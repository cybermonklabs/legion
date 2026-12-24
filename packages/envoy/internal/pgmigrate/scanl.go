package pgmigrate

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

type lexState int

const (
	lexInitial lexState = iota
	lexXB
	lexXC
	lexXD
	lexXDolq
	lexXE
	lexXEU
	lexXH
	lexXQ
	lexXQS
	lexXUI
	lexXUS
	lexStates
)

type lexer struct {
	text                      string
	standardConformingStrings bool

	state  lexState
	pos    int
	start  int
	kind   sqlTokenKind
	before lexState
	depth  int
	dolq   string
	lit    strings.Builder
	emit   func(sqlToken)

	sawNonASCII bool

	utf16First int

	op opRun

	hooks *lexHooks

	failAt int
}

type lexRule struct {
	name  string
	match func(l *lexer, i int) int
	act   func(l *lexer, i, n int)
}

var lexRules = [lexStates][]lexRule{
	lexInitial: {
		{"{whitespace}", matchWhitespace, actWhitespace},
		{"{xcstart}", matchXcstart, actXcstart},
		{"{xbstart}", matchXbstart, actXbstart},
		{"{xhstart}", matchXhstart, actXhstart},
		{"{xnstart}", matchXnstart, actXnstart},
		{"{xqstart}", matchQuote, actXqstart},
		{"{xestart}", matchXestart, actXestart},
		{"{xusstart}", matchXusstart, actXusstart},
		{"{dolqdelim}", matchDolqdelim, actDolqdelim},
		{"{dolqfailed}", matchDolqfailed, actDolqfailed},
		{"{xdstart}", matchDquote, actXdstart},
		{"{xuistart}", matchXuistart, actXuistart},
		{"{xufailed}", matchXufailed, actXufailed},
		{"{typecast}", literal("::"), actOneToken(sqlOther)},
		{"{dot_dot}", literal(".."), actOneToken(sqlOther)},
		{"{colon_equals}", literal(":="), actOneToken(sqlOther)},
		{"{equals_greater}", literal("=>"), actOneToken(sqlOther)},
		{"{less_equals}", literal("<="), actOneToken(sqlOther)},
		{"{greater_equals}", literal(">="), actOneToken(sqlOther)},
		{"{less_greater}", literal("<>"), actOneToken(sqlOther)},
		{"{not_equals}", literal("!="), actOneToken(sqlOther)},
		{"{self}", matchSelf, actOneToken(sqlOther)},
		{"{operator}", matchOperator, actOperator},
		{"{param}", matchParam, actParam},
		{"{param_junk}", matchParamJunk, actJunk(sqlParam)},
		{"{decinteger}", matchDecinteger, actOneToken(sqlNumber)},
		{"{hexinteger}", matchHexinteger, actOneToken(sqlNumber)},
		{"{octinteger}", matchOctinteger, actOneToken(sqlNumber)},
		{"{bininteger}", matchBininteger, actOneToken(sqlNumber)},
		{"{hexfail}", matchHexfail, actJunk(sqlNumber)},
		{"{octfail}", matchOctfail, actJunk(sqlNumber)},
		{"{binfail}", matchBinfail, actJunk(sqlNumber)},
		{"{numeric}", matchNumeric, actOneToken(sqlNumber)},
		{"{numericfail}", matchNumericfail, actNumericfail},
		{"{real}", matchReal, actOneToken(sqlNumber)},
		{"{realfail}", matchRealfail, actJunk(sqlNumber)},
		{"{integer_junk}", matchIntegerJunk, actJunk(sqlNumber)},
		{"{numeric_junk}", matchNumericJunk, actJunk(sqlNumber)},
		{"{real_junk}", matchRealJunk, actJunk(sqlNumber)},
		{"{identifier}", matchIdentifier, actOneToken(sqlWord)},
		{"{other}", matchOther, actOneToken(sqlOther)},
	},
	lexXC: {
		{"<xc>{xcstart}", matchXcstart, actXcDeeper},
		{"<xc>{xcstop}", matchXcstop, actXcstop},
		{"<xc>{xcinside}", matchXcinside, actSkip},
		{"<xc>{op_chars}", matchOpChar, actSkip},
		{`<xc>\*+`, matchStars, actSkip},
	},
	lexXB: {
		{"<xb>{xbinside}", matchXbinside, actSkip},
		{"<xb>{quote}", matchQuote, actQuoteStop},
	},
	lexXH: {
		{"<xh>{xhinside}", matchXhinside, actSkip},
		{"<xh>{quote}", matchQuote, actQuoteStop},
	},
	lexXQ: {
		{"<xq>{quote}", matchQuote, actQuoteStop},
		{"<xq>{xqdouble}", literal("''"), actSkip},
		{"<xq>{xqinside}", matchXqinside, actSkip},
	},
	lexXE: {
		{"<xe>{quote}", matchQuote, actQuoteStop},
		{"<xe>{xqdouble}", literal("''"), actXqdouble},
		{"<xe>{xeinside}", matchXeinside, actAddLit},
		{"<xe>{xeunicode}", matchXeunicode, actXeunicode},
		{"<xe>{xeunicodefail}", matchXeunicodefail, actXeunicodefail},
		{"<xe>{xeescape}", matchXeescape, actXeescape},
		{"<xe>{xeoctesc}", matchXeoctesc, actXeoctesc},
		{"<xe>{xehexesc}", matchXehexesc, actXehexesc},
		{"<xe>.", matchDot, actAddLit},
	},
	lexXEU: {
		{"<xeu>{xeunicode}", matchXeunicode, actXeuSecond},
		{"<xeu>.", matchDot, actXeuFail},
		{`<xeu>\n`, matchNewlineByte, actXeuFail},
		{"<xeu>{xeunicodefail}", matchXeunicodefail, actXeunicodefail},
	},
	lexXUS: {
		{"<xus>{quote}", matchQuote, actQuoteStop},
		{"<xus>{xqdouble}", literal("''"), actSkip},
		{"<xus>{xqinside}", matchXqinside, actSkip},
	},
	lexXDolq: {
		{"<xdolq>{dolqdelim}", matchDolqdelim, actXdolqDelim},
		{"<xdolq>{dolqinside}", matchDolqinside, actSkip},
		{"<xdolq>{dolqfailed}", matchDolqfailed, actSkip},
		{"<xdolq>.", matchDot, actSkip},
	},
	lexXD: {
		{"<xd>{xdstop}", matchDquote, actXdstop},
		{"<xd>{xddouble}", literal(`""`), actXddouble},
		{"<xd>{xdinside}", matchXdinside, actXdinside},
	},
	lexXUI: {
		{"<xui>{dquote}", matchDquote, actXdstop},
		{"<xui>{xddouble}", literal(`""`), actXddouble},
		{"<xui>{xdinside}", matchXdinside, actXdinside},
	},
}

