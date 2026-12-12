package app

// The GlobalQuran app: /quran (reading, help, your translation, a daily verse), its Home tab and its welcome.

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/quran"
	. "github.com/MuslimSalat/muslimsalat-slack/internal/slack"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

// defaultVerseHour is when a daily verse is posted unless another hour is given.
const defaultVerseHour = 7

// quranCommand runs /quran in the GlobalQuran app: a passage, or one of the words help, daily, translation.
func (a *App) quranCommand(ctx context.Context, w *who, text string) (*Reply, error) {
	word, rest, _ := strings.Cut(strings.TrimSpace(text), " ")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(word) {
	case "help", "?":
		return a.quranHelp(w), nil
	case "daily", "verse":
		return a.cmdDaily(ctx, w, rest)
	case "translation", "tr":
		return a.cmdTranslation(ctx, w, rest)
	case "translations":
		return a.cmdTranslation(ctx, w, "")
	}
	return a.cmdQuran(ctx, w, text)
}

// zoneOf is the person's Slack time zone (their daily verse follows it), else UTC.
func zoneOf(w *who) (string, *time.Location) {
	if w.user.TZ != "" {
		if loc, err := time.LoadLocation(w.user.TZ); err == nil {
			return w.user.TZ, loc
		}
	}
	return "UTC", time.UTC
}

// personalVerse is the person's own daily verse, posted in their messages with the app.
func (a *App) personalVerse(w *who) (store.Verse, bool) {
	vs, _ := a.Store.Verses(w.team.ID)
	for _, v := range vs {
		if v.ChannelID == w.user.UserID {
			return v, true
		}
	}
	return store.Verse{}, false
}

func (a *App) quranHelp(w *who) *Reply {
	tr := translationFor(w)
	label := tr
	if ed, ok := a.Quran.Edition(context.Background(), tr); ok {
		label = ed.Label()
	}
	daily := "Your daily verse by direct message is *off*."
	if v, ok := a.personalVerse(w); ok {
		zone, _ := zoneOf(w)
		daily = fmt.Sprintf("Your daily verse by direct message is *on*, at %02d:00 (%s).", v.Hour, zone)
	}
	blocks := []Block{
		Section("📖 *GlobalQuran* — the Quran in Arabic with 100+ translations in about 70 languages, from globalquran.com.\n" +
			"Your translation: *" + Escape(label) + "*. " + daily),
		Section("*Read*\n`/quran 2:255` · `/quran 2:255-257` (up to 10 ayahs) · `/quran 36` (the start of a surah) · `/quran` (today's verse)\n" +
			"Add a translation for once: `/quran 2:255 ur.jalandhry`. ◀ ▶ read on, and *Post in channel* shares it."),
		Section("*Your translation*\n`/quran translation ur.jalandhry` · `/quran translations` lists them · or choose it in the app's *Home* tab"),
		Section("*A verse every day*\nIn a channel: `/quran daily 7` posts the verse of the day there every day at 07:00 · `/quran daily off`\n" +
			"For yourself: turn it on in the app's *Home* tab, or run `/quran daily 7` in a direct message."),
	}
	var els []Block
	if hl := a.homeLink(w); hl != "" {
		els = append(els, LinkButton("open_home", "Open the Home tab", hl))
	}
	els = append(els, LinkButton("open_site", "globalquran.com", QuranSite), LinkButton("open_support", "Support", a.BaseURL+"/support"))
	blocks = append(blocks, Actions("help", els...))
	return &Reply{Text: "GlobalQuran help", Blocks: blocks}
}

// parseHour reads "7", "07", "7:00", "19h".
func parseHour(s string) (int, bool) {
	s = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ":00"), "h")
	h, err := strconv.Atoi(s)
	return h, err == nil && h >= 0 && h <= 23
}

