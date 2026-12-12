package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/fake"
	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/schedule"
	"github.com/MuslimSalat/muslimsalat-slack/internal/slack"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

// fakeSlack records every Web API call.
type fakeSlack struct {
	mu        sync.Mutex
	posts     []slack.Message
	homes     map[string]string // user → the published blocks as JSON
	views     []map[string]any
	responses []slack.Message
	tz        string
	postErr   map[string]string // channel → Slack error code
	shareErr  string            // the Slack error code an in_channel response gets
	exchanged string
}

func (f *fakeSlack) PostMessage(_ context.Context, token string, m slack.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if token != "xoxb-T1-secret" {
		return &slack.Error{Method: "chat.postMessage", Code: "invalid_auth"}
	}
	if code := f.postErr[m.Channel]; code != "" {
		return &slack.Error{Method: "chat.postMessage", Code: code}
	}
	f.posts = append(f.posts, m)
	return nil
}

func (f *fakeSlack) PublishHome(_ context.Context, _, userID string, blocks []slack.Block) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.homes == nil {
		f.homes = map[string]string{}
	}
	if len(blocks) > 100 {
		return &slack.Error{Method: "views.publish", Code: "invalid_blocks"}
	}
	f.homes[userID] = dump(blocks)
	return nil
}

func (f *fakeSlack) OpenView(_ context.Context, _, _ string, view map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views = append(f.views, view)
	return nil
}

func (f *fakeSlack) UserInfo(_ context.Context, _, userID string) (slack.UserInfo, error) {
	return slack.UserInfo{ID: userID, TZ: f.tz, Locale: "en-US"}, nil
}

func (f *fakeSlack) Exchange(_ context.Context, id, secret, code, redirect string) (slack.OAuthAccess, error) {
	f.mu.Lock()
	f.exchanged = code
	f.mu.Unlock()
	if code != "good-code" || id != "cid" || secret != "csecret" {
		return slack.OAuthAccess{}, &slack.Error{Method: "oauth.v2.access", Code: "invalid_code"}
	}
	var a slack.OAuthAccess
	a.AppID, a.AccessToken, a.Scope, a.BotUserID = "A1", "xoxb-T1-secret", "commands,chat:write,users:read", "B1"
	a.Team.ID, a.Team.Name, a.AuthedUser.ID = "T1", "Test Workspace", "U1"
	return a, nil
}

func (f *fakeSlack) Respond(_ context.Context, _ string, m slack.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.shareErr != "" && m.ResponseType == "in_channel" {
		return &slack.Error{Method: "response_url", Code: f.shareErr}
	}
	f.responses = append(f.responses, m)
	return nil
}

func (f *fakeSlack) home(user string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.homes[user]
}

func (f *fakeSlack) resps() []slack.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]slack.Message(nil), f.responses...)
}

func (f *fakeSlack) nviews() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.views)
}

func (f *fakeSlack) lastPost() slack.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.posts) == 0 {
		return slack.Message{}
	}
	return f.posts[len(f.posts)-1]
}

type env struct {
	a     *App
	sl    *fakeSlack
	api   *fake.API
	db    *store.Store
	now   time.Time
	mux   *http.ServeMux
	sweep int
}

const secret = "signing-secret"

func newEnv(t *testing.T) *env { t.Helper(); return newEnvKind(t, KindSalat) }

// newQuranEnv is the GlobalQuran app.
func newQuranEnv(t *testing.T) *env { t.Helper(); return newEnvKind(t, KindQuran) }

func newEnvKind(t *testing.T, kind Kind) *env {
	t.Helper()
	seal, err := store.NewSealer(strings.Repeat("cd", 32))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.TempDir()+"/app.db", seal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e := &env{sl: &fakeSlack{tz: "Europe/London"}, api: fake.New(), db: db, now: time.Date(2027, 1, 8, 10, 0, 0, 0, time.UTC)} // a Friday, 10:00 in London
	clock := func() time.Time { return e.now }
	e.a = &App{Kind: kind, Store: db, Times: prayer.NewService(e.api, db, clock), Quran: &fake.Quran{}, Slack: e.sl, NowFn: clock,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), ClientID: "cid", ClientSecret: "csecret", SigningSecret: secret,
		StateKey: []byte("state-key"), BaseURL: "https://slack.example", SupportEmail: "help@example.com"}
	e.mux = http.NewServeMux()
	e.mux.HandleFunc("POST /slack/commands", e.a.ServeCommands)
	e.mux.HandleFunc("POST /slack/interactions", e.a.ServeInteractions)
	e.mux.HandleFunc("POST /slack/events", e.a.ServeEvents)
	e.mux.HandleFunc("GET /slack/install", e.a.ServeInstall)
	e.mux.HandleFunc("GET /slack/oauth_redirect", e.a.ServeOAuthRedirect)
	for _, p := range []string{"privacy", "terms", "support"} {
		e.mux.HandleFunc("GET /"+p, e.a.Page(p))
	}
	e.mux.HandleFunc("GET /{$}", e.a.Page("index"))
	return e
}