func lexSQL(text string, standardConformingStrings bool, emit func(sqlToken), hooks *lexHooks) int {
	l := &lexer{text: text, standardConformingStrings: standardConformingStrings, emit: emit, failAt: -1, hooks: hooks}
	for l.pos < len(text) {
		if l.state == lexXQS {
			if n := matchQuotecontinue(l, l.pos); n > 0 {
				actQuotecontinue(l, l.pos, n)
			} else {
				actQuoteStopFail(l, l.pos, 0)
			}
			continue
		}
		best, length := -1, 0
		for r := range lexRules[l.state] {
			if n := lexRules[l.state][r].match(l, l.pos); n > length {
				best, length = r, n
			}
		}
		if best < 0 {
			l.fail()
			l.pos++
			continue
		}
		lexRules[l.state][best].act(l, l.pos, length)
	}
	l.atEOF()
	return l.failAt
}

func (l *lexer) atEOF() {
	switch l.state {
	case lexInitial:
	case lexXQS:
		actQuoteStopFail(l, l.pos, 0)
	case lexXC:
		l.fail()
		l.ret(sqlComment, len(l.text))
	case lexXB:
		l.fail()
		l.ret(sqlString, len(l.text))
	case lexXH:
		l.fail()
		l.ret(sqlString, len(l.text))
	case lexXQ, lexXE, lexXUS:
		l.fail()
		l.ret(l.kind, len(l.text))
	case lexXEU:
		l.fail()
		l.ret(l.kind, len(l.text))
	case lexXDolq:
		l.fail()
		l.ret(sqlDollarString, len(l.text))
	case lexXD, lexXUI:
		l.fail()
		l.ret(l.kind, len(l.text))
	}
}

