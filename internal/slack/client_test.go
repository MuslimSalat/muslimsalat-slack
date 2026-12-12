package slack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// Slack's response URL answers 200 even when it refuses a message; the refusal is in the body.
func TestRespondReadsTheRefusal(t *testing.T) {
	for body, wantCode := range map[string]string{
		`{"ok":true}`: "",
		`ok`:          "",
		`{"ok":false,"error":"channel_not_found"}`: "channel_not_found",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }))
		c := NewClient("test")
		err := c.Respond(context.Background(), srv.URL+"/hook", Message{Text: "hi"})
		srv.Close()
		if Code(err) != wantCode || (wantCode == "" && err != nil) {
			t.Errorf("%s: err %v, want code %q", body, err, wantCode)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("expired_url"))
	}))
	defer srv.Close()
	if err := NewClient("test").Respond(context.Background(), srv.URL, Message{}); Code(err) != "expired_url" {
		t.Errorf("404: %v", err)
	}
	if err := NewClient("test").Respond(context.Background(), "https://example.com/x", Message{}); err == nil {
		t.Error("a non-Slack URL was accepted")
	}
}

func TestVerify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte("token=x&command=/quran")
	ts := strconv.FormatInt(now.Unix(), 10)
	sig := SignHeader("secret", ts, body)
	if err := Verify("secret", ts, sig, body, now); err != nil {
		t.Fatal(err)
	}
	if Verify("other", ts, sig, body, now) == nil || Verify("secret", ts, sig, body, now.Add(6*time.Minute)) == nil {
		t.Error("a bad signature or an old request was accepted")
	}
}
