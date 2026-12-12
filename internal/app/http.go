package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/MuslimSalat/muslimsalat-slack/internal/prayer"
	"github.com/MuslimSalat/muslimsalat-slack/internal/schedule"
	. "github.com/MuslimSalat/muslimsalat-slack/internal/slack"
	"github.com/MuslimSalat/muslimsalat-slack/internal/store"
)

// fastAnswer is how long a command may take before the app acknowledges it and answers through response_url
// instead (Slack waits 3 seconds).
const fastAnswer = 2300 * time.Millisecond

// verified reads the body and checks Slack's signature. It answers 401 and returns nil when the check fails.
func (a *App) verified(w http.ResponseWriter, r *http.Request) []byte {
	if a.SigningSecret == "" {
		http.Error(w, "not configured yet", http.StatusServiceUnavailable)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return nil
	}
	if err := Verify(a.SigningSecret, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), body, a.now()); err != nil {
		a.log().Warn("unsigned request refused", "path", r.URL.Path, "err", err)
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return nil
	}
	return body
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// message turns a Reply into a response body.
func (rep *Reply) message(shareable bool) Message {
	m := Message{Text: rep.Text, Blocks: rep.Blocks, ResponseType: "ephemeral"}
	if rep.InChannel {
		m.ResponseType = "in_channel"
	}
	if shareable && rep.Share != "" && !rep.InChannel {
		m.Blocks = append(append([]Block{}, m.Blocks...), Actions("share", Button("share", "Post in channel", rep.Share, "")))
	}
	if len(m.Blocks) == 0 {
		m.Blocks = nil
	}
	return m
}

func errorReply(err error) *Reply {
	return &Reply{Text: "⚠️ " + friendly(err)}
}

// ---------- slash commands ----------

// Command runs one slash command (also used by the "Post in channel" button and tests).
func (a *App) Command(ctx context.Context, w *who, command, text, triggerID string) (*Reply, error) {
	text = strings.TrimSpace(text)
	if a.isQuran() {
		if command == "/quran" {
			return a.quranCommand(ctx, w, text)
		}
		return nil, uerr("Unknown command %s. GlobalQuran answers `/quran`; `/quran help` lists what it does.", Escape(command))
	}
	switch command {
	case "/prayertimes", "/salah", "/prayer":
		return a.cmdPrayerTimes(ctx, w, text)
	case "/nextprayer":
		return a.cmdNextPrayer(ctx, w, text)
	case "/qibla":
		return a.cmdQibla(ctx, w, text)
	case "/ramadan":
		return a.cmdRamadan(ctx, w, text)
	case "/hijri":
		return a.cmdHijri(ctx, w, text)
	case "/quran":
		return nil, uerr("The Quran has its own Slack app, GlobalQuran: add it at https://slack.globalquran.com.")
	case "/salat":
		return a.cmdSalat(ctx, w, text, triggerID)
	}
	return nil, uerr("Unknown command %s.", Escape(command))
}

// ServeCommands handles POST /slack/commands.
func (a *App) ServeCommands(w http.ResponseWriter, r *http.Request) {
	body := a.verified(w, r)
	if body == nil {
		return
	}
	f, err := url.ParseQuery(string(body))
	if err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	command, text, responseURL := f.Get("command"), f.Get("text"), f.Get("response_url")
	team, user, channel, trigger := f.Get("team_id"), f.Get("user_id"), f.Get("channel_id"), f.Get("trigger_id")
	a.log().Info("command", "command", command, "team", team)

	ctx := context.WithoutCancel(r.Context())
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	done := make(chan *Reply, 1)
	go func() {
		defer cancel()
		defer func() {
			if p := recover(); p != nil {
				a.log().Error("command panicked", "command", command, "panic", fmt.Sprint(p))
				done <- &Reply{Text: "⚠️ Something went wrong on our side; please try again in a moment."}
			}
		}()
		who, err := a.load(ctx, team, user, channel)
		if err != nil {
			done <- errorReply(err)
			return
		}
		rep, err := a.Command(ctx, who, command, text, trigger)
		if err != nil {
			rep = errorReply(err)
		}
		done <- rep // nil: answered another way (a modal opened)
	}()
	select {
	case rep := <-done:
		if rep == nil {
			w.WriteHeader(http.StatusOK)
			return
		}
		writeJSON(w, rep.message(true))
	case <-time.After(fastAnswer):
		w.WriteHeader(http.StatusOK) // acknowledge now; the answer follows through response_url
		go func() {
			rep := <-done
			if rep == nil {
				return
			}
			if err := a.Slack.Respond(context.Background(), responseURL, rep.message(true)); err != nil {
				a.log().Warn("late answer", "err", err)
			}
		}()
	}
}