func (e *env) install(t *testing.T) {
	t.Helper()
	if err := e.db.SaveTeam(store.Team{ID: "T1", Name: "Test", AppID: "A1", Token: "xoxb-T1-secret"}); err != nil {
		t.Fatal(err)
	}
}

// signed sends a request signed the way Slack signs it.
func (e *env) signed(t *testing.T, path, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	ts := strconv.FormatInt(e.now.Unix(), 10)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", slack.SignHeader(secret, ts, []byte(body)))
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	return w
}

// command runs a slash command through the HTTP handler and returns the answer's text and blocks as one string.
func (e *env) command(t *testing.T, user, channel, command, text string) string {
	t.Helper()
	f := url.Values{"command": {command}, "text": {text}, "team_id": {"T1"}, "user_id": {user}, "channel_id": {channel},
		"response_url": {"https://hooks.slack.com/commands/x"}, "trigger_id": {"trig"}}
	w := e.signed(t, "/slack/commands", "application/x-www-form-urlencoded", f.Encode())
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s: status %d %s", command, text, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func (e *env) interact(t *testing.T, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(payload)
	return e.signed(t, "/slack/interactions", "application/x-www-form-urlencoded", url.Values{"payload": {string(b)}}.Encode())
}

func action(user, actionID, value string, selected ...string) map[string]any {
	act := map[string]any{"action_id": actionID, "value": value}
	if len(selected) > 0 {
		var opts []map[string]string
		for _, s := range selected {
			opts = append(opts, map[string]string{"value": s})
		}
		act["selected_options"] = opts
	}
	return map[string]any{"type": "block_actions", "team": map[string]string{"id": "T1"}, "user": map[string]string{"id": user},
		"container": map[string]string{"type": "view"}, "trigger_id": "trig", "actions": []any{act}}
}

// wait lets the goroutines that answer after the acknowledgement finish.
func wait() { time.Sleep(150 * time.Millisecond) }

func must(t *testing.T, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Errorf("missing %q in:\n%s", p, s)
		}
	}
}

func dump(v any) string { b, _ := json.Marshal(v); return string(b) }

// ---------- signing and events ----------

func TestUnsignedRequestsAreRefused(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/slack/commands", "/slack/interactions", "/slack/events"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("command=/qibla"))
		req.Header.Set("X-Slack-Request-Timestamp", strconv.FormatInt(e.now.Unix(), 10))
		req.Header.Set("X-Slack-Signature", "v0=00")
		w := httptest.NewRecorder()
		e.mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s answered %d to a bad signature", path, w.Code)
		}
	}
	// a correctly signed but old request (a replay)
	body := "command=/qibla"
	old := strconv.FormatInt(e.now.Add(-10*time.Minute).Unix(), 10)
	req := httptest.NewRequest(http.MethodPost, "/slack/commands", strings.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", old)
	req.Header.Set("X-Slack-Signature", slack.SignHeader(secret, old, []byte(body)))
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("a replayed request answered %d", w.Code)
	}
}

func TestURLVerificationAndUninstall(t *testing.T) {
	e := newEnv(t)
	w := e.signed(t, "/slack/events", "application/json", `{"type":"url_verification","challenge":"abc123"}`)
	must(t, w.Body.String(), `"challenge":"abc123"`)

	e.install(t)
	u, _ := e.db.User("T1", "U1")
	u.Prefs.Place, u.Subscribed = "London", true
	_ = e.db.SaveUser(u)
	_ = e.db.SaveChannel(store.Channel{TeamID: "T1", ChannelID: "C1", Prefs: store.Prefs{Place: "London", Prayers: store.DefaultPrayers}})
	_ = e.db.SaveVerse(store.Verse{TeamID: "T1", ChannelID: "C1", Hour: 7})
	e.signed(t, "/slack/events", "application/json", `{"type":"event_callback","team_id":"T1","event":{"type":"app_uninstalled"}}`)
	if _, ok, _ := e.db.Team("T1"); ok {
		t.Error("the workspace is still stored after app_uninstalled")
	}
	if u, _ := e.db.User("T1", "U1"); u.Prefs.Place != "" || u.Subscribed {
		t.Error("a person's settings are still stored after uninstall")
	}
	if chs, _ := e.db.Channels("T1"); len(chs) != 0 {
		t.Error("channel reminders are still stored after uninstall")
	}
	// tokens_revoked may come after: nothing left to do, no error
	w = e.signed(t, "/slack/events", "application/json", `{"type":"event_callback","team_id":"T1","event":{"type":"tokens_revoked","tokens":{"bot":["B1"]}}}`)
	if w.Code != http.StatusOK {
		t.Errorf("tokens_revoked answered %d", w.Code)
	}
}

// ---------- OAuth ----------