// cmdDaily sets or stops the daily verse: in a channel for the channel, in a direct message for the person.
func (a *App) cmdDaily(ctx context.Context, w *who, rest string) (*Reply, error) {
	personal := strings.HasPrefix(w.channel, "D") || w.channel == ""
	target := w.channel
	if personal {
		target = w.user.UserID
	}
	rest = strings.ToLower(rest)
	if rest == "off" || rest == "stop" {
		ok, err := a.Store.DeleteVerse(w.team.ID, target)
		if err != nil {
			return nil, err
		}
		a.changed()
		if personal {
			go a.publishHomeLater(w)
			if !ok {
				return &Reply{Text: "Your daily verse was already off."}, nil
			}
			return &Reply{Text: "Your daily verse has stopped."}, nil
		}
		if !ok {
			return &Reply{Text: "There is no daily verse in this channel."}, nil
		}
		return &Reply{Text: "The daily verse in this channel has stopped.", InChannel: true}, nil
	}
	hour := defaultVerseHour
	if rest != "" {
		h, ok := parseHour(rest)
		if !ok {
			return nil, uerr("Give the hour as a number from 0 to 23, for example `/quran daily 7`, or `/quran daily off`.")
		}
		hour = h
	}
	if err := a.setDaily(ctx, w, target, personal, hour); err != nil {
		return nil, err
	}
	if personal {
		return &Reply{Text: fmt.Sprintf("Done: the verse of the day will come in your messages with GlobalQuran every day at %02d:00. Stop with `/quran daily off`.", hour)}, nil
	}
	return &Reply{Text: "Done. Stop it any time with `/quran daily off`."}, nil
}

// setDaily saves a daily verse after checking the app can post there (a channel says so to everyone in it).
func (a *App) setDaily(ctx context.Context, w *who, target string, personal bool, hour int) error {
	zone, _ := zoneOf(w)
	var note string
	if personal {
		note = fmt.Sprintf("📖 Your daily verse is on: the verse of the day will be posted here every day at %02d:00 (%s).", hour, zone)
	} else {
		note = fmt.Sprintf("📖 <@%s> set the verse of the day to be posted here every day at %02d:00 (%s).", w.user.UserID, hour, zone)
	}
	if err := a.Slack.PostMessage(ctx, w.team.Token, Message{Channel: target, Text: note}); err != nil {
		return a.notInChannel(err)
	}
	v := store.Verse{TeamID: w.team.ID, ChannelID: target, Hour: hour, Place: "tz:" + zone,
		Translation: w.user.Prefs.Translation, Lang: w.user.Prefs.Lang}
	if err := a.Store.SaveVerse(v); err != nil {
		return err
	}
	a.changed()
	go a.publishHomeLater(w)
	return nil
}

// cmdTranslation saves the person's translation, or lists translations.
func (a *App) cmdTranslation(ctx context.Context, w *who, id string) (*Reply, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return a.translationList(ctx, w)
	}
	ed, ok := a.Quran.Edition(ctx, id)
	if !ok || (ed.Type != "" && ed.Type != "translation" && ed.ID != ArabicEdition) {
		return nil, uerr("I don't know the translation `%s`. `/quran translations` lists them.", Escape(id))
	}
	if err := a.setTranslation(w, ed.ID); err != nil {
		return nil, err
	}
	go a.publishHomeLater(w)
	return &Reply{Text: fmt.Sprintf("Your translation is now *%s*. Try `/quran 1:1`.", Escape(ed.Label()))}, nil
}

// setTranslation stores the person's translation; their own daily verse follows it.
func (a *App) setTranslation(w *who, id string) error {
	w.user.Prefs.Translation = id
	if err := a.saveUser(w); err != nil {
		return err
	}
	if v, ok := a.personalVerse(w); ok {
		v.Translation = id
		if err := a.Store.SaveVerse(v); err != nil {
			return err
		}
		a.changed()
	}
	return nil
}

// translations are the translation editions, grouped by language, the person's own language first.
func (a *App) translations(ctx context.Context, first string) (langs []string, by map[string][]quran.Edition) {
	eds, err := a.Quran.Editions(ctx)
	if err != nil {
		return nil, nil
	}
	by = map[string][]quran.Edition{}
	for _, e := range eds {
		if e.Type != "translation" || strings.Contains(e.ID, "transliteration") {
			continue
		}
		if _, ok := by[e.Language]; !ok {
			langs = append(langs, e.Language)
		}
		by[e.Language] = append(by[e.Language], e)
	}
	sort.SliceStable(langs, func(i, j int) bool {
		if (langs[i] == first) != (langs[j] == first) {
			return langs[i] == first
		}
		if (langs[i] == "en") != (langs[j] == "en") {
			return langs[i] == "en"
		}
		return langs[i] < langs[j]
	})
	return langs, by
}

