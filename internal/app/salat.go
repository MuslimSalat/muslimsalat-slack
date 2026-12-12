package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/schedule"
	. "github.com/MuslimSalat/muslimsalat-slack/internal/slack"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

// homeLink opens the app's Home tab in Slack.
func (a *App) homeLink(w *who) string {
	app := a.AppID
	if w.team.AppID != "" {
		app = w.team.AppID
	}
	if app == "" {
		return ""
	}
	return fmt.Sprintf("slack://app?team=%s&id=%s&tab=home", w.team.ID, app)
}

func (a *App) helpReply(w *who) *Reply {
	status := "Reminders by direct message are *off*."
	if w.user.Subscribed {
		status = "Reminders by direct message are *on* (" + prayersText(w.lang, w.user.Prefs.Prayers) + ")."
	}
	place := "No place saved yet."
	if w.user.Prefs.Place != "" {
		place = "Your place: *" + Escape(w.user.Prefs.Place) + "*."
	}
	blocks := []Block{
		Section("🕌 *MuslimSalat* — prayer times from your *local mosque's own timetable* where there is one (otherwise your country's usual method), and a message at each prayer.\n" + place + " " + status),
		Section("*Your reminders*\n`/salat place London` saves your city (or `51.5074,-0.1278`)\n`/salat on` · `/salat off` · `/salat pause` (until midnight) · `/salat test`\nEverything else, prayer by prayer, is in the app's *Home* tab."),
		Section("*For a channel* (run it in the channel)\n`/salat channel` posts a reminder there at each prayer, for everyone · `/salat channel off`"),
		Section("*Look up*\n`/prayertimes [place] [tomorrow|friday|2027-02-08]` · `/nextprayer` · `/qibla` · `/ramadan` · `/hijri`"),
		Context("The Quran, with a daily verse, is in our other Slack app: " + link("https://slack.globalquran.com", "GlobalQuran for Slack") + "."),
	}
	els := []Block{Button("open_place", "Set my place", "", "primary")}
	if hl := a.homeLink(w); hl != "" {
		els = append(els, LinkButton("open_home", "Open the Home tab", hl))
	}
	els = append(els, LinkButton("open_support", "Support", a.BaseURL+"/support"))
	blocks = append(blocks, Actions("help", els...))
	return &Reply{Text: "MuslimSalat help", Blocks: blocks}
}

