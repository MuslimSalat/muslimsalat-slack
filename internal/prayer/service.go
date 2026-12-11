package prayer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client calls the public MuslimSalat API with this service's own key (X-API-Key), so the admin usage pages
// count the bot under its own name.
type Client struct {
	Base      string
	Key       string
	UserAgent string
	HTTP      *http.Client
}

func NewClient(base, key, ua string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), Key: key, UserAgent: ua, HTTP: &http.Client{Timeout: 20 * time.Second}}
}

// Get fetches a path with a query and returns the body of a 200 answer.
func (c *Client) Get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	full := c.Base + path
	if len(q) > 0 {
		full += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, full, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)
	if c.Key != "" {
		req.Header.Set("X-API-Key", c.Key)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the MuslimSalat API could not be reached: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("the MuslimSalat API is busy right now; try again in a minute")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the MuslimSalat API answered %d", resp.StatusCode)
	}
	return body, nil
}

// PathPlace escapes a place as a URL path segment, keeping the comma of "lat,lng" readable.
func PathPlace(p string) string { return strings.ReplaceAll(url.PathEscape(p), "%2C", ",") }

// Fetcher is what the Service needs from the API (a fake in tests).
type Fetcher interface {
	Get(ctx context.Context, path string, q url.Values) ([]byte, error)
}

// MonthStore keeps fetched months across restarts (SQLite in production).
type MonthStore interface {
	LoadMonth(key, month string) (body []byte, fetched time.Time, ok bool)
	SaveMonth(key, month string, body []byte, fetched time.Time) error
}

// Service is the cache in front of the API. Timetables are fetched a month at a time per Key and kept in memory
// and in the store; reminders for every server are planned from the cache, so the API is called about once a
// month per distinct place, never per server per minute.
type Service struct {
	api   Fetcher
	store MonthStore
	now   func() time.Time

	// Refresh is how old a stored month may get before it is fetched again (a mosque may update its timetable).
	Refresh time.Duration

	mu       sync.Mutex
	months   map[string]*monthEntry // key|YYYY-MM
	notFound map[string]time.Time   // place key → until
	extra    map[string]extraEntry  // ramadan.json, methods.json
	inflight map[string]*call
	sem      chan struct{}
}

type monthEntry struct {
	times   *Times
	fetched time.Time
}

type extraEntry struct {
	body    []byte
	expires time.Time
}

type call struct {
	done chan struct{}
	err  error
}

func NewService(api Fetcher, store MonthStore, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{api: api, store: store, now: now, Refresh: 7 * 24 * time.Hour,
		months: map[string]*monthEntry{}, notFound: map[string]time.Time{}, extra: map[string]extraEntry{},
		inflight: map[string]*call{}, sem: make(chan struct{}, 4)}
}

func monthID(t time.Time) string { return t.Format("2006-01") }

// Month returns the whole month (local dates) for a Key. ym is any time in that month; only year and month count.
func (s *Service) Month(ctx context.Context, k Key, ym time.Time) (*Times, error) {
	if !k.Valid() {
		return nil, errors.New("no place set")
	}
	mid := monthID(ym)
	ck := k.String() + "|" + mid
	for {
		s.mu.Lock()
		if until, ok := s.notFound[strings.ToLower(k.String())]; ok && s.now().Before(until) {
			s.mu.Unlock()
			return nil, &PlaceNotFound{Place: k.Place}
		}
		if e, ok := s.months[ck]; ok && s.now().Sub(e.fetched) < s.Refresh {
			s.mu.Unlock()
			return e.times, nil
		}
		if c, ok := s.inflight[ck]; ok {
			s.mu.Unlock()
			select {
			case <-c.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if c.err != nil {
				return nil, c.err
			}
			continue // read the result from the map
		}
		c := &call{done: make(chan struct{})}
		s.inflight[ck] = c
		s.mu.Unlock()

		t, err := s.load(ctx, k, mid)
		s.mu.Lock()
		delete(s.inflight, ck)
		c.err = err
		close(c.done)
		s.mu.Unlock()
		return t, err
	}
}

func (s *Service) load(ctx context.Context, k Key, mid string) (*Times, error) {
	ks := k.String()
	var stale *Times
	if s.store != nil {
		if body, fetched, ok := s.store.LoadMonth(ks, mid); ok {
			if t, err := Parse(body, k.Place); err == nil {
				if s.now().Sub(fetched) < s.Refresh {
					s.keep(ks+"|"+mid, t, fetched)
					return t, nil
				}
				stale = t
			}
		}
	}
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	body, err := s.fetchMonth(ctx, k, mid)
	<-s.sem
	if err == nil {
		var t *Times
		t, err = Parse(body, k.Place)
		if err == nil {
			now := s.now()
			s.keep(ks+"|"+mid, t, now)
			if s.store != nil {
				_ = s.store.SaveMonth(ks, mid, body, now)
			}
			return t, nil
		}
	}
	var nf *PlaceNotFound
	if errors.As(err, &nf) {
		s.mu.Lock()
		s.notFound[strings.ToLower(ks)] = s.now().Add(time.Hour)
		s.mu.Unlock()
		return nil, err
	}
	if stale != nil { // the API is down: an old copy of a mosque's timetable beats no reminder; try again in an hour
		s.keep(ks+"|"+mid, stale, s.now().Add(time.Hour-s.Refresh))
		return stale, nil
	}
	return nil, err
}

func (s *Service) keep(ck string, t *Times, fetched time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.months) > 50000 {
		s.months = map[string]*monthEntry{}
	}
	s.months[ck] = &monthEntry{times: t, fetched: fetched}
}