func (l *lexer) fail() {
	if l.failAt < 0 {
		l.failAt = l.start
	}
}

func (l *lexer) ret(kind sqlTokenKind, end int) {
	token := sqlToken{kind: kind, start: l.start, end: end}
	if kind == sqlQuotedIdentifier {
		token.identifier = l.lit.String()
	}
	l.emit(token)
	l.state = lexInitial
	l.pos = end
}

func isLexSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func isLexNonNewlineSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\f' || c == '\v'
}

func isLexNewline(c byte) bool { return c == '\n' || c == '\r' }

func matchComment(text string, i int) int {
	if !strings.HasPrefix(text[i:], "--") {
		return -1
	}
	j := i + 2
	for j < len(text) && !isLexNewline(text[j]) {
		j++
	}
	return j - i
}

func matchWhitespace(l *lexer, i int) int {
	if isLexSpace(l.text[i]) {
		j := i
		for j < len(l.text) && isLexSpace(l.text[j]) {
			j++
		}
		return j - i
	}
	return matchComment(l.text, i)
}

func matchWhitespaceWithNewline(text string, i int) int {
	j := i
	for j < len(text) {
		if isLexNonNewlineSpace(text[j]) {
			j++
		} else if n := matchComment(text, j); n > 0 {
			j += n
		} else {
			break
		}
	}
	if j >= len(text) || !isLexNewline(text[j]) {
		return -1
	}
	j++
	for j < len(text) {
		if isLexSpace(text[j]) {
			j++
		} else if n := matchComment(text, j); n > 0 && j+n < len(text) && isLexNewline(text[j+n]) {
			j += n + 1
		} else {
			break
		}
	}
	return j - i
}

func matchQuote(l *lexer, i int) int {
	if l.text[i] == '\'' {
		return 1
	}
	return -1
}

func matchQuotecontinue(l *lexer, i int) int {
	n := matchWhitespaceWithNewline(l.text, i)
	if n < 0 || i+n >= len(l.text) || l.text[i+n] != '\'' {
		return -1
	}
	return n + 1
}

func matchXbstart(l *lexer, i int) int { return matchPrefixQuote(l.text, i, "bB", 1) }

func matchXhstart(l *lexer, i int) int { return matchPrefixQuote(l.text, i, "xX", 1) }

func matchXnstart(l *lexer, i int) int { return matchPrefixQuote(l.text, i, "nN", 1) }

func matchXestart(l *lexer, i int) int { return matchPrefixQuote(l.text, i, "eE", 1) }

func matchXusstart(l *lexer, i int) int { return matchPrefixQuote(l.text, i, "uU", 2) }

func matchXuistart(l *lexer, i int) int {
	if i+2 < len(l.text) && (l.text[i] == 'u' || l.text[i] == 'U') && l.text[i+1] == '&' && l.text[i+2] == '"' {
		return 3
	}
	return -1
}

func matchXufailed(l *lexer, i int) int {
	if i+1 < len(l.text) && (l.text[i] == 'u' || l.text[i] == 'U') && l.text[i+1] == '&' {
		return 2
	}
	return -1
}

func matchPrefixQuote(text string, i int, starts string, width int) int {
	if strings.IndexByte(starts, text[i]) < 0 {
		return -1
	}
	if width == 2 && (i+1 >= len(text) || text[i+1] != '&') {
		return -1
	}
	if i+width >= len(text) || text[i+width] != '\'' {
		return -1
	}
	return width + 1
}

func matchXbinside(l *lexer, i int) int { return runUntilByte(l.text, i, '\'') }
func matchXhinside(l *lexer, i int) int { return runUntilByte(l.text, i, '\'') }

func matchXqinside(l *lexer, i int) int { return runUntilByte(l.text, i, '\'') }

func matchXeinside(l *lexer, i int) int {
	j := i
	for j < len(l.text) && l.text[j] != '\\' && l.text[j] != '\'' {
		j++
	}
	if j == i {
		return -1
	}
	return j - i
}