func TestOAuthInstall(t *testing.T) {
	e := newEnv(t)
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/slack/install", nil))
	if w.Code != http.StatusFound {
		t.Fatalf("install answered %d", w.Code)
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	if loc.Host != "slack.com" || loc.Path != "/oauth/v2/authorize" {
		t.Fatalf("install redirects to %s", loc)
	}
	q := loc.Query()
	if q.Get("scope") != "commands,chat:write,users:read" || q.Get("client_id") != "cid" || q.Get("redirect_uri") != "https://slack.example/slack/oauth_redirect" {
		t.Errorf("authorize query %v", q)
	}
	state := q.Get("state")
	cookie := w.Result().Cookies()[0]
	if cookie.Value != state || !cookie.HttpOnly || !cookie.Secure {
		t.Errorf("state cookie %+v", cookie)
	}

	// a forged state is refused, and nothing is exchanged
	req := httptest.NewRequest(http.MethodGet, "/slack/oauth_redirect?code=good-code&state=forged", nil)
	req.AddCookie(&http.Cookie{Name: "ms_slack_state", Value: "forged"})
	w = httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || e.sl.exchanged != "" {
		t.Errorf("forged state: %d, exchanged %q", w.Code, e.sl.exchanged)
	}

	req = httptest.NewRequest(http.MethodGet, "/slack/oauth_redirect?code=good-code&state="+url.QueryEscape(state), nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("redirect answered %d: %s", w.Code, w.Body.String())
	}
	must(t, w.Body.String(), "installed in Test Workspace", "app_redirect?app=A1&amp;team=T1")
	team, ok, err := e.db.Team("T1")
	if err != nil || !ok || team.Token != "xoxb-T1-secret" || team.InstalledBy != "U1" {
		t.Fatalf("team %+v %v %v", team, ok, err)
	}
	wait()
	must(t, e.sl.lastPost().Text, "MuslimSalat is installed")

	// the token is not stored in clear
	var raw string
	if err := e.db.RawToken("T1", &raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "xoxb") {
		t.Error("the bot token is stored unencrypted")
	}

	// cancelled on Slack's page
	w = httptest.NewRecorder()
	e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/slack/oauth_redirect?error=access_denied", nil))
	must(t, w.Body.String(), "Installation cancelled")
}

func TestPublicPages(t *testing.T) {
	e := newEnv(t)
	for path, want := range map[string]string{"/": "Add to Slack", "/privacy": "What the app keeps", "/terms": "Terms of use", "/support": "help@example.com"} {
		w := httptest.NewRecorder()
		e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
		must(t, w.Body.String(), want)
	}
}

// ---------- commands ----------

func TestPrayerTimesUsesTheLocalMosque(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	out := e.command(t, "U1", "C1", "/prayertimes", "London")
	must(t, out, "Prayer times in London, UK", "Regent's Park Mosque", "Jumuah", "Post in channel")
	for _, r := range e.api.Requests {
		if strings.Contains(r, "method=") || strings.Contains(r, "asr=") {
			t.Errorf("method or asr sent although nobody chose one: %s", r)
		}
	}
	// a date word after the place
	out = e.command(t, "U1", "C1", "/prayertimes", "London tomorrow")
	must(t, out, "Saturday 9 January 2027")
}

func TestCommandsWithoutPlaceUseTheSlackTimeZone(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	out := e.command(t, "U1", "C1", "/nextprayer", "")
	must(t, out, "Next prayer", "Jumuah", "from your Slack time zone")

	e.sl.tz = "UTC"
	out = e.command(t, "U2", "C1", "/nextprayer", "")
	must(t, out, "/salat place London")
}

func TestQiblaRamadanHijri(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	must(t, e.command(t, "U1", "C1", "/qibla", "Karachi"), "Qibla from Karachi", "qibla_compass/400/118.99.png")
	must(t, e.command(t, "U1", "C1", "/ramadan", "London"), "expected to begin on", "Monday 8 February 2027")
	e.now = time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	must(t, e.command(t, "U1", "C1", "/ramadan", "London"), "Day 3", "Imsak", "ends Suhoor", "Iftar")
	must(t, e.command(t, "U1", "C1", "/hijri", ""), "Ramadan 1448")
	must(t, e.command(t, "U1", "C1", "/prayertimes", "London"), "Iftar — Maghrib")
}

func TestQuranAndPaging(t *testing.T) {
	e := newQuranEnv(t)
	e.install(t)
	out := e.command(t, "U1", "C1", "/quran", "2:255")
	must(t, out, "Al-Baqarah 2:255", "[quran-simple 2:255]", "[en.sahih 2:255]", "q_next", "globalquran.com")
	out = e.command(t, "U1", "C1", "/quran", "2:255-257 ur.jalandhry")
	must(t, out, "[ur.jalandhry 2:257]")
	must(t, e.command(t, "U1", "C1", "/quran", "112"), "Al-Ikhlas 112:1-4")
	must(t, e.command(t, "U1", "C1", "/quran", ""), "Verse of the day")
	must(t, e.command(t, "U1", "C1", "/quran", "2:255 xx.nothing"), "don't know the translation")
	must(t, e.command(t, "U1", "C1", "/quran", "115:1"), "114 surahs")

	// ▶ moves on, across the end of a surah, in place of the message
	p := action("U1", "q_next", "1|7|7|en.sahih")
	p["container"] = map[string]any{"type": "message", "is_ephemeral": true}
	p["response_url"] = "https://hooks.slack.com/actions/x"
	e.interact(t, p)
	wait()
	rs := e.sl.resps()
	last := rs[len(rs)-1]
	if !last.ReplaceOriginal {
		t.Error("paging should replace the message")
	}
	must(t, dump(last), "Al-Baqarah 2:1", "[en.sahih 2:1]", "/quran 2:1 en.sahih")

	// the Arabic and the translation are blocks of their own (Slack lays a block out right to
	// left when it starts with Arabic)
	for _, b := range last.Blocks {
		if s := dump(b); strings.Contains(s, "[quran-simple") && strings.Contains(s, "[en.sahih") {
			t.Errorf("Arabic and translation share a block: %s", s)
		}
	}

	// a passage already posted in the channel has no "Post in channel" button after paging
	p["container"] = map[string]any{"type": "message", "is_ephemeral": false}
	e.interact(t, p)
	wait()
	rs = e.sl.resps()
	if s := dump(rs[len(rs)-1]); strings.Contains(s, "Post in channel") {
		t.Errorf("a shared passage got a share button: %s", s)
	}
}

func TestShareButtonPostsInChannel(t *testing.T) {
	e := newQuranEnv(t)
	e.install(t)
	share := func(channel string) {
		p := action("U1", "share", "/quran 1:1")
		p["container"] = map[string]string{"type": "message"}
		p["channel"] = map[string]string{"id": channel}
		p["response_url"] = "https://hooks.slack.com/actions/x"
		e.interact(t, p)
		wait()
	}
	// a channel the app is in: posted as the app, and the private answer removed
	share("C1")
	post := e.sl.lastPost()
	if post.Channel != "C1" || post.ResponseType != "" {
		t.Errorf("shared post %s", dump(post))
	}
	must(t, dump(post), "[en.sahih 1:1]", "Shared by \\u003c@U1\\u003e")
	rs := e.sl.resps()
	if len(rs) != 1 || !rs[0].DeleteOriginal {
		t.Fatalf("responses %s", dump(rs))
	}

	// a channel the app is not in: the response URL posts it, and the private answer is not deleted
	e.sl.postErr = map[string]string{"C2": "not_in_channel", "D9": "channel_not_found"}
	share("C2")
	rs = e.sl.resps()
	last := rs[len(rs)-1]
	if last.ResponseType != "in_channel" || last.DeleteOriginal {
		t.Errorf("fallback %s", dump(last))
	}

	// where Slack refuses that too, the private answer stays and the person is told why
	e.sl.shareErr = "channel_not_found"
	share("D9")
	rs = e.sl.resps()
	last = rs[len(rs)-1]
	if last.DeleteOriginal || last.ReplaceOriginal {
		t.Errorf("the private answer was removed: %s", dump(rs))
	}
	must(t, last.Text, "can't post in this conversation", "/invite @GlobalQuran")
}

// ---------- reminders for a person ----------

func TestSubscribeWithCommands(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	out := e.command(t, "U1", "D1", "/salat", "on") // no place yet: the place modal opens
	must(t, out, "Choose your place first")
	if len(e.sl.views) != 1 || e.sl.views[0]["callback_id"] != modalPlace {
		t.Fatalf("views %v", e.sl.views)
	}
	must(t, dump(e.sl.views[0]), `"initial_value":"London"`, "Suggested from your Slack time zone")

	out = e.command(t, "U1", "D1", "/salat", "place Manchester")
	must(t, out, "Manchester, UK", "Manchester Central Mosque", "Turn on reminders")
	out = e.command(t, "U1", "D1", "/salat", "on")
	must(t, out, "Reminders are on", "First one", "Jumuah")
	u, _ := e.db.User("T1", "U1")
	if !u.Subscribed || u.Prefs.Place != "Manchester" || u.Prefs.Method != "" || u.Prefs.Asr != "" {
		t.Fatalf("user %+v", u)
	}
	subs, _ := e.db.Subs()
	if len(subs) != 1 || !subs[0].IsUser || subs[0].Target != "U1" {
		t.Errorf("subs %+v", subs)
	}

	must(t, e.command(t, "U1", "D1", "/salat", "pause"), "paused until midnight")
	u, _ = e.db.User("T1", "U1")
	// midnight in Manchester (GMT in January) after 10:00 UTC on 8 January
	if !u.SnoozeUntil.Equal(time.Date(2027, 1, 9, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("snooze until %v", u.SnoozeUntil.UTC())
	}
	must(t, e.command(t, "U1", "D1", "/salat", "test"), "Sent you a sample")
	must(t, dump(e.sl.lastPost()), "Test:", "It's time for Jumuah", "Play the adhan")
	must(t, e.command(t, "U1", "D1", "/salat", "off"), "off")
	if u, _ := e.db.User("T1", "U1"); u.Subscribed {
		t.Error("still subscribed after /salat off")
	}
	must(t, e.command(t, "U1", "D1", "/salat", ""), "local mosque", "/salat channel")
	must(t, e.command(t, "U1", "D1", "/salat", "dance"), "don't know")
}

func TestPlaceModalSubmission(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	sub := func(place, method, asr string) *httptest.ResponseRecorder {
		values := map[string]any{
			"place":  map[string]any{"v": map[string]any{"type": "plain_text_input", "value": place}},
			"method": map[string]any{"v": map[string]any{"type": "static_select", "selected_option": map[string]string{"value": method}}},
			"asr":    map[string]any{"v": map[string]any{"type": "static_select", "selected_option": map[string]string{"value": asr}}},
		}
		return e.interact(t, map[string]any{"type": "view_submission", "team": map[string]string{"id": "T1"}, "user": map[string]string{"id": "U1"},
			"view": map[string]any{"callback_id": modalPlace, "state": map[string]any{"values": values}}})
	}
	w := sub("Atlantis", "auto", "auto")
	must(t, w.Body.String(), `"response_action":"errors"`, "could not find this place")
	w = sub("Sydney", "auto", "auto")
	if w.Body.Len() != 0 {
		t.Errorf("a good place should close the modal: %s", w.Body.String())
	}
	u, _ := e.db.User("T1", "U1")
	if u.Prefs.Place != "Sydney" || u.Prefs.Method != "" || u.Prefs.Asr != "" {
		t.Errorf("automatic must store no method or asr: %+v", u.Prefs)
	}
	sub("Sydney", "mwl", "hanafi")
	u, _ = e.db.User("T1", "U1")
	if u.Prefs.Method != "mwl" || u.Prefs.Asr != "hanafi" {
		t.Errorf("chosen method not stored: %+v", u.Prefs)
	}
	wait()
}

func TestHomeTab(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.signed(t, "/slack/events", "application/json", `{"type":"event_callback","team_id":"T1","event":{"type":"app_home_opened","user":"U1","tab":"home"}}`)
	wait()
	home := e.sl.home("U1")
	must(t, home, "Set your place", "your Slack time zone suggests *London*", "Reminders by direct message: off")

	u, _ := e.db.User("T1", "U1")
	u.Prefs.Place = "London"
	_ = e.db.SaveUser(u)
	e.interact(t, action("U1", "home_sub", "on"))
	wait()
	home = e.sl.home("U1")
	must(t, home, "Prayer times in London, UK", "Regent's Park Mosque", "Reminders by direct message: on", "Turn off")

	e.interact(t, action("U1", "home_prayers", "", "fajr", "maghrib"))
	wait()
	e.interact(t, map[string]any{"type": "block_actions", "team": map[string]string{"id": "T1"}, "user": map[string]string{"id": "U1"},
		"container": map[string]string{"type": "view"}, "actions": []any{map[string]any{"action_id": "home_pre", "selected_option": map[string]string{"value": "15"}}}})
	wait()
	e.interact(t, action("U1", "home_extras", "", "kahf"))
	wait()
	u, _ = e.db.User("T1", "U1")
	if u.Prefs.Prayers != store.BitFajr|store.BitMaghrib || u.Prefs.PreMinutes != 15 || !u.Prefs.Kahf || u.Prefs.Ramadan {
		t.Errorf("home choices not saved: %+v", u.Prefs)
	}
	must(t, e.sl.home("U1"), "At Fajr, Maghrib. Also 15 minutes before each.")
	e.interact(t, action("U1", "home_pause", ""))
	wait()
	must(t, e.sl.home("U1"), "Paused until", "Resume reminders")
	e.interact(t, action("U1", "home_resume", ""))
	wait()
	if u, _ := e.db.User("T1", "U1"); !u.SnoozeUntil.IsZero() {
		t.Error("resume did not clear the pause")
	}
	e.interact(t, map[string]any{"type": "block_actions", "team": map[string]string{"id": "T1"}, "user": map[string]string{"id": "U1"},
		"container": map[string]string{"type": "view"}, "actions": []any{map[string]any{"action_id": "home_lang", "selected_option": map[string]string{"value": "tr"}}}})
	wait()
	if u, _ := e.db.User("T1", "U1"); u.Prefs.Lang != "tr" {
		t.Errorf("language %q", u.Prefs.Lang)
	}
	// the place button opens the modal at once (the trigger lasts 3 seconds)
	e.interact(t, action("U1", "home_place", ""))
	if e.sl.nviews() != 1 {
		t.Error("the place modal did not open")
	}
}

// ---------- channel reminders and the daily verse ----------

func TestChannelReminders(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.command(t, "U1", "C9", "/salat", "channel")
	if len(e.sl.views) != 1 || e.sl.views[0]["callback_id"] != modalChannel || e.sl.views[0]["private_metadata"] != "C9" {
		t.Fatalf("channel modal %v", e.sl.views)
	}
	submit := func(channel string) *httptest.ResponseRecorder {
		values := map[string]any{
			"place":   map[string]any{"v": map[string]any{"type": "plain_text_input", "value": "London"}},
			"method":  map[string]any{"v": map[string]any{"type": "static_select", "selected_option": map[string]string{"value": "auto"}}},
			"asr":     map[string]any{"v": map[string]any{"type": "static_select", "selected_option": map[string]string{"value": "auto"}}},
			"prayers": map[string]any{"v": map[string]any{"type": "checkboxes", "selected_options": []map[string]string{{"value": "dhuhr"}, {"value": "asr"}}}},
			"pre":     map[string]any{"v": map[string]any{"type": "static_select", "selected_option": map[string]string{"value": "10"}}},
			"suhoor":  map[string]any{"v": map[string]any{"type": "static_select", "selected_option": map[string]string{"value": "30"}}},
			"extras":  map[string]any{"v": map[string]any{"type": "checkboxes", "selected_options": []map[string]string{{"value": "ramadan"}}}},
		}
		return e.interact(t, map[string]any{"type": "view_submission", "team": map[string]string{"id": "T1"}, "user": map[string]string{"id": "U1"},
			"view": map[string]any{"callback_id": modalChannel, "private_metadata": channel, "state": map[string]any{"values": values}}})
	}
	// the app is not in the channel: the form says how to fix it, and nothing is saved
	e.sl.postErr = map[string]string{"C8": "not_in_channel"}
	w := submit("C8")
	must(t, w.Body.String(), "/invite @MuslimSalat")
	if _, ok, _ := e.db.Channel("T1", "C8"); ok {
		t.Error("a channel the app cannot post in was saved")
	}
	w = submit("C9")
	if w.Body.Len() != 0 {
		t.Fatalf("submission: %s", w.Body.String())
	}
	c, ok, _ := e.db.Channel("T1", "C9")
	if !ok || c.Prefs.Prayers != store.BitDhuhr|store.BitAsr || c.Prefs.PreMinutes != 10 || !c.Prefs.Ramadan || c.CreatedBy != "U1" {
		t.Fatalf("channel %+v", c)
	}
	must(t, e.sl.lastPost().Text, "<@U1> turned on prayer reminders in this channel", "Dhuhr, Asr")
	out := e.command(t, "U1", "C9", "/salat", "channel off")
	must(t, out, "in_channel", "stopped the prayer reminders")
	if _, ok, _ := e.db.Channel("T1", "C9"); ok {
		t.Error("channel reminders not stopped")
	}
	must(t, e.command(t, "U1", "D1", "/salat", "channel"), "Run `/salat channel` in the channel")

	// the daily verse and the Quran are in the GlobalQuran app now
	must(t, e.command(t, "U1", "C9", "/salat", "verse 6"), "GlobalQuran", "/quran daily 7")
	must(t, e.command(t, "U1", "C9", "/quran", "2:255"), "GlobalQuran", "slack.globalquran.com")
	if vs, _ := e.db.Verses("T1"); len(vs) != 0 {
		t.Errorf("MuslimSalat saved a daily verse: %+v", vs)
	}
}

// ---------- reminder messages ----------

func TestReminderMessages(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	s := &Sender{App: e.a}
	loc, _ := time.LoadLocation("Europe/London")
	base := schedule.Event{TeamID: "T1", Target: "U1", IsUser: true, Place: "London, UK", Query: "london",
		Timetable: "Regent's Park Mosque", Location: loc, Prefs: store.DefaultPrefs()}
	at := time.Date(2027, 2, 10, 18, 0, 0, 0, loc)
	for _, c := range []struct {
		kind   schedule.Kind
		label  string
		prayer string
		want   []string
	}{
		{schedule.KindPrayer, "iftar", "maghrib", []string{"It's time for Iftar — Maghrib", "break the fast", "Ramadan 3", "Regent's Park Mosque", "adhan.mp3", "Pause for today"}},
		{schedule.KindPrayer, "jumuah", "dhuhr", []string{"Jumuah", "khutbah"}},
		{schedule.KindPrayer, "fajr", "fajr", []string{"adhan-fajr.mp3"}},
		{schedule.KindPrayer, "sunrise", "sunrise", []string{"Fajr time has ended"}},
		{schedule.KindPre, "asr", "asr", []string{"in 10 minutes"}},
		{schedule.KindSuhoor, "", "", []string{"Suhoor: 30 minutes left", "ends Suhoor"}},
		{schedule.KindKahf, "", "", []string{"Surah al-Kahf", "globalquran.com/en.sahih/18:1"}},
		{schedule.KindVerse, "", "", []string{"Verse of the day", "quran-simple"}},
	} {
		ev := base
		ev.Kind, ev.Label, ev.Prayer, ev.Time, ev.At, ev.RamadanDay, ev.Lead = c.kind, c.label, c.prayer, at, at, 3, 10
		if c.kind == schedule.KindSuhoor {
			ev.Lead = 30
			ev.Imsak = prayer.Clock{At: at, OK: true}
			ev.Fajr = prayer.Clock{At: at.Add(10 * time.Minute), OK: true}
		}
		m := s.Render(context.Background(), ev)
		if m == nil {
			t.Fatalf("%s: nothing rendered", c.kind)
		}
		must(t, m.Text+dump(m.Blocks), c.want...)
	}
	// a channel reminder has no "pause" button (it is for everyone)
	ev := base
	ev.IsUser, ev.Target, ev.Kind, ev.Label, ev.Prayer, ev.Time, ev.At = false, "C1", schedule.KindPrayer, "asr", "asr", at, at
	if strings.Contains(dump(s.Render(context.Background(), ev).Blocks), "dm_pause") {
		t.Error("channel reminder offers a personal pause")
	}
}

func TestSenderSortsSlackErrors(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	s := &Sender{App: e.a}
	loc, _ := time.LoadLocation("Europe/London")
	ev := schedule.Event{Kind: schedule.KindPrayer, TeamID: "T1", Target: "C1", Prayer: "asr", Label: "asr", Location: loc, Time: e.now, At: e.now}
	if err := s.Send(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if e.sl.lastPost().Channel != "C1" {
		t.Error("not posted to the target")
	}
	e.sl.postErr = map[string]string{"C2": "channel_not_found", "U9": "user_disabled"}
	for _, target := range []string{"C2", "U9"} {
		ev.Target = target
		if err := s.Send(context.Background(), ev); err == nil || !strings.Contains(err.Error(), schedule.ErrGone.Error()) {
			t.Errorf("%s: %v, want ErrGone", target, err)
		}
	}
	ev.TeamID = "T-unknown"
	if err := s.Send(context.Background(), ev); err != schedule.ErrTeamGone {
		t.Errorf("unknown workspace: %v", err)
	}
	_ = e.db.SaveTeam(store.Team{ID: "T2", Token: "xoxb-revoked"})
	ev.TeamID = "T2"
	if err := s.Send(context.Background(), ev); err == nil || !strings.Contains(err.Error(), schedule.ErrTeamGone.Error()) {
		t.Errorf("revoked token: %v", err)
	}
}

func TestCityFromTZ(t *testing.T) {
	for tz, want := range map[string]string{"Europe/London": "London", "America/New_York": "New York", "America/Argentina/Buenos_Aires": "Buenos Aires",
		"Asia/Calcutta": "Kolkata", "UTC": "", "Etc/GMT+5": "", "": ""} {
		if got := CityFromTZ(tz); got != want {
			t.Errorf("%q → %q, want %q", tz, got, want)
		}
	}
}

func TestSlowCommandAnswersThroughResponseURL(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.a.Times = slowTimes{e.a.Times, 2600 * time.Millisecond}
	out := e.command(t, "U1", "C1", "/nextprayer", "London")
	if out != "" {
		t.Errorf("a slow command should be acknowledged empty, got %q", out)
	}
	time.Sleep(800 * time.Millisecond)
	if rs := e.sl.resps(); len(rs) != 1 || !strings.Contains(dump(rs[0]), "Next prayer") {
		t.Errorf("late answer %s", dump(rs))
	}
}

type slowTimes struct {
	Times
	d time.Duration
}

func (s slowTimes) Window(ctx context.Context, k prayer.Key, from, to time.Time) (*prayer.Times, error) {
	time.Sleep(s.d)
	return s.Times.Window(ctx, k, from, to)
}

var _ = fmt.Sprint

// ---------- the GlobalQuran app ----------

func TestQuranAppCommands(t *testing.T) {
	e := newQuranEnv(t)
	e.install(t)
	must(t, e.command(t, "U1", "C1", "/quran", "help"), "GlobalQuran", "/quran daily 7", "/quran translation")
	must(t, e.command(t, "U1", "C1", "/prayertimes", ""), "Unknown command", "/quran help")

	// the translation is kept, and used from then on
	must(t, e.command(t, "U1", "C1", "/quran", "translations"), "`en.sahih`", "`ur.jalandhry`")
	must(t, e.command(t, "U1", "C1", "/quran", "translation xx.nothing"), "don't know the translation")
	must(t, e.command(t, "U1", "C1", "/quran", "translation ur.jalandhry"), "Fateh Muhammad Jalandhry")
	must(t, e.command(t, "U1", "C1", "/quran", "1:1"), "[ur.jalandhry 1:1]")

	// a daily verse in a channel, on the clock of the person who set it
	must(t, e.command(t, "U1", "C9", "/quran", "daily 6"), "Done", "/quran daily off")
	must(t, e.sl.lastPost().Text, "<@U1> set the verse of the day to be posted here every day at 06:00 (Europe/London)")
	vs, _ := e.db.Verses("T1")
	if len(vs) != 1 || vs[0].ChannelID != "C9" || vs[0].Hour != 6 || vs[0].Place != "tz:Europe/London" || vs[0].Translation != "ur.jalandhry" {
		t.Fatalf("verses %+v", vs)
	}
	must(t, e.command(t, "U1", "C9", "/quran", "daily 25"), "0 to 23")
	e.sl.postErr = map[string]string{"C8": "not_in_channel"}
	must(t, e.command(t, "U1", "C8", "/quran", "daily"), "/invite @GlobalQuran")
	if vs, _ := e.db.Verses("T1"); len(vs) != 1 {
		t.Errorf("a channel the app cannot post in was saved: %+v", vs)
	}

	// in a direct message it is the person's own, posted in their messages with the app
	must(t, e.command(t, "U1", "D1", "/quran", "daily"), "every day at 07:00")
	if v, ok := e.a.personalVerse(&who{team: store.Team{ID: "T1"}, user: store.User{UserID: "U1"}}); !ok || v.Hour != 7 {
		t.Errorf("personal verse %+v %v", v, ok)
	}
	must(t, e.command(t, "U1", "C9", "/quran", "daily off"), "in_channel", "stopped")
	must(t, e.command(t, "U1", "D1", "/quran", "daily off"), "Your daily verse has stopped")
	if vs, _ := e.db.Verses("T1"); len(vs) != 0 {
		t.Errorf("verses left %+v", vs)
	}
}

func TestQuranAppHomeTab(t *testing.T) {
	e := newQuranEnv(t)
	e.install(t)
	e.signed(t, "/slack/events", "application/json", `{"type":"event_callback","team_id":"T1","event":{"type":"app_home_opened","user":"U1","tab":"home"}}`)
	wait()
	home := e.sl.home("U1")
	must(t, home, "GlobalQuran", "Verse of the day", "[en.sahih", "qhome_tr", "Daily verse by direct message: off", "/quran daily 7")
	if strings.Contains(home, "Set your place") || strings.Contains(home, "prayer") {
		t.Errorf("the Quran app's Home tab shows prayer times: %s", home)
	}
	sel := func(id, v string) {
		e.interact(t, map[string]any{"type": "block_actions", "team": map[string]string{"id": "T1"}, "user": map[string]string{"id": "U1"},
			"container": map[string]string{"type": "view"}, "actions": []any{map[string]any{"action_id": id, "selected_option": map[string]string{"value": v}}}})
		wait()
	}
	e.interact(t, action("U1", "qhome_daily_on", ""))
	wait()
	must(t, e.sl.home("U1"), "Daily verse by direct message: on", "07:00 (Europe/London)")
	must(t, e.sl.lastPost().Text, "Your daily verse is on")
	sel("qhome_hour", "21")
	sel("qhome_tr", "tr.diyanet")
	vs, _ := e.db.Verses("T1")
	if len(vs) != 1 || vs[0].ChannelID != "U1" || vs[0].Hour != 21 || vs[0].Translation != "tr.diyanet" {
		t.Fatalf("personal verse %+v", vs)
	}
	if u, _ := e.db.User("T1", "U1"); u.Prefs.Translation != "tr.diyanet" {
		t.Errorf("translation %q", u.Prefs.Translation)
	}
	must(t, e.sl.home("U1"), "21:00", "[tr.diyanet")
	e.interact(t, action("U1", "qhome_daily_off", ""))
	wait()
	must(t, e.sl.home("U1"), "Daily verse by direct message: off")

	// a channel's daily verse is listed, and can be stopped from here
	_ = e.db.SaveVerse(store.Verse{TeamID: "T1", ChannelID: "C5", Hour: 8, Place: "tz:Asia/Karachi"})
	e.interact(t, action("U1", "qhome_verse_stop", "C5"))
	wait()
	if vs, _ := e.db.Verses("T1"); len(vs) != 0 {
		t.Errorf("channel verse not stopped: %+v", vs)
	}
}

func TestQuranAppInstallAndPages(t *testing.T) {
	e := newQuranEnv(t)
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/slack/install", nil))
	state := w.Result().Cookies()[0]
	if state.Name != "gq_slack_state" {
		t.Errorf("cookie %q", state.Name)
	}
	req := httptest.NewRequest(http.MethodGet, "/slack/oauth_redirect?code=good-code&state="+url.QueryEscape(state.Value), nil)
	req.AddCookie(state)
	w = httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	must(t, w.Body.String(), "GlobalQuran is installed")
	wait()
	must(t, e.sl.lastPost().Text, "GlobalQuran is installed")
	for path, want := range map[string]string{"/": "/quran 2:255", "/privacy": "GlobalQuran", "/terms": "GlobalQuran", "/support": "/quran daily"} {
		w := httptest.NewRecorder()
		e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
		must(t, w.Body.String(), want, "globalquran.com/img/icons/icon-192.png")
		if strings.Contains(w.Body.String(), "/salat") {
			t.Errorf("%s mentions /salat", path)
		}
	}
}
