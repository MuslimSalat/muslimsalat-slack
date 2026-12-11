package prayer

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Key names one timetable: a place, and a method or Asr only when a server admin chose one.
// Many servers in one city share a Key, so they share one cached timetable.
type Key struct {
	Place  string
	Method string
	Asr    string
}

// String is the cache key. Place names are compared without case ("London" = "london").
func (k Key) String() string {
	return strings.ToLower(k.Place) + "|" + k.Method + "|" + k.Asr
}

func (k Key) Valid() bool { return k.Place != "" }

var latLngPattern = regexp.MustCompile(`^\s*(-?\d{1,3}(?:\.\d+)?)\s*,\s*(-?\d{1,3}(?:\.\d+)?)\s*$`)
var methodIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)

// CleanPlace validates a place name or "lat,lng". Coordinates are rounded to 4 decimals (SPEC section 2).
func CleanPlace(p string) (string, error) {
	p = strings.Join(strings.Fields(p), " ")
	if p == "" {
		return "", fmt.Errorf("no place given")
	}
	if m := latLngPattern.FindStringSubmatch(p); m != nil {
		lat, _ := strconv.ParseFloat(m[1], 64)
		lng, _ := strconv.ParseFloat(m[2], 64)
		if lat < -90 || lat > 90 || lng < -180 || lng > 180 {
			return "", fmt.Errorf("%q is not a valid latitude,longitude", p)
		}
		return fmt.Sprintf("%.4f,%.4f", lat, lng), nil
	}
	if len([]rune(p)) > 100 {
		return "", fmt.Errorf("the place name is too long")
	}
	for _, r := range p {
		if r < 32 || r == 127 || r == '/' || r == '?' || r == '#' {
			return "", fmt.Errorf("the place name has a character that cannot be used")
		}
	}
	return p, nil
}

// CleanAsr maps the words people use to the API's asr values. Empty stays empty, so the local mosque's Asr is used.
func CleanAsr(a string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "", "local", "mosque", "default":
		return "", nil
	case "standard", "shafi", "shafii", "shafi'i", "maliki", "hanbali":
		return "shafi", nil
	case "hanafi":
		return "hanafi", nil
	}
	return "", fmt.Errorf("asr must be standard or hanafi (leave it out to follow the local mosque)")
}

// CleanMethod checks a method id from /api/methods.json. Empty (and "local") means the local mosque.
func CleanMethod(m string) (string, error) {
	m = strings.ToLower(strings.TrimSpace(m))
	if m == "" || m == "local" {
		return "", nil
	}
	if !methodIDPattern.MatchString(m) {
		return "", fmt.Errorf("%q is not a method id", m)
	}
	return m, nil
}
