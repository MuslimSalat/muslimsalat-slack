// Package prayer reads prayer times from the MuslimSalat v5 API (apps/SPEC.md section 2) and keeps them cached.
//
// The rule that matters most: with no method and no Asr, the API answers with the place's own convention,
// which is the local mosque's timetable where one is known. So a Key carries a method or an Asr only when a
// server admin chose one, and every answer names whose timetable it is (MethodName).
package prayer

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// flex reads a JSON value that may be a string, a number or null.
type flex string

func (f *flex) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	switch {
	case s == "null":
		*f = ""
	case strings.HasPrefix(s, `"`):
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*f = flex(v)
	default:
		*f = flex(s)
	}
	return nil
}

type rawItem struct {
	DateFor   flex `json:"date_for"`
	Fajr      flex `json:"fajr"`
	Shurooq   flex `json:"shurooq"`
	Dhuhr     flex `json:"dhuhr"`
	Asr       flex `json:"asr"`
	Maghrib   flex `json:"maghrib"`
	Isha      flex `json:"isha"`
	AsrHanafi flex `json:"asr_hanafi"`
	HijriDate flex `json:"hijri_date"`
	Imsak     flex `json:"imsak"`
	Iftar     flex `json:"iftar"`
}

type rawResponse struct {
	Address        flex      `json:"address"`
	City           flex      `json:"city"`
	State          flex      `json:"state"`
	Country        flex      `json:"country"`
	CountryCode    flex      `json:"country_code"`
	Latitude       flex      `json:"latitude"`
	Longitude      flex      `json:"longitude"`
	QiblaDirection flex      `json:"qibla_direction"`
	MethodID       flex      `json:"prayer_method_id"`
	MethodName     flex      `json:"prayer_method_name"`
	Timezone       flex      `json:"timezone_name"`
	StatusValid    flex      `json:"status_valid"`
	Items          []rawItem `json:"items"`
}

// Clock is one prayer time: the API's own text and the instant at the place.
type Clock struct {
	At time.Time
	OK bool
}

// Day is one row of a timetable. Date is midnight at the place.
type Day struct {
	Date      time.Time
	Hijri     Hijri
	Fajr      Clock
	Sunrise   Clock
	Dhuhr     Clock
	Asr       Clock
	Maghrib   Clock
	Isha      Clock
	AsrHanafi Clock
	Imsak     Clock
	Iftar     Clock
}

// Prayer names, in the order of the day.
const (
	Fajr    = "fajr"
	Sunrise = "sunrise"
	Dhuhr   = "dhuhr"
	Asr     = "asr"
	Maghrib = "maghrib"
	Isha    = "isha"
)

// Order is the six times of a day.
var Order = []string{Fajr, Sunrise, Dhuhr, Asr, Maghrib, Isha}

// Get returns one of the six times by name.
func (d Day) Get(name string) Clock {
	switch name {
	case Fajr:
		return d.Fajr
	case Sunrise:
		return d.Sunrise
	case Dhuhr:
		return d.Dhuhr
	case Asr:
		return d.Asr
	case Maghrib:
		return d.Maghrib
	case Isha:
		return d.Isha
	}
	return Clock{}
}

// Info is what an answer says about the place and its timetable.
type Info struct {
	Name        string // "London, UK"
	City        string
	Country     string
	CountryCode string
	Latitude    float64
	Longitude   float64
	Timezone    string
	Qibla       float64
	MethodID    string
	MethodName  string // whose timetable: always shown
}

// Times is one parsed answer.
type Times struct {
	Info Info
	Loc  *time.Location
	Days []Day
}

// PlaceNotFound is returned when the API cannot find the place (it answers 200 with status_valid 0).
type PlaceNotFound struct{ Place string }

func (e *PlaceNotFound) Error() string {
	return fmt.Sprintf("MuslimSalat could not find %q: try a larger city nearby, add the country, or give latitude,longitude", e.Place)
}

// Parse turns the API's JSON into Times.
func Parse(body []byte, place string) (*Times, error) {
	var r rawResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("the MuslimSalat API sent something unreadable")
	}
	if string(r.StatusValid) != "1" || len(r.Items) == 0 {
		return nil, &PlaceNotFound{Place: place}
	}
	if r.Timezone == "" {
		return nil, fmt.Errorf("the MuslimSalat API did not give a time zone for %q", place)
	}
	loc, err := time.LoadLocation(string(r.Timezone))
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q for %q", r.Timezone, place)
	}
	lat, _ := strconv.ParseFloat(string(r.Latitude), 64)
	lng, _ := strconv.ParseFloat(string(r.Longitude), 64)
	qibla, _ := strconv.ParseFloat(string(r.QiblaDirection), 64)
	if qibla == 0 {
		qibla = QiblaBearing(lat, lng)
	}
	name := strings.TrimSpace(string(r.Address))
	if name == "" {
		name = joinPlace(string(r.City), string(r.State), string(r.Country))
	}
	if name == "" {
		name = fmt.Sprintf("%.4f, %.4f", lat, lng)
	}
	t := &Times{Loc: loc, Info: Info{
		Name: name, City: string(r.City), Country: string(r.Country), CountryCode: string(r.CountryCode),
		Latitude: lat, Longitude: lng, Timezone: loc.String(), Qibla: qibla,
		MethodID: string(r.MethodID), MethodName: string(r.MethodName),
	}}
	if t.Info.MethodName == "" {
		t.Info.MethodName = t.Info.MethodID
	}
	for _, it := range r.Items {
		d, err := ParseDate(string(it.DateFor))
		if err != nil {
			continue
		}
		day := Day{Date: time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc), Hijri: ParseHijri(string(it.HijriDate))}
		mk := func(f flex) Clock { return parseClock(string(f), day.Date) }
		day.Fajr, day.Sunrise, day.Dhuhr, day.Asr = mk(it.Fajr), mk(it.Shurooq), mk(it.Dhuhr), mk(it.Asr)
		day.Maghrib, day.Isha, day.AsrHanafi = mk(it.Maghrib), mk(it.Isha), mk(it.AsrHanafi)
		day.Imsak, day.Iftar = mk(it.Imsak), mk(it.Iftar)
		t.Days = append(t.Days, day)
	}
	if len(t.Days) == 0 {
		return nil, fmt.Errorf("the MuslimSalat API sent no usable days")
	}
	return t, nil
}

