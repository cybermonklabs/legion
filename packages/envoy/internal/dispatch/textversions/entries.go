package textversions

import (
	"hash/maphash"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// entries is what the version an event starts counts against batchEntries at a batch's first cut,
// as batchEntries states. An issue's spec counts the lexemes of its stored vector, which the
// batch read beside its bytes (readSpecVersions, readIssueRows), since its markdown stays in the
// database until the insert reads it, and the batch counts the specs it admits exactly before it
// ends (decider.exactSpecs); a lexeme of the key or the title that the spec holds too counts
// twice, where the issue's vector holds it once.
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

// keywordEntries counts the entries a row of the keyword table whose vector is made of texts
// writes into the table's GIN index (search_text_versions_search), one for each distinct lexeme:
// the count batchEntries bounds, made in Go before the insert, since the work of the insert grows
// with it and not with the bytes. It counts at least the lexemes the english configuration gives
// each text through search_text (search_vector), so a batch it bounds does no more index work
// than the bound states.
//
// It reads each text with a copy of Postgres's default parser (tsParser) and counts each token
// the english configuration indexes once, by its dictionary and its text with its ASCII letters
// lowercased (foldKey), but a word of the english stop list, which the configuration drops
// (englishStopWords). Each such token gives at most one lexeme, and two tokens of one key give
// the same one, so the count is at least the lexemes; a word the english stemmer merges with
// another only counts more. Where the copy cannot tell what the server reads, it counts
// crudeEntriesPerRune for each rune instead (countSpan). seen holds the keys counted:
// keywordEntries clears it first, so a caller keeps one, and the count allocates nothing once the
// set and the parser's stack (tsCounters) have grown.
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

// tsCounter is what a count reads its texts with: the set its keys go to, and the stack and the
// steps of its parser (tsSpan.tokens), which a count leaves in tsCounters for the next.
type tsCounter struct {
	seen  map[uint64]struct{}
	stack []tsPosition
	steps int
}

var tsCounters = sync.Pool{New: func() any { return new(tsCounter) }}

// countText adds to seen the keys of the tokens of text and answers what it counts of them apart
// from seen. No token the configuration indexes holds a break (isBreak) or a space search_text
// puts in (searchTextBreaks): only a tag, which it does not index, reads on through one. So it
// reads each span between two breaks alone (countSpan), with the break before it.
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

// noBreak is the break before a span at the text's start and after one at its end.
const noBreak = -1

// searchTextBreaks finds where search_text puts a space (0056): after each sixteenth segment of a
// run of segments, a segment being letters, digits, points and hyphens with an underscore after
// them. The regular expression matches from the first segment of a run on, and again where its
// last match ended, so the count of segments since the run's first or the last space settles it.
type searchTextBreaks struct {
	segments  int
	inSegment bool
}

// after reads the next character of the text and answers whether search_text puts a space after it.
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

// countSpan adds to seen the keys of the tokens the server can read in text[start:end], a span
// between two breaks, of which before is the one before it and after the one after it (noBreak
// at the text's start and end), and answers what it counts apart from seen. Most spans of prose
// and of numbers are plain (plainRun), which the parser need not read.
//
// A rune above ASCII is a letter where the database's LC_CTYPE is C (tsC) and what glibc's tables
// make it where it is en_US.utf8 (tsGlibc), so a span that holds one is read under both. Go's
// tables are glibc's for the runes of settledRunes alone: a span that holds another counts
// crudeEntriesPerRune for each of its runes under en_US.utf8, as one that is no UTF-8 does under
// both.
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

// plainRun is the run of ASCII letters and digits of span, where span is that run with only
// plain punctuation (isPlainPunct) before it and only plain punctuation and points after it, no
// point followed by another. The parser reads no other token in such a span: the punctuation
// starts none and goes on with none, and a point after a letter or a digit starts neither a
// path, a host nor a number but where a letter, a digit, an underscore, a point or a '/' follows
// it.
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

// isPlainPunct is whether c is punctuation that starts no token and that no token reads after a
// letter or a digit, but in a URL's path or a tag.
func isPlainPunct(c byte) bool {
	return strings.IndexByte("!#$%'()*,;=?[]", c) >= 0
}

// addPlainRun adds the keys of the tokens the parser reads in a plain run (plainRun): the run as
// one word or number, but where it opens with a number in exponent form followed by a letter
// (exponentEnd), that number and then the rest, a word.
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

// exponentEnd is where a number in exponent form, digits, an e and digits, that a run of letters
// and digits opens with ends, where a letter follows it, and 0 for any other run.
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

// crudeEntriesPerRune is what a rune of a part of a text the count cannot read as the server does
// counts: at most two tokens the configuration indexes start at one place, a URL and its host, or
// a hyphenated word and its first part, and each gives one lexeme.
const crudeEntriesPerRune = 2

func crudeEntries(s string) int64 {
	return crudeEntriesPerRune * int64(utf8.RuneCountInString(s))
}

// settledRunes is the runes above ASCII whose class in Go's tables (glibcClass) is the one a
// server's glibc since Unicode 6.0 and PostgreSQL 18's own tables give them: blocks Unicode has
// added no letter and no space to since then. Go's tables are of a later Unicode than a server's
// can be, and make a letter of a rune the server does not know, which it reads as a break (the
// newer letters of TestTheEntryCountIsAtLeastTheLexemesOfEachTokenShape). The blocks are those a
// Dispatch text uses most: Latin and its marks, Greek and Cyrillic letters, punctuation, symbols
// and emoji, CJK letters and their punctuation, and the selectors and tags emoji join.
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

// tsSpan is a span countSpan reads: text[start:end], the breaks before and after it, and the
// count it is read for.
type tsSpan struct {
	counter       *tsCounter
	text          string
	start, end    int
	before, after int
}

// read adds the keys of the tokens the server reads in the span where the database's LC_CTYPE is
// w and answers what it counts apart from them. The parser starts the span's first token at its
// first character at the text's start or after a tag, which ends at a '>'; after any other break
// it is reading a blank, which ends at a letter, a digit or one of - + & / (tsInSpace), and the
// span's first token starts there. A tag's end and a blank differ at a '.' or a '~' alone, which
// starts a path from tsBase and goes on with a blank, so after a '>' the span is read both ways.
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

// tokens adds the keys of the tokens the parser reads from tsBase at from to the span's end and
// answers what it counts apart from them: nothing, or where the parser has taken
// tsStepsPerByte steps for each byte from from and tsStepsBase more, crudeEntries of the rest of
// the span from the token it was reading. The parser reads some text again from each of many
// places, `a-1-b-2-…` from each letter to the end, so its time grows with the square of such a
// span, where the bound keeps the count's linear in the text.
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

// tsStepsPerByte and tsStepsBase bound the steps the parser takes over a span (tsSpan.tokens):
// far above what prose, code, paths, URLs and runs of up to sixteen underscore-joined segments,
// all search_text leaves, take.
const (
	tsStepsPerByte = 32
	tsStepsBase    = 256
)

// tsParser is Postgres's default text-search parser, its TParser and TParserGet
// (https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/tsearch/wparser_def.c),
// over a span: text up to end, then the break after where limit is end+1, which the parser reads
// as the character it is, and the text's end at limit. It leaves out the states and the actions
// of tags, which start at a '<', a break, and of the flag a <script> or <style> tag sets, which
// makes it read the rest as blanks: neither can start in a span, and the tokens it reads without
// them are those it reads with them or more.
type tsParser struct {
	text       string
	end, limit int
	after      byte
	world      tsWorld
	// stack is the positions of the parser (TParserPosition), the one it reads at last and the
	// ones before it that a pop goes back to.
	stack    []tsPosition
	wanthost bool
	steps    *int
	maxSteps int
	// start, length and token are the token get read last: its place, its bytes and its type.
	start, length int
	token         tsToken
	// class is the classes of the character the position at the top of the stack is at.
	class tsClass
}

// tsPosition is a position of the parser (TParserPosition): where it is, the bytes of the token
// so far, the bytes of the character at pos, its state, and the action of the state to read next,
// one past the one it pushed this position at, or 0 to read the state's actions from the first.
type tsPosition struct {
	pos, length, charLen int
	state                tsState
	resume               int
}

// get reads the next token, as TParserGet does, and answers whether it read one. It starts from
// the position at the top of the stack alone: the positions an earlier token pushed below it are
// never popped again, since every pop and clear of a token follows a push of the same token.
func (p *tsParser) get() bool {
	top := p.stack[len(p.stack)-1]
	if top.pos >= p.limit {
		return false
	}
	top.resume = 0
	p.stack = append(p.stack[:0], top)
	p.start = top.pos
	var action *tsAction
	for p.stack[len(p.stack)-1].pos <= p.limit {
		if *p.steps++; *p.steps > p.maxSteps {
			return false
		}
		current := &p.stack[len(p.stack)-1]
		var key int
		current.charLen, p.class, key = p.charAt(current.pos)
		actions := tsActions[current.state]
		index := 0
		switch {
		case current.resume > 0:
			index, current.resume = current.resume, 0
		case key >= 0:
			index = int(tsFirst[current.state][key])
		}
		for actions[index].test != testOther && !p.is(&actions[index]) {
			index++
		}
		action = &actions[index]
		switch action.special {
		case specialFURL:
			p.wanthost = true
			current.pos -= current.length
		case specialHyphen:
			current.pos -= current.length
		case specialVerVersion:
			current.pos -= current.length
			current.length = 0
		}
		if action.flags&tsBingo != 0 {
			p.length, p.token = current.length, action.token
			current.length = 0
		}
		switch n := len(p.stack); {
		case action.flags&tsPop != 0:
			p.stack = p.stack[:n-1]
		case action.flags&tsPush != 0:
			current.resume = index + 1
			pushed := *current
			pushed.resume = 0
			p.stack = append(p.stack, pushed)
		case action.flags&tsClear != 0:
			p.stack[n-2] = p.stack[n-1]
			p.stack = p.stack[:n-1]
		case action.flags&tsClearAll != 0:
			p.stack[0] = p.stack[n-1]
			p.stack = p.stack[:1]
		}
		current = &p.stack[len(p.stack)-1]
		if action.to != tsNull {
			current.state = action.to
		}
		if action.flags&tsBingo != 0 || current.pos >= p.limit && action.flags&tsRerun == 0 {
			break
		}
		if action.flags&(tsRerun|tsPop) != 0 {
			continue
		}
		current.pos += current.charLen
		current.length += current.charLen
	}
	return action != nil && action.flags&tsBingo != 0
}

// charAt is the bytes of the character at pos, its classes and its key in tsFirst: none at limit,
// the text's end, whose key is utf8.RuneSelf; the break after the span at end; and else the
// text's, whose key is -1 above ASCII.
func (p *tsParser) charAt(pos int) (int, tsClass, int) {
	switch {
	case pos >= p.limit:
		return 0, 0, utf8.RuneSelf
	case pos == p.end:
		return 1, asciiClasses[p.after], int(p.after)
	case p.text[pos] < utf8.RuneSelf:
		return 1, asciiClasses[p.text[pos]], int(p.text[pos])
	}
	r, size := utf8.DecodeRuneInString(p.text[pos:p.end])
	return size, tsClassOf(r, p.world), -1
}

// tsFirst is, for each state and each character below ASCII, and at utf8.RuneSelf the text's end,
// the first of the state's actions whose test the character passes or whose test reads more than
// the character (testStopHost and those after it): get starts there, past the actions before it,
// which the character fails.
var tsFirst = func() (first [tsNull][utf8.RuneSelf + 1]uint8) {
	for state, actions := range tsActions {
		for key := range utf8.RuneSelf + 1 {
			var class tsClass
			if key < utf8.RuneSelf {
				class = asciiClasses[key]
			}
			index := 0
			for {
				a := actions[index]
				if a.test == testOther || a.test >= testStopHost ||
					a.test == testEOF && key == utf8.RuneSelf ||
					a.test == testEq && key == int(a.c) ||
					a.test == testClass && class&a.class != 0 ||
					a.test == testNotAlnum && class&(clAlpha|clDigit) == 0 {
					break
				}
				index++
			}
			first[state][key] = uint8(index)
		}
	}
	return first
}()

// is is whether the character at the top position passes the action's test (its isclass).
func (p *tsParser) is(a *tsAction) bool {
	current := &p.stack[len(p.stack)-1]
	switch a.test {
	case testEOF:
		return current.pos >= p.limit
	case testEq:
		return current.charLen == 1 && p.byteAt(current.pos) == a.c
	case testClass:
		return p.class&a.class != 0
	case testNotAlnum:
		return p.class&(clAlpha|clDigit) == 0
	case testStopHost:
		stop := p.wanthost
		p.wanthost = false
		return stop
	case testHost:
		return p.host(current)
	case testURLPath:
		return p.urlPath(current)
	}
	return true
}

func (p *tsParser) byteAt(pos int) byte {
	if pos == p.end {
		return p.after
	}
	return p.text[pos]
}

// host is p_ishost: whether a host starts at current, which a parser of its own, from tsBase and
// wanting a host, reads as its first token; current goes past it where it does.
func (p *tsParser) host(current *tsPosition) bool {
	sub := tsParser{
		text: p.text, end: p.end, limit: p.limit, after: p.after, world: p.world,
		steps: p.steps, maxSteps: p.maxSteps, wanthost: true,
		stack: append(p.stack[len(p.stack):], tsPosition{pos: current.pos, state: tsBase}),
	}
	if !sub.get() || sub.token != tokHost {
		return false
	}
	current.pos += sub.length
	current.length += sub.length
	current.charLen = sub.stack[len(sub.stack)-1].charLen
	return true
}

// urlPath is p_isURLPath: whether a URL's path goes on from current, the character after the '/'
// that follows a host, which the parser of its own that p_isURLPath starts in TPS_InURLPathFirst
// reads as a token of the URL's characters (isURLChar) if the first is one; current goes past
// them where it does.
func (p *tsParser) urlPath(current *tsPosition) bool {
	pos := current.pos
	for pos < p.limit && isURLChar(p.byteAt(pos)) {
		pos++
	}
	*p.steps += pos - current.pos
	if pos == current.pos {
		return false
	}
	current.length += pos - current.pos
	current.pos = pos
	current.charLen, _, _ = p.charAt(pos)
	return true
}

// tsWorld is the LC_CTYPE of the database, which sets the classes of a rune above ASCII.
type tsWorld uint8

const (
	// tsC is a database whose LC_CTYPE is C, which takes every rune above ASCII for a letter.
	tsC tsWorld = iota
	// tsGlibc is a database whose LC_CTYPE is en_US.utf8 under glibc, the test server's and
	// production's.
	tsGlibc
)

// tsClass is the classes of a character the parser's tests read (p_isalpha and the others).
type tsClass uint8

const (
	clASCIILetter tsClass = 1 << iota
	clAlpha
	clDigit
	clSpace
	clSpecial
	clXDigit
	clURL
)

// asciiClasses is the classes of each ASCII character, alike under each LC_CTYPE.
var asciiClasses = func() (classes [utf8.RuneSelf]tsClass) {
	for c := range classes {
		b := byte(c)
		switch {
		case 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z':
			classes[c] = clASCIILetter | clAlpha
			if 'a' <= b|0x20 && b|0x20 <= 'f' {
				classes[c] |= clXDigit
			}
		case '0' <= b && b <= '9':
			classes[c] = clDigit | clXDigit
		case b == ' ' || '\t' <= b && b <= '\r':
			classes[c] = clSpace
		}
		if isURLChar(b) {
			classes[c] |= clURL
		}
	}
	return classes
}()

// tsClassOf is the classes of r under w.
func tsClassOf(r rune, w tsWorld) tsClass {
	switch {
	case r < utf8.RuneSelf:
		return asciiClasses[r]
	case w == tsC:
		return clAlpha
	}
	return glibcClass(r)
}

// glibcClass is the class glibc gives r, a rune above ASCII, where LC_CTYPE is en_US.utf8, and
// that Postgres's own tables add (p_isspecial): alphabetic for a letter, a digit or another rune
// of Unicode's Alphabetic property; a space for a space that is no no-break space; and, for a
// mark or a format character, a mark of no width, which the parser reads inside a word but never
// starts one at. glibc's digit class holds the ASCII digits alone.
func glibcClass(r rune) tsClass {
	switch {
	case unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.In(r, unicode.Nl, unicode.Other_Alphabetic):
		return clAlpha
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return clSpecial
	case unicode.In(r, unicode.Zl, unicode.Zp), unicode.Is(unicode.Zs, r) && r != '\u00a0' && r != '\u2007' && r != '\u202f':
		return clSpace
	}
	return 0
}

// isURLChar is whether c can be in a URL's path: an ASCII character that is printable and no
// space, but those RFC 3986 rules out (p_isurlchar).
func isURLChar(c byte) bool {
	return 0x21 <= c && c <= 0x7e && strings.IndexByte("\"<>\\^`{|}", c) < 0
}

// isBreak is whether c is a byte of a character the parser reads in no token but a tag or a
// blank: an ASCII character that is no letter, no digit and none a URL's path holds.
func isBreak(c byte) bool {
	return c < utf8.RuneSelf && !isURLChar(c)
}

// tsState is a state of the parser (TParserState), named as Postgres names it.
type tsState uint8

const (
	tsBase tsState = iota
	tsInNumWord
	tsInASCIIWord
	tsInWord
	tsInUnsignedInt
	tsInSignedIntFirst
	tsInSignedInt
	tsInSpace
	tsInUDecimalFirst
	tsInUDecimal
	tsInDecimalFirst
	tsInDecimal
	tsInVerVersion
	tsInSVerVersion
	tsInVersionFirst
	tsInVersion
	tsInMantissaFirst
	tsInMantissaSign
	tsInMantissa
	tsInXMLEntityFirst
	tsInXMLEntity
	tsInXMLEntityNumFirst
	tsInXMLEntityNum
	tsInXMLEntityHexNumFirst
	tsInXMLEntityHexNum
	tsInXMLEntityEnd
	tsInHostFirstDomain
	tsInHostDomainSecond
	tsInHostDomain
	tsInPortFirst
	tsInPort
	tsInHostFirstAN
	tsInHost
	tsInEmail
	tsInFileFirst
	tsInFileTwiddle
	tsInPathFirst
	tsInPathFirstFirst
	tsInPathSecond
	tsInFile
	tsInFileNext
	tsInURLPathStart
	tsInURLPath
	tsInFURL
	tsInProtocolFirst
	tsInProtocolSecond
	tsInProtocolEnd
	tsInHyphenASCIIWordFirst
	tsInHyphenASCIIWord
	tsInHyphenWordFirst
	tsInHyphenWord
	tsInHyphenNumWordFirst
	tsInHyphenNumWord
	tsInHyphenDigitLookahead
	tsInParseHyphen
	tsInParseHyphenHyphen
	tsInHyphenWordPart
	tsInHyphenASCIIWordPart
	tsInHyphenNumWordPart
	tsInHyphenUnsignedInt
	tsNull
)

// tsToken is a type of token (ts_token_type('default')), named by its alias.
type tsToken uint8

const (
	tokNone tsToken = iota
	tokASCIIWord
	tokWord
	tokNumWord
	tokEmail
	tokURL
	tokHost
	tokSFloat
	tokVersion
	tokHWordNumPart
	tokHWordPart
	tokHWordASCIIPart
	tokBlank
	tokProtocol
	tokNumHWord
	tokASCIIHWord
	tokHWord
	tokURLPath
	tokFile
	tokFloat
	tokInt
	tokUInt
	tokEntity
)

// tsDictionary is the dictionary the english configuration reads a type of token through
// (pg_ts_config_map), or none for a type it does not index.
type tsDictionary uint8

const (
	tsNotIndexed tsDictionary = iota
	tsEnglishStem
	tsSimple
)

func (t tsToken) dictionary() tsDictionary {
	switch t {
	case tokASCIIWord, tokWord, tokHWordPart, tokHWordASCIIPart, tokASCIIHWord, tokHWord:
		return tsEnglishStem
	case tokBlank, tokProtocol, tokEntity, tokNone:
		return tsNotIndexed
	}
	return tsSimple
}

// tsAction is an action of a state (TParserStateActionItem): the test the character must pass,
// with the character or the classes it tests for, the flags, the state to go to, the type of the
// token a bingo reads and the special handler.
type tsAction struct {
	test    tsTest
	c       byte
	class   tsClass
	flags   tsFlag
	to      tsState
	token   tsToken
	special tsSpecial
}

type tsTest uint8

const (
	testOther tsTest = iota
	testEOF
	testEq
	testClass
	testNotAlnum
	testStopHost
	testHost
	testURLPath
)

type tsFlag uint8

const (
	tsNext  tsFlag = 0
	tsBingo tsFlag = 1 << (iota - 1)
	tsPop
	tsPush
	tsRerun
	tsClear
	tsClearAll
)

type tsSpecial uint8

const (
	specialNone tsSpecial = iota
	specialFURL
	specialHyphen
	specialVerVersion
)

func onEOF(flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: testEOF, flags: flags, to: to, token: token}
}

