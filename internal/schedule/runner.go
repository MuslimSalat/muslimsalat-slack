package schedule

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

// ErrGone is returned by a Sender when the channel or person can no longer be reached (channel archived or
// deleted, the app removed from it, the account deactivated). The runner stops everything for that target.
var ErrGone = errors.New("target gone or not allowed")

// ErrTeamGone is returned when the workspace's token no longer works (uninstalled, revoked). The runner forgets
// the workspace.
var ErrTeamGone = errors.New("workspace token revoked")

// RetryAfter is returned by a Sender when Slack asks to slow down; the post is tried again after the wait.
type RetryAfter struct{ Wait time.Duration }

func (r *RetryAfter) Error() string { return "rate limited; retry after " + r.Wait.String() }

// Sender posts one event (Slack's chat.postMessage in production).
type Sender interface {
	Send(ctx context.Context, e Event) error
}

// Settings is what the runner reads from the database.
type Settings interface {
	ConfigVersion() (int64, error)
	Subs() ([]store.Sub, error)
	Verses(teamID string) ([]store.Verse, error)
	MarkSent(id string, at time.Time) (bool, error)
	PruneSent(before time.Time) error
	DeleteTarget(teamID, target string) error
	DeleteTeam(teamID string) error
}

// Runner keeps the plan and posts each event when its time comes.
//
// Posting: every workspace has its own lane with its own rate (Slack limits chat.postMessage per workspace),
// so one large workspace whose 2,000 members all pray Dhuhr at 12:04 cannot delay another workspace's
// reminders. A global limiter sits above the lanes.
type Runner struct {
	Src        Source
	DB         Settings
	Out        Sender
	Log        *slog.Logger
	Horizon    time.Duration // how far ahead to plan (default 26 h)
	Replan     time.Duration // rebuild the plan this often (default 1 h)
	Late       time.Duration // an event later than this is skipped, not posted stale (default 10 min)
	Poll       time.Duration // how often to look for settings changes (default 10 s)
	PerSec     float64       // posts per second across all workspaces (default 100)
	TeamPerSec float64       // posts per second in one workspace (default 4, about 240 a minute)
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) // waits for Retry-After (tests replace it)
	OnPlanned  func(PlanResult)
	Wake       <-chan struct{} // a settings change in this process: plan again at once instead of at the next poll

	mu       sync.Mutex
	events   []Event
	next     int // index of the first event not yet due
	plannedV int64
	plannedT time.Time
	planTo   time.Time
	global   *rate.Limiter
	lanes    map[string]*lane
	wg       sync.WaitGroup
	gone     map[string]bool // teams forgotten in this run, so queued posts for them are dropped
}

type lane struct {
	q       []Event
	limiter *rate.Limiter
	running bool
}

func (r *Runner) defaults() {
	if r.Horizon == 0 {
		r.Horizon = 26 * time.Hour
	}
	if r.Replan == 0 {
		r.Replan = time.Hour
	}
	if r.Late == 0 {
		r.Late = 10 * time.Minute
	}
	if r.Poll == 0 {
		r.Poll = 10 * time.Second
	}
	if r.PerSec == 0 {
		r.PerSec = 100
	}
	if r.TeamPerSec == 0 {
		r.TeamPerSec = 4
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.Sleep == nil {
		r.Sleep = func(ctx context.Context, d time.Duration) {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
			case <-t.C:
			}
		}
	}
	if r.Log == nil {
		r.Log = slog.Default()
	}
}

// Run plans and posts until ctx ends, then waits for posts in flight.
func (r *Runner) Run(ctx context.Context) {
	r.Start(ctx)
	defer r.Stop()
	for {
		wait := r.Tick(ctx)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-r.Wake:
			t.Stop()
		}
	}
}

// Start prepares the lanes. Run calls it; tests that drive Tick themselves call it too.
func (r *Runner) Start(ctx context.Context) {
	r.defaults()
	r.mu.Lock()
	r.global = rate.NewLimiter(rate.Limit(r.PerSec), int(r.PerSec))
	r.lanes = map[string]*lane{}
	r.gone = map[string]bool{}
	r.mu.Unlock()
}

// Stop waits until every queued post has been tried (or ctx ended).
func (r *Runner) Stop() {
	r.wg.Wait()
}

// Drain waits for the posts in flight (tests).
func (r *Runner) Drain() { r.wg.Wait() }

