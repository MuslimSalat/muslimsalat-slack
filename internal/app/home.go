package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/i18n"
	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/schedule"
	. "github.com/MuslimSalat/muslimsalat-slack/internal/slack"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

var preChoices = []int{0, 5, 10, 15, 20, 30}
var suhoorChoices = []int{0, 15, 30, 45, 60}

func minutesOptions(choices []int, offLabel, suffix string) []Block {
	var out []Block
	for _, m := range choices {
		if m == 0 {
			out = append(out, Option(offLabel, "0"))
		} else {
			out = append(out, Option(fmt.Sprintf("%d min %s", m, suffix), strconv.Itoa(m)))
		}
	}
	return out
}

func pick(opts []Block, value string) Block {
	for _, o := range opts {
		if o["value"] == value {
			return o
		}
	}
	return nil
}

// prayerOptions are the checkboxes for the six times; Sunrise is a silent notice, never an adhan.
func prayerOptions(lang *i18n.Lang) []Block {
	var out []Block
	for _, p := range prayer.Order {
		name := lang.Prayer(p)
		if p == prayer.Sunrise {
			out = append(out, MrkdwnOption(name, p, "End of Fajr time (a notice, off by default)"))
			continue
		}
		out = append(out, Option(name, p))
	}
	return out
}

func prayerInitial(lang *i18n.Lang, bits uint8) []Block {
	var out []Block
	for _, o := range prayerOptions(lang) {
		if bits&store.PrayerBit(o["value"].(string)) != 0 {
			out = append(out, o)
		}
	}
	return out
}

func prayersText(lang *i18n.Lang, bits uint8) string {
	var names []string
	for _, p := range prayer.Order {
		if bits&store.PrayerBit(p) != 0 {
			names = append(names, lang.Prayer(p))
		}
	}
	if len(names) == 0 {
		return "no prayers"
	}
	return strings.Join(names, ", ")
}

func extrasOptions() []Block {
	return []Block{
		MrkdwnOption("Ramadan: Suhoor reminder and Iftar", "ramadan", "Maghrib is marked Iftar; turns on by itself from the Hijri date"),
		MrkdwnOption("Friday: read Surah al-Kahf", "kahf", "A reminder on Friday morning"),
	}
}

func extrasInitial(p store.Prefs) []Block {
	var out []Block
	for _, o := range extrasOptions() {
		if (o["value"] == "ramadan" && p.Ramadan) || (o["value"] == "kahf" && p.Kahf) {
			out = append(out, o)
		}
	}
	return out
}

func langOptions() []Block {
	out := []Block{Option("Automatic (my Slack language)", "auto")}
	for _, l := range i18n.All() {
		label := l.Name
		if l.English != l.Name {
			label += " · " + l.English
		}
		out = append(out, Option(label, l.Code))
	}
	return out
}

func clockOptions() []Block {
	return []Block{Option("12-hour clock (5:50 pm)", "12"), Option("24-hour clock (17:50)", "24")}
}

func hijriOptions() []Block {
	var out []Block
	for d := -2; d <= 2; d++ {
		lbl := "Hijri date as calculated"
		if d != 0 {
			lbl = fmt.Sprintf("Hijri date %+d day", d)
			if d*d > 1 {
				lbl += "s"
			}
		}
		out = append(out, Option(lbl, strconv.Itoa(d)))
	}
	return out
}

// localMidnight is the start of the next day at the place (for "pause for today").
func localMidnight(now time.Time, loc *time.Location) time.Time {
	l := now.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day()+1, 0, 0, 0, 0, loc)
}