func onEq(c byte, flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: testEq, c: c, flags: flags, to: to, token: token}
}

func onClass(class tsClass, flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: testClass, class: class, flags: flags, to: to, token: token}
}

func onTest(test tsTest, flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: test, flags: flags, to: to, token: token}
}

func otherwise(flags tsFlag, to tsState, token tsToken) tsAction {
	return tsAction{test: testOther, flags: flags, to: to, token: token}
}

func (a tsAction) with(special tsSpecial) tsAction {
	a.special = special
	return a
}

const clAlnum = clAlpha | clDigit

// tsActions is the actions of each state, in the order Postgres tries them (actionTPS_*).
var tsActions = [tsNull][]tsAction{
	tsBase: {
		onEOF(tsNext, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInASCIIWord, 0),
		onClass(clAlpha, tsNext, tsInWord, 0),
		onClass(clDigit, tsNext, tsInUnsignedInt, 0),
		onEq('-', tsPush, tsInSignedIntFirst, 0),
		onEq('+', tsPush, tsInSignedIntFirst, 0),
		onEq('&', tsPush, tsInXMLEntityFirst, 0),
		onEq('~', tsPush, tsInFileTwiddle, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		onEq('.', tsPush, tsInPathFirstFirst, 0),
		otherwise(tsNext, tsInSpace, 0),
	},
	tsInNumWord: {
		onEOF(tsBingo, tsBase, tokNumWord),
		onClass(clAlnum, tsNext, tsInNumWord, 0),
		onClass(clSpecial, tsNext, tsInNumWord, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		onEq('.', tsPush, tsInFileNext, 0),
		onEq('-', tsPush, tsInHyphenNumWordFirst, 0),
		otherwise(tsBingo, tsBase, tokNumWord),
	},
	tsInASCIIWord: {
		onEOF(tsBingo, tsBase, tokASCIIWord),
		onClass(clASCIILetter, tsNext, tsNull, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('.', tsPush, tsInFileNext, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('-', tsPush, tsInHyphenASCIIWordFirst, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onEq(':', tsPush, tsInProtocolFirst, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		onClass(clDigit, tsPush, tsInHost, 0),
		onClass(clDigit, tsNext, tsInNumWord, 0),
		onClass(clAlpha, tsNext, tsInWord, 0),
		onClass(clSpecial, tsNext, tsInWord, 0),
		otherwise(tsBingo, tsBase, tokASCIIWord),
	},
	tsInWord: {
		onEOF(tsBingo, tsBase, tokWord),
		onClass(clAlpha, tsNext, tsNull, 0),
		onClass(clSpecial, tsNext, tsNull, 0),
		onClass(clDigit, tsNext, tsInNumWord, 0),
		onEq('-', tsPush, tsInHyphenWordFirst, 0),
		otherwise(tsBingo, tsBase, tokWord),
	},
	tsInUnsignedInt: {
		onEOF(tsBingo, tsBase, tokUInt),
		onClass(clDigit, tsNext, tsNull, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('.', tsPush, tsInUDecimalFirst, 0),
		onEq('e', tsPush, tsInMantissaFirst, 0),
		onEq('E', tsPush, tsInMantissaFirst, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onClass(clASCIILetter, tsPush, tsInHost, 0),
		onClass(clAlpha, tsNext, tsInNumWord, 0),
		onClass(clSpecial, tsNext, tsInNumWord, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		otherwise(tsBingo, tsBase, tokUInt),
	},
	tsInSignedIntFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext|tsClear, tsInSignedInt, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInSignedInt: {
		onEOF(tsBingo, tsBase, tokInt),
		onClass(clDigit, tsNext, tsNull, 0),
		onEq('.', tsPush, tsInDecimalFirst, 0),
		onEq('e', tsPush, tsInMantissaFirst, 0),
		onEq('E', tsPush, tsInMantissaFirst, 0),
		otherwise(tsBingo, tsBase, tokInt),
	},
	tsInSpace: {
		onEOF(tsBingo, tsBase, tokBlank),
		onEq('-', tsBingo, tsBase, tokBlank),
		onEq('+', tsBingo, tsBase, tokBlank),
		onEq('&', tsBingo, tsBase, tokBlank),
		onEq('/', tsBingo, tsBase, tokBlank),
		onTest(testNotAlnum, tsNext, tsInSpace, 0),
		otherwise(tsBingo, tsBase, tokBlank),
	},
	tsInUDecimalFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInUDecimal, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInUDecimal: {
		onEOF(tsBingo, tsBase, tokFloat),
		onClass(clDigit, tsNext, tsInUDecimal, 0),
		onEq('.', tsPush, tsInVersionFirst, 0),
		onEq('e', tsPush, tsInMantissaFirst, 0),
		onEq('E', tsPush, tsInMantissaFirst, 0),
		otherwise(tsBingo, tsBase, tokFloat),
	},
	tsInDecimalFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInDecimal, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInDecimal: {
		onEOF(tsBingo, tsBase, tokFloat),
		onClass(clDigit, tsNext, tsInDecimal, 0),
		onEq('.', tsPush, tsInVerVersion, 0),
		onEq('e', tsPush, tsInMantissaFirst, 0),
		onEq('E', tsPush, tsInMantissaFirst, 0),
		otherwise(tsBingo, tsBase, tokFloat),
	},
	tsInVerVersion: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsRerun, tsInSVerVersion, 0).with(specialVerVersion),
		otherwise(tsPop, tsNull, 0),
	},
	tsInSVerVersion: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsBingo|tsClearAll, tsInUnsignedInt, tokBlank),
		otherwise(tsNext, tsNull, 0),
	},
	tsInVersionFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInVersion, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInVersion: {
		onEOF(tsBingo, tsBase, tokVersion),
		onClass(clDigit, tsNext, tsInVersion, 0),
		onEq('.', tsPush, tsInVersionFirst, 0),
		otherwise(tsBingo, tsBase, tokVersion),
	},
	tsInMantissaFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInMantissa, 0),
		onEq('+', tsNext, tsInMantissaSign, 0),
		onEq('-', tsNext, tsInMantissaSign, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInMantissaSign: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsClear, tsInMantissa, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInMantissa: {
		onEOF(tsBingo, tsBase, tokSFloat),
		onClass(clDigit, tsNext, tsInMantissa, 0),
		otherwise(tsBingo, tsBase, tokSFloat),
	},
	tsInXMLEntityFirst: {
		onEOF(tsPop, tsNull, 0),
		onEq('#', tsNext, tsInXMLEntityNumFirst, 0),
		onClass(clASCIILetter, tsNext, tsInXMLEntity, 0),
		onEq(':', tsNext, tsInXMLEntity, 0),
		onEq('_', tsNext, tsInXMLEntity, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntity: {
		onEOF(tsPop, tsNull, 0),
		onClass(clAlnum, tsNext, tsInXMLEntity, 0),
		onEq(':', tsNext, tsInXMLEntity, 0),
		onEq('_', tsNext, tsInXMLEntity, 0),
		onEq('.', tsNext, tsInXMLEntity, 0),
		onEq('-', tsNext, tsInXMLEntity, 0),
		onEq(';', tsNext, tsInXMLEntityEnd, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityNumFirst: {
		onEOF(tsPop, tsNull, 0),
		onEq('x', tsNext, tsInXMLEntityHexNumFirst, 0),
		onEq('X', tsNext, tsInXMLEntityHexNumFirst, 0),
		onClass(clDigit, tsNext, tsInXMLEntityNum, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityHexNumFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clXDigit, tsNext, tsInXMLEntityHexNum, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityNum: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInXMLEntityNum, 0),
		onEq(';', tsNext, tsInXMLEntityEnd, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityHexNum: {
		onEOF(tsPop, tsNull, 0),
		onClass(clXDigit, tsNext, tsInXMLEntityHexNum, 0),
		onEq(';', tsNext, tsInXMLEntityEnd, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInXMLEntityEnd: {
		otherwise(tsBingo|tsClear, tsBase, tokEntity),
	},
	tsInHostFirstDomain: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInHostDomainSecond, 0),
		onClass(clDigit, tsNext, tsInHost, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHostDomainSecond: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInHostDomain, 0),
		onClass(clDigit, tsPush, tsInHost, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('@', tsPush, tsInEmail, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHostDomain: {
		onEOF(tsBingo|tsClearAll, tsBase, tokHost),
		onClass(clASCIILetter, tsNext, tsInHostDomain, 0),
		onClass(clDigit, tsPush, tsInHost, 0),
		onEq(':', tsPush, tsInPortFirst, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onClass(clDigit, tsPop, tsNull, 0),
		onTest(testStopHost, tsBingo|tsClearAll, tsInURLPathStart, tokHost),
		onEq('/', tsPush, tsInFURL, 0),
		otherwise(tsBingo|tsClearAll, tsBase, tokHost),
	},
	tsInPortFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInPort, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInPort: {
		onEOF(tsBingo|tsClearAll, tsBase, tokHost),
		onClass(clDigit, tsNext, tsInPort, 0),
		onTest(testStopHost, tsBingo|tsClearAll, tsInURLPathStart, tokHost),
		onEq('/', tsPush, tsInFURL, 0),
		otherwise(tsBingo|tsClearAll, tsBase, tokHost),
	},
	tsInHostFirstAN: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInHost, 0),
		onClass(clASCIILetter, tsNext, tsInHost, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHost: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInHost, 0),
		onClass(clASCIILetter, tsNext, tsInHost, 0),
		onEq('@', tsPush, tsInEmail, 0),
		onEq('.', tsPush, tsInHostFirstDomain, 0),
		onEq('-', tsPush, tsInHostFirstAN, 0),
		onEq('_', tsPush, tsInHostFirstAN, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInEmail: {
		onTest(testStopHost, tsPop, tsNull, 0),
		onTest(testHost, tsBingo|tsClearAll, tsBase, tokEmail),
		otherwise(tsPop, tsNull, 0),
	},
	tsInFileFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInFile, 0),
		onClass(clDigit, tsNext, tsInFile, 0),
		onEq('.', tsNext, tsInPathFirst, 0),
		onEq('_', tsNext, tsInFile, 0),
		onEq('~', tsPush, tsInFileTwiddle, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInFileTwiddle: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInFile, 0),
		onClass(clDigit, tsNext, tsInFile, 0),
		onEq('_', tsNext, tsInFile, 0),
		onEq('/', tsNext, tsInFileFirst, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInPathFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInFile, 0),
		onClass(clDigit, tsNext, tsInFile, 0),
		onEq('_', tsNext, tsInFile, 0),
		onEq('.', tsNext, tsInPathSecond, 0),
		onEq('/', tsNext, tsInFileFirst, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInPathFirstFirst: {
		onEOF(tsPop, tsNull, 0),
		onEq('.', tsNext, tsInPathSecond, 0),
		onEq('/', tsNext, tsInFileFirst, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInPathSecond: {
		onEOF(tsBingo|tsClear, tsBase, tokFile),
		onEq('/', tsNext|tsPush, tsInFileFirst, 0),
		onEq('/', tsBingo|tsClear, tsBase, tokFile),
		onClass(clSpace, tsBingo|tsClear, tsBase, tokFile),
		otherwise(tsPop, tsNull, 0),
	},
	tsInFile: {
		onEOF(tsBingo, tsBase, tokFile),
		onClass(clASCIILetter, tsNext, tsInFile, 0),
		onClass(clDigit, tsNext, tsInFile, 0),
		onEq('.', tsPush, tsInFileNext, 0),
		onEq('_', tsNext, tsInFile, 0),
		onEq('-', tsNext, tsInFile, 0),
		onEq('/', tsPush, tsInFileFirst, 0),
		otherwise(tsBingo, tsBase, tokFile),
	},
	tsInFileNext: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsClear, tsInFile, 0),
		onClass(clDigit, tsClear, tsInFile, 0),
		onEq('_', tsClear, tsInFile, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInURLPathStart: {
		otherwise(tsNext, tsInURLPath, 0),
	},
	tsInURLPath: {
		onEOF(tsBingo, tsBase, tokURLPath),
		onClass(clURL, tsNext, tsInURLPath, 0),
		otherwise(tsBingo, tsBase, tokURLPath),
	},
	tsInFURL: {
		onEOF(tsPop, tsNull, 0),
		onTest(testURLPath, tsBingo|tsClearAll, tsBase, tokURL).with(specialFURL),
		otherwise(tsPop, tsNull, 0),
	},
	tsInProtocolFirst: {
		onEOF(tsPop, tsNull, 0),
		onEq('/', tsNext, tsInProtocolSecond, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInProtocolSecond: {
		onEOF(tsPop, tsNull, 0),
		onEq('/', tsNext, tsInProtocolEnd, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInProtocolEnd: {
		otherwise(tsBingo|tsClearAll, tsBase, tokProtocol),
	},
	tsInHyphenASCIIWordFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clASCIILetter, tsNext, tsInHyphenASCIIWord, 0),
		onClass(clAlpha, tsNext, tsInHyphenWord, 0),
		onClass(clDigit, tsNext, tsInHyphenDigitLookahead, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHyphenASCIIWord: {
		onEOF(tsBingo|tsClearAll, tsInParseHyphen, tokASCIIHWord).with(specialHyphen),
		onClass(clASCIILetter, tsNext, tsInHyphenASCIIWord, 0),
		onClass(clAlpha, tsNext, tsInHyphenWord, 0),
		onClass(clSpecial, tsNext, tsInHyphenWord, 0),
		onClass(clDigit, tsNext, tsInHyphenNumWord, 0),
		onEq('-', tsPush, tsInHyphenASCIIWordFirst, 0),
		otherwise(tsBingo|tsClearAll, tsInParseHyphen, tokASCIIHWord).with(specialHyphen),
	},
	tsInHyphenWordFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clAlpha, tsNext, tsInHyphenWord, 0),
		onClass(clDigit, tsNext, tsInHyphenDigitLookahead, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHyphenWord: {
		onEOF(tsBingo|tsClearAll, tsInParseHyphen, tokHWord).with(specialHyphen),
		onClass(clAlpha, tsNext, tsInHyphenWord, 0),
		onClass(clSpecial, tsNext, tsInHyphenWord, 0),
		onClass(clDigit, tsNext, tsInHyphenNumWord, 0),
		onEq('-', tsPush, tsInHyphenWordFirst, 0),
		otherwise(tsBingo|tsClearAll, tsInParseHyphen, tokHWord).with(specialHyphen),
	},
	tsInHyphenNumWordFirst: {
		onEOF(tsPop, tsNull, 0),
		onClass(clAlpha, tsNext, tsInHyphenNumWord, 0),
		onClass(clDigit, tsNext, tsInHyphenDigitLookahead, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHyphenNumWord: {
		onEOF(tsBingo|tsClearAll, tsInParseHyphen, tokNumHWord).with(specialHyphen),
		onClass(clAlnum, tsNext, tsInHyphenNumWord, 0),
		onClass(clSpecial, tsNext, tsInHyphenNumWord, 0),
		onEq('-', tsPush, tsInHyphenNumWordFirst, 0),
		otherwise(tsBingo|tsClearAll, tsInParseHyphen, tokNumHWord).with(specialHyphen),
	},
	tsInHyphenDigitLookahead: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsInHyphenDigitLookahead, 0),
		onClass(clAlpha, tsNext, tsInHyphenNumWord, 0),
		onClass(clSpecial, tsNext, tsInHyphenNumWord, 0),
		otherwise(tsPop, tsNull, 0),
	},
	tsInParseHyphen: {
		onEOF(tsRerun, tsBase, 0),
		onClass(clASCIILetter, tsNext, tsInHyphenASCIIWordPart, 0),
		onClass(clAlpha, tsNext, tsInHyphenWordPart, 0),
		onClass(clDigit, tsPush, tsInHyphenUnsignedInt, 0),
		onEq('-', tsPush, tsInParseHyphenHyphen, 0),
		otherwise(tsRerun, tsBase, 0),
	},
	tsInParseHyphenHyphen: {
		onEOF(tsPop, tsNull, 0),
		onClass(clAlnum, tsBingo|tsClear, tsInParseHyphen, tokBlank),
		onClass(clSpecial, tsBingo|tsClear, tsInParseHyphen, tokBlank),
		otherwise(tsPop, tsNull, 0),
	},
	tsInHyphenWordPart: {
		onEOF(tsBingo, tsBase, tokHWordPart),
		onClass(clAlpha, tsNext, tsInHyphenWordPart, 0),
		onClass(clSpecial, tsNext, tsInHyphenWordPart, 0),
		onClass(clDigit, tsNext, tsInHyphenNumWordPart, 0),
		otherwise(tsBingo, tsInParseHyphen, tokHWordPart),
	},
	tsInHyphenASCIIWordPart: {
		onEOF(tsBingo, tsBase, tokHWordASCIIPart),
		onClass(clASCIILetter, tsNext, tsInHyphenASCIIWordPart, 0),
		onClass(clAlpha, tsNext, tsInHyphenWordPart, 0),
		onClass(clSpecial, tsNext, tsInHyphenWordPart, 0),
		onClass(clDigit, tsNext, tsInHyphenNumWordPart, 0),
		otherwise(tsBingo, tsInParseHyphen, tokHWordASCIIPart),
	},
	tsInHyphenNumWordPart: {
		onEOF(tsBingo, tsBase, tokHWordNumPart),
		onClass(clAlnum, tsNext, tsInHyphenNumWordPart, 0),
		onClass(clSpecial, tsNext, tsInHyphenNumWordPart, 0),
		otherwise(tsBingo, tsInParseHyphen, tokHWordNumPart),
	},
	tsInHyphenUnsignedInt: {
		onEOF(tsPop, tsNull, 0),
		onClass(clDigit, tsNext, tsNull, 0),
		onClass(clAlpha, tsClear, tsInHyphenNumWordPart, 0),
		onClass(clSpecial, tsClear, tsInHyphenNumWordPart, 0),
		otherwise(tsPop, tsNull, 0),
	},
}

// englishStemSeed and simpleSeed key a token the english_stem and the simple dictionary read
// (foldKey). They are drawn for each process, so no writer can choose two words whose keys are
// one, which would count two lexemes once.
var (
	englishStemSeed = maphash.MakeSeed()
	simpleSeed      = maphash.MakeSeed()
)

// foldKey is the key of s, its ASCII letters lowercased, under seed, so two spellings of a word
// that differ only in the case of ASCII letters count once. The parser lowercases a lexeme's
// letters above ASCII too where its database's LC_CTYPE is en_US.utf8, but not where it is C, so
// two spellings that differ in the case of such a letter count twice: at least the lexemes of
// either.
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

// englishStopWords is the key (foldKey) of each word of englishStopList. The english
// configuration reads each word of letters, and each letter part of a hyphenated word, through
// the english_stem dictionary, which drops a word of its stop list before it stems, so no vector
// holds one and keywordEntries counts none. Counted, they were a fifth of the count of the
// comments of production's text (the sample batchEntries names): the bound on entries would
// have stood that much above the index work it bounds.
var englishStopWords = func() map[uint64]bool {
	words := strings.Fields(englishStopList)
	keys := make(map[uint64]bool, len(words))
	for _, word := range words {
		keys[foldKey(englishStemSeed, word)] = true
	}
	return keys
}()

// englishStopList is the stop list of Postgres's english_stem dictionary, its
// share/tsearch_data/english.stop, as PostgreSQL 18 ships it (Snowball's English list).
// TestEveryStopWordTheEntryCountLeavesOutGivesNoLexeme holds each word to the server's english
// configuration: a word the server indexes would be counted below its lexemes.
const englishStopList = `i me my myself we our ours ourselves you your yours yourself yourselves he him his himself
she her hers herself it its itself they them their theirs themselves what which who whom this that
these those am is are was were be been being have has had having do does did doing a an the and
but if or because as until while of at by for with about against between into through during
before after above below to from up down in out on off over under again further then once here
there when where why how all any both each few more most other some such no nor not only own
same so than too very s t can will just don should now`
