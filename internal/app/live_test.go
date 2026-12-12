//go:build live

package app

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/quran"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

// TestLive runs the commands against the real MuslimSalat and Global Quran APIs (no Slack needed):
//
//	go test -tags live -run Live -v ./internal/app/
func TestLive(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.now = time.Now()
	e.a.NowFn = time.Now
	e.a.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	e.a.Times = prayer.NewService(prayer.NewClient("https://muslimsalat.com", os.Getenv("MUSLIMSALAT_API_KEY"), "muslimsalat-slack/live-test"), nil, nil)
	e.a.Quran = quran.NewClient("https://api.globalquran.com", os.Getenv("GLOBALQURAN_API_KEY"), "muslimsalat-slack/live-test")
	ctx := context.Background()
	w := &who{team: store.Team{ID: "T1", Token: "xoxb-T1-secret"}, user: store.User{TeamID: "T1", UserID: "U1", Prefs: store.DefaultPrefs()}, lang: langFor(store.Prefs{}, "en-GB")}
	for _, c := range []struct{ cmd, text, want string }{
		{"/prayertimes", "London", "Regent's Park Mosque"},
		{"/prayertimes", "Manchester tomorrow", "Manchester"},
		{"/nextprayer", "Istanbul", "Next prayer"},
		{"/qibla", "New York", "Qibla from"},
		{"/ramadan", "Karachi", "Ramadan"},
		{"/hijri", "", "144"},
		{"/quran", "2:255", "Al-Baqarah"},
		{"/quran", "1:1-7 ur.jalandhry", "Al-Fatihah"},
		{"/quran", "", "Verse of the day"},
		{"/quran", "translations", "en.sahih"},
	} {
		a := e.a
		if c.cmd == "/quran" { // the GlobalQuran app
			q := *e.a
			q.Kind = KindQuran
			a = &q
		}
		rep, err := a.Command(ctx, w, c.cmd, c.text, "")
		if err != nil {
			t.Errorf("%s %s: %v", c.cmd, c.text, err)
			continue
		}
		out := dump(rep.message(true))
		if !strings.Contains(out, c.want) {
			t.Errorf("%s %s: no %q in %s", c.cmd, c.text, c.want, out)
		}
		if len(out) > 1500 {
			out = out[:1500] + "…"
		}
		t.Logf("%s %s\n%s\n", c.cmd, c.text, out)
	}
}
