package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/MuslimSalat/muslimsalat-slack/internal/quran"
	. "github.com/MuslimSalat/muslimsalat-slack/internal/slack"
)

// translationFor is the person's chosen translation, else their language's usual one.
func translationFor(w *who) string {
	return quran.TranslationFor(w.user.Prefs.Translation, w.lang.Code)
}

// parseQuranText reads "2:255", "2:255-257 ur.jalandhry", "36" (the first ayahs of a surah) or "" (today's verse).
func parseQuranText(text string, surahs []quran.Surah) (ref quran.Ref, tr string, daily bool, err error) {
	f := strings.Fields(text)
	if len(f) > 0 && strings.Contains(f[len(f)-1], ".") && !strings.ContainsAny(f[len(f)-1], ":") {
		if _, e := strconv.Atoi(strings.ReplaceAll(f[len(f)-1], ".", "")); e != nil { // "18.10" is a reference
			tr, f = f[len(f)-1], f[:len(f)-1]
		}
	}
	rest := strings.Join(f, " ")
	if rest == "" {
		return quran.Ref{}, tr, true, nil
	}
	if n, e := strconv.Atoi(rest); e == nil { // a whole surah: its first ayahs
		if n < 1 || n > 114 {
			return quran.Ref{}, "", false, uerr("There are 114 surahs.")
		}
		to := quran.MaxAyahs
		if len(surahs) == 114 && surahs[n-1].Ayahs < to {
			to = surahs[n-1].Ayahs
		}
		return quran.Ref{Surah: n, From: 1, To: to}, tr, false, nil
	}
	ref, e := quran.ParseRef(rest, surahs)
	if e != nil {
		return quran.Ref{}, "", false, uerr("%s.", strings.ToUpper(e.Error()[:1])+e.Error()[1:])
	}
	return ref, tr, false, nil
}

func (a *App) cmdQuran(ctx context.Context, w *who, text string) (*Reply, error) {
	surahs, err := a.Quran.Surahs(ctx)
	if err != nil {
		return nil, err
	}
	ref, tr, daily, err := parseQuranText(text, surahs)
	if err != nil {
		return nil, err
	}
	if tr == "" {
		tr = translationFor(w)
	} else if _, ok := a.Quran.Edition(ctx, tr); !ok {
		return nil, uerr("I don't know the translation `%s`. Try `en.sahih`, `ur.jalandhry`, `tr.diyanet`, `id.indonesian` or `fr.hamidullah`; the full list is on globalquran.com.", Escape(tr))
	}
	title := ""
	if daily {
		_, loc := zoneOf(w) // the day where the person is
		today := a.now().In(loc)
		ref = quran.DailyRef(today, surahs)
		title = "📖 Verse of the day · " + w.lang.Date(today)
	}
	blocks, fallback, err := a.passageBlocks(ctx, surahs, ref, tr, title, true)
	if err != nil {
		return nil, err
	}
	return &Reply{Text: fallback, Blocks: blocks, Share: "/quran " + text}, nil
}

// passageBlocks is a passage: the Arabic and the translation of each ayah, and buttons to read on.
func (a *App) passageBlocks(ctx context.Context, surahs []quran.Surah, ref quran.Ref, tr, title string, nav bool) ([]Block, string, error) {
	eds := []string{ArabicEdition, tr}
	if tr == ArabicEdition {
		eds = []string{ArabicEdition}
	}
	ayahs, err := a.Quran.Passage(ctx, ref, eds)
	if err != nil {
		return nil, "", err
	}
	ed, _ := a.Quran.Edition(ctx, tr)
	s := surahs[ref.Surah-1]
	readURL := quran.ReaderURL(ref, tr)
	head := fmt.Sprintf("*%s %s* · %s", Escape(s.NameEnglish), ref, s.NameArabic)
	if title != "" {
		head = "*" + Escape(title) + "*\n" + head
	}
	blocks := []Block{Section(head)}
	fallback := fmt.Sprintf("%s %s", s.NameEnglish, ref)
	// The Arabic and the translation go in blocks of their own: Slack sets one text direction for
	// a whole block from its first letter, so an English line after the Arabic would be laid out
	// right to left.
	for _, ay := range ayahs {
		if t := ay.Text[ArabicEdition]; t != "" {
			blocks = append(blocks, Section(clipText(t+" ﴿"+arabicDigits(ay.Number)+"﴾", 2900, readURL)))
		}
		if t := ay.Text[tr]; t != "" && tr != ArabicEdition {
			var line string
			if quran.IsRTL(tr) {
				line = fmt.Sprintf("%s ﴿%d﴾", t, ay.Number)
			} else {
				line = fmt.Sprintf("*%d.* %s", ay.Number, t)
			}
			blocks = append(blocks, Section(clipText(line, 2900, readURL)))
			if fallback == fmt.Sprintf("%s %s", s.NameEnglish, ref) {
				fallback += ": " + clipText(t, 200, "")
			}
		}
	}
	blocks = append(blocks, Context(Escape(ed.Label())+" · "+link(readURL, "globalquran.com")))
	if nav {
		blocks = append(blocks, navButtons(surahs, ref, tr))
	}
	return blocks, fallback, nil
}

