// Command muslimsalat-slack runs two Slack apps, each installed with OAuth in any number of workspaces:
//
//   - MuslimSalat (slack.muslimsalat.com): prayer times from the local mosque's timetable, a message at each
//     prayer (to each person who asks, or in a channel), Ramadan reminders, the Qibla.
//   - GlobalQuran (slack.globalquran.com): the Quran with 100+ translations, and a verse of the day.
//
// Each app has its own Slack credentials, database and web pages; requests are told apart by host name.
//
// Slack calls it over HTTPS (slash commands, interactivity, events). Reminders are posted by one process at a
// time: whoever holds the lock file in DATA_DIR. During a deploy the new container serves requests at once and
// takes over reminders when the old one stops.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/app"
	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/quran"
	"github.com/MuslimSalat/muslimsalat-slack/internal/schedule"
	"github.com/MuslimSalat/muslimsalat-slack/internal/slack"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

var version = "dev"

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

// slackApp is one Slack app's settings, read from the environment with a prefix ("" or "QURAN_").
type slackApp struct {
	kind                                  app.Kind
	db                                    string // file in DATA_DIR
	clientID, secret, signing, appID, url string
}

func readApp(kind app.Kind, prefix, db, defURL string) slackApp {
	return slackApp{kind: kind, db: db, clientID: os.Getenv(prefix + "SLACK_CLIENT_ID"), secret: os.Getenv(prefix + "SLACK_CLIENT_SECRET"),
		signing: os.Getenv(prefix + "SLACK_SIGNING_SECRET"), appID: os.Getenv(prefix + "SLACK_APP_ID"),
		url: strings.TrimRight(env(prefix+"BASE_URL", defURL), "/")}
}

func run(log *slog.Logger) error {
	if os.Getenv("TOKEN_KEY") == "" {
		return errors.New("TOKEN_KEY must be set (openssl rand -hex 32)")
	}
	apps := []slackApp{
		readApp(app.KindSalat, "", "app.db", "https://slack.muslimsalat.com"),
		readApp(app.KindQuran, "QURAN_", "quran.db", "https://slack.globalquran.com"),
	}
	for i, prefix := range []string{"", "QURAN_"} {
		if apps[i].clientID == "" || apps[i].secret == "" || apps[i].signing == "" {
			// the public pages still work; Slack's endpoints answer 503 until the app exists
			log.Warn("Slack app not configured: requests from Slack are refused until it is", "app", apps[i].kind,
				"set", prefix+"SLACK_CLIENT_ID, "+prefix+"SLACK_CLIENT_SECRET, "+prefix+"SLACK_SIGNING_SECRET")
		}
	}
	seal, err := store.NewSealer(os.Getenv("TOKEN_KEY"))
	if err != nil {
		return err
	}
	dataDir := env("DATA_DIR", "/data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}

	ua := "muslimsalat-slack/" + version
	qc := quran.NewClient(env("GLOBALQURAN_API_URL", "https://api.globalquran.com"), os.Getenv("GLOBALQURAN_API_KEY"), ua)
	sc := slack.NewClient(ua)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var leader atomic.Bool
	var times *prayer.Service
	var runners []*schedule.Runner
	var cacheDB *store.Store
	hosts := map[string]http.Handler{}
	var fallback http.Handler
	for _, sa := range apps {
		db, err := store.Open(filepath.Join(dataDir, sa.db), seal)
		if err != nil {
			return err
		}
		defer db.Close()
		if times == nil { // the timetable cache lives in MuslimSalat's database
			cacheDB = db
			times = prayer.NewService(prayer.NewClient(env("MUSLIMSALAT_API_URL", "https://muslimsalat.com"), os.Getenv("MUSLIMSALAT_API_KEY"), ua), db, nil)
		}
		// the OAuth state is signed with a key derived from the app's signing secret and the token key
		sk := sha256.Sum256([]byte("oauth-state|" + string(sa.kind) + "|" + sa.signing + "|" + os.Getenv("TOKEN_KEY")))
		wake := make(chan struct{}, 1)
		a := &app.App{Kind: sa.kind, Store: db, Times: times, Quran: qc, Slack: sc, Log: log.With("app", string(sa.kind)),
			ClientID: sa.clientID, ClientSecret: sa.secret, SigningSecret: sa.signing, StateKey: sk[:], BaseURL: sa.url, AppID: sa.appID,
			SupportEmail: env("SUPPORT_EMAIL", "info@globalquran.com"), Version: version,
			Wakeup: func() {
				select {
				case wake <- struct{}{}:
				default:
				}
			}}
		runner := &schedule.Runner{Src: times, DB: db, Out: &app.Sender{App: a}, Log: log.With("app", string(sa.kind)), Wake: wake}
		runners = append(runners, runner)
		mux := routes(a, runner, &leader)
		if fallback == nil {
			fallback = mux
		}
		if u, err := url.Parse(sa.url); err == nil {
			hosts[u.Hostname()] = mux
		}
	}
	// the host name says which app a request is for; anything else (localhost, the health check) is MuslimSalat
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if m, ok := hosts[strings.ToLower(host)]; ok {
			m.ServeHTTP(w, r)
			return
		}
		fallback.ServeHTTP(w, r)
	})
	srv := &http.Server{Addr: ":" + env("PORT", "8080"), Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http", "err", err)
			stop()
		}
	}()
	log.Info("listening", "addr", srv.Addr, "version", version)

	// keep the cached timetables to the last two months
	go func() {
		for {
			_ = cacheDB.PruneMonths(time.Now().AddDate(0, -2, 0).Format("2006-01"))
			select {
			case <-ctx.Done():
				return
			case <-time.After(24 * time.Hour):
			}
		}
	}()

	if env("REMINDERS", "1") == "1" {
		lock, err := waitLock(ctx, filepath.Join(dataDir, "leader.lock"), log)
		if err == nil {
			leader.Store(true)
			log.Info("this process posts the reminders")
			var wg sync.WaitGroup
			for _, r := range runners {
				wg.Add(1)
				go func() { defer wg.Done(); r.Run(ctx) }() // until SIGTERM
			}
			wg.Wait()
			lock.Close() // the next container takes over
			leader.Store(false)
		}
	} else { // a deploy's trial container: requests and health only
		<-ctx.Done()
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// routes are one app's endpoints and pages.
func routes(a *app.App, runner *schedule.Runner, leader *atomic.Bool) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /slack/commands", a.ServeCommands)
	mux.HandleFunc("POST /slack/interactions", a.ServeInteractions)
	mux.HandleFunc("POST /slack/events", a.ServeEvents)
	mux.HandleFunc("GET /slack/install", a.ServeInstall)
	mux.HandleFunc("GET /slack/oauth_redirect", a.ServeOAuthRedirect)
	mux.HandleFunc("GET /install", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/slack/install", http.StatusFound) })
	mux.HandleFunc("GET /{$}", a.Page("index"))
	for _, p := range []string{"privacy", "terms", "support"} {
		mux.HandleFunc("GET /"+p, a.Page(p))
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		h, err := a.Health(leader.Load(), runner.Pending())
		if err != nil {
			http.Error(w, "database: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h)
	})
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("User-agent: *\nDisallow: /slack/\n"))
	})
	return mux
}

// waitLock blocks until this process holds the lock file (or ctx ends).
func waitLock(ctx context.Context, path string, log *slog.Logger) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	logged := false
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return f, nil
		}
		if !logged {
			log.Info("another process posts the reminders; waiting to take over")
			logged = true
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
