package fake

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/MuslimSalat/muslimsalat-slack/internal/quran"
)

// Quran stands in for the Global Quran client.
type Quran struct {
	mu        sync.Mutex
	Downloads []string
}

// Surahs: real ayah counts for the surahs the tests use, 7 ayahs for the rest.
func (q *Quran) Surahs(context.Context) ([]quran.Surah, error) {
	counts := map[int]int{1: 7, 2: 286, 18: 110, 67: 30, 112: 4, 113: 5, 114: 6}
	names := map[int]string{1: "Al-Fatihah", 2: "Al-Baqarah", 18: "Al-Kahf", 67: "Al-Mulk", 112: "Al-Ikhlas", 113: "Al-Falaq", 114: "An-Nas"}
	var out []quran.Surah
	start := 1
	for i := 1; i <= 114; i++ {
		n := counts[i]
		if n == 0 {
			n = 7
		}
		name := names[i]
		if name == "" {
			name = fmt.Sprintf("Surah %d", i)
		}
		out = append(out, quran.Surah{Number: i, NameEnglish: name, NameArabic: "سورة", Ayahs: n, StartAyah: start})
		start += n
	}
	return out, nil
}

func (q *Quran) Editions(context.Context) ([]quran.Edition, error) {
	return []quran.Edition{
		{ID: "quran-simple", Name: "Simple", EnglishName: "Simple", Language: "ar", Type: "quran"},
		{ID: "en.sahih", Name: "Saheeh International", EnglishName: "Saheeh International", Language: "en", Type: "translation"},
		{ID: "ur.jalandhry", Name: "جالندہری", EnglishName: "Fateh Muhammad Jalandhry", Language: "ur", Type: "translation"},
		{ID: "tr.diyanet", Name: "Diyanet", EnglishName: "Diyanet Isleri", Language: "tr", Type: "translation"},
		{ID: "ar.muyassar", Name: "الميسر", EnglishName: "King Fahad Quran Complex", Language: "ar", Type: "tafsir"},
	}, nil
}

func (q *Quran) Edition(ctx context.Context, id string) (quran.Edition, bool) {
	eds, _ := q.Editions(ctx)
	for _, e := range eds {
		if e.ID == id {
			return e, true
		}
	}
	return quran.Edition{ID: id}, false
}

func (q *Quran) Passage(_ context.Context, r quran.Ref, eds []string) ([]quran.Ayah, error) {
	var out []quran.Ayah
	for a := r.From; a <= r.To; a++ {
		ay := quran.Ayah{Surah: r.Surah, Number: a, Text: map[string]string{}}
		for _, e := range eds {
			if e == "en.bogus" {
				return nil, fmt.Errorf("no text came back for %s; check the translation", r)
			}
			ay.Text[e] = fmt.Sprintf("[%s %d:%d]", e, r.Surah, a)
			if strings.HasPrefix(e, "ar.") { // a long tafsir
				ay.Text[e] = strings.Repeat("تفسير ", 1200)
			}
		}
		out = append(out, ay)
	}
	return out, nil
}

func (q *Quran) Reciters(context.Context) ([]quran.Reciter, error) {
	return []quran.Reciter{
		{ID: "ar.alafasy", Name: "مشاري راشد العفاسي", Language: "ar", Media: []quran.Media{
			{Mode: "surahbysurah", Type: "mp3", Kbs: 128, Path: "ar.alafasy/mp3/128kbs-surah/"},
			{Mode: "versebyverse", Type: "mp3", Kbs: 128, Path: "ar.alafasy/mp3/128kbs/"},
		}},
		{ID: "ar.husary", Name: "محمود خليل الحصري", Language: "ar", Media: []quran.Media{
			{Mode: "versebyverse", Type: "mp3", Kbs: 64, Path: "ar.husary/mp3/64kbs/"},
		}},
	}, nil
}

func (q *Quran) Download(_ context.Context, u string, max int64) ([]byte, error) {
	q.mu.Lock()
	q.Downloads = append(q.Downloads, u)
	q.mu.Unlock()
	return []byte("ID3fake-mp3"), nil
}
