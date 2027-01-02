package textversions

import (
	"hash/maphash"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

func (d *decider) entries(v version, starts bool) int64 {
	switch {
	case !starts:
		return 0
	case v.Kind != kindIssue:
		return keywordEntries(d.tokens, v.Body)
	}
	entries := keywordEntries(d.tokens, v.ID, v.Body)
	if key, ok := v.spec(); ok {
		entries += d.specs[key].entries
	}
	return entries
}

func keywordEntries(seen map[uint64]struct{}, texts ...string) int64 {
	clear(seen)
	c := tsCounters.Get().(*tsCounter)
	c.seen = seen
	var crude int64
	for _, text := range texts {
		crude += c.countText(text)
	}
	c.seen = nil
	tsCounters.Put(c)
	return int64(len(seen)) + crude
}

type tsCounter struct {
	seen  map[uint64]struct{}
	stack []tsPosition
	steps int
}

var tsCounters = sync.Pool{New: func() any { return new(tsCounter) }}

func (c *tsCounter) countText(text string) int64 {
	var (
		inserted searchTextBreaks
		crude    int64
	)
	before := noBreak
	for start := 0; start < len(text); {
		if isBreak(text[start]) {
			inserted = searchTextBreaks{}
			before = int(text[start])
			start++
			continue
		}
		end, after := start, noBreak
		for end < len(text) {
			if b := text[end]; isBreak(b) {
				after = int(b)
				break
			}
			end++
			if inserted.after(text[end-1]) {
				after = ' '
				break
			}
		}
		crude += c.countSpan(text, start, end, before, after)
		before, start = after, end
	}
	return crude
}

const noBreak = -1

type searchTextBreaks struct {
	segments  int
	inSegment bool
}

func (b *searchTextBreaks) after(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '-':
		b.inSegment = true
	case c == '_' && b.inSegment:
		b.segments++
		b.inSegment = false
		if b.segments == 16 {
			b.segments = 0
			return true
		}
	default:
		*b = searchTextBreaks{}
	}
	return false
}

func (c *tsCounter) countSpan(text string, start, end, before, after int) int64 {
	if run, ok := plainRun(text[start:end]); ok {
		c.addPlainRun(run)
		return 0
	}
	ascii, settled := true, true
	for i := start; i < end; {
		if text[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:end])
		if r == utf8.RuneError && size == 1 {
			return crudeEntries(text[start:end])
		}
		ascii = false
		settled = settled && unicode.Is(settledRunes, r) && !unicode.Is(unicode.Cn, r)
		i += size
	}
	s := tsSpan{counter: c, text: text, start: start, end: end, before: before, after: after}
	crude := s.read(tsC)
	switch {
	case ascii:
	case settled:
		crude += s.read(tsGlibc)
	default:
		crude += crudeEntries(text[start:end])
	}
	return crude
}

func plainRun(span string) (string, bool) {
	start := 0
	for start < len(span) && isPlainPunct(span[start]) {
		start++
	}
	end := start
	for end < len(span) && span[end] < utf8.RuneSelf && asciiClasses[span[end]]&(clAlpha|clDigit) != 0 {
		end++
	}
	if end == start {
		return "", false
	}
	for i := end; i < len(span); i++ {
		if !isPlainPunct(span[i]) && (span[i] != '.' || i+1 < len(span) && span[i+1] == '.') {
			return "", false
		}
	}
	return span[start:end], true
}

func isPlainPunct(c byte) bool {
	return strings.IndexByte("!#$%'()*,;=?[]", c) >= 0
}

func (c *tsCounter) addPlainRun(run string) {
	if split := exponentEnd(run); split > 0 {
		c.seen[foldKey(simpleSeed, run[:split])] = struct{}{}
		run = run[split:]
	}
	for i := range len(run) {
		if asciiClasses[run[i]]&clDigit != 0 {
			c.seen[foldKey(simpleSeed, run)] = struct{}{}
			return
		}
	}
	if key := foldKey(englishStemSeed, run); !englishStopWords[key] {
		c.seen[key] = struct{}{}
	}
}

func exponentEnd(run string) int {
	e := digitsEnd(run, 0)
	if e == 0 || e == len(run) || run[e] != 'e' && run[e] != 'E' {
		return 0
	}
	end := digitsEnd(run, e+1)
	if end == e+1 || end == len(run) {
		return 0
	}
	return end
}

func digitsEnd(s string, from int) int {
	for from < len(s) && '0' <= s[from] && s[from] <= '9' {
		from++
	}
	return from
}

const crudeEntriesPerRune = 2

func crudeEntries(s string) int64 {
	return crudeEntriesPerRune * int64(utf8.RuneCountInString(s))
}