// Tick plans again when needed, hands every due event to its workspace's lane, and says how long to sleep.
func (r *Runner) Tick(ctx context.Context) time.Duration {
	now := r.Now()
	v, err := r.DB.ConfigVersion()
	if err != nil {
		r.Log.Error("reading settings version", "err", err)
	}
	r.mu.Lock()
	stale := v != r.plannedV || now.Sub(r.plannedT) >= r.Replan || r.planTo.Sub(now) < r.Horizon/2 || r.plannedT.IsZero()
	r.mu.Unlock()
	if stale {
		r.plan(ctx, now, v)
	}

	r.mu.Lock()
	var due []Event
	for r.next < len(r.events) && !r.events[r.next].At.After(now) {
		due = append(due, r.events[r.next])
		r.next++
	}
	wait := r.Poll
	if r.next < len(r.events) {
		if d := r.events[r.next].At.Sub(now); d < wait {
			wait = d
		}
	}
	r.mu.Unlock()

	for _, e := range due {
		if now.Sub(e.At) > r.Late {
			continue // the app was down at the time: a reminder long after the prayer began is worse than none
		}
		first, err := r.DB.MarkSent(e.ID, e.At)
		if err != nil {
			r.Log.Error("recording an event", "id", e.ID, "err", err)
			continue
		}
		if !first {
			continue // already posted (before a restart, or by the other container during a deploy)
		}
		r.enqueue(ctx, e)
	}
	if wait < 0 {
		wait = 0
	}
	return wait
}

func (r *Runner) enqueue(ctx context.Context, e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.lanes[e.TeamID]
	if l == nil {
		l = &lane{limiter: rate.NewLimiter(rate.Limit(r.TeamPerSec), int(r.TeamPerSec*2)+1)}
		r.lanes[e.TeamID] = l
	}
	l.q = append(l.q, e)
	if !l.running {
		l.running = true
		r.wg.Add(1)
		go r.drain(ctx, e.TeamID, l)
	}
}

// drain posts one workspace's queue in order at the workspace's rate, then ends.
func (r *Runner) drain(ctx context.Context, team string, l *lane) {
	defer r.wg.Done()
	for {
		r.mu.Lock()
		if len(l.q) == 0 || ctx.Err() != nil || r.gone[team] {
			l.q, l.running = nil, false
			r.mu.Unlock()
			return
		}
		e := l.q[0]
		l.q = l.q[1:]
		r.mu.Unlock()
		r.post(ctx, l, e)
	}
}

func (r *Runner) plan(ctx context.Context, now time.Time, v int64) {
	subs, err := r.DB.Subs()
	if err != nil {
		r.Log.Error("reading subscriptions", "err", err)
		return
	}
	verses, err := r.DB.Verses("")
	if err != nil {
		r.Log.Error("reading daily verses", "err", err)
		return
	}
	from, to := now.Add(-r.Late), now.Add(r.Horizon)
	res := Plan(ctx, r.Src, subs, verses, from, to)
	for k, err := range res.Failed {
		r.Log.Warn("timetable unavailable; its reminders wait for the next plan", "key", k, "err", err)
	}
	r.mu.Lock()
	r.events, r.next = res.Events, 0
	r.plannedV, r.plannedT, r.planTo = v, now, to
	r.gone = map[string]bool{}
	r.mu.Unlock()
	if err := r.DB.PruneSent(now.Add(-72 * time.Hour)); err != nil {
		r.Log.Warn("pruning sent events", "err", err)
	}
	r.Log.Info("planned", "events", len(res.Events), "subscriptions", len(subs), "verses", len(verses), "failed", len(res.Failed))
	if r.OnPlanned != nil {
		r.OnPlanned(res)
	}
}

func (r *Runner) post(ctx context.Context, l *lane, e Event) {
	for attempt := 0; attempt < 4; attempt++ {
		if err := l.limiter.Wait(ctx); err != nil {
			return
		}
		if err := r.global.Wait(ctx); err != nil {
			return
		}
		err := r.Out.Send(ctx, e)
		var ra *RetryAfter
		switch {
		case err == nil:
			return
		case errors.As(err, &ra):
			if r.Now().Add(ra.Wait).Sub(e.At) > r.Late {
				r.Log.Warn("rate limited past the late limit; skipped", "id", e.ID)
				return
			}
			r.Sleep(ctx, ra.Wait)
			continue
		case errors.Is(err, ErrTeamGone):
			r.Log.Info("workspace token revoked; forgetting the workspace", "team", e.TeamID)
			r.mu.Lock()
			r.gone[e.TeamID] = true
			r.mu.Unlock()
			if err := r.DB.DeleteTeam(e.TeamID); err != nil {
				r.Log.Error("forgetting a workspace", "err", err)
			}
			return
		case errors.Is(err, ErrGone):
			r.Log.Info("target gone; its reminders stop", "team", e.TeamID, "target", e.Target)
			if err := r.DB.DeleteTarget(e.TeamID, e.Target); err != nil {
				r.Log.Error("removing a gone target", "err", err)
			}
			return
		default:
			r.Log.Warn("posting failed", "id", e.ID, "err", err)
			return
		}
	}
}

// Pending is how many events are planned and not yet due (for the health page).
func (r *Runner) Pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events) - r.next
}