// cmdSalat is /salat: help and settings in words, for those who prefer them to the Home tab.
func (a *App) cmdSalat(ctx context.Context, w *who, text, triggerID string) (*Reply, error) {
	f := strings.Fields(text)
	sub, rest := "", ""
	if len(f) > 0 {
		sub, rest = strings.ToLower(f[0]), strings.Join(f[1:], " ")
	}
	switch sub {
	case "", "help", "settings", "home":
		return a.helpReply(w), nil
	case "place", "city", "location":
		if rest == "" {
			return nil, a.openPlaceModal(ctx, w, triggerID)
		}
		return a.setPlace(ctx, w, rest, "", "")
	case "on", "subscribe", "start":
		if w.user.Prefs.Place == "" {
			if err := a.openPlaceModal(ctx, w, triggerID); err != nil {
				return nil, err
			}
			return &Reply{Text: "Choose your place first; reminders start as soon as it is saved."}, nil
		}
		w.user.Subscribed = true
		if err := a.saveUser(w); err != nil {
			return nil, err
		}
		go a.publishHome(context.WithoutCancel(ctx), w)
		return a.subscribedReply(ctx, w)
	case "off", "unsubscribe", "stop":
		w.user.Subscribed, w.user.SnoozeUntil = false, time.Time{}
		if err := a.saveUser(w); err != nil {
			return nil, err
		}
		go a.publishHome(context.WithoutCancel(ctx), w)
		return &Reply{Text: "Reminders by direct message are off. Turn them on again with `/salat on`."}, nil
	case "pause", "snooze":
		if !w.user.Subscribed {
			return nil, uerr("Your reminders are off, so there is nothing to pause. Turn them on with `/salat on`.")
		}
		if err := a.pauseToday(ctx, w); err != nil {
			return nil, err
		}
		go a.publishHome(context.WithoutCancel(ctx), w)
		return &Reply{Text: "Reminders are paused until midnight at your place. `/salat resume` brings them back now."}, nil
	case "resume", "unpause":
		w.user.SnoozeUntil = time.Time{}
		if err := a.saveUser(w); err != nil {
			return nil, err
		}
		go a.publishHome(context.WithoutCancel(ctx), w)
		return &Reply{Text: "Reminders are back on."}, nil
	case "test":
		if err := a.testReminder(ctx, w); err != nil {
			return nil, err
		}
		return &Reply{Text: "Sent you a sample reminder in your messages with MuslimSalat."}, nil
	case "channel", "here":
		if strings.EqualFold(rest, "off") || strings.EqualFold(rest, "stop") {
			ok, err := a.Store.DeleteChannel(w.team.ID, w.channel)
			if err != nil {
				return nil, err
			}
			if !ok {
				return &Reply{Text: "There are no prayer reminders in this channel."}, nil
			}
			a.changed()
			return &Reply{Text: fmt.Sprintf("<@%s> stopped the prayer reminders in this channel.", w.user.UserID), InChannel: true}, nil
		}
		if strings.HasPrefix(w.channel, "D") {
			return nil, uerr("Run `/salat channel` in the channel that should get the reminders. For your own reminders use `/salat on`.")
		}
		return nil, a.openChannelModal(ctx, w, triggerID, rest)
	case "verse":
		if strings.ToLower(strings.TrimSpace(rest)) == "off" { // a daily verse set before the Quran moved apps
			return a.cmdVerse(ctx, w, rest)
		}
		return nil, uerr("The daily verse is in our Quran app now: add GlobalQuran at https://slack.globalquran.com, then run `/quran daily 7` in the channel.")
	}
	return nil, uerr("I don't know `/salat %s`. Type `/salat` for help.", Escape(sub))
}

// subscribedReply confirms reminders and says when the next one comes.
func (a *App) subscribedReply(ctx context.Context, w *who) (*Reply, error) {
	p := w.user.Prefs
	k := schedule.KeyFor(p)
	now := a.now()
	t, err := a.Times.Window(ctx, k, now.Add(-48*time.Hour), now.Add(72*time.Hour))
	if err != nil {
		return nil, err
	}
	msg := fmt.Sprintf("🔔 Reminders are on. You'll get a message from MuslimSalat at %s in *%s*.", prayersText(w.lang, p.Prayers), Escape(t.Info.Name))
	if n, ok := nextPrayer(t.Days, now, p.HijriAdjust); ok {
		msg += fmt.Sprintf("\nFirst one: *%s* at *%s* (in %s).", prayerTitle(w.lang, n.label, n.name), w.lang.Time(n.at, p.Clock24), HumanDuration(n.at.Sub(now)))
	}
	return &Reply{Text: "Reminders are on", Blocks: []Block{Section(msg), Context(timesBy(t, k), "Choose prayers, a notice before, Ramadan and Friday reminders in the Home tab.")}}, nil
}