func matchXeescape(l *lexer, i int) int {
	if l.text[i] == '\\' && i+1 < len(l.text) && (l.text[i+1] < '0' || l.text[i+1] > '7') {
		return 2
	}
	return -1
}

func matchXeoctesc(l *lexer, i int) int {
	if l.text[i] != '\\' {
		return -1
	}
	j := i + 1
	for j < len(l.text) && j < i+4 && '0' <= l.text[j] && l.text[j] <= '7' {
		j++
	}
	if j == i+1 {
		return -1
	}
	return j - i
}

func matchXehexesc(l *lexer, i int) int {
	if l.text[i] != '\\' || i+1 >= len(l.text) || l.text[i+1] != 'x' {
		return -1
	}
	j := i + 2
	for j < len(l.text) && j < i+4 && isHexDigit(l.text[j]) {
		j++
	}
	if j == i+2 {
		return -1
	}
	return j - i
}

func matchXeunicode(l *lexer, i int) int {
	if l.text[i] != '\\' || i+1 >= len(l.text) {
		return -1
	}
	want := 0
	switch l.text[i+1] {
	case 'u':
		want = 4
	case 'U':
		want = 8
	default:
		return -1
	}
	if i+2+want > len(l.text) {
		return -1
	}
	for j := i + 2; j < i+2+want; j++ {
		if !isHexDigit(l.text[j]) {
			return -1
		}
	}
	return 2 + want
}

func matchXeunicodefail(l *lexer, i int) int {
	if l.text[i] != '\\' || i+1 >= len(l.text) {
		return -1
	}
	most := 0
	switch l.text[i+1] {
	case 'u':
		most = 3
	case 'U':
		most = 7
	default:
		return -1
	}
	j := i + 2
	for j < len(l.text) && j < i+2+most && isHexDigit(l.text[j]) {
		j++
	}
	return j - i
}

func isDolqStart(c byte) bool { return isIdentStart(c) }
func isDolqCont(c byte) bool  { return isIdentStart(c) || isDigit(c) }

func matchDolqdelim(l *lexer, i int) int {
	if l.text[i] != '$' {
		return -1
	}
	j := i + 1
	if j < len(l.text) && isDolqStart(l.text[j]) {
		for j++; j < len(l.text) && isDolqCont(l.text[j]); j++ {
		}
	}
	if j >= len(l.text) || l.text[j] != '$' {
		return -1
	}
	return j + 1 - i
}

func matchDolqfailed(l *lexer, i int) int {
	if l.text[i] != '$' || i+1 >= len(l.text) || !isDolqStart(l.text[i+1]) {
		return -1
	}
	j := i + 2
	for j < len(l.text) && isDolqCont(l.text[j]) {
		j++
	}
	return j - i
}

func matchDolqinside(l *lexer, i int) int { return runUntilByte(l.text, i, '$') }

func matchDquote(l *lexer, i int) int {
	if l.text[i] == '"' {
		return 1
	}
	return -1
}

func matchXdinside(l *lexer, i int) int { return runUntilByte(l.text, i, '"') }

func matchXcstart(l *lexer, i int) int {
	if !strings.HasPrefix(l.text[i:], "/*") {
		return -1
	}
	return l.opRunTo(i+2) - i
}

func matchXcstop(l *lexer, i int) int {
	if l.text[i] != '*' {
		return -1
	}
	j := i
	for j < len(l.text) && l.text[j] == '*' {
		j++
	}
	if j >= len(l.text) || l.text[j] != '/' {
		return -1
	}
	return j + 1 - i
}

func matchXcinside(l *lexer, i int) int {
	j := i
	for j < len(l.text) && l.text[j] != '*' && l.text[j] != '/' {
		j++
	}
	if j == i {
		return -1
	}
	return j - i
}

func matchStars(l *lexer, i int) int {
	j := i
	for j < len(l.text) && l.text[j] == '*' {
		j++
	}
	if j == i {
		return -1
	}
	return j - i
}

