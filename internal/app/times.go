package app

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/i18n"
	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/schedule"
	. "github.com/MuslimSalat/muslimsalat-slack/internal/slack"
)

// Reply is what a command answers.
type Reply struct {
	Text      string // notification and fallback text
	Blocks    []Block
	InChannel bool
	Share     string // "/command text": offer a button that posts the same answer in the channel
}

// placeURL links to the place's page on muslimsalat.com.
func placeURL(k prayer.Key) string {
	return SiteURL + "/" + prayer.PathPlace(strings.ToLower(k.Place))
}

func link(url, text string) string { return "<" + url + "|" + Escape(text) + ">" }

// label is the name a prayer is shown under on a date: Jumuah on Friday, Iftar at Maghrib in Ramadan.
func label(p string, d prayer.Day, ramadan bool) string {
	switch {
	case p == prayer.Dhuhr && d.Date.Weekday() == time.Friday:
		return "jumuah"
	case p == prayer.Maghrib && ramadan:
		return "iftar"
	}
	return p
}

func prayerTitle(lang *i18n.Lang, lbl, p string) string {
	if lbl == "iftar" {
		return lang.Prayer("iftar") + " — " + lang.Prayer(prayer.Maghrib)
	}
	return lang.Prayer(lbl)
}

// HumanDuration: "27 min", "1 h 05 min".
func HumanDuration(d time.Duration) string {
	mins := int(math.Ceil(d.Minutes()))
	if mins < 1 {
		return "less than a minute"
	}
	if mins < 60 {
		return fmt.Sprintf("%d min", mins)
	}
	return fmt.Sprintf("%d h %02d min", mins/60, mins%60)
}

type nextInfo struct {
	name, label string
	at          time.Time
	day         prayer.Day
}

// nextPrayer finds the first of the five prayers after now (sunrise is not a prayer).
func nextPrayer(days []prayer.Day, now time.Time, adj int) (nextInfo, bool) {
	for i, d := range days {
		for _, p := range prayer.Order {
			if p == prayer.Sunrise {
				continue
			}
			if c := d.Get(p); c.OK && c.At.After(now) {
				return nextInfo{name: p, label: label(p, d, schedule.AdjustedHijri(days, i, adj).IsRamadan()), at: c.At, day: d}, true
			}
		}
	}
	return nextInfo{}, false
}

// timesBy is the line every answer carries: whose timetable it is (apps/SPEC.md section 2).
func timesBy(t *prayer.Times, k prayer.Key) string {
	return "Times: *" + Escape(t.Info.MethodName) + "* · " + link(placeURL(k), "muslimsalat.com")
}

// parseDay reads "", "today", "tomorrow", a weekday or YYYY-MM-DD, relative to today at the place.
func parseDay(s string, today time.Time) (time.Time, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "", "today":
		return today, nil
	case "tomorrow":
		return today.AddDate(0, 0, 1), nil
	case "yesterday":
		return today.AddDate(0, 0, -1), nil
	}
	for i := 0; i < 7; i++ {
		wd := time.Weekday(i)
		if s == strings.ToLower(wd.String()) || s == strings.ToLower(wd.String()[:3]) {
			diff := (i - int(today.Weekday()) + 7) % 7
			return today.AddDate(0, 0, diff), nil
		}
	}
	d, err := prayer.ParseDate(s)
	if err != nil {
		return time.Time{}, uerr("Write the date as YYYY-MM-DD (for example 2027-02-08), or \"tomorrow\", or a weekday.")
	}
	if d.Year() < 1900 || d.Year() > 2200 {
		return time.Time{}, uerr("That date is out of range.")
	}
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, today.Location()), nil
}

