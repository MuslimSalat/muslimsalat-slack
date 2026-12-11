// Package quran reads the Quran text, translations, tafsir and reciters from the Global Quran API
// (api.globalquran.com), the same endpoints the Global Quran MCP server uses. Everything it reads is cached:
// the lists for a day, verse text for a week (the text does not change).
package quran

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client calls the Global Quran API with this service's own key.
type Client struct {
	Base      string
	Key       string
	UserAgent string
	HTTP      *http.Client
	Now       func() time.Time

	mu    sync.Mutex
	cache map[string]entry
}

type entry struct {
	body    []byte
	expires time.Time
}

func NewClient(base, key, ua string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), Key: key, UserAgent: ua,
		HTTP: &http.Client{Timeout: 20 * time.Second}, Now: time.Now, cache: map[string]entry{}}
}

const maxCache = 3000

func (c *Client) get(ctx context.Context, path string, ttl time.Duration) ([]byte, error) {
	now := c.Now()
	c.mu.Lock()
	e, ok := c.cache[path]
	c.mu.Unlock()
	if ok && now.Before(e.expires) {
		return e.body, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)
	if c.Key != "" {
		req.Header.Set("X-API-Key", c.Key)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ok {
			return e.body, nil
		}
		return nil, fmt.Errorf("the Global Quran API could not be reached: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("the Global Quran API is busy right now; try again in a minute")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the Global Quran API answered %d", resp.StatusCode)
	}
	c.mu.Lock()
	if len(c.cache) >= maxCache {
		c.cache = map[string]entry{}
	}
	c.cache[path] = entry{body: body, expires: now.Add(ttl)}
	c.mu.Unlock()
	return body, nil
}

// ---------- editions ----------

// Edition is a text edition: Arabic, a translation, a tafsir or a transliteration.
type Edition struct {
	ID          string
	Name        string
	EnglishName string
	Language    string
	Type        string // quran, translation, tafsir, transliteration
}

// Label is how an edition is shown in a menu: "Saheeh International (en)".
func (e Edition) Label() string {
	n := e.EnglishName
	if n == "" {
		n = e.Name
	}
	if n == "" {
		n = e.ID
	}
	return fmt.Sprintf("%s (%s)", n, e.Language)
}

