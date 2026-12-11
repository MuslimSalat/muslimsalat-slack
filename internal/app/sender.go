package app

import (
	"context"
	"fmt"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/i18n"
	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/quran"
	"github.com/MuslimSalat/muslimsalat-slack/internal/schedule"
	. "github.com/MuslimSalat/muslimsalat-slack/internal/slack"
)

// Sender posts the scheduler's events with chat.postMessage: to a person (their user ID as the channel, so the
// message lands in their DM with MuslimSalat) or to a channel.
type Sender struct{ App *App }

// Send posts one event and sorts Slack's errors into what the scheduler should do.
func (s *Sender) Send(ctx context.Context, e schedule.Event) error {
	a := s.App
	t, ok, err := a.Store.Team(e.TeamID)
	if err != nil {
		return err
	}
	if !ok {
		return schedule.ErrTeamGone
	}
	m := s.Render(ctx, e)
	if m == nil {
		return nil
	}
	m.Channel = e.Target
	err = a.Slack.PostMessage(ctx, t.Token, *m)
	var se *Error
	switch {
	case err == nil:
		return nil
	case TeamGone(err):
		return fmt.Errorf("%w: %v", schedule.ErrTeamGone, err)
	case TargetGone(err):
		return fmt.Errorf("%w: %v", schedule.ErrGone, err)
	case asError(err, &se) && se.Code == "ratelimited":
		return &schedule.RetryAfter{Wait: se.RetryAfter}
	}
	return err
}

func asError(err error, se **Error) bool {
	e, ok := err.(*Error)
	if ok {
		*se = e
	}
	return ok
}

// Render writes the message for an event.
func (s *Sender) Render(ctx context.Context, e schedule.Event) *Message {
	lang := langFor(e.Prefs, "")
	h24 := e.Prefs.Clock24
	at := func(t time.Time) string { return lang.Time(t.In(e.Location), h24) }
	by := "Times: " + Escape(e.Timetable) + " · " + link(placeURL(prayer.Key{Place: e.Query}), "muslimsalat.com")
	if e.RamadanDay > 0 {
		by = fmt.Sprintf("🌙 Ramadan %d · ", e.RamadanDay) + by
	}
	var text, body string
	var buttons []Block
	switch e.Kind {
	case schedule.KindPrayer:
		title := prayerTitle(lang, e.Label, e.Prayer)
		if e.Prayer == prayer.Sunrise {
			text = fmt.Sprintf("🌅 Sunrise at %s in %s", at(e.Time), e.Place)
			body = fmt.Sprintf("🌅 *%s* · the sun rises at *%s* in %s: Fajr time has ended.", lang.Prayer(prayer.Sunrise), at(e.Time), Escape(e.Place))
			break
		}
		text = fmt.Sprintf("🕌 It's time for %s · %s in %s", title, at(e.Time), e.Place)
		body = fmt.Sprintf("🕌 *It's time for %s* · *%s* in %s", title, at(e.Time), Escape(e.Place))
		switch e.Label {
		case "jumuah":
			body += "\nJumu'ah Mubarak. Check your mosque for the khutbah time."
		case "iftar":
			body += "\nTime to break the fast. _Allahumma laka sumtu wa 'ala rizqika aftartu._"
		}
		adhan := AdhanURL
		if e.Prayer == prayer.Fajr {
			adhan = AdhanFajrURL
		}
		buttons = append(buttons, LinkButton("adhan", "▶ Play the adhan", adhan))
	case schedule.KindPre:
		title := prayerTitle(lang, e.Label, e.Prayer)
		text = fmt.Sprintf("⏳ %s in %d minutes · %s", title, e.Lead, at(e.Time))
		body = fmt.Sprintf("⏳ *%s* in %d minutes, at *%s* in %s", title, e.Lead, at(e.Time), Escape(e.Place))
	case schedule.KindSuhoor:
		text = fmt.Sprintf("🌙 Suhoor: %d minutes left", e.Lead)
		if e.Imsak.OK && e.Fajr.OK && !e.Imsak.At.Equal(e.Fajr.At) {
			body = fmt.Sprintf("🌙 *Suhoor: %d minutes left.* Imsak is at *%s*; Fajr at *%s* ends Suhoor, in %s.", e.Lead, at(e.Time), at(e.Fajr.At), Escape(e.Place))
		} else {
			body = fmt.Sprintf("🌙 *Suhoor: %d minutes left.* Fajr at *%s* ends Suhoor, in %s.", e.Lead, at(e.Time), Escape(e.Place))
		}
	case schedule.KindKahf:
		u := quran.ReaderURL(quran.Ref{Surah: 18, From: 1, To: 1}, quran.TranslationFor(e.Prefs.Translation, lang.Code))
		text = "📖 It is Friday: a reminder to read Surah al-Kahf"
		body = "📖 *It is Friday.* A reminder to read Surah al-Kahf (18) today."
		buttons = append(buttons, LinkButton("kahf", "Read Surah al-Kahf", u))
		by = link(QuranSite, "globalquran.com")
	case schedule.KindVerse:
		return s.renderVerse(ctx, e, lang)
	default:
		return nil
	}
	if e.IsUser && e.Kind != schedule.KindKahf {
		buttons = append(buttons, Button("dm_pause", "Pause for today", "", ""))
	}
	blocks := []Block{Section(body), Context(by)}
	if len(buttons) > 0 {
		blocks = append(blocks, Actions("reminder", buttons...))
	}
	return &Message{Text: text, Blocks: blocks}
}