func (a *App) translationList(ctx context.Context, w *who) (*Reply, error) {
	langs, by := a.translations(ctx, w.lang.Code)
	if len(langs) == 0 {
		return nil, uerr("The list of translations could not be loaded just now; please try again in a moment.")
	}
	var b strings.Builder
	for _, l := range langs {
		var ids []string
		for _, e := range by[l] {
			ids = append(ids, "`"+e.ID+"`")
		}
		line := fmt.Sprintf("*%s* %s\n", l, strings.Join(ids, " "))
		if b.Len()+len(line) > 2800 {
			b.WriteString("…and more on " + link(QuranSite, "globalquran.com") + "\n")
			break
		}
		b.WriteString(line)
	}
	return &Reply{Text: "Quran translations", Blocks: []Block{
		Section("*Translations* — choose one with `/quran translation <id>`, or in the app's Home tab"),
		Section(b.String()),
	}}, nil
}

// translationSelect is the Home tab's translation menu: every translation in the person's language, then the
// usual one of each other language (Slack allows 100 options).
func (a *App) translationSelect(ctx context.Context, w *who, current string) Block {
	langs, by := a.translations(ctx, w.lang.Code)
	var groups []Block
	var initial Block
	n := 0
	add := func(label string, eds []quran.Edition) {
		var opts []Block
		for _, e := range eds {
			if n == 100 {
				break
			}
			o := Option(e.Label(), e.ID)
			if e.ID == current {
				initial = o
			}
			opts = append(opts, o)
			n++
		}
		if len(opts) > 0 {
			groups = append(groups, Block{"label": Plain(label), "options": opts})
		}
	}
	if len(langs) > 0 {
		add("Your language", by[langs[0]])
	}
	var others []quran.Edition
	for _, l := range langs[min(1, len(langs)):] {
		pickID := quran.TranslationFor("", l)
		chosen := by[l][0]
		for _, e := range by[l] {
			if e.ID == pickID || e.ID == current {
				chosen = e
				if e.ID == current {
					break
				}
			}
		}
		others = append(others, chosen)
	}
	add("Other languages", others)
	sel := Block{"type": "static_select", "action_id": "qhome_tr", "placeholder": Plain("Translation"), "option_groups": groups}
	if initial != nil {
		sel["initial_option"] = initial
	}
	return sel
}

func hourOptions() []Block {
	var out []Block
	for h := 0; h < 24; h++ {
		out = append(out, Option(fmt.Sprintf("%02d:00", h), strconv.Itoa(h)))
	}
	return out
}

// quranHomeBlocks is the GlobalQuran Home tab: today's verse, the translation, the daily verse, channels.
func (a *App) quranHomeBlocks(ctx context.Context, w *who) []Block {
	blocks := []Block{Header("📖 GlobalQuran · the Quran in Slack")}
	tr := translationFor(w)
	zone, loc := zoneOf(w)
	today := a.now().In(loc)
	if surahs, err := a.Quran.Surahs(ctx); err == nil {
		ref := quran.DailyRef(today, surahs)
		if vb, _, err := a.passageBlocks(ctx, surahs, ref, tr, "Verse of the day · "+w.lang.Date(today), false); err == nil {
			blocks = append(blocks, vb...)
			blocks = append(blocks, Actions("verse_read", LinkButton("qhome_read", "Read on at globalquran.com", quran.ReaderURL(ref, tr))))
		}
	} else {
		blocks = append(blocks, Section("The Quran text could not be loaded just now; open this tab again in a moment."))
	}

	blocks = append(blocks, Divider(),
		SectionWith("*🌐 Your translation*\nUsed by `/quran`, this page and your daily verse.", a.translationSelect(ctx, w, tr)))

	hours := hourOptions()
	if v, ok := a.personalVerse(w); ok {
		blocks = append(blocks, Divider(),
			SectionWith(fmt.Sprintf("*📬 Daily verse by direct message: on*\nEvery day at %02d:00 (%s), in your messages with GlobalQuran.", v.Hour, zone),
				Button("qhome_daily_off", "Turn off", "", "danger")),
			Actions("daily_hour", Select("qhome_hour", "Hour", hours, pick(hours, strconv.Itoa(v.Hour)))))
	} else {
		blocks = append(blocks, Divider(),
			SectionWith(fmt.Sprintf("*📬 Daily verse by direct message: off*\nGet the verse of the day in your messages with GlobalQuran every day, at 07:00 or an hour you choose (%s).", zone),
				Button("qhome_daily_on", "Turn on", "", "primary")))
	}

	blocks = append(blocks, Divider(), Section("*📣 Daily verse in a channel*\nIn a team or community channel, type `/quran daily 7` to post the verse of the day there every day at 07:00. "+
		"Add GlobalQuran to a private channel first (`/invite @GlobalQuran`)."))
	vs, _ := a.Store.Verses(w.team.ID)
	shown := 0
	for _, v := range vs {
		if isUserID(v.ChannelID) || shown == 20 {
			continue
		}
		shown++
		blocks = append(blocks, SectionWith(fmt.Sprintf("<#%s> · every day at %02d:00 (%s)", v.ChannelID, v.Hour, strings.TrimPrefix(v.Place, "tz:")),
			Button("qhome_verse_stop", "Stop", v.ChannelID, "danger")))
	}

	blocks = append(blocks, Divider(),
		Section("*Commands*\n`/quran 2:255` with ◀ ▶ to read on · `/quran 36` · `/quran` for today's verse · `/quran 1:1 ur.jalandhry` for another translation\n"+
			"`/quran translation ur.jalandhry` · `/quran daily 7` · `/quran help`"),
		Context(link(QuranSite, "globalquran.com")+" · "+link(a.BaseURL+"/support", "Support")+" · "+
			link(a.BaseURL+"/privacy", "Privacy")+" · Free and open source · Prayer times: "+link("https://slack.muslimsalat.com", "MuslimSalat for Slack")))
	if len(blocks) > 100 {
		blocks = blocks[:100]
	}
	return blocks
}