// setPlace checks a place with the API and saves it, with a method and Asr only if they were chosen.
func (a *App) setPlace(ctx context.Context, w *who, place, method, asr string) (*Reply, error) {
	c, err := prayer.CleanPlace(place)
	if err != nil {
		return nil, uerr("%s", err.Error())
	}
	k := prayer.Key{Place: c, Method: method, Asr: asr}
	now := a.now()
	t, err := a.Times.Window(ctx, k, now, now)
	if err != nil {
		return nil, err
	}
	w.user.Prefs.Place, w.user.Prefs.Method, w.user.Prefs.Asr = c, method, asr
	if err := a.saveUser(w); err != nil {
		return nil, err
	}
	go a.publishHome(context.WithoutCancel(ctx), w)
	msg := fmt.Sprintf("📍 Saved: *%s* (%s). Times: *%s*.", Escape(t.Info.Name), t.Info.Timezone, Escape(t.Info.MethodName))
	if method == "" && asr == "" {
		msg += " That is the local timetable for your place."
	}
	if !w.user.Subscribed {
		return &Reply{Text: msg, Blocks: []Block{SectionWith(msg+"\nWant a message at each prayer?", Button("dm_subscribe", "Turn on reminders", "", "primary"))}}, nil
	}
	return &Reply{Text: msg}, nil
}

// ---------- the place modal ----------

const (
	modalPlace   = "place_modal"
	modalChannel = "channel_modal"
)

func asrOptions() []Block {
	return []Block{
		Option("Automatic: as my local mosque", "auto"),
		Option("Standard (Shafi'i, Maliki, Hanbali)", "shafi"),
		Option("Hanafi", "hanafi"),
	}
}

func (a *App) methodOptions(ctx context.Context) []Block {
	out := []Block{Option("Automatic: my local mosque (recommended)", "auto")}
	ms, err := a.Times.Methods(ctx)
	if err != nil {
		return out
	}
	for _, m := range ms {
		if len(out) == 100 {
			break
		}
		out = append(out, Option(m.Name, m.ID))
	}
	return out
}

// placeBlocks are the place, method and Asr inputs, shared by the two modals.
func (a *App) placeBlocks(ctx context.Context, place, method, asr, hint string) []Block {
	methods := a.methodOptions(ctx)
	if method == "" {
		method = "auto"
	}
	if asr == "" {
		asr = "auto"
	}
	asrs := asrOptions()
	return []Block{
		Input("place", "City, or latitude,longitude", TextInput("v", place, "London"), false, hint),
		Input("method", "Timetable", Select("v", "Timetable", methods, pick(methods, method)), false,
			"Automatic uses the local mosque's own timetable where MuslimSalat knows one, else your country's usual method. Choosing another replaces it."),
		Input("asr", "Asr", Select("v", "Asr", asrs, pick(asrs, asr)), false, ""),
	}
}

func (a *App) openPlaceModal(ctx context.Context, w *who, triggerID string) error {
	place, hint := w.user.Prefs.Place, ""
	if place == "" {
		place = CityFromTZ(w.user.TZ)
		if place != "" {
			hint = "Suggested from your Slack time zone; change it to your own city."
		}
	}
	blocks := append([]Block{Section("Your place is used for your reminders and for commands you run without a place. Only you see it.")},
		a.placeBlocks(ctx, place, w.user.Prefs.Method, w.user.Prefs.Asr, hint)...)
	return a.Slack.OpenView(ctx, w.team.Token, triggerID, Modal(modalPlace, "Your place", "Save", "", blocks))
}

// ---------- channel reminders ----------

