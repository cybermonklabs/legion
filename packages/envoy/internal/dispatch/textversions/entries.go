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

type tsParser struct {
	text          string
	end, limit    int
	after         byte
	world         tsWorld
	stack         []tsPosition
	wanthost      bool
	steps         *int
	maxSteps      int
	start, length int
	token         tsToken
	class         tsClass
}

type tsPosition struct {
	pos, length, charLen int
	state                tsState
	resume               int
}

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

type tsWorld uint8

const (
	tsC tsWorld = iota
	tsGlibc
)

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

func tsClassOf(r rune, w tsWorld) tsClass {
	switch {
	case r < utf8.RuneSelf:
		return asciiClasses[r]
	case w == tsC:
		return clAlpha
	}
	return glibcClass(r)
}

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

func isURLChar(c byte) bool {
	return 0x21 <= c && c <= 0x7e && strings.IndexByte("\"<>\\^`{|}", c) < 0
}

func isBreak(c byte) bool {
	return c < utf8.RuneSelf && !isURLChar(c)
}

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