func matchIdentifier(l *lexer, i int) int {
	if i >= len(l.text) || !isIdentStart(l.text[i]) {
		return -1
	}
	j := i + 1
	for j < len(l.text) && isIdentCont(l.text[j]) {
		j++
	}
	return j - i
}

func isSelfChar(c byte) bool { return strings.IndexByte(`,()[].;:+-*/%^<>=`, c) >= 0 }

func matchSelf(l *lexer, i int) int {
	if isSelfChar(l.text[i]) {
		return 1
	}
	return -1
}

type lexHooks struct {
	opCharRead   func()
	opRunScanned func(run opRun, slash, dash int)
}

func (l *lexer) isOpChar(c byte) bool {
	if l.hooks != nil && l.hooks.opCharRead != nil {
		l.hooks.opCharRead()
	}
	return strings.IndexByte("~!@#^&|`?+-*/%<>=", c) >= 0
}

func matchOpChar(l *lexer, i int) int {
	if l.isOpChar(l.text[i]) {
		return 1
	}
	return -1
}

type opRun struct {
	from, to int
	stop     int
	qualify  int
	plus     int
}

func (l *lexer) opRunTo(i int) int {
	if i >= l.op.from && i < l.op.to {
		return l.op.to
	}
	l.op = l.measureOpRun(i)
	return l.op.to
}

func (l *lexer) opRunAt(i int) opRun {
	if i >= l.op.from && i < l.op.stop {
		return l.op
	}
	l.op = l.measureOpRun(i)
	return l.op
}

func (l *lexer) measureOpRun(i int) opRun {
	run := opRun{from: i, to: i, qualify: -1}
	if i >= l.op.from && i < l.op.to {
		run.to = l.op.to
	} else {
		for run.to < len(l.text) && l.isOpChar(l.text[run.to]) {
			run.to++
		}
	}
	run.stop = run.to
	slash := strings.Index(l.text[i:run.to], "/*")
	if slash >= 0 {
		run.stop = i + slash
	}
	dash := strings.Index(l.text[i:run.stop], "--")
	if dash >= 0 {
		run.stop = i + dash
	}
	run.plus = run.stop
	for run.plus > i && (l.text[run.plus-1] == '+' || l.text[run.plus-1] == '-') {
		run.plus--
	}
	for at := run.stop - 2; at >= i; at-- {
		if strings.IndexByte("~!@#^&|`?%", l.text[at]) >= 0 {
			run.qualify = at
			break
		}
	}
	if l.hooks != nil && l.hooks.opRunScanned != nil {
		l.hooks.opRunScanned(run, slash, dash)
	}
	return run
}

func matchOperator(l *lexer, i int) int {
	if to := l.opRunTo(i); to > i {
		return to - i
	}
	return -1
}

func isHexDigit(c byte) bool {
	return isDigit(c) || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}
func isOctDigit(c byte) bool { return '0' <= c && c <= '7' }
func isBinDigit(c byte) bool { return c == '0' || c == '1' }

func matchDecinteger(l *lexer, i int) int { return matchDigits(l.text, i, isDigit) }

func matchDigits(text string, i int, digit func(byte) bool) int {
	if i >= len(text) || !digit(text[i]) {
		return -1
	}
	j := i + 1
	for j < len(text) {
		if digit(text[j]) {
			j++
		} else if text[j] == '_' && j+1 < len(text) && digit(text[j+1]) {
			j += 2
		} else {
			break
		}
	}
	return j - i
}

func matchHexinteger(l *lexer, i int) int { return matchRadixInteger(l.text, i, "xX", isHexDigit) }

func matchOctinteger(l *lexer, i int) int { return matchRadixInteger(l.text, i, "oO", isOctDigit) }

func matchBininteger(l *lexer, i int) int { return matchRadixInteger(l.text, i, "bB", isBinDigit) }

func matchRadixInteger(text string, i int, marks string, digit func(byte) bool) int {
	if text[i] != '0' || i+1 >= len(text) || strings.IndexByte(marks, text[i+1]) < 0 {
		return -1
	}
	j := i + 2
	for j < len(text) {
		if digit(text[j]) {
			j++
		} else if text[j] == '_' && j+1 < len(text) && digit(text[j+1]) {
			j += 2
		} else {
			break
		}
	}
	if j == i+2 {
		return -1
	}
	return j - i
}

