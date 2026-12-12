// Package app is the two Slack apps, MuslimSalat (prayer times and reminders) and GlobalQuran (the Quran):
// slash commands, the App Home tab, modals, OAuth installs, Slack events, and the messages the scheduler posts.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/i18n"
	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/quran"
	"github.com/MuslimSalat/muslimsalat-slack/internal/slack"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

// Times is what the app needs from the prayer-times cache (prayer.Service).
type Times interface {
	Window(ctx context.Context, k prayer.Key, from, to time.Time) (*prayer.Times, error)
	Day(ctx context.Context, k prayer.Key, date time.Time) (*prayer.Times, prayer.Day, error)
	Ramadan(ctx context.Context, k prayer.Key) (*prayer.Times, error)
	Methods(ctx context.Context) ([]prayer.Method, error)
}

// Quran is what the app needs from the Global Quran client.
type Quran interface {
	Surahs(ctx context.Context) ([]quran.Surah, error)
	Editions(ctx context.Context) ([]quran.Edition, error)
	Edition(ctx context.Context, id string) (quran.Edition, bool)
	Passage(ctx context.Context, r quran.Ref, editions []string) ([]quran.Ayah, error)
}

// Slack is the part of the Web API the app calls (slack.Client; a fake in tests).
type Slack interface {
	PostMessage(ctx context.Context, token string, m slack.Message) error
	PublishHome(ctx context.Context, token, userID string, blocks []slack.Block) error
	OpenView(ctx context.Context, token, triggerID string, view map[string]any) error
	UserInfo(ctx context.Context, token, userID string) (slack.UserInfo, error)
	Exchange(ctx context.Context, clientID, secret, code, redirect string) (slack.OAuthAccess, error)
	Respond(ctx context.Context, responseURL string, m slack.Message) error
}

// App holds everything the handlers of one Slack app share.
type App struct {
	Kind   Kind // KindSalat (the default) or KindQuran
	Store  *store.Store
	Times  Times
	Quran  Quran
	Slack  Slack
	Log    *slog.Logger
	NowFn  func() time.Time
	Wakeup func() // tells the scheduler that settings changed (optional; it also polls)

	ClientID      string
	ClientSecret  string
	SigningSecret string
	StateKey      []byte // signs the OAuth state
	BaseURL       string // https://slack.muslimsalat.com or https://slack.globalquran.com
	AppID         string // for "open in Slack" links; also learned from installs
	SupportEmail  string
	Version       string
}

// Brand and links.
const (
	IconURL       = "https://muslimsalat.com/static/icon-512.png"
	SiteURL       = "https://muslimsalat.com"
	QuranSite     = "https://globalquran.com"
	AdhanURL      = "https://muslimsalat.com/static/adhan.mp3"
	AdhanFajrURL  = "https://muslimsalat.com/static/adhan-fajr.mp3"
	ArabicEdition = "quran-simple"
	RepoURL       = "https://github.com/MuslimSalat/muslimsalat-slack"
)

// BotScopes are all the app asks for: slash commands, posting (reminders in its DM with each person, and in
// channels it was added to), and reading a person's time zone and locale as hints for their place and language.
var BotScopes = []string{"commands", "chat:write", "users:read"}

func (a *App) now() time.Time {
	if a.NowFn != nil {
		return a.NowFn()
	}
	return time.Now()
}

func (a *App) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

func (a *App) changed() {
	if a.Wakeup != nil {
		a.Wakeup()
	}
}

// ---------- errors people see ----------

// userError is a message for the person, not a fault.
type userError struct{ msg string }

func (e *userError) Error() string { return e.msg }

func uerr(format string, a ...any) error { return &userError{msg: fmt.Sprintf(format, a...)} }

var errNoPlace = &userError{msg: "Tell me your city first: `/salat place London` (a city, or latitude,longitude). " +
	"Or add a place to the command, for example `/prayertimes Istanbul`."}

// friendly turns an error into one sentence for the person.
func friendly(err error) string {
	var ue *userError
	var nf *prayer.PlaceNotFound
	switch {
	case errors.As(err, &ue):
		return ue.msg
	case errors.As(err, &nf):
		return nf.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "That took too long; please try again in a moment."
	}
	msg := err.Error()
	if strings.Contains(msg, "MuslimSalat API") || strings.Contains(msg, "Global Quran API") {
		return msg + "."
	}
	return "Something went wrong on our side; please try again in a moment."
}

// ---------- the person behind a request ----------

// who is the person (and workspace) a command, button or event comes from.
type who struct {
	team    store.Team
	user    store.User
	channel string
	lang    *i18n.Lang
}

func (w *who) h24() bool { return w.user.Prefs.Clock24 }

// langFor picks a language: the chosen one, else the Slack locale, else English.
func langFor(p store.Prefs, locale string) *i18n.Lang {
	if p.Lang != "" && i18n.Known(p.Lang) {
		return i18n.Get(p.Lang)
	}
	if locale != "" {
		return i18n.Get(i18n.FromSlack(locale))
	}
	return i18n.Get("en")
}

// hintAge is how long a person's Slack time zone and locale are kept before they are read again.
const hintAge = 7 * 24 * time.Hour

// load reads the workspace and the person, and refreshes the person's time zone and locale hints from Slack
// when they are old. It returns a userError when the workspace has not installed the app.
func (a *App) load(ctx context.Context, teamID, userID, channel string) (*who, error) {
	t, ok, err := a.Store.Team(teamID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, uerr("%s is not installed in this workspace any more. Add it again at %s.", a.Brand().Name, a.BaseURL)
	}
	u, err := a.Store.User(teamID, userID)
	if err != nil {
		return nil, err
	}
	if userID != "" && a.now().Sub(u.HintAt) > hintAge {
		hctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		info, err := a.Slack.UserInfo(hctx, t.Token, userID)
		cancel()
		if err == nil {
			u.TZ, u.Locale, u.HintAt = info.TZ, info.Locale, a.now()
			if err := a.Store.SaveHint(teamID, userID, u.TZ, u.Locale, u.HintAt); err != nil {
				a.log().Warn("saving a time zone hint", "err", err)
			}
		} else {
			a.log().Info("users.info", "err", err)
		}
	}
	return &who{team: t, user: u, channel: channel, lang: langFor(u.Prefs, u.Locale)}, nil
}

// CityFromTZ turns a Slack time zone into a city to suggest: "America/New_York" → "New York". It returns ""
// for zones that are not a city ("UTC", "Etc/GMT+5").
func CityFromTZ(tz string) string {
	if tz == "" || strings.HasPrefix(tz, "Etc/") || !strings.Contains(tz, "/") {
		return ""
	}
	i := strings.LastIndex(tz, "/")
	city := strings.ReplaceAll(tz[i+1:], "_", " ")
	switch city {
	case "Calcutta":
		return "Kolkata"
	case "Saigon":
		return "Ho Chi Minh City"
	case "Kiev":
		return "Kyiv"
	}
	return city
}
