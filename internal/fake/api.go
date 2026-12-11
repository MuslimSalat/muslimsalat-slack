// Package fake is a stand-in for the MuslimSalat and Global Quran APIs in tests. It answers monthly.json the
// way the real API does (v3-compatible strings, unpadded dates), with fixed wall-clock times, so tests go
// through the real parser and cache.
package fake

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Place is a place the fake API knows.
type Place struct {
	Name     string
	Zone     string
	Lat, Lng float64
	Mosque   string // prayer_method_name when no method is sent
	// Times are wall-clock "HH:MM" for fajr, sunrise, dhuhr, asr, maghrib, isha.
	Times [6]string
	Imsak string // "" = same as Fajr
}

// Default times, the same every day (enough to test the scheduling arithmetic).
var Default = [6]string{"05:00", "06:30", "12:00", "15:00", "18:00", "19:30"}

// API answers like the MuslimSalat v5 API and records each request.
type API struct {
	Places map[string]Place // lower-case place → place
	// RamadanStart is the Gregorian date that is 1 Ramadan (its Hijri date); before it the month is Sha'ban.
	RamadanStart time.Time
	Fail         error

	mu       sync.Mutex
	Requests []string // path?query of every request
}

func New() *API {
	return &API{Places: map[string]Place{
		"london":     {Name: "London, UK", Zone: "Europe/London", Lat: 51.5081, Lng: -0.128, Mosque: "Regent's Park Mosque (London Central Mosque)", Times: Default, Imsak: "04:50"},
		"new york":   {Name: "New York, NY, US", Zone: "America/New_York", Lat: 40.71, Lng: -74.0, Mosque: "Islamic Society of North America", Times: Default},
		"sydney":     {Name: "Sydney, NSW, Australia", Zone: "Australia/Sydney", Lat: -33.87, Lng: 151.21, Mosque: "Lakemba Mosque", Times: Default},
		"auckland":   {Name: "Auckland, New Zealand", Zone: "Pacific/Auckland", Lat: -36.85, Lng: 174.76, Mosque: "Muslim World League", Times: Default},
		"karachi":    {Name: "Karachi, Pakistan", Zone: "Asia/Karachi", Lat: 24.86, Lng: 67.0, Mosque: "University of Islamic Sciences, Karachi", Times: Default},
		"honolulu":   {Name: "Honolulu, HI, US", Zone: "Pacific/Honolulu", Lat: 21.3, Lng: -157.85, Mosque: "Islamic Society of North America", Times: Default},
		"gapcity":    {Name: "Gap City, UK", Zone: "Europe/London", Lat: 51, Lng: 0, Mosque: "Test", Times: [6]string{"01:30", "06:30", "12:00", "15:00", "18:00", "19:30"}},
		"manchester": {Name: "Manchester, UK", Zone: "Europe/London", Lat: 53.48, Lng: -2.24, Mosque: "Manchester Central Mosque", Times: Default},
	}, RamadanStart: time.Date(2027, 2, 8, 0, 0, 0, 0, time.UTC)}
}

// Calls counts requests whose path contains s.
func (a *API) Calls(s string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, r := range a.Requests {
		if strings.Contains(r, s) {
			n++
		}
	}
	return n
}

// Hijri gives a simple Hijri date: day 1 of Ramadan (1448) on RamadanStart, 30-day months around it.
func (a *API) Hijri(d time.Time) (y, m, day int) {
	start := time.Date(a.RamadanStart.Year(), a.RamadanStart.Month(), a.RamadanStart.Day(), 0, 0, 0, 0, time.UTC)
	diff := int(time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).Sub(start).Hours() / 24)
	// month index counted from Ramadan 1448 (month 9)
	idx := 8 + floorDiv(diff, 30)
	y = 1448 + floorDiv(idx, 12)
	m = mod(idx, 12) + 1
	day = mod(diff, 30) + 1
	return
}

func floorDiv(a, b int) int {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}
func mod(a, b int) int { return ((a % b) + b) % b }

func clock12(hhmm string) string {
	var h, m int
	fmt.Sscanf(hhmm, "%d:%d", &h, &m)
	ap := "am"
	if h >= 12 {
		ap = "pm"
	}
	h12 := h % 12
	if h12 == 0 {
		h12 = 12
	}
	return fmt.Sprintf("%d:%02d %s", h12, m, ap)
}

func (a *API) Get(_ context.Context, path string, q url.Values) ([]byte, error) {
	a.mu.Lock()
	a.Requests = append(a.Requests, path+"?"+q.Encode())
	a.mu.Unlock()
	if a.Fail != nil {
		return nil, a.Fail
	}
	if path == "/api/methods.json" {
		return []byte(`[{"id":"mwl","name":"Muslim World League","verified":true},{"id":"isna","name":"ISNA","verified":true}]`), nil
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 2 {
		return nil, fmt.Errorf("fake: unknown path %s", path)
	}
	name, _ := url.PathUnescape(parts[0])
	p, ok := a.Places[strings.ToLower(name)]
	if !ok {
		return []byte(`{"status_valid":0,"status_error":{"invalid_query":"not found"},"items":[]}`), nil
	}
	loc, _ := time.LoadLocation(p.Zone)
	var dates []time.Time
	switch parts[1] {
	case "monthly.json":
		d, _ := time.Parse("2006-01-02", q.Get("date"))
		for x := d; x.Month() == d.Month(); x = x.AddDate(0, 0, 1) {
			dates = append(dates, x)
		}
	case "ramadan.json":
		for i := 0; i < 30; i++ {
			dates = append(dates, a.RamadanStart.AddDate(0, 0, i))
		}
	case "daily.json":
		n := time.Now().In(loc)
		dates = []time.Time{time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)}
	default:
		return nil, fmt.Errorf("fake: unknown period %s", parts[1])
	}
	method := p.Mosque
	if m := q.Get("method"); m != "" {
		method = "Method " + m
	}
	var items []map[string]string
	for _, d := range dates {
		y, m, day := a.Hijri(d)
		it := map[string]string{
			"date_for": fmt.Sprintf("%d-%d-%d", d.Year(), int(d.Month()), d.Day()),
			"fajr":     clock12(p.Times[0]), "shurooq": clock12(p.Times[1]), "dhuhr": clock12(p.Times[2]),
			"asr": clock12(p.Times[3]), "maghrib": clock12(p.Times[4]), "isha": clock12(p.Times[5]),
			"asr_hanafi": clock12("15:45"), "hijri_date": fmt.Sprintf("%d-%02d-%02d", y, m, day),
		}
		if q.Get("ramadan") == "1" || parts[1] == "ramadan.json" {
			imsak := p.Imsak
			if imsak == "" {
				imsak = p.Times[0]
			}
			it["imsak"], it["iftar"] = clock12(imsak), it["maghrib"]
		}
		items = append(items, it)
	}
	body := map[string]any{
		"query": name, "address": p.Name, "city": strings.Split(p.Name, ",")[0], "country": "X", "country_code": "XX",
		"latitude": fmt.Sprint(p.Lat), "longitude": fmt.Sprint(p.Lng), "qibla_direction": "118.99",
		"prayer_method_id": "local", "prayer_method_name": method, "timezone_name": p.Zone, "status_valid": 1, "items": items,
	}
	return json.Marshal(body)
}