func joinPlace(parts ...string) string {
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && (len(out) == 0 || out[len(out)-1] != p) {
			out = append(out, p)
		}
	}
	return strings.Join(out, ", ")
}

// parseClock reads "6:05 am" or "18:05" as a wall-clock time on a date at the place. time.Date applies the
// zone's rules for that date, so DST is handled by the zone database. Empty (no night at the place) is not OK.
func parseClock(s string, date time.Time) Clock {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return Clock{}
	}
	pm, am := strings.HasSuffix(s, "pm"), strings.HasSuffix(s, "am")
	core := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(s, "pm"), "am"))
	parts := strings.Split(core, ":")
	if len(parts) != 2 {
		return Clock{}
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || m < 0 || m > 59 || h < 0 || h > 23 {
		return Clock{}
	}
	if pm && h < 12 {
		h += 12
	}
	if am && h == 12 {
		h = 0
	}
	return Clock{At: time.Date(date.Year(), date.Month(), date.Day(), h, m, 0, 0, date.Location()), OK: true}
}

var datePattern = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})$`)

// ParseDate reads YYYY-MM-DD (also unpadded, as the API writes it) as a UTC date.
func ParseDate(s string) (time.Time, error) {
	m := datePattern.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return time.Time{}, fmt.Errorf("bad date %q", s)
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != mo || t.Day() != d {
		return time.Time{}, fmt.Errorf("bad date %q", s)
	}
	return t, nil
}

// ---------- Hijri ----------

// Hijri is a date in the Hijri calendar as the API gives it.
type Hijri struct {
	Day, Month, Year int
}

// ParseHijri reads "1448-06-26". An unreadable value gives the zero Hijri (Month 0).
func ParseHijri(s string) Hijri {
	p := strings.Split(strings.TrimSpace(s), "-")
	if len(p) != 3 {
		return Hijri{}
	}
	y, e1 := strconv.Atoi(p[0])
	m, e2 := strconv.Atoi(p[1])
	d, e3 := strconv.Atoi(p[2])
	if e1 != nil || e2 != nil || e3 != nil || m < 1 || m > 12 || d < 1 || d > 30 {
		return Hijri{}
	}
	return Hijri{Day: d, Month: m, Year: y}
}

func (h Hijri) OK() bool        { return h.Month != 0 }
func (h Hijri) IsRamadan() bool { return h.Month == 9 }

// ---------- Qibla ----------

const (
	kaabaLat = 21.4225
	kaabaLng = 39.8262
	earthKm  = 6371.0088
)

// QiblaBearing is the great-circle bearing from the place to the Kaaba, degrees from true north.
func QiblaBearing(lat, lng float64) float64 {
	p1, p2 := rad(lat), rad(kaabaLat)
	dl := rad(kaabaLng - lng)
	y := math.Sin(dl) * math.Cos(p2)
	x := math.Cos(p1)*math.Sin(p2) - math.Sin(p1)*math.Cos(p2)*math.Cos(dl)
	b := math.Mod(deg(math.Atan2(y, x))+360, 360)
	return math.Round(b*100) / 100
}

// KaabaDistanceKm is the great-circle distance to the Kaaba.
func KaabaDistanceKm(lat, lng float64) float64 {
	p1, p2 := rad(lat), rad(kaabaLat)
	dp, dl := p2-p1, rad(kaabaLng-lng)
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * earthKm * math.Asin(math.Min(1, math.Sqrt(a)))
}

var compassPoints = [...]string{"N", "NNE", "NE", "ENE", "E", "ESE", "SE", "SSE", "S", "SSW", "SW", "WSW", "W", "WNW", "NW", "NNW"}

// CompassPoint names a bearing: 119 → "ESE".
func CompassPoint(bearing float64) string {
	i := int(math.Round(math.Mod(bearing, 360)/22.5)) % 16
	return compassPoints[i]
}

func rad(d float64) float64 { return d * math.Pi / 180 }
func deg(r float64) float64 { return r * 180 / math.Pi }
