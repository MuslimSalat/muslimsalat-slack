package prayer

import (
	"testing"
	"time"
)

// An answer as the live API gave it on 11 Dec 2026 (trimmed to two days).
const london = `{"title":"","query":"london","for":"monthly","method":5,"prayer_method_name":"Regent's Park Mosque (London Central Mosque)",
"qibla_direction":"118.99","latitude":"51.508129","longitude":"-0.128005","address":"London, UK","city":"London","state":"",
"country":"UK","country_code":"GB","status_valid":1,"prayer_method_id":"regents-park","timezone_name":"Europe/London","hijri":"1448-07-02",
"items":[{"date_for":"2026-12-11","fajr":"6:11 am","shurooq":"7:53 am","dhuhr":"11:59 am","asr":"1:37 pm","maghrib":"3:54 pm","isha":"5:31 pm","asr_hanafi":"2:07 pm","hijri_date":"1448-07-02","imsak":"6:11 am","iftar":"3:54 pm"},
{"date_for":"2027-3-15","fajr":"4:35 am","shurooq":"6:12 am","dhuhr":"12:14 pm","asr":"3:22 pm","maghrib":"6:08 pm","isha":"7:28 pm","asr_hanafi":"4:10 pm","hijri_date":"1448-10-07"}]}`

func TestParseLiveAnswer(t *testing.T) {
	tt, err := Parse([]byte(london), "london")
	if err != nil {
		t.Fatal(err)
	}
	if tt.Info.MethodName != "Regent's Park Mosque (London Central Mosque)" || tt.Info.Timezone != "Europe/London" || tt.Info.Qibla != 118.99 {
		t.Errorf("info %+v", tt.Info)
	}
	d := tt.Days[0]
	if d.Fajr.At.Format("2006-01-02 15:04 MST") != "2026-12-11 06:11 GMT" || d.Maghrib.At.Hour() != 15 || !d.Imsak.OK {
		t.Errorf("day %+v", d)
	}
	if d.Hijri != (Hijri{Day: 2, Month: 7, Year: 1448}) {
		t.Errorf("hijri %+v", d.Hijri)
	}
	if tt.Days[1].Date.Format("2006-01-02") != "2027-03-15" || tt.Days[1].Imsak.OK {
		t.Errorf("unpadded date or missing imsak: %+v", tt.Days[1])
	}
	if _, err := Parse([]byte(`{"status_valid":0,"items":[]}`), "x"); err == nil {
		t.Error("not found accepted")
	}
}

func TestParseClockEdges(t *testing.T) {
	day := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{"12:05 am": "00:05", "12:05 pm": "12:05", "18:05": "18:05", "1:00 PM": "13:00"} {
		if c := parseClock(in, day); !c.OK || c.At.Format("15:04") != want {
			t.Errorf("%q → %v", in, c.At)
		}
	}
	for _, bad := range []string{"", "25:00", "noon", "5"} {
		if parseClock(bad, day).OK {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestClean(t *testing.T) {
	if p, _ := CleanPlace("  51.50812345 , -0.1280049 "); p != "51.5081,-0.1280" {
		t.Errorf("coordinates %q", p)
	}
	if p, _ := CleanPlace("new   york"); p != "new york" {
		t.Errorf("spaces %q", p)
	}
	for _, bad := range []string{"", "91,0", "a/b", "x?y"} {
		if _, err := CleanPlace(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if a, _ := CleanAsr("local"); a != "" {
		t.Error("local Asr must send nothing")
	}
	if a, _ := CleanAsr("Shafi'i"); a != "shafi" {
		t.Error(a)
	}
	if m, _ := CleanMethod("local"); m != "" {
		t.Error("local method must send nothing")
	}
	if (Key{Place: "London"}).String() != (Key{Place: "london"}).String() {
		t.Error("place keys should ignore case")
	}
}

func TestQibla(t *testing.T) {
	if b := QiblaBearing(51.5081, -0.128); b < 118 || b > 120 {
		t.Errorf("London qibla %v", b)
	}
	if CompassPoint(119) != "ESE" || CompassPoint(359) != "N" {
		t.Error("compass points")
	}
	if km := KaabaDistanceKm(51.5081, -0.128); km < 4700 || km > 4850 {
		t.Errorf("distance %v", km)
	}
}