func (s *Sender) renderVerse(ctx context.Context, e schedule.Event, lang *i18n.Lang) *Message {
	a := s.App
	surahs, err := a.Quran.Surahs(ctx)
	if err != nil {
		a.log().Warn("daily verse: surah list", "err", err)
		return nil
	}
	date := e.At.In(e.Location)
	ref := quran.DailyRef(date, surahs)
	tr := quran.TranslationFor(e.Prefs.Translation, lang.Code)
	blocks, fallback, err := a.passageBlocks(ctx, surahs, ref, tr, "📖 Verse of the day · "+lang.Date(date), false)
	if err != nil {
		a.log().Warn("daily verse", "ref", ref.String(), "err", err)
		return nil
	}
	return &Message{Text: "📖 Verse of the day: " + fallback, Blocks: blocks}
}

// testReminder sends a person a sample of the message they will get at the next prayer.
func (a *App) testReminder(ctx context.Context, w *who) error {
	p := w.user.Prefs
	if p.Place == "" {
		return errNoPlace
	}
	k := schedule.KeyFor(p)
	now := a.now()
	t, err := a.Times.Window(ctx, k, now.Add(-48*time.Hour), now.Add(72*time.Hour))
	if err != nil {
		return err
	}
	n, ok := nextPrayer(t.Days, now, p.HijriAdjust)
	if !ok {
		return uerr("No upcoming prayer time was found for %s.", t.Info.Name)
	}
	e := schedule.Event{Kind: schedule.KindPrayer, TeamID: w.team.ID, Target: w.user.UserID, IsUser: true, Prayer: n.name, Label: n.label,
		Time: n.at, At: n.at, Place: t.Info.Name, Query: k.Place, Timetable: t.Info.MethodName, Location: t.Loc, Prefs: p}
	m := (&Sender{App: a}).Render(ctx, e)
	m.Channel = w.user.UserID
	m.Text = "Test: " + m.Text
	m.Blocks = append([]Block{Context(fmt.Sprintf("🧪 A test. Your next real reminder: *%s* at %s.", prayerTitle(w.lang, n.label, n.name), w.lang.Time(n.at, p.Clock24)))}, m.Blocks...)
	return a.Slack.PostMessage(ctx, w.team.Token, *m)
}