func (a *App) openChannelModal(ctx context.Context, w *who, triggerID, place string) error {
	c, ok, err := a.Store.Channel(w.team.ID, w.channel)
	if err != nil {
		return err
	}
	if !ok {
		c = store.Channel{TeamID: w.team.ID, ChannelID: w.channel, Prefs: store.DefaultPrefs()}
		c.Prefs.Place, c.Prefs.Method, c.Prefs.Asr = w.user.Prefs.Place, w.user.Prefs.Method, w.user.Prefs.Asr
		if c.Prefs.Place == "" {
			c.Prefs.Place = CityFromTZ(w.user.TZ)
		}
	}
	if place != "" {
		c.Prefs.Place, c.Prefs.Method, c.Prefs.Asr = place, "", ""
	}
	lang := w.lang
	pre := minutesOptions(preChoices, "No notice before", "before")
	suh := minutesOptions(suhoorChoices, "No Suhoor reminder", "before Imsak")
	blocks := []Block{Section(fmt.Sprintf("Post a reminder in <#%s> at each prayer time, for everyone in the channel.", w.channel))}
	blocks = append(blocks, a.placeBlocks(ctx, c.Prefs.Place, c.Prefs.Method, c.Prefs.Asr, "")...)
	blocks = append(blocks,
		Input("prayers", "Prayers", Checkboxes("v", prayerOptions(lang), prayerInitial(lang, c.Prefs.Prayers)), true, ""),
		Input("pre", "Notice before each prayer", Select("v", "Notice", pre, pick(pre, strconv.Itoa(c.Prefs.PreMinutes))), false, ""),
		Input("extras", "Also", Checkboxes("v", extrasOptions(), extrasInitial(c.Prefs)), true, ""),
		Input("suhoor", "Ramadan Suhoor reminder", Select("v", "Suhoor", suh, pick(suh, strconv.Itoa(c.Prefs.Suhoor))), false, ""),
	)
	return a.Slack.OpenView(ctx, w.team.Token, triggerID, Modal(modalChannel, "Channel reminders", "Save", w.channel, blocks))
}

func (a *App) cmdVerse(ctx context.Context, w *who, rest string) (*Reply, error) {
	if strings.HasPrefix(w.channel, "D") {
		return nil, uerr("Run `/salat verse` in the channel that should get the daily verse.")
	}
	rest = strings.ToLower(strings.TrimSpace(rest))
	if rest == "off" || rest == "stop" {
		ok, err := a.Store.DeleteVerse(w.team.ID, w.channel)
		if err != nil {
			return nil, err
		}
		if !ok {
			return &Reply{Text: "There is no daily verse in this channel."}, nil
		}
		a.changed()
		return &Reply{Text: "The daily verse in this channel has stopped.", InChannel: true}, nil
	}
	hour := 7
	if rest != "" {
		h, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(rest, ":00"), "h"))
		if err != nil || h < 0 || h > 23 {
			return nil, uerr("Give the hour as a number from 0 to 23, for example `/salat verse 7`.")
		}
		hour = h
	}
	// the hour is on the clock of the channel's reminders, else of the person who set it
	place := w.user.Prefs.Place
	if c, ok, _ := a.Store.Channel(w.team.ID, w.channel); ok {
		place = c.Prefs.Place
	}
	if place == "" {
		place = CityFromTZ(w.user.TZ)
	}
	zone := "UTC"
	if place != "" {
		now := a.now()
		if t, err := a.Times.Window(ctx, prayer.Key{Place: place}, now, now); err == nil {
			zone = t.Info.Timezone
		} else {
			place = ""
		}
	}
	// check the app can post here before promising a verse every day
	err := a.Slack.PostMessage(ctx, w.team.Token, Message{Channel: w.channel,
		Text: fmt.Sprintf("📖 <@%s> set a verse of the Quran to be posted here every day at %02d:00 (%s).", w.user.UserID, hour, zone)})
	if err != nil {
		return nil, a.notInChannel(err)
	}
	tr := w.user.Prefs.Translation
	if err := a.Store.SaveVerse(store.Verse{TeamID: w.team.ID, ChannelID: w.channel, Hour: hour, Place: place, Translation: tr, Lang: w.user.Prefs.Lang}); err != nil {
		return nil, err
	}
	a.changed()
	return &Reply{Text: fmt.Sprintf("Done. Stop it any time with `/salat verse off`.")}, nil
}

// notInChannel explains why the app could not post in a channel.
func (a *App) notInChannel(err error) error {
	switch Code(err) {
	case "not_in_channel", "channel_not_found":
		return uerr("I can't post in this channel yet. Add me first with `/invite @%s`, then run the command again.", a.Brand().Name)
	case "is_archived":
		return uerr("This channel is archived.")
	case "restricted_action", "restricted_action_read_only_channel":
		return uerr("This channel does not allow apps to post. A workspace admin can change that.")
	}
	return err
}
