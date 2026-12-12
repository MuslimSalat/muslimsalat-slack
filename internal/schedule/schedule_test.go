package schedule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/fake"
	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	seal, err := store.NewSealer(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.TempDir()+"/app.db", seal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func utc(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func service(api *fake.API, now time.Time, db prayer.MonthStore) *prayer.Service {
	return prayer.NewService(api, db, func() time.Time { return now })
}

// remind is a person in team T subscribed to the default reminders. IDs in the tests are "T:<target>:<date>:<what>".
func remind(team, target string) store.Sub {
	return store.Sub{TeamID: team, Target: target, IsUser: true, Prefs: store.DefaultPrefs()}
}

func plan(t *testing.T, api *fake.API, place string, s store.Sub, from, to time.Time) []Event {
	t.Helper()
	s.Prefs.Place = place
	res := Plan(context.Background(), service(api, from, nil), []store.Sub{s}, nil, from, to)
	for k, err := range res.Failed {
		t.Fatalf("%s: %v", k, err)
	}
	return res.Events
}

func find(evs []Event, id string) (Event, bool) {
	for _, e := range evs {
		if e.ID == id {
			return e, true
		}
	}
	return Event{}, false
}

// Fajr at 05:00 London is 05:00 UTC in winter and 04:00 UTC in summer; the switch happens on the right night.
func TestLondonSpringForward(t *testing.T) {
	api := fake.New()
	evs := plan(t, api, "London", remind("g", "c"), utc("2027-03-26 12:00"), utc("2027-03-29 12:00"))
	cases := map[string]string{
		"g:c:2027-03-27:fajr":    "2027-03-27 05:00", // GMT
		"g:c:2027-03-28:fajr":    "2027-03-28 04:00", // BST from 01:00 UTC that morning
		"g:c:2027-03-28:maghrib": "2027-03-28 17:00",
		"g:c:2027-03-29:fajr":    "2027-03-29 04:00",
	}
	for id, want := range cases {
		e, ok := find(evs, id)
		if !ok {
			t.Fatalf("%s not planned", id)
		}
		if !e.At.Equal(utc(want)) {
			t.Errorf("%s at %s UTC, want %s", id, e.At.UTC().Format("2006-01-02 15:04"), want)
		}
		if e.Timetable != "Regent's Park Mosque (London Central Mosque)" {
			t.Errorf("timetable %q", e.Timetable)
		}
	}
}

func TestLondonFallBack(t *testing.T) {
	api := fake.New()
	evs := plan(t, api, "London", remind("g", "c"), utc("2027-10-30 00:00"), utc("2027-11-01 00:00"))
	for id, want := range map[string]string{
		"g:c:2027-10-30:fajr":  "2027-10-30 04:00", // BST
		"g:c:2027-10-31:fajr":  "2027-10-31 05:00", // GMT from 01:00 UTC
		"g:c:2027-10-31:isha":  "2027-10-31 19:30",
		"g:c:2027-10-30:dhuhr": "2027-10-30 11:00",
	} {
		e, ok := find(evs, id)
		if !ok || !e.At.Equal(utc(want)) {
			t.Errorf("%s = %v (found %v), want %s", id, e.At.UTC(), ok, want)
		}
	}
}

// A wall-clock time that does not exist (inside the spring-forward gap) still fires once, at the moment the
// clocks reach it; a repeated hour in autumn fires once.
func TestDSTGapAndRepeatedHour(t *testing.T) {
	api := fake.New() // Gap City: Fajr 01:30 every day
	evs := plan(t, api, "gapcity", remind("g", "c"), utc("2027-03-27 12:00"), utc("2027-03-29 00:00"))
	e, ok := find(evs, "g:c:2027-03-28:fajr")
	if !ok {
		t.Fatal("fajr in the gap was not planned")
	}
	if !e.At.Equal(utc("2027-03-28 01:30")) {
		t.Errorf("fajr in the gap at %v UTC, want 01:30 UTC (02:30 BST)", e.At.UTC())
	}
	evs = plan(t, api, "gapcity", remind("g", "c"), utc("2027-10-30 12:00"), utc("2027-11-01 00:00"))
	n := 0
	for _, e := range evs {
		if strings.HasPrefix(e.ID, "g:c:2027-10-31:fajr") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("repeated hour: %d fajr events, want 1", n)
	}
}

func TestOtherZones(t *testing.T) {
	api := fake.New()
	// New York springs forward on 14 March 2027
	evs := plan(t, api, "New York", remind("g", "c"), utc("2027-03-13 00:00"), utc("2027-03-15 12:00"))
	for id, want := range map[string]string{"g:c:2027-03-13:fajr": "2027-03-13 10:00", "g:c:2027-03-14:fajr": "2027-03-14 09:00"} {
		if e, ok := find(evs, id); !ok || !e.At.Equal(utc(want)) {
			t.Errorf("NY %s = %v, want %s", id, e.At.UTC(), want)
		}
	}
	// Sydney falls back on 4 April 2027 (southern hemisphere)
	evs = plan(t, api, "Sydney", remind("g", "c"), utc("2027-04-02 00:00"), utc("2027-04-05 00:00"))
	for id, want := range map[string]string{"g:c:2027-04-03:dhuhr": "2027-04-03 01:00", "g:c:2027-04-04:dhuhr": "2027-04-04 02:00"} {
		if e, ok := find(evs, id); !ok || !e.At.Equal(utc(want)) {
			t.Errorf("Sydney %s = %v, want %s", id, e.At.UTC(), want)
		}
	}
	// Karachi has no DST: +5 all year
	evs = plan(t, api, "Karachi", remind("g", "c"), utc("2027-06-01 00:00"), utc("2027-06-02 00:00"))
	if e, ok := find(evs, "g:c:2027-06-01:maghrib"); !ok || !e.At.Equal(utc("2027-06-01 13:00")) {
		t.Errorf("Karachi maghrib = %v", e.At.UTC())
	}
}

// Planned late in the evening, the next day's Fajr is there; across a month end the next month is fetched;
// each date gets its own event id.
func TestDayAndMonthChange(t *testing.T) {
	api := fake.New()
	// 23:00 on 31 January in London
	evs := plan(t, api, "London", remind("g", "c"), utc("2027-01-31 23:00"), utc("2027-02-01 23:00"))
	if _, ok := find(evs, "g:c:2027-02-01:fajr"); !ok {
		t.Fatal("tomorrow's Fajr (next month) is missing")
	}
	if _, ok := find(evs, "g:c:2027-01-31:isha"); ok {
		t.Error("today's Isha has passed and should not be planned")
	}
	if api.Calls("date=2027-02-01") == 0 || api.Calls("date=2027-01-01") == 0 {
		t.Errorf("both months should be fetched: %v", api.Requests)
	}
	// Auckland is UTC+13 in January: at 12:00 UTC on 31 December it is already 1 January there
	evs = plan(t, api, "Auckland", remind("g", "c"), utc("2027-12-31 12:00"), utc("2028-01-01 12:00"))
	// so its 1 January Fajr (05:00 NZDT) is at 16:00 UTC on 31 December, from January's timetable
	e, ok := find(evs, "g:c:2028-01-01:fajr")
	if !ok || !e.At.Equal(utc("2027-12-31 16:00")) {
		t.Errorf("Auckland fajr on 1 January = %v %v", e.At.UTC(), ok)
	}
	// Honolulu is UTC-10: at 05:00 UTC on 1 March it is still 28 February there
	evs = plan(t, api, "Honolulu", remind("g", "c"), utc("2027-03-01 05:00"), utc("2027-03-02 05:00"))
	if e, ok := find(evs, "g:c:2027-02-28:isha"); !ok || !e.At.Equal(utc("2027-03-01 05:30")) {
		t.Errorf("Honolulu isha on 28 February = %v %v", e.At.UTC(), ok)
	}
}

func TestFridayAndPrayerChoice(t *testing.T) {
	api := fake.New()
	r := remind("g", "c")
	r.Prefs.Prayers = store.BitDhuhr | store.BitSunrise
	r.Prefs.PreMinutes = 10
	r.Prefs.Kahf = true
	evs := plan(t, api, "London", r, utc("2027-01-08 00:00"), utc("2027-01-09 00:00")) // a Friday
	var kinds []string
	for _, e := range evs {
		kinds = append(kinds, e.ID)
	}
	want := []string{"g:c:2027-01-08:sunrise", "g:c:2027-01-08:kahf", "g:c:2027-01-08:pre-dhuhr", "g:c:2027-01-08:dhuhr"}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("events %v, want %v", kinds, want)
	}
	if e, _ := find(evs, "g:c:2027-01-08:dhuhr"); e.Label != "jumuah" {
		t.Errorf("Friday Dhuhr label %q", e.Label)
	}
	if e, _ := find(evs, "g:c:2027-01-08:pre-dhuhr"); !e.At.Equal(utc("2027-01-08 11:50")) || e.Kind != KindPre {
		t.Errorf("pre-dhuhr %v", e.At)
	}
	if e, _ := find(evs, "g:c:2027-01-08:kahf"); !e.At.Equal(utc("2027-01-08 07:30")) {
		t.Errorf("kahf at %v, want an hour after sunrise", e.At)
	}
}

// In Ramadan: a Suhoor reminder before Imsak, Maghrib relabelled Iftar (one message, not two), even for a
// channel that does not post Maghrib otherwise.
func TestRamadan(t *testing.T) {
	api := fake.New() // 1 Ramadan = 8 Feb 2027; London Imsak 04:50
	r := remind("g", "c")
	r.Prefs.Prayers = store.BitFajr
	evs := plan(t, api, "London", r, utc("2027-02-07 00:00"), utc("2027-02-09 00:00"))
	if _, ok := find(evs, "g:c:2027-02-07:suhoor"); ok {
		t.Error("no Suhoor reminder before Ramadan")
	}
	s, ok := find(evs, "g:c:2027-02-08:suhoor")
	if !ok || !s.At.Equal(utc("2027-02-08 04:20")) || s.RamadanDay != 1 {
		t.Errorf("suhoor = %+v", s)
	}
	m, ok := find(evs, "g:c:2027-02-08:maghrib")
	if !ok || m.Label != "iftar" {
		t.Errorf("iftar = %+v", m)
	}
	n := 0
	for _, e := range evs {
		if strings.HasPrefix(e.ID, "g:c:2027-02-08:") && e.At.Equal(utc("2027-02-08 18:00")) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d messages at Maghrib, want 1", n)
	}
	if _, ok := find(evs, "g:c:2027-02-07:maghrib"); ok {
		t.Error("Maghrib before Ramadan was not chosen for this channel")
	}

	// someone who follows a mosque that sights the moon a day later (adjust -1) starts Ramadan on 9 February
	r.Prefs.Place, r.Prefs.HijriAdjust = "London", -1
	res := Plan(context.Background(), service(api, utc("2027-02-07 00:00"), nil), []store.Sub{r}, nil, utc("2027-02-07 00:00"), utc("2027-02-10 00:00"))
	if _, ok := find(res.Events, "g:c:2027-02-08:suhoor"); ok {
		t.Error("adjusted -1: no Suhoor on 8 February")
	}
	if e, ok := find(res.Events, "g:c:2027-02-09:suhoor"); !ok || e.RamadanDay != 1 {
		t.Errorf("adjusted -1: Suhoor on 9 February is day 1, got %+v %v", e.RamadanDay, ok)
	}
}

// Many people in many workspaces, in a few cities: one timetable fetch per city per month, not per person.
func TestManyWorkspacesShareTimetables(t *testing.T) {
	api := fake.New()
	cities := []string{"London", "london", "New York", "Sydney", "Karachi", "Manchester"}
	var subs []store.Sub
	for i := 0; i < 20000; i++ {
		s := remind(fmt.Sprintf("T%d", i%400), fmt.Sprintf("U%d", i))
		s.Prefs.Place = cities[i%len(cities)]
		if i%3 == 0 { // a third are channel reminders
			s.IsUser, s.Target = false, fmt.Sprintf("C%d", i)
		}
		subs = append(subs, s)
	}
	from := utc("2027-05-10 00:00")
	res := Plan(context.Background(), service(api, from, nil), subs, nil, from, from.Add(26*time.Hour))
	if len(res.Failed) != 0 {
		t.Fatal(res.Failed)
	}
	if got := len(api.Requests); got > 5 { // 5 distinct cities ("London" = "london"), one month each
		t.Errorf("%d API calls for 20000 subscriptions, want 5: %v", got, api.Requests)
	}
	if len(res.Events) < 20000*5 {
		t.Errorf("only %d events", len(res.Events))
	}
	ids := map[string]bool{}
	for i, e := range res.Events {
		if i > 0 && e.At.Before(res.Events[i-1].At) {
			t.Fatal("events are not in time order")
		}
		if ids[e.ID] {
			t.Fatalf("event id %s twice", e.ID)
		}
		ids[e.ID] = true
	}
}

// Never send method or Asr unless someone chose them (SPEC section 2).
func TestNoMethodUnlessChosen(t *testing.T) {
	api := fake.New()
	a, b, c := remind("T", "1"), remind("T", "2"), remind("T2", "3")
	a.Prefs.Place = "London"
	b.Prefs.Place, b.Prefs.Method, b.Prefs.Asr = "Manchester", "mwl", "hanafi"
	c.Prefs.Place = "Sydney"
	from := utc("2027-05-10 00:00")
	res := Plan(context.Background(), service(api, from, nil), []store.Sub{a, b, c}, nil, from, from.Add(time.Hour*20))
	for _, r := range api.Requests {
		hasMethod := strings.Contains(r, "method=") || strings.Contains(r, "asr=")
		if strings.HasPrefix(r, "/Manchester/") != hasMethod {
			t.Errorf("request %s: method/asr only for the person who chose them", r)
		}
	}
	for _, e := range res.Events {
		if e.Target == "2" && e.Timetable != "Method mwl" {
			t.Errorf("chosen method not shown: %q", e.Timetable)
		}
		if e.Target == "1" && e.Timetable != "Regent's Park Mosque (London Central Mosque)" {
			t.Errorf("local mosque not shown: %q", e.Timetable)
		}
	}
}

// "Pause for today" drops every reminder until the snooze ends, then they come back.
func TestSnooze(t *testing.T) {
	api := fake.New()
	s := remind("g", "c")
	s.SnoozeUntil = utc("2027-06-02 00:00") // midnight in London is 23:00 UTC; the app sets the place's midnight
	evs := plan(t, api, "London", s, utc("2027-06-01 00:00"), utc("2027-06-03 00:00"))
	for _, e := range evs {
		if e.At.Before(s.SnoozeUntil) {
			t.Errorf("%s planned during the pause", e.ID)
		}
	}
	if _, ok := find(evs, "g:c:2027-06-02:fajr"); !ok {
		t.Error("reminders did not come back after the pause")
	}
}

// The daily verse is at the hour of the place's own clock, across DST.
func TestDailyVerse(t *testing.T) {
	api := fake.New()
	v := store.Verse{TeamID: "T", ChannelID: "C", Hour: 7, Place: "London"}
	from := utc("2027-03-27 00:00")
	res := Plan(context.Background(), service(api, from, nil), nil, []store.Verse{v}, from, from.Add(48*time.Hour))
	if e, ok := find(res.Events, "T:C:2027-03-27:verse"); !ok || !e.At.Equal(utc("2027-03-27 07:00")) {
		t.Errorf("verse before DST = %v %v", e.At.UTC(), ok)
	}
	if e, ok := find(res.Events, "T:C:2027-03-28:verse"); !ok || !e.At.Equal(utc("2027-03-28 06:00")) {
		t.Errorf("verse after DST = %v %v", e.At.UTC(), ok)
	}
}

// The GlobalQuran app has no place: a daily verse follows a time zone, without asking for a timetable.
func TestDailyVerseInATimeZone(t *testing.T) {
	api := fake.New()
	from := utc("2027-03-27 00:00")
	vs := []store.Verse{
		{TeamID: "T", ChannelID: "U1", Hour: 7, Place: "tz:Europe/London"},
		{TeamID: "T", ChannelID: "C2", Hour: 21, Place: "tz:Asia/Karachi"},
		{TeamID: "T", ChannelID: "C3", Hour: 9, Place: "tz:Not/AZone"}, // falls back to UTC
	}
	res := Plan(context.Background(), service(api, from, nil), nil, vs, from, from.Add(48*time.Hour))
	for id, want := range map[string]string{
		"T:U1:2027-03-27:verse": "2027-03-27 07:00", "T:U1:2027-03-28:verse": "2027-03-28 06:00", // London's clocks go forward
		"T:C2:2027-03-27:verse": "2027-03-27 16:00", "T:C3:2027-03-27:verse": "2027-03-27 09:00",
	} {
		if e, ok := find(res.Events, id); !ok || !e.At.Equal(utc(want)) {
			t.Errorf("%s = %v %v, want %s", id, e.At.UTC(), ok, want)
		}
	}
	if api.Calls("") != 0 {
		t.Errorf("a time zone verse fetched %d timetables", api.Calls(""))
	}
}

// ---------- the runner ----------

type sink struct {
	mu        sync.Mutex
	sent      map[string]int
	gone      map[string]bool
	teamGone  map[string]bool
	limitOnce map[string]bool
}

func (s *sink) Send(_ context.Context, e Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.teamGone[e.TeamID] {
		return fmt.Errorf("%w: test", ErrTeamGone)
	}
	if s.gone[e.Target] {
		return fmt.Errorf("%w: test", ErrGone)
	}
	if s.limitOnce[e.ID] {
		delete(s.limitOnce, e.ID)
		return &RetryAfter{Wait: 2 * time.Second}
	}
	s.sent[e.ID]++
	return nil
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func install(t *testing.T, db *store.Store, team string) {
	t.Helper()
	if err := db.SaveTeam(store.Team{ID: team, Token: "xoxb-" + team}); err != nil {
		t.Fatal(err)
	}
}

func subscribe(t *testing.T, db *store.Store, team, user, place string) {
	t.Helper()
	u, _ := db.User(team, user)
	u.Prefs.Place, u.Subscribed = place, true
	if err := db.SaveUser(u); err != nil {
		t.Fatal(err)
	}
}

func newRunner(src Source, db Settings, out Sender, clock func() time.Time) *Runner {
	return &Runner{Src: src, DB: db, Out: out, Log: quiet(), Now: clock, PerSec: 1e6, TeamPerSec: 1e6,
		Sleep: func(context.Context, time.Duration) {}}
}

// A simulated day and a half for 2,000 people and 100 channels in 50 workspaces, in several cities, with two
// runners sharing the database the way the old and new containers do during a deploy: every reminder is posted
// exactly once, on time.
func TestRunnerPostsEachEventOnce(t *testing.T) {
	db := newStore(t)
	api := fake.New()
	cities := []string{"London", "New York", "Sydney", "Karachi", "Auckland"}
	for i := 0; i < 50; i++ {
		install(t, db, fmt.Sprintf("T%d", i))
	}
	for i := 0; i < 2000; i++ {
		subscribe(t, db, fmt.Sprintf("T%d", i%50), fmt.Sprintf("U%d", i), cities[i%len(cities)])
	}
	for i := 0; i < 100; i++ {
		c := store.Channel{TeamID: fmt.Sprintf("T%d", i%50), ChannelID: fmt.Sprintf("C%d", i), Prefs: store.DefaultPrefs()}
		c.Prefs.Place = cities[i%len(cities)]
		if err := db.SaveChannel(c); err != nil {
			t.Fatal(err)
		}
	}
	// someone who never chose a place gets nothing (no place is guessed for reminders)
	u, _ := db.User("T0", "nowhere")
	u.Subscribed = true
	_ = db.SaveUser(u)

	now := utc("2027-03-27 12:00") // across London's DST change
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	src := service(api, now, db)
	out := &sink{sent: map[string]int{}}
	r1, r2 := newRunner(src, db, out, clock), newRunner(src, db, out, clock)
	ctx := context.Background()
	r1.Start(ctx)
	r2.Start(ctx)
	end := now.Add(36 * time.Hour)
	for clock().Before(end) { // the real runner wakes at each event; 2 min is within the 10 min grace
		r1.Tick(ctx)
		r2.Tick(ctx)
		r1.Drain()
		r2.Drain()
		mu.Lock()
		now = now.Add(2 * time.Minute)
		mu.Unlock()
	}
	r1.Stop()
	r2.Stop()

	if len(out.sent) == 0 {
		t.Fatal("nothing was posted")
	}
	for id, n := range out.sent {
		if n != 1 {
			t.Errorf("%s posted %d times", id, n)
		}
	}
	// five prayers a day: 36 h covers at least six prayers for everyone
	per := map[string]int{}
	for id := range out.sent {
		p := strings.SplitN(id, ":", 3)
		per[p[0]+":"+p[1]]++
	}
	if len(per) != 2100 {
		t.Errorf("%d targets got reminders, want 2100", len(per))
	}
	for target, n := range per {
		if n < 6 { // Sydney: 23:00 to 11:00 a day later is six prayers
			t.Errorf("%s got only %d reminders in 36 h", target, n)
		}
	}
	if per["T0:nowhere"] != 0 {
		t.Error("someone with no place got reminders")
	}
	if c := len(api.Requests); c > 12 {
		t.Errorf("%d API calls for 2100 subscriptions over 36 h", c)
	}
	if out.sent["T0:U0:2027-03-28:fajr"] != 1 {
		t.Error("London Fajr on the DST morning was not posted")
	}
}

// A reminder whose time passed while the app was down is skipped, not posted late; one within the grace
// period is still posted.
func TestRunnerSkipsStale(t *testing.T) {
	db := newStore(t)
	api := fake.New()
	install(t, db, "g")
	subscribe(t, db, "g", "c", "London")
	out := &sink{sent: map[string]int{}}
	now := utc("2027-06-01 12:05") // Dhuhr (11:00 UTC) long gone; Asr at 14:00 UTC
	r := newRunner(service(api, now, db), db, out, func() time.Time { return now })
	ctx := context.Background()
	r.Start(ctx)
	r.Tick(ctx)
	r.Drain()
	now = utc("2027-06-01 14:07") // started late: Asr 7 minutes ago is still posted
	r.Tick(ctx)
	r.Stop()
	if out.sent["g:c:2027-06-01:dhuhr"] != 0 {
		t.Error("a Dhuhr reminder an hour late was posted")
	}
	if out.sent["g:c:2027-06-01:asr"] != 1 {
		t.Errorf("Asr 7 minutes late should be posted: %v", out.sent)
	}
}

// Slack's 429: the post is retried after Retry-After, and still posted once.
func TestRunnerRetriesAfterRateLimit(t *testing.T) {
	db := newStore(t)
	api := fake.New()
	install(t, db, "g")
	subscribe(t, db, "g", "c", "London")
	out := &sink{sent: map[string]int{}, limitOnce: map[string]bool{"g:c:2027-06-01:dhuhr": true}}
	now := utc("2027-06-01 11:00")
	r := newRunner(service(api, now, db), db, out, func() time.Time { return now })
	ctx := context.Background()
	r.Start(ctx)
	r.Tick(ctx)
	r.Stop()
	if out.sent["g:c:2027-06-01:dhuhr"] != 1 {
		t.Errorf("rate-limited post not retried: %v", out.sent)
	}
}

// A channel the app was removed from stops; a person who left keeps nothing subscribed; others go on.
func TestRunnerDropsGoneTargets(t *testing.T) {
	db := newStore(t)
	api := fake.New()
	install(t, db, "g")
	for _, ch := range []string{"dead", "alive"} {
		c := store.Channel{TeamID: "g", ChannelID: ch, Prefs: store.DefaultPrefs()}
		c.Prefs.Place = "London"
		_ = db.SaveChannel(c)
	}
	subscribe(t, db, "g", "Ugone", "London")
	out := &sink{sent: map[string]int{}, gone: map[string]bool{"dead": true, "Ugone": true}}
	now := utc("2027-06-01 10:59")
	r := newRunner(service(api, now, db), db, out, func() time.Time { return now })
	ctx := context.Background()
	r.Start(ctx)
	r.Tick(ctx)
	now = utc("2027-06-01 11:00")
	r.Tick(ctx)
	r.Stop()
	chs, _ := db.Channels("g")
	if len(chs) != 1 || chs[0].ChannelID != "alive" {
		t.Errorf("channels left: %+v", chs)
	}
	if u, _ := db.User("g", "Ugone"); u.Subscribed {
		t.Error("a person who cannot be reached is still subscribed")
	}
}

// A revoked token (uninstalled while the app was down) forgets the whole workspace and posts nothing more there.
func TestRunnerForgetsRevokedWorkspace(t *testing.T) {
	db := newStore(t)
	api := fake.New()
	install(t, db, "gone")
	install(t, db, "ok")
	for i := 0; i < 20; i++ {
		subscribe(t, db, "gone", fmt.Sprintf("U%d", i), "London")
		subscribe(t, db, "ok", fmt.Sprintf("U%d", i), "London")
	}
	out := &sink{sent: map[string]int{}, teamGone: map[string]bool{"gone": true}}
	now := utc("2027-06-01 11:00")
	r := newRunner(service(api, now, db), db, out, func() time.Time { return now })
	ctx := context.Background()
	r.Start(ctx)
	r.Tick(ctx)
	r.Stop()
	if _, ok, _ := db.Team("gone"); ok {
		t.Error("the revoked workspace is still stored")
	}
	if subs, _ := db.Subs(); len(subs) != 20 {
		t.Errorf("%d subscriptions left, want the other workspace's 20", len(subs))
	}
	n := 0
	for id := range out.sent {
		if strings.HasPrefix(id, "ok:") {
			n++
		}
	}
	if n != 20 {
		t.Errorf("the other workspace got %d reminders, want 20", n)
	}
}

// When settings change, the next tick plans again.
func TestRunnerReplansOnChange(t *testing.T) {
	db := newStore(t)
	api := fake.New()
	install(t, db, "g")
	now := utc("2027-06-01 10:00")
	r := newRunner(service(api, now, db), db, &sink{sent: map[string]int{}}, func() time.Time { return now })
	ctx := context.Background()
	r.Start(ctx)
	defer r.Stop()
	r.Tick(ctx)
	if r.Pending() != 0 {
		t.Fatalf("pending %d with no reminders", r.Pending())
	}
	subscribe(t, db, "g", "c", "London")
	if wait := r.Tick(ctx); wait <= 0 {
		t.Errorf("wait %v", wait)
	}
	if r.Pending() == 0 {
		t.Error("the new subscription was not planned")
	}
}

func TestAPIDownUsesStoredMonth(t *testing.T) {
	db := newStore(t)
	api := fake.New()
	now := utc("2027-06-01 10:00")
	if _, err := service(api, now, db).Window(context.Background(), prayer.Key{Place: "London"}, now, now); err != nil {
		t.Fatal(err)
	}
	// a restart while the API is down: the stored month is used
	api.Fail = errors.New("down")
	t2, err := service(api, now.Add(time.Hour), db).Window(context.Background(), prayer.Key{Place: "London"}, now, now)
	if err != nil || len(t2.Days) != 1 {
		t.Fatalf("stored month not used: %v (%d days)", err, len(t2.Days))
	}
	// ... even when it is older than the refresh age
	s := service(api, now.Add(10*24*time.Hour), db)
	if _, err := s.Month(context.Background(), prayer.Key{Place: "London"}, now); err != nil {
		t.Fatalf("stale month not used while the API is down: %v", err)
	}
}