func matchHexfail(l *lexer, i int) int { return matchRadixFail(l.text, i, "xX") }
func matchOctfail(l *lexer, i int) int { return matchRadixFail(l.text, i, "oO") }
func matchBinfail(l *lexer, i int) int { return matchRadixFail(l.text, i, "bB") }

func matchRadixFail(text string, i int, marks string) int {
	if text[i] != '0' || i+1 >= len(text) || strings.IndexByte(marks, text[i+1]) < 0 {
		return -1
	}
	if i+2 < len(text) && text[i+2] == '_' {
		return 3
	}
	return 2
}

func matchNumeric(l *lexer, i int) int {
	if l.text[i] == '.' {
		if n := matchDecinteger(l, i+1); n > 0 {
			return 1 + n
		}
		return -1
	}
	whole := matchDecinteger(l, i)
	if whole < 0 || i+whole >= len(l.text) || l.text[i+whole] != '.' {
		return -1
	}
	n := whole + 1
	if part := matchDigits(l.text, i+n, isDigit); part > 0 {
		n += part
	}
	return n
}

func matchNumericfail(l *lexer, i int) int {
	whole := matchDecinteger(l, i)
	if whole < 0 || !strings.HasPrefix(l.text[i+whole:], "..") {
		return -1
	}
	return whole + 2
}

func matchReal(l *lexer, i int) int {
	n := matchRealMantissa(l, i)
	if n < 0 {
		return -1
	}
	j := i + n
	if j >= len(l.text) || (l.text[j] != 'e' && l.text[j] != 'E') {
		return -1
	}
	j++
	if j < len(l.text) && (l.text[j] == '-' || l.text[j] == '+') {
		j++
	}
	exponent := matchDecinteger(l, j)
	if exponent < 0 {
		return -1
	}
	return j + exponent - i
}

func matchRealfail(l *lexer, i int) int {
	n := matchRealMantissa(l, i)
	if n < 0 {
		return -1
	}
	j := i + n
	if j >= len(l.text) || (l.text[j] != 'e' && l.text[j] != 'E') {
		return -1
	}
	j++
	if j >= len(l.text) || (l.text[j] != '-' && l.text[j] != '+') {
		return -1
	}
	return j + 1 - i
}

func matchRealMantissa(l *lexer, i int) int {
	n := matchNumeric(l, i)
	if whole := matchDecinteger(l, i); whole > n {
		n = whole
	}
	return n
}

func matchIntegerJunk(l *lexer, i int) int { return matchJunk(l, i, matchDecinteger(l, i)) }

func matchNumericJunk(l *lexer, i int) int { return matchJunk(l, i, matchNumeric(l, i)) }

func matchRealJunk(l *lexer, i int) int { return matchJunk(l, i, matchReal(l, i)) }

func matchJunk(l *lexer, i, n int) int {
	if n < 0 {
		return -1
	}
	end := i + n
	run := end
	for run > i && (isDigit(l.text[run-1]) || l.text[run-1] == '_') {
		run--
	}
	if at := strings.IndexByte(l.text[run:end], '_'); at >= 0 {
		end = run + at
	}
	name := matchIdentifier(l, end)
	if name < 0 {
		return -1
	}
	return end + name - i
}

func matchParam(l *lexer, i int) int {
	if l.text[i] != '$' {
		return -1
	}
	j := i + 1
	for j < len(l.text) && isDigit(l.text[j]) {
		j++
	}
	if j == i+1 {
		return -1
	}
	return j - i
}

func matchParamJunk(l *lexer, i int) int {
	n := matchParam(l, i)
	if n < 0 {
		return -1
	}
	name := matchIdentifier(l, i+n)
	if name < 0 {
		return -1
	}
	return n + name
}

func matchOther(l *lexer, i int) int { return matchDot(l, i) }

func matchDot(l *lexer, i int) int {
	if l.text[i] == '\n' {
		return -1
	}
	return 1
}

func matchNewlineByte(l *lexer, i int) int {
	if l.text[i] == '\n' {
		return 1
	}
	return -1
}