var settledRunes = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x00a0, Hi: 0x036f, Stride: 1},
		{Lo: 0x0384, Hi: 0x03ce, Stride: 1},
		{Lo: 0x0400, Hi: 0x045f, Stride: 1},
		{Lo: 0x2000, Hi: 0x206f, Stride: 1},
		{Lo: 0x20a0, Hi: 0x20e3, Stride: 1},
		{Lo: 0x2190, Hi: 0x23ff, Stride: 1},
		{Lo: 0x2500, Hi: 0x2bff, Stride: 1},
		{Lo: 0x3000, Hi: 0x30ff, Stride: 1},
		{Lo: 0x4e00, Hi: 0x9fa5, Stride: 1},
		{Lo: 0xac00, Hi: 0xd7a3, Stride: 1},
		{Lo: 0xfe00, Hi: 0xfe0f, Stride: 1},
		{Lo: 0xfeff, Hi: 0xfeff, Stride: 1},
		{Lo: 0xff01, Hi: 0xffee, Stride: 1},
		{Lo: 0xfffd, Hi: 0xfffd, Stride: 1},
	},
	R32: []unicode.Range32{
		{Lo: 0x1f000, Hi: 0x1f0ff, Stride: 1},
		{Lo: 0x1f1e6, Hi: 0x1f1ff, Stride: 1},
		{Lo: 0x1f300, Hi: 0x1faff, Stride: 1},
		{Lo: 0x20000, Hi: 0x2a6d6, Stride: 1},
		{Lo: 0xe0001, Hi: 0xe0001, Stride: 1},
		{Lo: 0xe0020, Hi: 0xe007f, Stride: 1},
	},
}

type tsSpan struct {
	counter       *tsCounter
	text          string
	start, end    int
	before, after int
}

func (s *tsSpan) read(w tsWorld) int64 {
	var crude int64
	if s.before == noBreak || s.before == '>' && (s.text[s.start] == '.' || s.text[s.start] == '~') {
		crude += s.tokens(w, s.start)
	}
	if s.before == noBreak {
		return crude
	}
	from := s.start
	for from < s.end {
		c, r := s.text[from], rune(s.text[from])
		size := 1
		if c >= utf8.RuneSelf {
			r, size = utf8.DecodeRuneInString(s.text[from:s.end])
		}
		if tsClassOf(r, w)&(clAlpha|clDigit) != 0 || c == '-' || c == '+' || c == '&' || c == '/' {
			break
		}
		from += size
	}
	if from < s.end {
		crude += s.tokens(w, from)
	}
	return crude
}

func (s *tsSpan) tokens(w tsWorld, from int) int64 {
	limit := s.end
	if s.after != noBreak {
		limit++
	}
	c := s.counter
	c.steps = 0
	p := tsParser{
		text: s.text, end: s.end, limit: limit, after: byte(s.after), world: w,
		steps: &c.steps, maxSteps: tsStepsPerByte*(s.end-from) + tsStepsBase,
		stack: append(c.stack[:0], tsPosition{pos: from, state: tsBase}),
	}
	var crude int64
	for p.stack[len(p.stack)-1].pos < s.end {
		read := p.get()
		if c.steps > p.maxSteps {
			crude = crudeEntries(s.text[p.start:s.end])
			break
		}
		if !read {
			break
		}
		switch p.token.dictionary() {
		case tsEnglishStem:
			if key := foldKey(englishStemSeed, s.text[p.start:p.start+p.length]); !englishStopWords[key] {
				c.seen[key] = struct{}{}
			}
		case tsSimple:
			c.seen[foldKey(simpleSeed, s.text[p.start:p.start+p.length])] = struct{}{}
		}
	}
	c.stack = p.stack[:0]
	return crude
}

const (
	tsStepsPerByte = 32
	tsStepsBase    = 256
)

var (
	englishStemSeed = maphash.MakeSeed()
	simpleSeed      = maphash.MakeSeed()
)

func foldKey(seed maphash.Seed, s string) uint64 {
	upper := 0
	for upper < len(s) && (s[upper] < 'A' || 'Z' < s[upper]) {
		upper++
	}
	if upper == len(s) {
		return maphash.String(seed, s)
	}
	var h maphash.Hash
	h.SetSeed(seed)
	h.WriteString(s[:upper])
	for i := upper; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		h.WriteByte(c)
	}
	return h.Sum64()
}

var englishStopWords = func() map[uint64]bool {
	words := strings.Fields(englishStopList)
	keys := make(map[uint64]bool, len(words))
	for _, word := range words {
		keys[foldKey(englishStemSeed, word)] = true
	}
	return keys
}()

const englishStopList = `i me my myself we our ours ourselves you your yours yourself yourselves he him his himself
she her hers herself it its itself they them their theirs themselves what which who whom this that
these those am is are was were be been being have has had having do does did doing a an the and
but if or because as until while of at by for with about against between into through during
before after above below to from up down in out on off over under again further then once here
there when where why how all any both each few more most other some such no nor not only own
same so than too very s t can will just don should now`