func (c *Client) Editions(ctx context.Context) ([]Edition, error) {
	body, err := c.get(ctx, "/v1/quran", 24*time.Hour)
	if err != nil {
		return nil, err
	}
	var env struct {
		List map[string]struct {
			LanguageCode string `json:"language_code"`
			Name         string `json:"name"`
			EnglishName  string `json:"english_name"`
			Format       string `json:"format"`
			Type         string `json:"type"`
		} `json:"quranList"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("unexpected edition list from the Global Quran API")
	}
	out := make([]Edition, 0, len(env.List))
	for id, e := range env.List {
		if e.Format != "text" {
			continue
		}
		out = append(out, Edition{ID: id, Name: e.Name, EnglishName: e.EnglishName, Language: e.LanguageCode, Type: e.Type})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Edition finds one edition by id.
func (c *Client) Edition(ctx context.Context, id string) (Edition, bool) {
	eds, err := c.Editions(ctx)
	if err != nil {
		return Edition{ID: id}, false
	}
	for _, e := range eds {
		if e.ID == id {
			return e, true
		}
	}
	return Edition{ID: id}, false
}

// ---------- surahs ----------

type Surah struct {
	Number      int
	NameArabic  string
	NameEnglish string
	Translation string
	Ayahs       int
	StartAyah   int // global number of its first ayah
}

func (c *Client) Surahs(ctx context.Context) ([]Surah, error) {
	body, err := c.get(ctx, "/v1/surah", 24*time.Hour)
	if err != nil {
		return nil, err
	}
	var env struct {
		List map[string]struct {
			Number      int    `json:"surah_number"`
			NameArabic  string `json:"name_arabic"`
			NameEnglish string `json:"name_english"`
			Translation string `json:"name_translation"`
			Ayahs       int    `json:"ayahs"`
			StartAyah   int    `json:"start_ayah"`
		} `json:"surahList"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("unexpected surah list from the Global Quran API")
	}
	out := make([]Surah, 0, len(env.List))
	for _, s := range env.List {
		out = append(out, Surah{s.Number, s.NameArabic, s.NameEnglish, s.Translation, s.Ayahs, s.StartAyah})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	if len(out) != 114 {
		return nil, fmt.Errorf("the Global Quran API sent %d surahs", len(out))
	}
	return out, nil
}

// ---------- references ----------

// Ref is a passage: one surah, ayahs From..To.
type Ref struct {
	Surah, From, To int
}

func (r Ref) String() string {
	if r.From == r.To {
		return fmt.Sprintf("%d:%d", r.Surah, r.From)
	}
	return fmt.Sprintf("%d:%d-%d", r.Surah, r.From, r.To)
}

var refPattern = regexp.MustCompile(`^\s*(\d{1,3})\s*[:.\s]\s*(\d{1,3})\s*(?:-\s*(\d{1,3}))?\s*$`)

// MaxAyahs is the most ayahs one command shows (Discord's embed limits).
const MaxAyahs = 10

// ParseRef reads "2:255", "2:255-257", "2 255" or "18.10", and checks it against the surah list.
func ParseRef(s string, surahs []Surah) (Ref, error) {
	m := refPattern.FindStringSubmatch(s)
	if m == nil {
		return Ref{}, fmt.Errorf("write the reference as surah:ayah, for example 2:255 or 2:255-257")
	}
	su, _ := strconv.Atoi(m[1])
	from, _ := strconv.Atoi(m[2])
	to := from
	if m[3] != "" {
		to, _ = strconv.Atoi(m[3])
	}
	if su < 1 || su > 114 {
		return Ref{}, fmt.Errorf("there are 114 surahs")
	}
	if len(surahs) == 114 {
		n := surahs[su-1].Ayahs
		if from < 1 || from > n {
			return Ref{}, fmt.Errorf("surah %d (%s) has %d ayahs", su, surahs[su-1].NameEnglish, n)
		}
		if to > n {
			to = n
		}
	}
	if to < from {
		return Ref{}, fmt.Errorf("the range ends before it starts")
	}
	if to-from+1 > MaxAyahs {
		to = from + MaxAyahs - 1
	}
	return Ref{Surah: su, From: from, To: to}, nil
}

// ---------- verses ----------

// Ayah is one ayah in several editions (edition id → text).
type Ayah struct {
	Surah, Number int
	Text          map[string]string
}

var editionID = regexp.MustCompile(`^[A-Za-z0-9._-]{2,64}$`)

// Passage returns the ayahs of a reference in the given editions (at most 5).
func (c *Client) Passage(ctx context.Context, r Ref, editions []string) ([]Ayah, error) {
	if len(editions) == 0 || len(editions) > 5 {
		return nil, fmt.Errorf("ask for one to five editions")
	}
	for _, e := range editions {
		if !editionID.MatchString(e) {
			return nil, fmt.Errorf("%q is not an edition id", e)
		}
	}
	ids := url.PathEscape(strings.Join(editions, "|"))
	path := fmt.Sprintf("/v1/ayah/%d:%d/%s", r.Surah, r.From, ids)
	if r.To != r.From {
		path = fmt.Sprintf("/v1/surah/%d/%s", r.Surah, ids)
	}
	body, err := c.get(ctx, path, 7*24*time.Hour)
	if err != nil {
		return nil, err
	}
	var env struct {
		Quran map[string]map[string]struct {
			Surah int    `json:"surah"`
			Ayah  int    `json:"ayah"`
			Verse string `json:"verse"`
		} `json:"quran"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("unexpected verse answer from the Global Quran API")
	}
	by := map[int]*Ayah{}
	for _, id := range editions {
		for _, v := range env.Quran[id] {
			if v.Surah != r.Surah || v.Ayah < r.From || v.Ayah > r.To {
				continue
			}
			a := by[v.Ayah]
			if a == nil {
				a = &Ayah{Surah: v.Surah, Number: v.Ayah, Text: map[string]string{}}
				by[v.Ayah] = a
			}
			a.Text[id] = strings.TrimSpace(v.Verse)
		}
	}
	if len(by) == 0 {
		return nil, fmt.Errorf("no text came back for %s; check the translation", r)
	}
	out := make([]Ayah, 0, len(by))
	for _, a := range by {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// ---------- reciters and audio ----------

type Media struct {
	Mode string // versebyverse or surahbysurah
	Type string // mp3 or ogg
	Kbs  int
	Path string
}

type Reciter struct {
	ID       string
	Name     string
	Language string
	Media    []Media // best first
}

func (c *Client) Reciters(ctx context.Context) ([]Reciter, error) {
	body, err := c.get(ctx, "/v2/list/recitor", 24*time.Hour)
	if err != nil {
		return nil, err
	}
	var env struct {
		List map[string]struct {
			Language string `json:"language_code"`
			Name     string `json:"name"`
			Media    map[string]struct {
				Mode   string `json:"mode"`
				Type   string `json:"type"`
				Kbs    int    `json:"kbs"`
				Path   string `json:"path"`
				Status string `json:"status"`
			} `json:"media"`
		} `json:"list"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("unexpected reciter list from the Global Quran API")
	}
	out := make([]Reciter, 0, len(env.List))
	for id, r := range env.List {
		rec := Reciter{ID: id, Name: r.Name, Language: r.Language}
		for _, m := range r.Media {
			if m.Status == "active" && m.Path != "" {
				rec.Media = append(rec.Media, Media{Mode: m.Mode, Type: m.Type, Kbs: m.Kbs, Path: m.Path})
			}
		}
		if len(rec.Media) == 0 {
			continue
		}
		sort.Slice(rec.Media, func(i, j int) bool {
			a, b := rec.Media[i], rec.Media[j]
			if a.Mode != b.Mode {
				return a.Mode < b.Mode
			}
			if a.Type != b.Type {
				return a.Type < b.Type // mp3 before ogg
			}
			return a.Kbs > b.Kbs
		})
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// AudioBase is where the recitation files are.
const AudioBase = "https://audio.globalquran.com/"

// AudioURL is the mp3 of one ayah (verse by verse) or, with ayah 0, of the whole surah.
func AudioURL(r Reciter, s Surah, ayah int) (string, error) {
	mode := "surahbysurah"
	n := s.Number
	if ayah > 0 {
		mode = "versebyverse"
		if ayah > s.Ayahs {
			return "", fmt.Errorf("surah %d has %d ayahs", s.Number, s.Ayahs)
		}
		n = s.StartAyah + ayah - 1
	}
	// the best mp3 at 128 kbps or less (small enough to attach); else the smallest there is
	var pick *Media
	better := func(m, p *Media) bool {
		if p == nil {
			return true
		}
		if (m.Kbs <= 128) != (p.Kbs <= 128) {
			return m.Kbs <= 128
		}
		if m.Kbs <= 128 {
			return m.Kbs > p.Kbs
		}
		return m.Kbs < p.Kbs
	}
	for i := range r.Media {
		if m := &r.Media[i]; m.Mode == mode && m.Type == "mp3" && better(m, pick) {
			pick = m
		}
	}
	if pick == nil {
		if ayah > 0 {
			return "", fmt.Errorf("this reciter has no verse-by-verse recording; leave out the ayah for the whole surah, or pick another reciter")
		}
		return "", fmt.Errorf("this reciter has no whole-surah recording; give an ayah, or pick another reciter")
	}
	return AudioBase + pick.Path + strconv.Itoa(n) + "." + pick.Type, nil
}

// Download fetches an audio file of at most max bytes.
func (c *Client) Download(ctx context.Context, u string, max int64) ([]byte, error) {
	if !strings.HasPrefix(u, AudioBase) {
		return nil, fmt.Errorf("not a Global Quran audio address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the recitation file answered %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("the recitation file is too large to attach")
	}
	return b, nil
}

// ---------- verse of the day ----------

// DailyRef picks the day's ayah: the same for every server on the same date, so one API call serves them all.
// The order is a fixed shuffle of all 6,236 ayahs, so a year never repeats an ayah.
func DailyRef(date time.Time, surahs []Surah) Ref {
	days := int(time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400)
	const total = 6236
	const step = 2467 // coprime with 6236, so i*step covers every ayah once per cycle
	h := fnv.New32a()
	h.Write([]byte("muslimsalat"))
	n := (days*step+int(h.Sum32()%total))%total + 1 // global ayah 1..6236
	for _, s := range surahs {
		if n >= s.StartAyah && n < s.StartAyah+s.Ayahs {
			return Ref{Surah: s.Number, From: n - s.StartAyah + 1, To: n - s.StartAyah + 1}
		}
	}
	return Ref{Surah: 1, From: 1, To: 1}
}

// ReaderURL links to the passage on globalquran.com.
func ReaderURL(r Ref, translation string) string {
	if translation != "" && editionID.MatchString(translation) {
		return fmt.Sprintf("https://globalquran.com/%s/%d:%d", translation, r.Surah, r.From)
	}
	return fmt.Sprintf("https://globalquran.com/%d:%d", r.Surah, r.From)
}

// Tafsirs are the tafsir editions the API has today (all in Arabic).
var Tafsirs = []struct{ ID, Name string }{
	{"ar.muyassar", "Al-Muyassar (King Fahd Complex)"},
	{"ar.jalalayn", "Tafsir al-Jalalayn"},
	{"ar.baghawi", "Tafsir al-Baghawi"},
}

// DefaultTranslation is the usual translation for a language (ids checked against the API on 11 Dec 2026).
var DefaultTranslation = map[string]string{
	"en": "en.sahih", "ur": "ur.jalandhry", "pnb": "ur.jalandhry", "tr": "tr.diyanet", "id": "id.indonesian",
	"fr": "fr.hamidullah", "de": "de.bubenheim", "es": "es.garcia", "bn": "bn.bengali", "ms": "ms.basmeih",
	"ru": "ru.kuliev", "fa": "fa.ayati", "hi": "hi.farooq", "sq": "sq.ahmeti", "bs": "bs.korkut", "nl": "nl.leemhuis",
	"it": "it.piccardo", "zh": "zh.jian", "ja": "ja.japanese", "ko": "ko.korean", "sw": "sw.barwani", "ha": "ha.gumi",
	"so": "so.abduh", "ta": "ta.tamil", "ml": "ml.abdulhameed", "pt": "pt.elhayek", "az": "az.mammadaliyev",
	"uz": "uz.sodik", "th": "th.thai", "am": "am.sadiq", "ckb": "ku.asan", "kk": "kk.khalifahaltai", "tg": "tg.ayati",
	"yo": "yo.mikail", "gu": "gu.omari", "sd": "sd.amroti", "fil": "tl.rwwad", "ps": "ps.abdulwali", "ar": "ar.muyassar",
}

// IsRTL says whether an edition is in a right-to-left script (by its language prefix).
func IsRTL(edition string) bool {
	lang, _, _ := strings.Cut(edition, ".")
	switch lang {
	case "ar", "ur", "fa", "ps", "sd", "ku", "ug", "dv", "he", "quran-simple", "quran-uthmani":
		return true
	}
	return strings.HasPrefix(edition, "quran-")
}

// TranslationFor is the edition to show for a server or member: their choice, else their language's usual one.
func TranslationFor(chosen, lang string) string {
	if chosen != "" {
		return chosen
	}
	if t, ok := DefaultTranslation[lang]; ok {
		return t
	}
	return "en.sahih"
}