func literal(s string) func(*lexer, int) int {
	return func(l *lexer, i int) int {
		if strings.HasPrefix(l.text[i:], s) {
			return len(s)
		}
		return -1
	}
}

func runUntilByte(text string, i int, stop byte) int {
	j := i
	for j < len(text) && text[j] != stop {
		j++
	}
	if j == i {
		return -1
	}
	return j - i
}

func actWhitespace(l *lexer, i, n int) {
	if l.text[i] == '-' {
		l.start = i
		l.ret(sqlComment, i+n)
		return
	}
	for j := i; j < i+n; j++ {
		l.emit(sqlToken{kind: sqlSpace, start: j, end: j + 1})
	}
	l.pos = i + n
}

func actXcstart(l *lexer, i, n int) {
	l.start = i
	l.depth = 0
	l.state = lexXC
	l.pos = i + 2
}

func actXcDeeper(l *lexer, i, n int) {
	l.depth++
	l.pos = i + 2
}

func actXcstop(l *lexer, i, n int) {
	if l.depth <= 0 {
		l.ret(sqlComment, i+n)
		return
	}
	l.depth--
	l.pos = i + n
}

func actXbstart(l *lexer, i, n int) { l.beginLiteral(i, n, lexXB, sqlString) }

func actXhstart(l *lexer, i, n int) { l.beginLiteral(i, n, lexXH, sqlString) }

func actXnstart(l *lexer, i, n int) {
	l.start = i
	l.ret(sqlWord, i+1)
}

func actXqstart(l *lexer, i, n int) {
	l.sawNonASCII = false
	if l.standardConformingStrings {
		l.beginLiteral(i, n, lexXQ, sqlString)
	} else {
		l.beginLiteral(i, n, lexXE, sqlString)
	}
}

func actXestart(l *lexer, i, n int) {
	l.sawNonASCII = false
	l.beginLiteral(i, n, lexXE, sqlString)
}

func actXusstart(l *lexer, i, n int) {
	l.beginLiteral(i, n, lexXUS, sqlUnicodeEscape)
	if !l.standardConformingStrings {
		l.fail()
	}
}

func (l *lexer) beginLiteral(i, n int, state lexState, kind sqlTokenKind) {
	l.start = i
	l.kind = kind
	l.state = state
	l.lit.Reset()
	l.pos = i + n
}

func actQuoteStop(l *lexer, i, n int) {
	l.before = l.state
	l.state = lexXQS
	l.pos = i + n
}

func actQuotecontinue(l *lexer, i, n int) {
	l.state = l.before
	l.pos = i + n
}

func actQuoteStopFail(l *lexer, i, n int) {
	if (l.before == lexXQ || l.before == lexXE) && l.sawNonASCII && !verifymbstr(l.lit.String()) {
		l.fail()
	}
	l.ret(l.kind, i)
}

func verifymbstr(literal string) bool {
	return strings.IndexByte(literal, 0) < 0 && utf8.ValidString(literal)
}

func actXeunicode(l *lexer, i, n int) {
	c := hexValue(l.text[i+2 : i+n])
	switch {
	case c >= 0xD800 && c <= 0xDBFF:
		l.utf16First = c
		l.state = lexXEU
	case c >= 0xDC00 && c <= 0xDFFF:
		l.fail()
	default:
		l.addUnicode(c)
	}
	l.pos = i + n
}

func actXeuSecond(l *lexer, i, n int) {
	c := hexValue(l.text[i+2 : i+n])
	if c < 0xDC00 || c > 0xDFFF {
		l.fail()
	}
	l.addUnicode(0x10000 + (l.utf16First-0xD800)*0x400 + (c - 0xDC00))
	l.state = lexXE
	l.pos = i + n
}

func actXeuFail(l *lexer, i, n int) {
	l.fail()
	l.pos = i + n
}

func actXeunicodefail(l *lexer, i, n int) {
	l.fail()
	l.pos = i + n
}

func hexValue(s string) int {
	v := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case isDigit(c):
			v = v*16 + int(c-'0')
		case 'a' <= c && c <= 'f':
			v = v*16 + int(c-'a') + 10
		default:
			v = v*16 + int(c-'A') + 10
		}
	}
	return v
}