// homeBlocks is a person's App Home tab.
func (a *App) homeBlocks(ctx context.Context, w *who) []Block {
	u, lang, now := w.user, w.lang, a.now()
	p := u.Prefs
	blocks := []Block{Header("🕌 MuslimSalat · prayer times & Quran")}

	var t *prayer.Times
	if p.Place == "" {
		hint := ""
		if c := CityFromTZ(u.TZ); c != "" {
			hint = fmt.Sprintf(" (your Slack time zone suggests *%s*)", Escape(c))
		}
		blocks = append(blocks, SectionWith("📍 *Set your place* to see today's times and get a message at each prayer"+hint+
			".\nMuslimSalat follows your *local mosque's own timetable* wherever it knows one.", Button("home_place", "Set your place", "", "primary")))
	} else {
		k := schedule.KeyFor(p)
		var err error
		t, err = a.Times.Window(ctx, k, now.Add(-48*time.Hour), now.Add(72*time.Hour))
		if err != nil {
			blocks = append(blocks, SectionWith("⚠️ "+Escape(friendly(err)), Button("home_place", "Change place", "", "")))
		} else {
			ln := now.In(t.Loc)
			today := time.Date(ln.Year(), ln.Month(), ln.Day(), 0, 0, 0, 0, t.Loc)
			idx := -1
			for i, d := range t.Days {
				if d.Date.Equal(today) {
					idx = i
				}
			}
			if idx >= 0 {
				day := dayBlocks(lang, p.Clock24, k, t, t.Days, idx, p.HijriAdjust, now)
				day[0]["accessory"] = Button("home_place", "Change place", "", "")
				blocks = append(blocks, day...)
				if n, ok := nextPrayer(t.Days, now, p.HijriAdjust); ok {
					blocks = append(blocks, Context(fmt.Sprintf("⏳ %s: *%s* at %s, in %s · 🧭 Qibla %.0f° %s · this page shows the time it was opened",
						lang.T("today.next"), prayerTitle(lang, n.label, n.name), lang.Time(n.at, p.Clock24), HumanDuration(n.at.Sub(now)),
						t.Info.Qibla, prayer.CompassPoint(t.Info.Qibla))))
				}
			}
		}
	}

	// reminders by direct message
	blocks = append(blocks, Divider())
	status := "*🔔 Reminders by direct message: off*\nTurn them on to get a message from MuslimSalat when each prayer time begins."
	btn := Button("home_sub", "Turn on reminders", "on", "primary")
	if u.Subscribed {
		status = "*🔔 Reminders by direct message: on*\nAt " + prayersText(lang, p.Prayers) + "."
		if p.PreMinutes > 0 {
			status += fmt.Sprintf(" Also %d minutes before each.", p.PreMinutes)
		}
		if t != nil && u.SnoozeUntil.After(now) {
			status += "\n⏸ Paused until " + lang.Time(u.SnoozeUntil.In(t.Loc), p.Clock24) + " (" + lang.LongDate(u.SnoozeUntil.In(t.Loc)) + ")."
		}
		btn = Button("home_sub", "Turn off", "off", "danger")
	}
	if p.Place == "" {
		btn = Button("home_place", "Set your place first", "", "primary")
	}
	blocks = append(blocks, SectionWith(status, btn))
	pre := minutesOptions(preChoices, "No notice before", "before")
	suh := minutesOptions(suhoorChoices, "No Suhoor reminder", "before Imsak")
	blocks = append(blocks,
		Actions("rem_prayers", Checkboxes("home_prayers", prayerOptions(lang), prayerInitial(lang, p.Prayers))),
		Actions("rem_more",
			Select("home_pre", "Notice before each prayer", pre, pick(pre, strconv.Itoa(p.PreMinutes))),
			Select("home_suhoor", "Ramadan Suhoor reminder", suh, pick(suh, strconv.Itoa(p.Suhoor)))),
		Actions("rem_extras", Checkboxes("home_extras", extrasOptions(), extrasInitial(p))),
	)
	row := []Block{}
	if u.Subscribed && u.SnoozeUntil.After(now) {
		row = append(row, Button("home_resume", "▶ Resume reminders", "", ""))
	} else if u.Subscribed {
		row = append(row, Button("home_pause", "⏸ Pause for today", "", ""))
	}
	if p.Place != "" {
		row = append(row, Button("home_test", "Send me a test reminder", "", ""))
	}
	row = append(row, LinkButton("home_adhan", "▶ Listen to the adhan", AdhanURL))
	blocks = append(blocks, Actions("rem_actions", row...))

	// display
	langs := langOptions()
	curLang := p.Lang
	if curLang == "" {
		curLang = "auto"
	}
	clocks := clockOptions()
	cur := "12"
	if p.Clock24 {
		cur = "24"
	}
	hij := hijriOptions()
	blocks = append(blocks, Divider(), Section("*⚙️ Language, clock and Hijri date*"),
		Actions("display",
			Select("home_lang", "Language", langs, pick(langs, curLang)),
			Select("home_clock", "Clock", clocks, pick(clocks, cur)),
			Select("home_hijri", "Hijri adjustment", hij, pick(hij, strconv.Itoa(p.HijriAdjust)))),
		Context("Language changes prayer names, dates and the Quran translation. The Hijri adjustment follows your local moon sighting, and moves Ramadan with it."))

	// channel reminders
	blocks = append(blocks, Divider(), Section("*📣 Channel reminders*\nIn a team or mosque channel, type `/salat channel` to post a reminder there at each prayer, for everyone in it. "+
		"`/salat verse` posts one ayah a day. Add MuslimSalat to a private channel first (`/invite @MuslimSalat`)."))
	chans, _ := a.Store.Channels(w.team.ID)
	verses, _ := a.Store.Verses(w.team.ID)
	shown := 0
	for _, c := range chans {
		if shown == 12 {
			break
		}
		shown++
		blocks = append(blocks, SectionWith(fmt.Sprintf("<#%s> · %s · %s", c.ChannelID, Escape(c.Prefs.Place), prayersText(lang, c.Prefs.Prayers)),
			Button("home_chan_stop", "Stop", c.ChannelID, "danger")))
	}
	for _, v := range verses {
		if shown == 16 {
			break
		}
		shown++
		blocks = append(blocks, SectionWith(fmt.Sprintf("<#%s> · daily verse at %02d:00", v.ChannelID, v.Hour), Button("home_verse_stop", "Stop", v.ChannelID, "danger")))
	}

	// commands
	blocks = append(blocks, Divider(),
		Section("*Commands*\n`/prayertimes` today or `/prayertimes Istanbul tomorrow` · `/nextprayer` · `/qibla` · `/ramadan` · `/hijri`\n"+
			"`/quran 2:255` with ◀ ▶ to read on · `/quran 36` · `/quran` for today's verse · `/quran 1:1 ur.jalandhry` for another translation\n"+
			"`/salat` for help and settings"),
		Context(link(SiteURL, "muslimsalat.com")+" · "+link(QuranSite, "globalquran.com")+" · "+link(a.BaseURL+"/support", "Support")+" · "+
			link(a.BaseURL+"/privacy", "Privacy")+" · Free and open source"))
	if len(blocks) > 100 {
		blocks = blocks[:100]
	}
	return blocks
}

