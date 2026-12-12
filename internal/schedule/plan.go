// Package schedule turns every subscription (a person's DM or a channel, in any workspace) into a list of
// timed events and posts each one once.
//
// How it scales: subscriptions that share a timetable (a place, plus a method or Asr only if one was chosen)
// share one cached month of times (prayer.Service), so planning 50,000 people in 300 cities needs 300
// timetables, fetched about once a month each. The plan covers the next day and is rebuilt every hour and
// whenever settings change; between rebuilds the runner only sleeps until the next event. Each event has a
// stable ID recorded in the database before it is posted, so a restart, a replan or a second container during
// a deploy never posts it twice.
package schedule

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

// Kind of event.
type Kind string

const (
	KindPrayer Kind = "prayer" // the time of a prayer
	KindPre    Kind = "pre"    // a notice some minutes before a prayer
	KindSuhoor Kind = "suhoor" // Ramadan: minutes before Imsak
	KindKahf   Kind = "kahf"   // Friday: read Surah al-Kahf
	KindVerse  Kind = "verse"  // the daily verse
)

// Event is one message to post. It carries everything needed to write the message, so posting needs no API
// call (apart from the daily verse's text, which is cached per day and translation).
type Event struct {
	ID     string
	At     time.Time
	Kind   Kind
	TeamID string
	Target string // user ID or channel ID
	IsUser bool

	Prayer     string // fajr..isha
	Label      string // "jumuah" on Friday's Dhuhr, "iftar" on Ramadan's Maghrib, else the prayer
	Time       time.Time
	Lead       int // minutes, for KindPre and KindSuhoor
	Imsak      prayer.Clock
	Fajr       prayer.Clock
	RamadanDay int // day of Ramadan, 0 outside it

	Place     string // "London, UK"
	Query     string // the place as set ("london", "51.5074,-0.1278"), for links
	Timetable string // whose timetable: always shown
	Location  *time.Location

	Prefs store.Prefs
}

// Source gives the days for a timetable (prayer.Service in production).
type Source interface {
	Window(ctx context.Context, k prayer.Key, from, to time.Time) (*prayer.Times, error)
}

// KeyFor is the timetable a subscription follows: its place, with only the method or Asr it chose.
// Nothing is filled in from defaults (apps/SPEC.md section 2).
func KeyFor(p store.Prefs) prayer.Key {
	return prayer.Key{Place: p.Place, Method: p.Method, Asr: p.Asr}
}

// PlanResult is the events in [from, to), sorted by time, and the timetables that could not be read.
type PlanResult struct {
	Events []Event
	Failed map[string]error // timetable key → error (place not found, API down)
}

// Plan builds every event in [from, to).
func Plan(ctx context.Context, src Source, subs []store.Sub, verses []store.Verse, from, to time.Time) PlanResult {
	res := PlanResult{Failed: map[string]error{}}
	// one Window per distinct timetable, however many people use it
	windows := map[string]*prayer.Times{}
	window := func(k prayer.Key) (*prayer.Times, error) {
		ks := k.String()
		if t, ok := windows[ks]; ok {
			return t, nil
		}
		if err, ok := res.Failed[ks]; ok {
			return nil, err
		}
		// two extra days each side: the Hijri adjustment looks at neighbouring rows
		t, err := src.Window(ctx, k, from.Add(-50*time.Hour), to.Add(50*time.Hour))
		if err != nil {
			res.Failed[ks] = err
			return nil, err
		}
		windows[ks] = t
		return t, nil
	}

	for _, s := range subs {
		k := KeyFor(s.Prefs)
		if !k.Valid() {
			continue
		}
		t, err := window(k)
		if err != nil {
			continue
		}
		res.Events = append(res.Events, planSub(s, k, t, from, to)...)
	}
	for _, v := range verses {
		loc, place := time.UTC, ""
		if zone, ok := strings.CutPrefix(v.Place, "tz:"); ok {
			// the GlobalQuran app has no place: its daily verse follows a time zone
			if l, err := time.LoadLocation(zone); err == nil {
				loc = l
			}
		} else if v.Place != "" {
			if t, err := window(prayer.Key{Place: v.Place}); err == nil {
				loc, place = t.Loc, t.Info.Name
			}
		}
		res.Events = append(res.Events, planVerse(v, loc, place, from, to)...)
	}
	sort.SliceStable(res.Events, func(i, j int) bool { return res.Events[i].At.Before(res.Events[j].At) })
	return res
}