// ---------- interactivity: buttons, menus, modals ----------

type interaction struct {
	Type      string `json:"type"`
	TriggerID string `json:"trigger_id"`
	Team      struct {
		ID string `json:"id"`
	} `json:"team"`
	User struct {
		ID     string `json:"id"`
		TeamID string `json:"team_id"`
	} `json:"user"`
	Channel struct {
		ID string `json:"id"`
	} `json:"channel"`
	Container struct {
		Type        string `json:"type"` // message, view
		IsEphemeral bool   `json:"is_ephemeral"`
	} `json:"container"`
	ResponseURL string `json:"response_url"`
	Actions     []struct {
		ActionID        string                   `json:"action_id"`
		BlockID         string                   `json:"block_id"`
		Value           string                   `json:"value"`
		SelectedOption  *struct{ Value string }  `json:"selected_option"`
		SelectedOptions []struct{ Value string } `json:"selected_options"`
	} `json:"actions"`
	View struct {
		ID              string `json:"id"`
		CallbackID      string `json:"callback_id"`
		PrivateMetadata string `json:"private_metadata"`
		State           struct {
			Values map[string]map[string]struct {
				Type            string                   `json:"type"`
				Value           string                   `json:"value"`
				SelectedOption  *struct{ Value string }  `json:"selected_option"`
				SelectedOptions []struct{ Value string } `json:"selected_options"`
			} `json:"values"`
		} `json:"state"`
	} `json:"view"`
}

func (in *interaction) teamID() string {
	if in.Team.ID != "" {
		return in.Team.ID
	}
	return in.User.TeamID
}