// isDay says whether a word reads as a date for /prayertimes and /hijri.
func isDay(s string) bool {
	_, err := parseDay(s, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	return err == nil && strings.TrimSpace(s) != ""
}

// splitPlaceDay splits "London tomorrow" into a place and a date word.
func splitPlaceDay(text string) (place, day string) {
	f := strings.Fields(text)
	if len(f) > 0 && isDay(f[len(f)-1]) {
		return strings.Join(f[:len(f)-1], " "), f[len(f)-1]
	}
	return strings.Join(f, " "), ""
}

// placeFor picks the timetable for a read command: the place typed, else the person's own place (with their
// method and Asr), else the city of their Slack time zone as a hint. own is true for their own place, whose
// Hijri adjustment then applies; hint is the note to show when the time zone was used.
func (a *App) placeFor(w *who, typed string) (k prayer.Key, own bool, hint string, err error) {
	if strings.TrimSpace(typed) != "" {
		c, err := prayer.CleanPlace(typed)
		if err != nil {
			return prayer.Key{}, false, "", uerr("%s", err.Error())
		}
		return prayer.Key{Place: c}, false, "", nil // a place someone types always gets its local mosque
	}
	if w.user.Prefs.Place != "" {
		return schedule.KeyFor(w.user.Prefs), true, "", nil
	}
	if city := CityFromTZ(w.user.TZ); city != "" {
		return prayer.Key{Place: city}, false, fmt.Sprintf("Using *%s* from your Slack time zone. Save your own place with `/salat place <city>`.", Escape(city)), nil
	}
	return prayer.Key{}, false, "", errNoPlace
}

func (a *App) cmdPrayerTimes(ctx context.Context, w *who, text string) (*Reply, error) {
	place, day := splitPlaceDay(text)
	k, own, hint, err := a.placeFor(w, place)
	if err != nil {
		return nil, err
	}
	now := a.now()
	t, err := a.Times.Window(ctx, k, now.Add(-48*time.Hour), now.Add(72*time.Hour))
	if err != nil {
		return nil, err
	}
	ln := now.In(t.Loc)
	today := time.Date(ln.Year(), ln.Month(), ln.Day(), 0, 0, 0, 0, t.Loc)
	date, err := parseDay(day, today)
	if err != nil {
		return nil, err
	}
	adj := 0
	if own {
		adj = w.user.Prefs.HijriAdjust
	}
	days, idx := t.Days, -1
	for i, d := range days {
		if d.Date.Equal(date) {
			idx = i
		}
	}
	if idx < 0 { // another month: fetch that day (the Hijri adjustment then uses the day itself)
		tt, d, err := a.Times.Day(ctx, k, date)
		if err != nil {
			return nil, err
		}
		t, days, idx = tt, []prayer.Day{d}, 0
	}
	blocks := dayBlocks(w.lang, w.h24(), k, t, days, idx, adj, now)
	if hint != "" {
		blocks = append(blocks, Context(hint))
	}
	return &Reply{Text: w.lang.T("today.title", t.Info.Name), Blocks: blocks, Share: "/prayertimes " + text}, nil
}

// dayBlocks is one day's six times with the next prayer marked, whose timetable it is, and the local time.
func dayBlocks(lang *i18n.Lang, h24 bool, k prayer.Key, t *prayer.Times, days []prayer.Day, idx, adj int, now time.Time) []Block {
	d := days[idx]
	h := schedule.AdjustedHijri(days, idx, adj)
	next, hasNext := nextPrayer(days, now, adj)
	sub := lang.LongDate(d.Date)
	if h.OK() {
		sub += " · " + lang.Hijri(h.Day, h.Month, h.Year)
	}
	if h.IsRamadan() {
		sub += " · 🌙 " + fmt.Sprintf("Ramadan %d", h.Day)
	}
	var fields []string
	for _, p := range prayer.Order {
		c := d.Get(p)
		val := "—"
		name := prayerTitle(lang, label(p, d, h.IsRamadan()), p)
		if c.OK {
			val = lang.Time(c.At, h24)
			if hasNext && next.name == p && next.day.Date.Equal(d.Date) {
				fields = append(fields, fmt.Sprintf("▸ *%s*\n*%s* · in %s", name, val, HumanDuration(c.At.Sub(now))))
				continue
			}
		}
		fields = append(fields, fmt.Sprintf("*%s*\n%s", name, val))
	}
	blocks := []Block{
		Section(fmt.Sprintf("🕌 *%s*\n%s", Escape(lang.T("today.title", t.Info.Name)), sub)),
		Fields(fields...),
	}
	if h.IsRamadan() && d.Fajr.OK && d.Maghrib.OK {
		blocks = append(blocks, Section("🌙 "+suhoorText(lang, d, h24)+" · Iftar *"+lang.Time(d.Maghrib.At, h24)+"*"))
	}
	blocks = append(blocks, Context(timesBy(t, k), "Local time "+lang.Time(now.In(t.Loc), h24)+" ("+t.Info.Timezone+")"))
	return blocks
}

func (a *App) cmdNextPrayer(ctx context.Context, w *who, text string) (*Reply, error) {
	k, own, hint, err := a.placeFor(w, text)
	if err != nil {
		return nil, err
	}
	now := a.now()
	t, err := a.Times.Window(ctx, k, now.Add(-48*time.Hour), now.Add(72*time.Hour))
	if err != nil {
		return nil, err
	}
	adj := 0
	if own {
		adj = w.user.Prefs.HijriAdjust
	}
	n, ok := nextPrayer(t.Days, now, adj)
	if !ok {
		return nil, uerr("No upcoming prayer time was found for %s.", t.Info.Name)
	}
	title := prayerTitle(w.lang, n.label, n.name)
	blocks := []Block{
		Section(fmt.Sprintf("⏳ *%s: %s* at *%s*, in %s\n%s", w.lang.T("today.next"), title, w.lang.Time(n.at, w.h24()),
			HumanDuration(n.at.Sub(now)), Escape(t.Info.Name))),
		Context(timesBy(t, k)),
	}
	if hint != "" {
		blocks = append(blocks, Context(hint))
	}
	return &Reply{Text: fmt.Sprintf("%s: %s at %s", w.lang.T("today.next"), title, w.lang.Time(n.at, w.h24())), Blocks: blocks, Share: "/nextprayer " + text}, nil
}

func (a *App) cmdQibla(ctx context.Context, w *who, text string) (*Reply, error) {
	k, _, hint, err := a.placeFor(w, text)
	if err != nil {
		return nil, err
	}
	now := a.now()
	t, err := a.Times.Window(ctx, k, now, now)
	if err != nil {
		return nil, err
	}
	deg := t.Info.Qibla
	km := prayer.KaabaDistanceKm(t.Info.Latitude, t.Info.Longitude)
	img := fmt.Sprintf("%s/qibla_compass/400/%.2f.png?style=astrolabe", SiteURL, deg)
	blocks := []Block{
		Section(fmt.Sprintf("🧭 *%s*\n*%.1f°* from true north (%s). Face north, then turn %.0f° clockwise.\nDistance to the Kaaba: %s km",
			Escape(w.lang.T("qib.title", t.Info.Name)), deg, prayer.CompassPoint(deg), deg, commas(int(km+0.5)))),
		Image(img, fmt.Sprintf("Qibla %.0f degrees from north", deg)),
		Context(link(placeURL(k), "muslimsalat.com")),
	}
	if hint != "" {
		blocks = append(blocks, Context(hint))
	}
	return &Reply{Text: fmt.Sprintf("Qibla from %s: %.1f° from north", t.Info.Name, deg), Blocks: blocks, Share: "/qibla " + text}, nil
}

func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

const moonNote = "Dates are calculated; the start and end of Ramadan follow local moon sighting. Adjust the Hijri date in the app's Home tab."

func (a *App) cmdRamadan(ctx context.Context, w *who, text string) (*Reply, error) {
	k, own, hint, err := a.placeFor(w, text)
	if err != nil {
		return nil, err
	}
	now := a.now()
	adj := 0
	if own {
		adj = w.user.Prefs.HijriAdjust
	}
	lang, h24 := w.lang, w.h24()
	t, err := a.Times.Window(ctx, k, now.Add(-72*time.Hour), now.Add(72*time.Hour))
	if err != nil {
		return nil, err
	}
	ln := now.In(t.Loc)
	today := time.Date(ln.Year(), ln.Month(), ln.Day(), 0, 0, 0, 0, t.Loc)
	var blocks []Block
	for i, d := range t.Days {
		if !d.Date.Equal(today) {
			continue
		}
		h := schedule.AdjustedHijri(t.Days, i, adj)
		if !h.IsRamadan() {
			break
		}
		lines := []string{
			fmt.Sprintf("🌙 *%s* · Day %d", Escape(lang.T("ram.title", h.Year, t.Info.Name)), h.Day),
			"*" + lang.T("ram.suhoorends") + ":* " + suhoorText(lang, d, h24),
			"*" + lang.T("ram.iftartoday") + ":* *" + lang.Time(d.Maghrib.At, h24) + "*" + rel(d.Maghrib, now),
		}
		if i+1 < len(t.Days) {
			nd := t.Days[i+1]
			if schedule.AdjustedHijri(t.Days, i+1, adj).IsRamadan() {
				lines = append(lines, fmt.Sprintf("*Tomorrow:* Suhoor ends *%s* · Iftar *%s*", lang.Time(stopAt(nd), h24), lang.Time(nd.Maghrib.At, h24)))
			}
		}
		blocks = append(blocks, Section(strings.Join(lines, "\n")), Context(timesBy(t, k), moonNote))
		break
	}
	if blocks == nil {
		rt, err := a.Times.Ramadan(ctx, k)
		if err != nil {
			return nil, err
		}
		var first, last prayer.Day
		for _, d := range rt.Days {
			if d.Date.Before(today) {
				continue
			}
			if first.Date.IsZero() {
				first = d
			}
			last = d
		}
		if first.Date.IsZero() {
			return nil, uerr("The dates of the next Ramadan are not available yet for %s.", rt.Info.Name)
		}
		start := first.Date.AddDate(0, 0, -adj) // a later moon sighting moves the start too
		days := int(start.Sub(today).Hours()/24 + 0.5)
		blocks = append(blocks,
			Section(fmt.Sprintf("🌙 *%s*\nRamadan is expected to begin on *%s*, in %d days, and to end on %s.\n*First day:* Suhoor ends *%s* · Iftar *%s*",
				Escape(lang.T("ram.title", first.Hijri.Year, rt.Info.Name)), lang.LongDate(start), days, lang.Date(last.Date.AddDate(0, 0, -adj)),
				lang.Time(stopAt(first), h24), lang.Time(first.Maghrib.At, h24))),
			Context(timesBy(rt, k), moonNote))
	}
	if hint != "" {
		blocks = append(blocks, Context(hint))
	}
	return &Reply{Text: "Ramadan times", Blocks: blocks, Share: "/ramadan " + text}, nil
}

func stopAt(d prayer.Day) time.Time {
	if d.Imsak.OK {
		return d.Imsak.At
	}
	return d.Fajr.At
}

// suhoorText words the end of Suhoor as SPEC section 3 does: Imsak to stop eating soon, Fajr ends Suhoor.
func suhoorText(lang *i18n.Lang, d prayer.Day, h24 bool) string {
	if d.Imsak.OK && d.Fajr.OK && !d.Imsak.At.Equal(d.Fajr.At) {
		return fmt.Sprintf("Imsak *%s* · Fajr *%s* ends Suhoor", lang.Time(d.Imsak.At, h24), lang.Time(d.Fajr.At, h24))
	}
	return fmt.Sprintf("Fajr *%s* ends Suhoor", lang.Time(d.Fajr.At, h24))
}

func rel(c prayer.Clock, now time.Time) string {
	if c.OK && c.At.After(now) {
		return " · in " + HumanDuration(c.At.Sub(now))
	}
	return ""
}

func (a *App) cmdHijri(ctx context.Context, w *who, text string) (*Reply, error) {
	place, day := splitPlaceDay(text)
	k, own, _, err := a.placeFor(w, place)
	if err == errNoPlace {
		k, own, err = prayer.Key{Place: "Makkah"}, false, nil // with no place, the date in Makkah (Umm al-Qura)
	}
	if err != nil {
		return nil, err
	}
	now := a.now()
	t, err := a.Times.Window(ctx, k, now.Add(-72*time.Hour), now.Add(72*time.Hour))
	if err != nil {
		return nil, err
	}
	ln := now.In(t.Loc)
	today := time.Date(ln.Year(), ln.Month(), ln.Day(), 0, 0, 0, 0, t.Loc)
	date, err := parseDay(day, today)
	if err != nil {
		return nil, err
	}
	adj := 0
	if own {
		adj = w.user.Prefs.HijriAdjust
	}
	var h prayer.Hijri
	found := false
	for i, d := range t.Days {
		if d.Date.Equal(date) {
			h, found = schedule.AdjustedHijri(t.Days, i, adj), true
		}
	}
	if !found {
		_, d, err := a.Times.Day(ctx, k, date)
		if err != nil {
			return nil, err
		}
		h = d.Hijri
	}
	if !h.OK() {
		return nil, uerr("No Hijri date is available for that day.")
	}
	lang := w.lang
	txt := fmt.Sprintf("📅 *%s*\n%s", lang.Hijri(h.Day, h.Month, h.Year), lang.LongDate(date))
	ctxLine := "For " + Escape(t.Info.Name) + " · " + link(SiteURL, "muslimsalat.com")
	if adj != 0 {
		ctxLine = fmt.Sprintf("Adjusted by %+d days for local moon sighting · ", adj) + ctxLine
	}
	return &Reply{Text: lang.Hijri(h.Day, h.Month, h.Year), Blocks: []Block{Section(txt), Context(ctxLine)}, Share: "/hijri " + text}, nil
}