// AdjustedHijri is the Hijri date of a day after a moon-sighting adjustment: the API's Hijri date of the day
// adj days later (or earlier). Without that row it falls back to the day's own.
func AdjustedHijri(days []prayer.Day, i, adj int) prayer.Hijri {
	if adj == 0 {
		return days[i].Hijri
	}
	want := days[i].Date.AddDate(0, 0, adj)
	for _, d := range days {
		if d.Date.Year() == want.Year() && d.Date.YearDay() == want.YearDay() && d.Hijri.OK() {
			return d.Hijri
		}
	}
	return days[i].Hijri
}

// EventID is stable for a target, a local date and a moment, so it is recorded once however often it is planned.
func EventID(team, target, date, what string) string {
	return fmt.Sprintf("%s:%s:%s:%s", team, target, date, what)
}

func planSub(s store.Sub, k prayer.Key, t *prayer.Times, from, to time.Time) []Event {
	var out []Event
	p := s.Prefs
	base := Event{TeamID: s.TeamID, Target: s.Target, IsUser: s.IsUser, Place: t.Info.Name, Query: k.Place,
		Timetable: t.Info.MethodName, Location: t.Loc, Prefs: p}
	add := func(e Event) {
		if e.At.Before(from) || !e.At.Before(to) {
			return
		}
		if !s.SnoozeUntil.IsZero() && e.At.Before(s.SnoozeUntil) {
			return // paused for today
		}
		out = append(out, e)
	}
	for i, d := range t.Days {
		h := AdjustedHijri(t.Days, i, p.HijriAdjust)
		ramadan := h.IsRamadan()
		date := d.Date.Format("2006-01-02")
		rday := 0
		if ramadan {
			rday = h.Day
		}
		friday := d.Date.Weekday() == time.Friday
		for _, name := range prayer.Order {
			c := d.Get(name)
			if !c.OK {
				continue
			}
			on := p.Prayers&store.PrayerBit(name) != 0
			iftar := name == prayer.Maghrib && ramadan && p.Ramadan
			if !on && !iftar {
				continue
			}
			label := name
			switch {
			case name == prayer.Dhuhr && friday:
				label = "jumuah"
			case iftar:
				label = "iftar" // Iftar is at Maghrib: one message, relabelled, never two (SPEC section 3)
			}
			e := base
			e.Kind, e.Prayer, e.Label, e.Time, e.At, e.RamadanDay = KindPrayer, name, label, c.At, c.At, rday
			e.ID = EventID(s.TeamID, s.Target, date, name)
			add(e)
			if p.PreMinutes > 0 && name != prayer.Sunrise {
				pe := e
				pe.Kind, pe.Lead = KindPre, p.PreMinutes
				pe.At = c.At.Add(-time.Duration(p.PreMinutes) * time.Minute)
				pe.ID = EventID(s.TeamID, s.Target, date, "pre-"+name)
				add(pe)
			}
		}
		if ramadan && p.Ramadan && p.Suhoor > 0 {
			stop := d.Imsak
			if !stop.OK {
				stop = d.Fajr
			}
			if stop.OK {
				e := base
				e.Kind, e.Lead, e.Imsak, e.Fajr, e.Time, e.RamadanDay = KindSuhoor, p.Suhoor, d.Imsak, d.Fajr, stop.At, rday
				e.At = stop.At.Add(-time.Duration(p.Suhoor) * time.Minute)
				e.ID = EventID(s.TeamID, s.Target, date, "suhoor")
				add(e)
			}
		}
		if p.Kahf && friday {
			// Friday morning: an hour after sunrise, or 9:00 where the sun does not rise
			at := time.Date(d.Date.Year(), d.Date.Month(), d.Date.Day(), 9, 0, 0, 0, t.Loc)
			if d.Sunrise.OK {
				at = d.Sunrise.At.Add(time.Hour)
			}
			e := base
			e.Kind, e.At, e.Time = KindKahf, at, at
			e.ID = EventID(s.TeamID, s.Target, date, "kahf")
			add(e)
		}
	}
	return out
}

func planVerse(v store.Verse, loc *time.Location, place string, from, to time.Time) []Event {
	var out []Event
	lf := from.In(loc)
	for day := time.Date(lf.Year(), lf.Month(), lf.Day()-1, 0, 0, 0, 0, loc); day.Before(to); day = day.AddDate(0, 0, 1) {
		at := time.Date(day.Year(), day.Month(), day.Day(), v.Hour, 0, 0, 0, loc)
		if at.Before(from) || !at.Before(to) {
			continue
		}
		out = append(out, Event{ID: EventID(v.TeamID, v.ChannelID, day.Format("2006-01-02"), "verse"), At: at, Time: at,
			Kind: KindVerse, TeamID: v.TeamID, Target: v.ChannelID, Place: place, Location: loc,
			Prefs: store.Prefs{Lang: v.Lang, Translation: v.Translation}})
	}
	return out
}
