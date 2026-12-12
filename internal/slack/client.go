// Package slack is the small part of Slack's platform the app uses: Web API calls, request signing, OAuth v2
// and Block Kit. It has no dependencies beyond the standard library.
package slack

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client calls the Slack Web API.
type Client struct {
	Base      string // https://slack.com/api
	UserAgent string
	HTTP      *http.Client
}

func NewClient(ua string) *Client {
	return &Client{Base: "https://slack.com/api", UserAgent: ua, HTTP: &http.Client{Timeout: 15 * time.Second}}
}

// Error is a Web API answer with ok:false, or a 429.
type Error struct {
	Method     string
	Code       string // "channel_not_found", "invalid_auth", "ratelimited"...
	RetryAfter time.Duration
}

func (e *Error) Error() string { return "slack " + e.Method + ": " + e.Code }

// Code returns the Slack error code of err, or "".
func Code(err error) string {
	var se *Error
	if errors.As(err, &se) {
		return se.Code
	}
	return ""
}

// TeamGone says whether an error means the workspace's token no longer works.
func TeamGone(err error) bool {
	switch Code(err) {
	case "invalid_auth", "not_authed", "account_inactive", "token_revoked", "token_expired", "team_access_not_granted":
		return true
	}
	return false
}

// TargetGone says whether an error means one channel or person can no longer be posted to.
func TargetGone(err error) bool {
	switch Code(err) {
	case "channel_not_found", "not_in_channel", "is_archived", "user_not_found", "user_disabled", "cannot_dm_bot",
		"restricted_action", "restricted_action_read_only_channel", "restricted_action_non_threadable_channel",
		"ekm_access_denied", "messages_tab_disabled", "team_not_found":
		return true
	}
	return false
}

// Call posts a JSON body to a Web API method with a bot token and decodes the answer into out.
func (c *Client) Call(ctx context.Context, method, token string, body any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/"+method, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+token)
	return c.do(req, method, out)
}

// Form posts form values (for methods that take no JSON, such as users.info and oauth.v2.access).
func (c *Client) Form(ctx context.Context, method, token string, v url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/"+method, strings.NewReader(v.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return c.do(req, method, out)
}