// ServeInteractions handles POST /slack/interactions.
func (a *App) ServeInteractions(w http.ResponseWriter, r *http.Request) {
	body := a.verified(w, r)
	if body == nil {
		return
	}
	f, err := url.ParseQuery(string(body))
	if err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	var in interaction
	if err := json.Unmarshal([]byte(f.Get("payload")), &in); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 25*time.Second)
	switch in.Type {
	case "view_submission":
		defer cancel()
		resp := a.submit(ctx, &in)
		if resp == nil {
			w.WriteHeader(http.StatusOK)
			return
		}
		writeJSON(w, resp)
	case "block_actions":
		// buttons that open a modal must use the trigger within 3 seconds: do those before answering
		if len(in.Actions) > 0 && (in.Actions[0].ActionID == "home_place" || in.Actions[0].ActionID == "open_place") {
			defer cancel()
			if who, err := a.load(ctx, in.teamID(), in.User.ID, in.Channel.ID); err == nil {
				if err := a.openPlaceModal(ctx, who, in.TriggerID); err != nil {
					a.log().Warn("opening the place modal", "err", err)
				}
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		go func() {
			defer cancel()
			a.act(ctx, &in)
		}()
	default:
		cancel()
		w.WriteHeader(http.StatusOK)
	}
}

// act handles one block_actions payload after it was acknowledged.
func (a *App) act(ctx context.Context, in *interaction) {
	if len(in.Actions) == 0 {
		return
	}
	act := in.Actions[0]
	value := act.Value
	if act.SelectedOption != nil {
		value = act.SelectedOption.Value
	}
	var selected []string
	for _, o := range act.SelectedOptions {
		selected = append(selected, o.Value)
	}
	w, err := a.load(ctx, in.teamID(), in.User.ID, in.Channel.ID)
	if err != nil {
		a.log().Info("action from an unknown workspace", "err", err)
		return
	}
	if strings.HasPrefix(act.ActionID, "qhome_") && a.isQuran() {
		if err := a.quranHomeAction(ctx, w, act.ActionID, value); err != nil {
			_ = a.Slack.PostMessage(ctx, w.team.Token, Message{Channel: w.user.UserID, Text: "⚠️ " + friendly(err)})
		}
		a.publishHome(ctx, w)
		return
	}
	respond := func(rep *Reply, replace bool) {
		if in.ResponseURL == "" || rep == nil {
			return
		}
		m := rep.message(false)
		m.ReplaceOriginal = replace
		if err := a.Slack.Respond(ctx, in.ResponseURL, m); err != nil {
			a.log().Info("respond", "err", err)
		}
	}
	switch {
	case strings.HasPrefix(act.ActionID, "home_"):
		republish, err := a.homeAction(ctx, w, act.ActionID, value, selected)
		if err != nil {
			a.log().Info("home action", "action", act.ActionID, "err", err)
			if in.Container.Type == "message" {
				respond(errorReply(err), false)
			} else {
				// the Home tab has no reply area: show the error in the app's messages
				_ = a.Slack.PostMessage(ctx, w.team.Token, Message{Channel: w.user.UserID, Text: "⚠️ " + friendly(err)})
			}
		}
		if republish || err != nil {
			a.publishHome(ctx, w)
		}
	case act.ActionID == "q_prev" || act.ActionID == "q_next":
		rep, err := a.quranStep(ctx, value, act.ActionID == "q_next")
		if err != nil {
			respond(errorReply(err), false)
			return
		}
		// keep the "Post in channel" button, unless the passage was already posted in the channel
		m := rep.message(in.Container.IsEphemeral)
		m.ReplaceOriginal = true
		if err := a.Slack.Respond(ctx, in.ResponseURL, m); err != nil {
			a.log().Info("respond", "err", err)
		}
	case act.ActionID == "share":
		cmd, text, _ := strings.Cut(value, " ")
		rep, err := a.Command(ctx, w, cmd, text, "")
		if err != nil {
			respond(errorReply(err), false)
			return
		}
		m := rep.message(false)
		m.Blocks = append(m.Blocks, Context(fmt.Sprintf("Shared by <@%s> · `%s`", w.user.UserID, Escape(strings.TrimSpace(value)))))
		// Post as the app where it is a member, then remove the private answer. (Slack turns an in_channel
		// response to a private answer into a replacement of it, so response_url is only the fallback.)
		if in.Channel.ID != "" {
			pm := m
			pm.Channel, pm.ResponseType = in.Channel.ID, ""
			err := a.Slack.PostMessage(ctx, w.team.Token, pm)
			if err == nil {
				_ = a.Slack.Respond(ctx, in.ResponseURL, Message{DeleteOriginal: true})
				return
			}
			a.log().Info("share", "err", err)
		}
		m.ResponseType = "in_channel"
		if err := a.Slack.Respond(ctx, in.ResponseURL, m); err != nil {
			// keep the private answer, and say why it could not be shared
			a.log().Info("share by response_url", "err", err)
			_ = a.Slack.Respond(ctx, in.ResponseURL, Message{ResponseType: "ephemeral",
				Text: fmt.Sprintf("⚠️ I can't post in this conversation. In a channel, add me first with `/invite @%s`; a direct message between people does not allow apps to post.", a.Brand().Name)})
		}
	case act.ActionID == "dm_pause":
		if err := a.pauseToday(ctx, w); err != nil {
			respond(errorReply(err), false)
			return
		}
		respond(&Reply{Text: "⏸ Reminders are paused until midnight at your place. Resume them in the Home tab or with `/salat resume`."}, false)
		a.publishHome(ctx, w)
	case act.ActionID == "dm_subscribe":
		if w.user.Prefs.Place == "" {
			return
		}
		w.user.Subscribed = true
		if err := a.saveUser(w); err != nil {
			respond(errorReply(err), false)
			return
		}
		rep, err := a.subscribedReply(ctx, w)
		if err != nil {
			rep = errorReply(err)
		}
		respond(rep, true)
		a.publishHome(ctx, w)
	}
}

// field reads a modal input's value.
func (in *interaction) field(block string) (value string, selected []string) {
	for _, v := range in.View.State.Values[block] {
		if v.SelectedOption != nil {
			return v.SelectedOption.Value, nil
		}
		for _, o := range v.SelectedOptions {
			selected = append(selected, o.Value)
		}
		return v.Value, selected
	}
	return "", nil
}

func viewErrors(block, msg string) map[string]any {
	return map[string]any{"response_action": "errors", "errors": map[string]string{block: msg}}
}

// submit handles a modal's Save. It answers with field errors, or nil to close the modal.
func (a *App) submit(ctx context.Context, in *interaction) map[string]any {
	w, err := a.load(ctx, in.teamID(), in.User.ID, in.Channel.ID)
	if err != nil {
		return viewErrors("place", friendly(err))
	}
	place, _ := in.field("place")
	method, _ := in.field("method")
	asr, _ := in.field("asr")
	if method == "auto" {
		method = ""
	}
	if asr == "auto" {
		asr = ""
	}
	c, err := prayer.CleanPlace(place)
	if err != nil {
		return viewErrors("place", err.Error())
	}
	if method, err = prayer.CleanMethod(method); err != nil {
		return viewErrors("method", err.Error())
	}
	if asr, err = prayer.CleanAsr(asr); err != nil {
		return viewErrors("asr", err.Error())
	}
	// check the place now (2 seconds at most: Slack waits 3); an unknown place is shown on the field
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	t, err := a.Times.Window(cctx, prayer.Key{Place: c, Method: method, Asr: asr}, a.now(), a.now())
	cancel()
	var nf *prayer.PlaceNotFound
	if errors.As(err, &nf) {
		return viewErrors("place", "MuslimSalat could not find this place: try a larger city nearby, add the country, or give latitude,longitude.")
	}

	switch in.View.CallbackID {
	case modalPlace:
		w.user.Prefs.Place, w.user.Prefs.Method, w.user.Prefs.Asr = c, method, asr
		if err := a.saveUser(w); err != nil {
			return viewErrors("place", friendly(err))
		}
		go func() {
			bg, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			a.publishHome(bg, w)
			if t != nil {
				msg := fmt.Sprintf("📍 Your place is *%s* (%s). Times: *%s*.", Escape(t.Info.Name), t.Info.Timezone, Escape(t.Info.MethodName))
				if !w.user.Subscribed {
					_ = a.Slack.PostMessage(bg, w.team.Token, Message{Channel: w.user.UserID, Text: msg,
						Blocks: []Block{SectionWith(msg+"\nWant a message at each prayer?", Button("dm_subscribe", "Turn on reminders", "", "primary"))}})
				}
			}
		}()
		return nil
	case modalChannel:
		channel := in.View.PrivateMetadata
		if channel == "" {
			return viewErrors("place", "This form is out of date; run /salat channel again.")
		}
		ch := store.Channel{TeamID: w.team.ID, ChannelID: channel, CreatedBy: w.user.UserID, Prefs: store.DefaultPrefs()}
		if old, ok, _ := a.Store.Channel(w.team.ID, channel); ok {
			ch.Prefs = old.Prefs
		}
		ch.Prefs.Place, ch.Prefs.Method, ch.Prefs.Asr = c, method, asr
		_, sel := in.field("prayers")
		ch.Prefs.Prayers = 0
		for _, s := range sel {
			ch.Prefs.Prayers |= store.PrayerBit(s)
		}
		if ch.Prefs.Prayers == 0 {
			return viewErrors("prayers", "Choose at least one prayer.")
		}
		pre, _ := in.field("pre")
		n, _ := strconv.Atoi(pre)
		ch.Prefs.PreMinutes = clampChoice(n, preChoices)
		suh, _ := in.field("suhoor")
		n, _ = strconv.Atoi(suh)
		ch.Prefs.Suhoor = clampChoice(n, suhoorChoices)
		_, ex := in.field("extras")
		ch.Prefs.Ramadan, ch.Prefs.Kahf = false, false
		for _, s := range ex {
			ch.Prefs.Ramadan = ch.Prefs.Ramadan || s == "ramadan"
			ch.Prefs.Kahf = ch.Prefs.Kahf || s == "kahf"
		}
		ch.Prefs.Lang, ch.Prefs.Clock24, ch.Prefs.HijriAdjust = w.user.Prefs.Lang, w.user.Prefs.Clock24, w.user.Prefs.HijriAdjust
		// the app must be able to post there: say so on the form instead of failing silently later
		name, by := c, method
		if t != nil {
			name, by = t.Info.Name, t.Info.MethodName
		}
		note := fmt.Sprintf("🔔 <@%s> turned on prayer reminders in this channel: %s in *%s*. Times: %s. Stop with `/salat channel off`.",
			w.user.UserID, prayersText(w.lang, ch.Prefs.Prayers), Escape(name), Escape(by))
		if err := a.Slack.PostMessage(ctx, w.team.Token, Message{Channel: channel, Text: note}); err != nil {
			return viewErrors("place", friendly(a.notInChannel(err)))
		}
		if err := a.Store.SaveChannel(ch); err != nil {
			return viewErrors("place", friendly(err))
		}
		a.changed()
		go func() {
			bg, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			a.publishHome(bg, w)
		}()
		return nil
	}
	return nil
}

// ---------- events ----------

type eventEnvelope struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	TeamID    string `json:"team_id"`
	Event     struct {
		Type   string `json:"type"`
		User   string `json:"user"`
		Tab    string `json:"tab"`
		Tokens struct {
			Bot []string `json:"bot"`
		} `json:"tokens"`
	} `json:"event"`
}