// clipText keeps text within a Block Kit limit, ending with a link to the rest.
func clipText(s string, max int, url string) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	more := "…"
	if url != "" {
		more = "… <" + url + "|Read on>"
	}
	r := []rune(s)
	cut := max - utf8.RuneCountInString(more)
	for i := cut; i > cut-200 && i > 0; i-- {
		if r[i] == ' ' || r[i] == '\n' {
			cut = i
			break
		}
	}
	return strings.TrimSpace(string(r[:cut])) + more
}

var easternDigits = []rune("٠١٢٣٤٥٦٧٨٩")

func arabicDigits(n int) string {
	var sb strings.Builder
	for _, c := range strconv.Itoa(n) {
		sb.WriteRune(easternDigits[c-'0'])
	}
	return sb.String()
}

// navButtons move to the passage before or after, of the same length. The state is in the button value.
func navButtons(surahs []quran.Surah, ref quran.Ref, tr string) Block {
	val := fmt.Sprintf("%d|%d|%d|%s", ref.Surah, ref.From, ref.To, tr)
	var els []Block
	if !(ref.Surah == 1 && ref.From == 1) {
		els = append(els, Button("q_prev", "◀ Previous", val, ""))
	}
	if !(ref.Surah == 114 && ref.To >= surahs[113].Ayahs) {
		els = append(els, Button("q_next", "Next ▶", val, ""))
	}
	els = append(els, LinkButton("q_open", "Open on globalquran.com", quran.ReaderURL(ref, tr)))
	return Actions("quran_nav", els...)
}

// step moves a passage forward or back by its own length, across surahs.
func step(surahs []quran.Surah, ref quran.Ref, forward bool) quran.Ref {
	n := ref.To - ref.From + 1
	if forward {
		s, from := ref.Surah, ref.To+1
		if from > surahs[s-1].Ayahs {
			if s == 114 {
				return ref
			}
			s, from = s+1, 1
		}
		to := from + n - 1
		if to > surahs[s-1].Ayahs {
			to = surahs[s-1].Ayahs
		}
		return quran.Ref{Surah: s, From: from, To: to}
	}
	s, to := ref.Surah, ref.From-1
	if to < 1 {
		if s == 1 {
			return ref
		}
		s, to = s-1, surahs[s-2].Ayahs
	}
	from := to - n + 1
	if from < 1 {
		from = 1
	}
	return quran.Ref{Surah: s, From: from, To: to}
}

// quranStep answers ◀ / ▶: the next or previous passage, in place of the message.
func (a *App) quranStep(ctx context.Context, value string, forward bool) (*Reply, error) {
	p := strings.Split(value, "|")
	if len(p) != 4 {
		return nil, uerr("That button is out of date; run /quran again.")
	}
	su, _ := strconv.Atoi(p[0])
	from, _ := strconv.Atoi(p[1])
	to, _ := strconv.Atoi(p[2])
	surahs, err := a.Quran.Surahs(ctx)
	if err != nil {
		return nil, err
	}
	if su < 1 || su > 114 || from < 1 || to < from || to > surahs[su-1].Ayahs {
		return nil, uerr("That button is out of date; run /quran again.")
	}
	ref := step(surahs, quran.Ref{Surah: su, From: from, To: to}, forward)
	blocks, fallback, err := a.passageBlocks(ctx, surahs, ref, p[3], "", true)
	if err != nil {
		return nil, err
	}
	return &Reply{Text: fallback, Blocks: blocks, Share: "/quran " + ref.String() + " " + p[3]}, nil
}