func (c *Client) do(req *http.Request, method string, out any) error {
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("slack %s: %w", method, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		wait := 30 * time.Second
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
			wait = time.Duration(s) * time.Second
		}
		return &Error{Method: method, Code: "ratelimited", RetryAfter: wait}
	}
	if resp.StatusCode != http.StatusOK {
		return &Error{Method: method, Code: "http_" + strconv.Itoa(resp.StatusCode)}
	}
	var env struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("slack %s: unreadable answer", method)
	}
	if !env.OK {
		return &Error{Method: method, Code: env.Error}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// ---------- the methods the app uses ----------

// Message is a chat.postMessage body (also a response_url body).
type Message struct {
	Channel         string  `json:"channel,omitempty"`
	Text            string  `json:"text"` // the notification and fallback text
	Blocks          []Block `json:"blocks,omitempty"`
	UnfurlLinks     bool    `json:"unfurl_links"`
	UnfurlMedia     bool    `json:"unfurl_media"`
	ResponseType    string  `json:"response_type,omitempty"` // response_url: ephemeral or in_channel
	ReplaceOriginal bool    `json:"replace_original,omitempty"`
	DeleteOriginal  bool    `json:"delete_original,omitempty"`
}

// PostMessage posts in a channel, or (with a user ID as the channel) in the app's DM with that person.
func (c *Client) PostMessage(ctx context.Context, token string, m Message) error {
	return c.Call(ctx, "chat.postMessage", token, m, nil)
}

// PublishHome shows a person's App Home tab.
func (c *Client) PublishHome(ctx context.Context, token, userID string, blocks []Block) error {
	return c.Call(ctx, "views.publish", token, map[string]any{"user_id": userID, "view": map[string]any{"type": "home", "blocks": blocks}}, nil)
}

// OpenView opens a modal for a trigger (from a slash command or a button, valid for 3 seconds).
func (c *Client) OpenView(ctx context.Context, token, triggerID string, view map[string]any) error {
	return c.Call(ctx, "views.open", token, map[string]any{"trigger_id": triggerID, "view": view}, nil)
}

// UserInfo is the part of users.info the app reads: the time zone and locale, as hints.
type UserInfo struct {
	ID      string `json:"id"`
	TZ      string `json:"tz"`
	Locale  string `json:"locale"`
	Deleted bool   `json:"deleted"`
	IsBot   bool   `json:"is_bot"`
}

func (c *Client) UserInfo(ctx context.Context, token, userID string) (UserInfo, error) {
	var out struct {
		User UserInfo `json:"user"`
	}
	err := c.Form(ctx, "users.info", token, url.Values{"user": {userID}, "include_locale": {"true"}}, &out)
	return out.User, err
}

// OAuthAccess is the answer of oauth.v2.access.
type OAuthAccess struct {
	AppID       string `json:"app_id"`
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Scope       string `json:"scope"`
	BotUserID   string `json:"bot_user_id"`
	Team        struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"team"`
	Enterprise *struct {
		ID string `json:"id"`
	} `json:"enterprise"`
	IsEnterpriseInstall bool `json:"is_enterprise_install"`
	AuthedUser          struct {
		ID string `json:"id"`
	} `json:"authed_user"`
}

// Exchange trades an OAuth code for the workspace's bot token.
func (c *Client) Exchange(ctx context.Context, clientID, secret, code, redirect string) (OAuthAccess, error) {
	var out OAuthAccess
	v := url.Values{"client_id": {clientID}, "client_secret": {secret}, "code": {code}}
	if redirect != "" {
		v.Set("redirect_uri", redirect)
	}
	err := c.Form(ctx, "oauth.v2.access", "", v, &out)
	return out, err
}

// Respond posts to a response_url (from a slash command or a button; 5 uses within 30 minutes).
func (c *Client) Respond(ctx context.Context, responseURL string, m Message) error {
	if !strings.HasPrefix(responseURL, "https://hooks.slack.com/") && !strings.HasPrefix(responseURL, c.Base) &&
		!strings.HasPrefix(responseURL, "http://127.0.0.1") {
		return errors.New("not a Slack response URL")
	}
	b, _ := json.Marshal(m)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, responseURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	// Slack answers 200 even when it refuses the message: the refusal is in the body, {"ok":false,"error":"..."}
	var r struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &r) == nil && r.OK != nil && !*r.OK {
		return &Error{Method: "response_url", Code: r.Error}
	}
	if resp.StatusCode != http.StatusOK {
		code := strings.TrimSpace(string(body))
		if len(code) > 80 || strings.ContainsAny(code, "<{") {
			code = ""
		}
		if code != "" {
			return &Error{Method: "response_url", Code: code}
		}
		return fmt.Errorf("response_url answered %d", resp.StatusCode)
	}
	return nil
}

// ---------- request signing ----------

// MaxSkew is how old a signed request may be (Slack's advice: five minutes, against replays).
const MaxSkew = 5 * time.Minute

// Verify checks the X-Slack-Signature of a request body: v0=HMAC-SHA256(secret, "v0:{timestamp}:{body}").
func Verify(secret, timestamp, signature string, body []byte, now time.Time) error {
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("no request timestamp")
	}
	if math.Abs(now.Sub(time.Unix(ts, 0)).Seconds()) > MaxSkew.Seconds() {
		return errors.New("request timestamp too old")
	}
	if !strings.HasPrefix(signature, "v0=") {
		return errors.New("no request signature")
	}
	got, err := hex.DecodeString(strings.TrimPrefix(signature, "v0="))
	if err != nil {
		return errors.New("bad request signature")
	}
	if !hmac.Equal(got, Sign(secret, timestamp, body)) {
		return errors.New("request signature does not match")
	}
	return nil
}

// Sign computes the signature Slack sends (tests use it to sign requests).
func Sign(secret, timestamp string, body []byte) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("v0:" + timestamp + ":"))
	m.Write(body)
	return m.Sum(nil)
}

// SignHeader is Sign as the header value.
func SignHeader(secret, timestamp string, body []byte) string {
	return "v0=" + hex.EncodeToString(Sign(secret, timestamp, body))
}