// ServeEvents handles POST /slack/events: the URL check, App Home opened, and uninstalls.
func (a *App) ServeEvents(w http.ResponseWriter, r *http.Request) {
	body := a.verified(w, r)
	if body == nil {
		return
	}
	var env eventEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		http.Error(w, "bad event", http.StatusBadRequest)
		return
	}
	if env.Type == "url_verification" {
		writeJSON(w, map[string]string{"challenge": env.Challenge})
		return
	}
	w.WriteHeader(http.StatusOK)
	if env.Type != "event_callback" {
		return
	}
	switch env.Event.Type {
	case "app_uninstalled":
		a.forgetTeam(env.TeamID, "uninstalled")
	case "tokens_revoked":
		if len(env.Event.Tokens.Bot) > 0 {
			a.forgetTeam(env.TeamID, "bot token revoked")
		}
	case "app_home_opened":
		if env.Event.Tab != "home" || env.Event.User == "" {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			who, err := a.load(ctx, env.TeamID, env.Event.User, "")
			if err != nil {
				return
			}
			a.publishHome(ctx, who)
		}()
	}
}

// forgetTeam deletes everything stored for a workspace. Slack may send app_uninstalled and tokens_revoked in
// either order; the second finds nothing left.
func (a *App) forgetTeam(team, why string) {
	if err := a.Store.DeleteTeam(team); err != nil {
		a.log().Error("forgetting a workspace", "team", team, "err", err)
		return
	}
	a.changed()
	a.log().Info("workspace forgotten", "team", team, "why", why)
}