func (s *Service) fetchMonth(ctx context.Context, k Key, mid string) ([]byte, error) {
	q := url.Values{}
	q.Set("date", mid+"-01")
	q.Set("ramadan", "1") // adds imsak and iftar to every day
	if k.Method != "" {   // only what an admin chose: anything else would replace the local mosque's timetable
		q.Set("method", k.Method)
	}
	if k.Asr != "" {
		q.Set("asr", k.Asr)
	}
	return s.api.Get(ctx, "/"+PathPlace(k.Place)+"/monthly.json", q)
}

// Window returns the place's details and every day whose local date falls between from and to (inclusive).
// It fetches at most the months those dates touch.
func (s *Service) Window(ctx context.Context, k Key, from, to time.Time) (*Times, error) {
	first, err := s.Month(ctx, k, from.UTC())
	if err != nil {
		return nil, err
	}
	loc := first.Loc
	lf, lt := from.In(loc), to.In(loc)
	start := time.Date(lf.Year(), lf.Month(), lf.Day(), 0, 0, 0, 0, loc)
	end := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, loc)
	out := &Times{Info: first.Info, Loc: loc}
	seen := map[string]bool{}
	// months by their local year and month (comparing instants would skip a month in zones ahead of UTC)
	last := end.Year()*12 + int(end.Month()) - 1
	for m := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC); m.Year()*12+int(m.Month())-1 <= last; m = m.AddDate(0, 1, 0) {
		t := first
		if monthID(m) != monthID(from.UTC()) {
			if t, err = s.Month(ctx, k, m); err != nil {
				return nil, err
			}
		}
		for _, d := range t.Days {
			id := d.Date.Format("2006-01-02")
			if d.Date.Before(start) || d.Date.After(end) || seen[id] {
				continue
			}
			seen[id] = true
			out.Days = append(out.Days, d)
		}
		out.Info = t.Info
	}
	sortDays(out.Days)
	return out, nil
}

func sortDays(d []Day) {
	for i := 1; i < len(d); i++ {
		for j := i; j > 0 && d[j].Date.Before(d[j-1].Date); j-- {
			d[j], d[j-1] = d[j-1], d[j]
		}
	}
}

// Day returns one local date (y, m, d) at the place.
func (s *Service) Day(ctx context.Context, k Key, date time.Time) (*Times, Day, error) {
	t, err := s.Month(ctx, k, date)
	if err != nil {
		return nil, Day{}, err
	}
	for _, d := range t.Days {
		if d.Date.Year() == date.Year() && d.Date.Month() == date.Month() && d.Date.Day() == date.Day() {
			return t, d, nil
		}
	}
	return t, Day{}, fmt.Errorf("no times for %s", date.Format("2006-01-02"))
}

// Today returns today and tomorrow at the place, by the place's own clock.
func (s *Service) Today(ctx context.Context, k Key) (*Times, error) {
	now := s.now()
	return s.Window(ctx, k, now, now.Add(30*time.Hour))
}

// Ramadan returns the API's ramadan.json for a Key (the coming or current Ramadan), cached for 12 hours.
func (s *Service) Ramadan(ctx context.Context, k Key) (*Times, error) {
	q := url.Values{}
	if k.Method != "" {
		q.Set("method", k.Method)
	}
	if k.Asr != "" {
		q.Set("asr", k.Asr)
	}
	body, err := s.cachedGet(ctx, "ramadan|"+k.String(), "/"+PathPlace(k.Place)+"/ramadan.json", q, 12*time.Hour)
	if err != nil {
		return nil, err
	}
	return Parse(body, k.Place)
}

// Method is one entry of /api/methods.json.
type Method struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Verified bool   `json:"verified"`
}

// Methods returns the methods list, cached for a day.
func (s *Service) Methods(ctx context.Context) ([]Method, error) {
	body, err := s.cachedGet(ctx, "methods", "/api/methods.json", nil, 24*time.Hour)
	if err != nil {
		return nil, err
	}
	var m []Method
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("the MuslimSalat methods list was unreadable")
	}
	return m, nil
}

func (s *Service) cachedGet(ctx context.Context, ck, path string, q url.Values, ttl time.Duration) ([]byte, error) {
	s.mu.Lock()
	e, ok := s.extra[ck]
	s.mu.Unlock()
	if ok && s.now().Before(e.expires) {
		return e.body, nil
	}
	body, err := s.api.Get(ctx, path, q)
	if err != nil {
		if ok {
			return e.body, nil
		}
		return nil, err
	}
	s.mu.Lock()
	if len(s.extra) > 5000 {
		s.extra = map[string]extraEntry{}
	}
	s.extra[ck] = extraEntry{body: body, expires: s.now().Add(ttl)}
	s.mu.Unlock()
	return body, nil
}
