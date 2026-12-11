package quran

import (
	"testing"
	"time"
)

func surahs() []Surah {
	// the real ayah counts
	counts := []int{7, 286, 200, 176, 120, 165, 206, 75, 129, 109, 123, 111, 43, 52, 99, 128, 111, 110, 98, 135, 112, 78, 118, 64, 77, 227, 93, 88, 69, 60, 34, 30, 73, 54, 45, 83, 182, 88, 75, 85, 54, 53, 89, 59, 37, 35, 38, 29, 18, 45, 60, 49, 62, 55, 78, 96, 29, 22, 24, 13, 14, 11, 11, 18, 12, 12, 30, 52, 52, 44, 28, 28, 20, 56, 40, 31, 50, 40, 46, 42, 29, 19, 36, 25, 22, 17, 19, 26, 30, 20, 15, 21, 11, 8, 8, 19, 5, 8, 8, 11, 11, 8, 3, 9, 5, 4, 7, 3, 6, 3, 5, 4, 5, 6}
	var out []Surah
	start := 1
	for i, n := range counts {
		out = append(out, Surah{Number: i + 1, Ayahs: n, StartAyah: start})
		start += n
	}
	return out
}

func TestParseRef(t *testing.T) {
	s := surahs()
	if s[113].StartAyah+s[113].Ayahs-1 != 6236 {
		t.Fatal("ayah counts do not add up to 6236")
	}
	for in, want := range map[string]string{"2:255": "2:255", " 2 : 255 - 257 ": "2:255-257", "18.10": "18:10", "2 255": "2:255",
		"1:5-20": "1:5-7", "2:1-50": "2:1-10"} {
		r, err := ParseRef(in, s)
		if err != nil || r.String() != want {
			t.Errorf("%q → %v %v, want %s", in, r, err, want)
		}
	}
	for _, bad := range []string{"", "2", "0:1", "115:1", "2:0", "2:287", "2:10-5", "a:b"} {
		if _, err := ParseRef(bad, s); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Every ayah comes up once before any repeats.
func TestDailyRefCoversEveryAyah(t *testing.T) {
	s := surahs()
	seen := map[string]bool{}
	d := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 6236; i++ {
		r := DailyRef(d.AddDate(0, 0, i), s)
		if seen[r.String()] {
			t.Fatalf("day %d repeats %s", i, r)
		}
		seen[r.String()] = true
	}
	// the same day gives the same ayah in every zone's midnight
	a := DailyRef(time.Date(2027, 3, 1, 0, 0, 0, 0, time.FixedZone("x", 13*3600)), s)
	b := DailyRef(time.Date(2027, 3, 1, 23, 0, 0, 0, time.FixedZone("y", -10*3600)), s)
	if a != b {
		t.Errorf("same local date gave %s and %s", a, b)
	}
}

func TestAudioURL(t *testing.T) {
	s := surahs()
	r := Reciter{ID: "ar.x", Media: []Media{
		{Mode: "versebyverse", Type: "mp3", Kbs: 192, Path: "x/192/"},
		{Mode: "versebyverse", Type: "mp3", Kbs: 64, Path: "x/64/"},
		{Mode: "versebyverse", Type: "mp3", Kbs: 128, Path: "x/128/"},
		{Mode: "versebyverse", Type: "ogg", Kbs: 128, Path: "x/ogg/"},
	}}
	u, err := AudioURL(r, s[1], 255)
	if err != nil || u != AudioBase+"x/128/262.mp3" {
		t.Errorf("%s %v", u, err)
	}
	if _, err := AudioURL(r, s[66], 0); err == nil {
		t.Error("no surah recording, yet a link")
	}
	r.Media = []Media{{Mode: "surahbysurah", Type: "mp3", Kbs: 192, Path: "x/s/"}}
	if u, _ := AudioURL(r, s[66], 0); u != AudioBase+"x/s/67.mp3" {
		t.Error(u)
	}
}

func TestTranslationFor(t *testing.T) {
	if TranslationFor("", "ur") != "ur.jalandhry" || TranslationFor("en.asad", "ur") != "en.asad" || TranslationFor("", "xx") != "en.sahih" {
		t.Error("translation defaults")
	}
}