// ---------- OAuth v2 install ----------

const stateTTL = 10 * time.Minute

func (a *App) redirectURI() string { return a.BaseURL + "/slack/oauth_redirect" }

// AuthorizeURL is where "Add to Slack" goes, with a signed state.
func (a *App) AuthorizeURL(state string) string {
	v := url.Values{"client_id": {a.ClientID}, "scope": {strings.Join(BotScopes, ",")}, "redirect_uri": {a.redirectURI()}, "state": {state}}
	return "https://slack.com/oauth/v2/authorize?" + v.Encode()
}

func (a *App) newState() string {
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	payload := base64.RawURLEncoding.EncodeToString(nonce) + "." + strconv.FormatInt(a.now().Unix(), 10)
	m := hmac.New(sha256.New, a.StateKey)
	m.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (a *App) checkState(state string) bool {
	p := strings.Split(state, ".")
	if len(p) != 3 {
		return false
	}
	m := hmac.New(sha256.New, a.StateKey)
	m.Write([]byte(p[0] + "." + p[1]))
	want := base64.RawURLEncoding.EncodeToString(m.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(p[2])) {
		return false
	}
	ts, err := strconv.ParseInt(p[1], 10, 64)
	return err == nil && a.now().Sub(time.Unix(ts, 0)) < stateTTL
}

// ServeInstall handles GET /slack/install: the direct install URL. It answers 302 to Slack's authorize page.
func (a *App) ServeInstall(w http.ResponseWriter, r *http.Request) {
	if a.ClientID == "" {
		a.page(w, http.StatusServiceUnavailable, "failed", map[string]string{"Reason": a.Brand().Name + " for Slack opens very soon. Please try again in a little while."})
		return
	}
	state := a.newState()
	http.SetCookie(w, &http.Cookie{Name: a.Brand().Cookie, Value: state, Path: "/slack", MaxAge: int(stateTTL.Seconds()),
		HttpOnly: true, Secure: strings.HasPrefix(a.BaseURL, "https://"), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, a.AuthorizeURL(state), http.StatusFound)
}

// ServeOAuthRedirect handles GET /slack/oauth_redirect: Slack sends the person back here with a code.
func (a *App) ServeOAuthRedirect(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		a.page(w, http.StatusOK, "cancelled", nil)
		return
	}
	state := q.Get("state")
	c, err := r.Cookie(a.Brand().Cookie)
	if state == "" || err != nil || c.Value != state || !a.checkState(state) {
		a.page(w, http.StatusBadRequest, "failed", map[string]string{"Reason": "The install link expired or was opened in another browser. Please start again."})
		return
	}
	http.SetCookie(w, &http.Cookie{Name: a.Brand().Cookie, Value: "", Path: "/slack", MaxAge: -1})
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	acc, err := a.Slack.Exchange(ctx, a.ClientID, a.ClientSecret, q.Get("code"), a.redirectURI())
	if err != nil || acc.AccessToken == "" || acc.Team.ID == "" {
		a.log().Warn("oauth exchange failed", "err", err)
		a.page(w, http.StatusBadGateway, "failed", map[string]string{"Reason": "Slack did not complete the install. Please try again."})
		return
	}
	t := store.Team{ID: acc.Team.ID, Name: acc.Team.Name, BotUserID: acc.BotUserID, AppID: acc.AppID, Token: acc.AccessToken,
		Scope: acc.Scope, InstalledBy: acc.AuthedUser.ID, InstalledAt: a.now()}
	if acc.Enterprise != nil {
		t.Enterprise = acc.Enterprise.ID
	}
	if err := a.Store.SaveTeam(t); err != nil {
		a.log().Error("saving an install", "err", err)
		a.page(w, http.StatusInternalServerError, "failed", map[string]string{"Reason": "The install could not be saved. Please try again."})
		return
	}
	a.changed()
	a.log().Info("installed", "team", t.ID)
	if a.AppID == "" {
		a.AppID = acc.AppID
	}
	// welcome the installer in the app's messages, with the next step
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if acc.AuthedUser.ID == "" {
			return
		}
		who, err := a.load(bg, t.ID, acc.AuthedUser.ID, "")
		if err != nil {
			return
		}
		welcome := Message{Text: "Assalamu alaikum! MuslimSalat is installed.",
			Blocks: []Block{
				Section("*Assalamu alaikum! MuslimSalat is installed.* 🕌\nIt follows your *local mosque's own timetable* wherever it knows one.\n" +
					"1. Set your place, then turn on reminders: you'll get a message here at each prayer time.\n" +
					"2. In a team or mosque channel, `/salat channel` posts reminders there for everyone.\n" +
					"3. `/prayertimes`, `/nextprayer`, `/qibla`, `/ramadan` and `/hijri` work anywhere."),
				Actions("welcome", Button("open_place", "Set my place", "", "primary")),
			}}
		if a.isQuran() {
			welcome = quranWelcome()
		}
		welcome.Channel = acc.AuthedUser.ID
		_ = a.Slack.PostMessage(bg, t.Token, welcome)
		a.publishHome(bg, who)
	}()
	a.page(w, http.StatusOK, "installed", map[string]string{"Team": t.Name, "Open": fmt.Sprintf("https://slack.com/app_redirect?app=%s&team=%s", url.QueryEscape(acc.AppID), url.QueryEscape(t.ID))})
}

// Health is the /health answer.
func (a *App) Health(leader bool, pending int) (map[string]any, error) {
	if err := a.Store.Ping(); err != nil {
		return nil, err
	}
	st, _ := a.Store.Stats()
	return map[string]any{"ok": true, "app": a.Brand().Name, "version": a.Version, "reminders_here": leader, "pending": pending, "teams": st["teams"]}, nil
}

var _ schedule.Sender = (*Sender)(nil)