func (l *lexer) addUnicode(c int) {
	if c <= 0 || c > 0x10FFFF {
		l.fail()
		return
	}
	l.lit.WriteRune(rune(c))
}

func octValue(s string) int {
	v := 0
	for i := range len(s) {
		v = v*8 + int(s[i]-'0')
	}
	return v
}

func actXqdouble(l *lexer, i, n int) {
	l.lit.WriteByte('\'')
	l.pos = i + n
}

func actAddLit(l *lexer, i, n int) {
	l.lit.WriteString(l.text[i : i+n])
	l.pos = i + n
}

func actXeescape(l *lexer, i, n int) {
	c := l.text[i+1]
	switch c {
	case 'b':
		c = '\b'
	case 'f':
		c = '\f'
	case 'n':
		c = '\n'
	case 'r':
		c = '\r'
	case 't':
		c = '\t'
	case 'v':
		c = '\v'
	}
	l.addEscaped(i, n, c)
}

func actXeoctesc(l *lexer, i, n int) { l.addEscaped(i, n, byte(octValue(l.text[i+1:i+n]))) }

func actXehexesc(l *lexer, i, n int) { l.addEscaped(i, n, byte(hexValue(l.text[i+2:i+n]))) }

func (l *lexer) addEscaped(i, n int, c byte) {
	l.lit.WriteByte(c)
	if c == 0 || c >= 0x80 {
		l.sawNonASCII = true
	}
	l.pos = i + n
}

func actDolqdelim(l *lexer, i, n int) {
	l.start = i
	l.kind = sqlDollarString
	l.dolq = l.text[i : i+n]
	l.state = lexXDolq
	l.pos = i + n
}

func actDolqfailed(l *lexer, i, n int) {
	l.start = i
	l.ret(sqlOther, i+1)
}

func actXdolqDelim(l *lexer, i, n int) {
	if l.text[i:i+n] == l.dolq {
		l.ret(sqlDollarString, i+n)
		return
	}
	l.pos = i + n - 1
}

func actXdstart(l *lexer, i, n int) {
	l.start = i
	l.kind = sqlQuotedIdentifier
	l.lit.Reset()
	l.state = lexXD
	l.pos = i + n
}

func actXuistart(l *lexer, i, n int) {
	l.start = i
	l.kind = sqlUnicodeEscape
	l.lit.Reset()
	l.state = lexXUI
	l.pos = i + n
}

func actXufailed(l *lexer, i, n int) {
	l.start = i
	l.ret(sqlWord, i+1)
}

func actXdstop(l *lexer, i, n int) {
	if l.lit.Len() == 0 {
		l.fail()
	}
	l.ret(l.kind, i+n)
}

func actXddouble(l *lexer, i, n int) {
	l.lit.WriteByte('"')
	l.pos = i + n
}

func actXdinside(l *lexer, i, n int) {
	l.lit.WriteString(l.text[i : i+n])
	l.pos = i + n
}

func actSkip(l *lexer, i, n int) { l.pos = i + n }

func actOneToken(kind sqlTokenKind) func(*lexer, int, int) {
	return func(l *lexer, i, n int) {
		l.start = i
		l.ret(kind, i+n)
	}
}

func actParam(l *lexer, i, n int) {
	l.start = i
	if _, err := strconv.ParseInt(l.text[i+1:i+n], 10, 32); err != nil {
		l.fail()
	}
	l.ret(sqlParam, i+n)
}

func actJunk(kind sqlTokenKind) func(*lexer, int, int) {
	return func(l *lexer, i, n int) {
		l.start = i
		l.fail()
		l.ret(kind, i+n)
	}
}

func actNumericfail(l *lexer, i, n int) {
	l.start = i
	l.ret(sqlNumber, i+n-2)
}

const namedatalen = 64

func actOperator(l *lexer, i, n int) {
	run := l.opRunAt(i)
	nchars := run.stop - i
	if nchars > 1 && (l.text[i+nchars-1] == '+' || l.text[i+nchars-1] == '-') && run.qualify < i {
		nchars = max(1, run.plus-i)
	}
	l.start = i
	if nchars >= namedatalen {
		l.fail()
	}
	l.ret(sqlOther, i+nchars)
}
