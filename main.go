// Command muslimsalat-slack is the MuslimSalat Slack app: prayer times from the local mosque's timetable, a
// message at each prayer (to each person who asks, or in a channel), Ramadan reminders, and the Quran from
// Global Quran, for any number of workspaces installed with OAuth.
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
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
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

func run(log *slog.Logger) error {
	if os.Getenv("TOKEN_KEY") == "" {
		return errors.New("TOKEN_KEY must be set (openssl rand -hex 32)")
	}
	var missing []string
	for _, v := range []string{"SLACK_CLIENT_ID", "SLACK_CLIENT_SECRET", "SLACK_SIGNING_SECRET"} {
		if os.Getenv(v) == "" {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 { // the public pages still work; Slack's endpoints answer 503 until the app exists
		log.Warn("Slack app not configured: requests from Slack are refused until these are set", "missing", strings.Join(missing, ", "))
	}
	seal, err := store.NewSealer(os.Getenv("TOKEN_KEY"))
	if err != nil {
		return err
	}
	dataDir := env("DATA_DIR", "/data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(dataDir, "app.db"), seal)
	if err != nil {
		return err
	}
	defer db.Close()

	ua := "muslimsalat-slack/" + version
	times := prayer.NewService(prayer.NewClient(env("MUSLIMSALAT_API_URL", "https://muslimsalat.com"), os.Getenv("MUSLIMSALAT_API_KEY"), ua), db, nil)
	qc := quran.NewClient(env("GLOBALQURAN_API_URL", "https://api.globalquran.com"), os.Getenv("GLOBALQURAN_API_KEY"), ua)

	// the OAuth state is signed with a key derived from the signing secret and the token key
	sk := sha256.Sum256([]byte("oauth-state|" + os.Getenv("SLACK_SIGNING_SECRET") + "|" + os.Getenv("TOKEN_KEY")))
	wake := make(chan struct{}, 1)
	a := &app.App{Store: db, Times: times, Quran: qc, Slack: slack.NewClient(ua), Log: log,
		ClientID: os.Getenv("SLACK_CLIENT_ID"), ClientSecret: os.Getenv("SLACK_CLIENT_SECRET"), SigningSecret: os.Getenv("SLACK_SIGNING_SECRET"),
		StateKey: sk[:], BaseURL: strings.TrimRight(env("BASE_URL", "https://slack.muslimsalat.com"), "/"), AppID: os.Getenv("SLACK_APP_ID"),
		SupportEmail: env("SUPPORT_EMAIL", "info@globalquran.com"), Version: version,
		Wakeup: func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		}}
	runner := &schedule.Runner{Src: times, DB: db, Out: &app.Sender{App: a}, Log: log}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var leader atomic.Bool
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
	srv := &http.Server{Addr: ":" + env("PORT", "8080"), Handler: mux, ReadHeaderTimeout: 10 * time.Second,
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
			_ = db.PruneMonths(time.Now().AddDate(0, -2, 0).Format("2006-01"))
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
			runner.Wake = wake
			runner.Run(ctx) // until SIGTERM
			lock.Close()    // the next container takes over
			leader.Store(false)
		}
	} else { // a deploy's trial container: requests and health only
		<-ctx.Done()
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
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
