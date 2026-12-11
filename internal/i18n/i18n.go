// Package i18n holds the app's languages: the 39 languages of muslimsalat.com, with the website's own reviewed
// words for prayers, dates and Ramadan (locales/*.txt, copied by tools/locales.py), and the app's own sentences
// (app.txt, English). A sentence a language lacks is shown in English.
package i18n

import (
	"bufio"
	"embed"
	"fmt"
	"strconv"
	"strings"
	"time"
)

//go:embed locales/*.txt app.txt
var files embed.FS

// Lang is one language.
type Lang struct {
	Code    string
	Name    string // in its own script
	English string
	RTL     bool
	H24     bool
	msgs    map[string]string
}

var byCode = map[string]*Lang{}
var english *Lang

func init() {
	app := parse("app.txt")
	for _, l := range langs {
		l.msgs = parse("locales/" + l.Code + ".txt")
		byCode[l.Code] = l
	}
	english = byCode["en"]
	for k, v := range app {
		if _, ok := english.msgs[k]; !ok {
			english.msgs[k] = v
		}
	}
}

func parse(name string) map[string]string {
	out := map[string]string{}
	f, err := files.Open(name)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			out[strings.TrimSpace(k)] = strings.ReplaceAll(v, `\n`, "\n")
		}
	}
	return out
}

// All returns every language, English first.
func All() []*Lang { return langs }

// Get returns a language by code; unknown codes give English.
func Get(code string) *Lang {
	if l, ok := byCode[code]; ok {
		return l
	}
	return english
}

// Known says whether a code is one of the languages.
func Known(code string) bool { _, ok := byCode[code]; return ok }

// FromSlack picks the language for a Slack locale ("en-US", "es-LA", "pt-BR", "zh-CN"...).
func FromSlack(locale string) string {
	base, _, _ := strings.Cut(strings.ToLower(strings.ReplaceAll(locale, "_", "-")), "-")
	if Known(base) {
		return base
	}
	return "en"
}

// T is a key's text with {0}, {1}… filled in.
func (l *Lang) T(key string, args ...any) string {
	s, ok := l.msgs[key]
	if !ok {
		if s, ok = english.msgs[key]; !ok {
			s = key
		}
	}
	if len(args) == 0 {
		return s
	}
	pairs := make([]string, 0, 2*len(args))
	for i, a := range args {
		pairs = append(pairs, "{"+strconv.Itoa(i)+"}", fmt.Sprint(a))
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// Prayer names a prayer ("fajr", "jumuah", "iftar"...).
func (l *Lang) Prayer(name string) string { return l.T("prayer." + name) }

// Time writes a time as the language reads it: "5:50 am", or "17:50" on a 24 hour clock.
func (l *Lang) Time(t time.Time, h24 bool) string {
	if h24 || l.H24 {
		return t.Format("15:04")
	}
	if t.Hour() < 12 {
		return l.T("time.am", t.Format("3:04"))
	}
	return l.T("time.pm", t.Format("3:04"))
}

// LongDate is "Friday 11 December 2026".
func (l *Lang) LongDate(t time.Time) string {
	return l.T("date.long", l.T("weekday."+strconv.Itoa(int(t.Weekday()))), t.Day(), l.T("month."+strconv.Itoa(int(t.Month()))), t.Year())
}

// Date is "11 December 2026".
func (l *Lang) Date(t time.Time) string {
	return l.T("date.full", t.Day(), l.T("month."+strconv.Itoa(int(t.Month()))), t.Year())
}

// Hijri is "2 Rajab 1448".
func (l *Lang) Hijri(day, month, year int) string {
	if month < 1 || month > 12 {
		return ""
	}
	return l.T("date.hijri", day, l.T("hijri."+strconv.Itoa(month)), year)
}
