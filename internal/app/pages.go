package app

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"time"
)

//go:embed pages/salat/*.html pages/quran/*.html
var pageFiles embed.FS

// pages are each app's own set of public pages.
var pages = map[Kind]*template.Template{
	KindSalat: template.Must(template.ParseFS(pageFiles, "pages/salat/*.html")),
	KindQuran: template.Must(template.ParseFS(pageFiles, "pages/quran/*.html")),
}

var titles = map[string]string{"privacy": "Privacy policy", "terms": "Terms of use", "support": "Support",
	"installed": "Installed", "cancelled": "Installation cancelled", "failed": "Install did not finish"}

// page writes one of the public pages. data adds page-specific values (Team, Open, Reason).
func (a *App) page(w http.ResponseWriter, status int, name string, data map[string]string) {
	b := a.Brand()
	d := map[string]any{
		"Base": a.BaseURL, "Install": a.BaseURL + "/slack/install", "Email": a.SupportEmail, "Repo": RepoURL,
		"Updated": "12 December 2026", "Year": time.Now().Year(), "Page": name,
	}
	d["Title"] = titles[name] + " · " + b.Name + " for Slack"
	if name == "index" {
		d["Title"] = "MuslimSalat for Slack: prayer times from your local mosque, reminders, Ramadan and the Qibla"
		if a.isQuran() {
			d["Title"] = "GlobalQuran for Slack: the Quran with 100+ translations and a verse of the day"
		}
	}
	for k, v := range data {
		d[k] = v
	}
	var buf bytes.Buffer
	set := pages[a.Kind]
	if set == nil {
		set = pages[KindSalat]
	}
	if err := set.ExecuteTemplate(&buf, name+".html", d); err != nil {
		a.log().Error("page", "name", name, "err", err)
		http.Error(w, "page error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https://muslimsalat.com https://globalquran.com https://platform.slack-edge.com data:; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	if name == "index" || name == "privacy" || name == "terms" || name == "support" {
		w.Header().Set("Cache-Control", "public, max-age=600")
	}
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// Page returns a handler for a public page.
func (a *App) Page(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { a.page(w, http.StatusOK, name, nil) }
}