// isUserID tells a person's ID (a daily verse in their DM) from a channel's.
func isUserID(id string) bool { return strings.HasPrefix(id, "U") || strings.HasPrefix(id, "W") }

// quranHomeAction applies one change from the GlobalQuran Home tab.
func (a *App) quranHomeAction(ctx context.Context, w *who, actionID, value string) error {
	switch actionID {
	case "qhome_tr":
		if _, ok := a.Quran.Edition(ctx, value); !ok {
			return uerr("That translation is not available any more.")
		}
		return a.setTranslation(w, value)
	case "qhome_daily_on":
		return a.setDaily(ctx, w, w.user.UserID, true, defaultVerseHour)
	case "qhome_hour":
		h, ok := parseHour(value)
		if !ok {
			return nil
		}
		v, has := a.personalVerse(w)
		if !has {
			return a.setDaily(ctx, w, w.user.UserID, true, h)
		}
		v.Hour = h
		if err := a.Store.SaveVerse(v); err != nil {
			return err
		}
		a.changed()
	case "qhome_daily_off":
		if _, err := a.Store.DeleteVerse(w.team.ID, w.user.UserID); err != nil {
			return err
		}
		a.changed()
	case "qhome_verse_stop":
		if _, err := a.Store.DeleteVerse(w.team.ID, value); err != nil {
			return err
		}
		a.changed()
		_ = a.Slack.PostMessage(ctx, w.team.Token, Message{Channel: value,
			Text: fmt.Sprintf("📖 <@%s> stopped the daily verse in this channel.", w.user.UserID)})
	}
	return nil
}

// publishHomeLater refreshes the Home tab after a command changed something it shows.
func (a *App) publishHomeLater(w *who) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a.publishHome(ctx, w)
}

// quranWelcome is the first message to the person who installed GlobalQuran.
func quranWelcome() Message {
	return Message{Text: "Assalamu alaikum! GlobalQuran is installed.", Blocks: []Block{
		Section("*Assalamu alaikum! GlobalQuran is installed.* 📖\nThe Quran in Arabic with 100+ translations, from globalquran.com.\n" +
			"1. `/quran 2:255` shows an ayah with its translation; ◀ ▶ read on, and *Post in channel* shares it.\n" +
			"2. Choose your translation and turn on a *daily verse* in the app's *Home* tab.\n" +
			"3. In a channel, `/quran daily 7` posts the verse of the day there every morning at 07:00."),
		Actions("welcome", Button("qhome_daily_on", "Send me a verse every day", "", "primary")),
	}}
}