// publishHome refreshes a person's Home tab (after any change, so the toggles show the new state).
func (a *App) publishHome(ctx context.Context, w *who) {
	if err := a.Slack.PublishHome(ctx, w.team.Token, w.user.UserID, a.homeBlocks(ctx, w)); err != nil {
		a.log().Warn("views.publish", "team", w.team.ID, "err", err)
	}
}

// saveUser stores a person's settings and wakes the scheduler.
func (a *App) saveUser(w *who) error {
	if err := a.Store.SaveUser(w.user); err != nil {
		return err
	}
	w.lang = langFor(w.user.Prefs, w.user.Locale)
	a.changed()
	return nil
}

// homeAction applies one change from the Home tab. It returns true when the Home tab should be published again.
func (a *App) homeAction(ctx context.Context, w *who, actionID, value string, selected []string) (bool, error) {
	u := &w.user
	switch actionID {
	case "home_sub":
		if value == "on" {
			if u.Prefs.Place == "" {
				return true, nil
			}
			u.Subscribed = true
		} else {
			u.Subscribed, u.SnoozeUntil = false, time.Time{}
		}
	case "home_prayers":
		var bits uint8
		for _, s := range selected {
			bits |= store.PrayerBit(s)
		}
		u.Prefs.Prayers = bits
	case "home_pre":
		n, _ := strconv.Atoi(value)
		u.Prefs.PreMinutes = clampChoice(n, preChoices)
	case "home_suhoor":
		n, _ := strconv.Atoi(value)
		u.Prefs.Suhoor = clampChoice(n, suhoorChoices)
	case "home_extras":
		u.Prefs.Ramadan, u.Prefs.Kahf = false, false
		for _, s := range selected {
			switch s {
			case "ramadan":
				u.Prefs.Ramadan = true
			case "kahf":
				u.Prefs.Kahf = true
			}
		}
	case "home_pause":
		if err := a.pauseToday(ctx, w); err != nil {
			return false, err
		}
		return true, nil
	case "home_resume":
		u.SnoozeUntil = time.Time{}
	case "home_lang":
		if value == "auto" || !i18n.Known(value) {
			value = ""
		}
		u.Prefs.Lang = value
	case "home_clock":
		u.Prefs.Clock24 = value == "24"
	case "home_hijri":
		n, _ := strconv.Atoi(value)
		if n < -2 || n > 2 {
			n = 0
		}
		u.Prefs.HijriAdjust = n
	case "home_test":
		return false, a.testReminder(ctx, w)
	case "home_chan_stop":
		if _, err := a.Store.DeleteChannel(w.team.ID, value); err != nil {
			return false, err
		}
		a.changed()
		a.announce(ctx, w, value, fmt.Sprintf("<@%s> stopped the prayer reminders in this channel.", w.user.UserID))
		return true, nil
	case "home_verse_stop":
		if _, err := a.Store.DeleteVerse(w.team.ID, value); err != nil {
			return false, err
		}
		a.changed()
		return true, nil
	default:
		return false, nil
	}
	return true, a.saveUser(w)
}

func clampChoice(n int, choices []int) int {
	for _, c := range choices {
		if c == n {
			return n
		}
	}
	return 0
}

// pauseToday stops a person's reminders until midnight at their place.
func (a *App) pauseToday(ctx context.Context, w *who) error {
	now := a.now()
	loc := time.UTC
	if w.user.Prefs.Place != "" {
		if t, err := a.Times.Window(ctx, schedule.KeyFor(w.user.Prefs), now, now); err == nil {
			loc = t.Loc
		}
	}
	w.user.SnoozeUntil = localMidnight(now, loc)
	return a.saveUser(w)
}

// announce posts a short note in a channel (best effort: the app may not be in it).
func (a *App) announce(ctx context.Context, w *who, channel, text string) {
	if err := a.Slack.PostMessage(ctx, w.team.Token, Message{Channel: channel, Text: text}); err != nil {
		a.log().Info("announce", "err", err)
	}
}
