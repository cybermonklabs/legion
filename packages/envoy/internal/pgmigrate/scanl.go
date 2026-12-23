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
	before lexState // yyextra->state_before_str_stop
	depth  int      // yyextra->xcdepth
	dolq   string   // yyextra->dolqstart

	// litFrom, litTo and lit are yyextra->literalbuf, which startlit() empties and addlit() and
	// addlitchar() fill. While the literal is one run of the text, it is text[litFrom:litTo] and
	// no byte of it is copied; the first byte added that is not the next byte of that run - an
	// escape's, a doubled quote's, the next part after a quote continuation - copies the run into
	// lit, which holds the literal from then on (litCopied). So a quoted identifier or an E'…'
	// literal that holds no such byte costs its reader no allocation.
	litFrom, litTo int
	lit            strings.Builder
	litCopied      bool

	// emit is handed every token in order (lexSQL). A TokenReader, which pulls its tokens one at a
	// time, gives none: ret then keeps the token in tok and sets have, and a run of space is
	// handed to nobody (actWhitespace).
	emit func(sqlToken)
	tok  sqlToken
	have bool

	sawNonASCII bool

	utf16First int

	op opRun

	hooks *lexHooks

	failAt int
}

// lexRule is one rule of scan.l's rules section: the name of its pattern as scan.l spells it, its
// pattern (lexMatcher) and its action (lexAction).
type lexRule struct {
	name    string
	matcher lexMatcher
	action  lexAction
}

// match is the length of the rule's match at i: -1 for no match, which a zero-length match is
// also reported as, flex never choosing one here.
func (r lexRule) match(l *lexer, i int) int { return r.matcher.match(l, i) }

// act takes the rule's action on the n bytes it matched at i.
func (r lexRule) act(l *lexer, i, n int) { r.action.act(l, i, n) }

var lexRules = [lexStates][]lexRule{
	lexInitial: {
		{"{whitespace}", matcherWhitespace, actionWhitespace},
		{"{xcstart}", matcherXcstart, actionXcstart},
		{"{xbstart}", matcherXbstart, actionXbstart},
		{"{xhstart}", matcherXhstart, actionXhstart},
		{"{xnstart}", matcherXnstart, actionXnstart},
		{"{xqstart}", matcherQuote, actionXqstart},
		{"{xestart}", matcherXestart, actionXestart},
		{"{xusstart}", matcherXusstart, actionXusstart},
		{"{dolqdelim}", matcherDolqdelim, actionDolqdelim},
		{"{dolqfailed}", matcherDolqfailed, actionDolqfailed},
		{"{xdstart}", matcherDquote, actionXdstart},
		{"{xuistart}", matcherXuistart, actionXuistart},
		{"{xufailed}", matcherXufailed, actionXufailed},
		{"{typecast}", matcherTypecast, actionOther},
		{"{dot_dot}", matcherDotDot, actionOther},
		{"{colon_equals}", matcherColonEquals, actionOther},
		{"{equals_greater}", matcherEqualsGreater, actionOther},
		{"{less_equals}", matcherLessEquals, actionOther},
		{"{greater_equals}", matcherGreaterEquals, actionOther},
		{"{less_greater}", matcherLessGreater, actionOther},
		{"{not_equals}", matcherNotEquals, actionOther},
		{"{self}", matcherSelf, actionOther},
		{"{operator}", matcherOperator, actionOperator},
		{"{param}", matcherParam, actionParam},
		{"{param_junk}", matcherParamJunk, actionParamJunk},
		{"{decinteger}", matcherDecinteger, actionNumber},
		{"{hexinteger}", matcherHexinteger, actionNumber},
		{"{octinteger}", matcherOctinteger, actionNumber},
		{"{bininteger}", matcherBininteger, actionNumber},
		{"{hexfail}", matcherHexfail, actionNumberJunk},
		{"{octfail}", matcherOctfail, actionNumberJunk},
		{"{binfail}", matcherBinfail, actionNumberJunk},
		{"{numeric}", matcherNumeric, actionNumber},
		{"{numericfail}", matcherNumericfail, actionNumericfail},
		{"{real}", matcherReal, actionNumber},
		{"{realfail}", matcherRealfail, actionNumberJunk},
		{"{integer_junk}", matcherIntegerJunk, actionNumberJunk},
		{"{numeric_junk}", matcherNumericJunk, actionNumberJunk},
		{"{real_junk}", matcherRealJunk, actionNumberJunk},
		{"{identifier}", matcherIdentifier, actionWord},
		{"{other}", matcherOther, actionOther},
	},
	lexXC: {
		{"<xc>{xcstart}", matcherXcstart, actionXcDeeper},
		{"<xc>{xcstop}", matcherXcstop, actionXcstop},
		{"<xc>{xcinside}", matcherXcinside, actionSkip},
		{"<xc>{op_chars}", matcherOpChar, actionSkip},
		{`<xc>\*+`, matcherStars, actionSkip},
	},
	lexXB: {
		{"<xb>{xbinside}", matcherXbinside, actionSkip},
		{"<xb>{quote}", matcherQuote, actionQuoteStop},
	},
	lexXH: {
		{"<xh>{xhinside}", matcherXhinside, actionSkip},
		{"<xh>{quote}", matcherQuote, actionQuoteStop},
	},
	lexXQ: {
		{"<xq>{quote}", matcherQuote, actionQuoteStop},
		{"<xq>{xqdouble}", matcherXqdouble, actionSkip},
		{"<xq>{xqinside}", matcherXqinside, actionSkip},
	},
	lexXE: {
		{"<xe>{quote}", matcherQuote, actionQuoteStop},
		{"<xe>{xqdouble}", matcherXqdouble, actionXqdouble},
		{"<xe>{xeinside}", matcherXeinside, actionAddLit},
		{"<xe>{xeunicode}", matcherXeunicode, actionXeunicode},
		{"<xe>{xeunicodefail}", matcherXeunicodefail, actionXeunicodefail},
		{"<xe>{xeescape}", matcherXeescape, actionXeescape},
		{"<xe>{xeoctesc}", matcherXeoctesc, actionXeoctesc},
		{"<xe>{xehexesc}", matcherXehexesc, actionXehexesc},
		{"<xe>.", matcherDot, actionAddLit},
	},
	lexXEU: {
		{"<xeu>{xeunicode}", matcherXeunicode, actionXeuSecond},
		{"<xeu>.", matcherDot, actionXeuFail},
		{`<xeu>\n`, matcherNewlineByte, actionXeuFail},
		{"<xeu>{xeunicodefail}", matcherXeunicodefail, actionXeunicodefail},
	},
	lexXUS: {
		{"<xus>{quote}", matcherQuote, actionQuoteStop},
		{"<xus>{xqdouble}", matcherXqdouble, actionSkip},
		{"<xus>{xqinside}", matcherXqinside, actionSkip},
	},
	lexXDolq: {
		{"<xdolq>{dolqdelim}", matcherDolqdelim, actionXdolqDelim},
		{"<xdolq>{dolqinside}", matcherDolqinside, actionSkip},
		{"<xdolq>{dolqfailed}", matcherDolqfailed, actionSkip},
		{"<xdolq>.", matcherDot, actionSkip},
	},
	lexXD: {
		{"<xd>{xdstop}", matcherDquote, actionXdstop},
		{"<xd>{xddouble}", matcherXddouble, actionXddouble},
		{"<xd>{xdinside}", matcherXdinside, actionXdinside},
	},
	lexXUI: {
		{"<xui>{dquote}", matcherDquote, actionXdstop},
		{"<xui>{xddouble}", matcherXddouble, actionXddouble},
		{"<xui>{xdinside}", matcherXdinside, actionXdinside},
	},
}

func lexSQL(text string, standardConformingStrings bool, emit func(sqlToken), hooks *lexHooks) int {
	l := lexer{text: text, standardConformingStrings: standardConformingStrings, emit: emit, failAt: -1, hooks: hooks}
	for l.pos < len(text) {
		l.step()
	}
	l.atEOF()
	return l.failAt
}

// step reads at the scan position, which is before the end of the text, as flex reads there: it
// takes the action of the rule with the longest match, the earliest rule of the file in a tie.
// It asks only the rules of the state that can begin with the byte there (lexCandidates), and of
// those only the ones that can still win (lexCandidate.mayWin), which is what makes it cheap: a
// letter is read by asking {identifier} alone rather than every rule of INITIAL, and the dot of
// a.b by asking {self} alone rather than {self} and the five numbers a dot can begin. lexSQL and
// a TokenReader read a text through it alike.
//
// The patterns most tokens are read by - {identifier}, {whitespace} and {self} - and the actions
// they take are called by name ahead of lexMatcher.match and lexAction.act, which call the same
// functions through a jump table: a call by name is a direct call, and actOneToken's is inlined.
// On the statements BenchmarkBind binds, a TokenReader read them about an eighth faster so.
func (l *lexer) step() {
	if l.state == lexXQS {
		// <xqs>{quotecontinue} is the only rule of this state with an action of its own.
		// <xqs>{quotecontinuefail}, <xqs>{other} and <xqs><<EOF>> share one action: throw
		// everything after the end quote back with yyless(0) and return the literal. That
		// action runs wherever {quotecontinue} does not match, so the three need no patterns
		// of their own and lexRules holds no row for this state.
		if n := matchQuotecontinue(l, l.pos); n > 0 {
			actQuotecontinue(l, l.pos, n)
		} else {
			actQuoteStopFail(l, l.pos, 0)
		}
		return
	}
	at, next := l.pos, -1
	if at+1 < len(l.text) {
		next = int(l.text[at+1])
	}
	var action lexAction
	length := 0
	candidates := lexCandidates[l.state][l.text[at]]
	for i := range candidates {
		// flex takes the longest match, and the earliest rule of the file in a tie.
		if candidate := &candidates[i]; candidate.mayWin(length, next) {
			// By name first, as step's comment says.
			var n int
			switch candidate.matcher {
			case matcherIdentifier:
				n = matchIdentifier(l, at)
			case matcherWhitespace:
				n = matchWhitespace(l, at)
			case matcherSelf:
				n = matchSelf(l, at)
			default:
				n = candidate.matcher.match(l, at)
			}
			if n > length {
				action, length = candidate.action, n
			}
		}
	}
	if length == 0 {
		// No rule of this state matches. Every state of scan.l has a rule for any one byte, so
		// this is a state of this reading that has lost one, and the byte it cannot read is a
		// byte whose meaning it does not know: a carriage return in <xeu> was exactly that, and
		// skipping it printed the tail of a refused statement. Failing here covers the rest of
		// the text, which is the answer a reading that cannot go on owes, and taking the byte
		// keeps the reading finite.
		l.fail()
		l.pos++
		return
	}
	switch action {
	case actionWord:
		actOneToken(l, at, length, sqlWord)
	case actionWhitespace:
		actWhitespace(l, at, length)
	case actionOther:
		actOneToken(l, at, length, sqlOther)
	default:
		action.act(l, at, length)
	}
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

// ret writes tok field by field: a token built whole and then copied in is stored a word at a time
// and read back in wider loads, which the processor cannot forward from those stores, and that
// stall was a sixth of a TokenReader's time.
func (l *lexer) ret(kind sqlTokenKind, end int) {
	identifier := ""
	if kind == sqlQuotedIdentifier {
		identifier = l.literal()
	}
	if l.emit != nil {
		l.emit(sqlToken{kind: kind, start: l.start, end: end, identifier: identifier})
	} else {
		l.tok.kind, l.tok.start, l.tok.end, l.tok.identifier = kind, l.start, end, identifier
		l.have = true
	}
	l.state = lexInitial
	l.pos = end
}

// startlit is scan.l's startlit(): the literal is empty.
func (l *lexer) startlit() {
	l.litFrom, l.litTo, l.litCopied = 0, 0, false
	l.lit.Reset()
}

// addlit is addlit(yytext, yyleng) of the n bytes of the text at i. Bytes that carry on the run
// the literal is are taken as that run (lexer.litFrom).
func (l *lexer) addlit(i, n int) {
	switch {
	case l.litCopied:
		l.lit.WriteString(l.text[i : i+n])
	case l.litFrom == l.litTo:
		l.litFrom, l.litTo = i, i+n
	case l.litTo == i:
		l.litTo = i + n
	default:
		l.copylit()
		l.lit.WriteString(l.text[i : i+n])
	}
}

// addlitchar is addlitchar(c): a byte that is no byte of the text where it stands.
func (l *lexer) addlitchar(c byte) {
	l.copylit()
	l.lit.WriteByte(c)
}

// copylit copies the run of the text the literal is into lit, which holds the literal from then
// on.
func (l *lexer) copylit() {
	if !l.litCopied {
		l.lit.WriteString(l.text[l.litFrom:l.litTo])
		l.litCopied = true
	}
}

// literal is the literal startlit() began, as addlit() and addlitchar() made it.
func (l *lexer) literal() string {
	if l.litCopied {
		return l.lit.String()
	}
	return l.text[l.litFrom:l.litTo]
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

func isLexOpChar(c byte) bool { return strings.IndexByte("~!@#^&|`?+-*/%<>=", c) >= 0 }

// isOpChar is isLexOpChar asked by this reading, which its hooks count (lexHooks). The first
// bytes of {operator} and <xc>{op_chars} (lexMatcher.begins) are not asked by a reading, and
// ask isLexOpChar.
func (l *lexer) isOpChar(c byte) bool {
	if l.hooks != nil && l.hooks.opCharRead != nil {
		l.hooks.opCharRead()
	}
	return isLexOpChar(c)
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

// matchLiteral matches one fixed string, for the rules scan.l spells out: "::", "..", ":=", "=>",
// "<=", ">=", "<>", "!=", {xqdouble} and {xddouble} (lexLiterals).
func matchLiteral(text string, i int, s string) int {
	if strings.HasPrefix(text[i:], s) {
		return len(s)
	}
	return -1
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

// lexMatcher is one pattern of lexRules: a definition of the definitions section above, or a
// pattern the rules section spells out (<xc>\*+, <xeu>\n and the dot of <xe>, <xeu> and
// <xdolq>). Its match calls the matcher written above for it by name rather than through a func
// value, as do lexAction's act and its action: a call through a func value is one the compiler
// cannot see into, so the lexer handed to it would be moved to the heap, where a TokenReader
// keeps its lexer in its caller's own variable and allocates nothing.
type lexMatcher uint8

const (
	matcherWhitespace lexMatcher = iota
	matcherXcstart
	matcherXbstart
	matcherXhstart
	matcherXnstart
	matcherQuote
	matcherXestart
	matcherXusstart
	matcherDolqdelim
	matcherDolqfailed
	matcherDquote
	matcherXuistart
	matcherXufailed
	matcherTypecast
	matcherDotDot
	matcherColonEquals
	matcherEqualsGreater
	matcherLessEquals
	matcherGreaterEquals
	matcherLessGreater
	matcherNotEquals
	matcherSelf
	matcherOperator
	matcherParam
	matcherParamJunk
	matcherDecinteger
	matcherHexinteger
	matcherOctinteger
	matcherBininteger
	matcherHexfail
	matcherOctfail
	matcherBinfail
	matcherNumeric
	matcherNumericfail
	matcherReal
	matcherRealfail
	matcherIntegerJunk
	matcherNumericJunk
	matcherRealJunk
	matcherIdentifier
	matcherOther
	matcherXcstop
	matcherXcinside
	matcherOpChar
	matcherStars
	matcherXbinside
	matcherXhinside
	matcherXqdouble
	matcherXqinside
	matcherXeinside
	matcherXeunicode
	matcherXeunicodefail
	matcherXeescape
	matcherXeoctesc
	matcherXehexesc
	matcherDot
	matcherNewlineByte
	matcherDolqinside
	matcherXddouble
	matcherXdinside
	lexMatchers
)

// lexLiterals holds the string of each pattern that is one fixed string (matchLiteral).
var lexLiterals = [lexMatchers]string{
	matcherTypecast:      "::", // typecast "::"
	matcherDotDot:        "..", // dot_dot \.\.
	matcherColonEquals:   ":=", // colon_equals ":="
	matcherEqualsGreater: "=>", // equals_greater "=>"
	matcherLessEquals:    "<=", // less_equals "<="
	matcherGreaterEquals: ">=", // greater_equals ">="
	matcherLessGreater:   "<>", // less_greater "<>"
	matcherNotEquals:     "!=", // not_equals "!="
	matcherXqdouble:      "''", // xqdouble {quote}{quote}
	matcherXddouble:      `""`, // xddouble {dquote}{dquote}
}

// match is the length of m's match at i, or -1 (lexRule.match).
func (m lexMatcher) match(l *lexer, i int) int {
	switch m {
	case matcherWhitespace:
		return matchWhitespace(l, i)
	case matcherXcstart:
		return matchXcstart(l, i)
	case matcherXbstart:
		return matchXbstart(l, i)
	case matcherXhstart:
		return matchXhstart(l, i)
	case matcherXnstart:
		return matchXnstart(l, i)
	case matcherQuote:
		return matchQuote(l, i)
	case matcherXestart:
		return matchXestart(l, i)
	case matcherXusstart:
		return matchXusstart(l, i)
	case matcherDolqdelim:
		return matchDolqdelim(l, i)
	case matcherDolqfailed:
		return matchDolqfailed(l, i)
	case matcherDquote:
		return matchDquote(l, i)
	case matcherXuistart:
		return matchXuistart(l, i)
	case matcherXufailed:
		return matchXufailed(l, i)
	case matcherTypecast, matcherDotDot, matcherColonEquals, matcherEqualsGreater, matcherLessEquals,
		matcherGreaterEquals, matcherLessGreater, matcherNotEquals, matcherXqdouble, matcherXddouble:
		return matchLiteral(l.text, i, lexLiterals[m])
	case matcherSelf:
		return matchSelf(l, i)
	case matcherOperator:
		return matchOperator(l, i)
	case matcherParam:
		return matchParam(l, i)
	case matcherParamJunk:
		return matchParamJunk(l, i)
	case matcherDecinteger:
		return matchDecinteger(l, i)
	case matcherHexinteger:
		return matchHexinteger(l, i)
	case matcherOctinteger:
		return matchOctinteger(l, i)
	case matcherBininteger:
		return matchBininteger(l, i)
	case matcherHexfail:
		return matchHexfail(l, i)
	case matcherOctfail:
		return matchOctfail(l, i)
	case matcherBinfail:
		return matchBinfail(l, i)
	case matcherNumeric:
		return matchNumeric(l, i)
	case matcherNumericfail:
		return matchNumericfail(l, i)
	case matcherReal:
		return matchReal(l, i)
	case matcherRealfail:
		return matchRealfail(l, i)
	case matcherIntegerJunk:
		return matchIntegerJunk(l, i)
	case matcherNumericJunk:
		return matchNumericJunk(l, i)
	case matcherRealJunk:
		return matchRealJunk(l, i)
	case matcherIdentifier:
		return matchIdentifier(l, i)
	case matcherOther:
		return matchOther(l, i)
	case matcherXcstop:
		return matchXcstop(l, i)
	case matcherXcinside:
		return matchXcinside(l, i)
	case matcherOpChar:
		return matchOpChar(l, i)
	case matcherStars:
		return matchStars(l, i)
	case matcherXbinside:
		return matchXbinside(l, i)
	case matcherXhinside:
		return matchXhinside(l, i)
	case matcherXqinside:
		return matchXqinside(l, i)
	case matcherXeinside:
		return matchXeinside(l, i)
	case matcherXeunicode:
		return matchXeunicode(l, i)
	case matcherXeunicodefail:
		return matchXeunicodefail(l, i)
	case matcherXeescape:
		return matchXeescape(l, i)
	case matcherXeoctesc:
		return matchXeoctesc(l, i)
	case matcherXehexesc:
		return matchXehexesc(l, i)
	case matcherDot:
		return matchDot(l, i)
	case matcherNewlineByte:
		return matchNewlineByte(l, i)
	case matcherDolqinside:
		return matchDolqinside(l, i)
	case matcherXdinside:
		return matchXdinside(l, i)
	}
	panic("pgmigrate: lexMatcher " + strconv.Itoa(int(m)) + " has no matcher")
}

func actWhitespace(l *lexer, i, n int) {
	if l.text[i] == '-' {
		l.start = i
		l.ret(sqlComment, i+n)
		return
	}
	if l.emit != nil {
		for j := i; j < i+n; j++ {
			l.emit(sqlToken{kind: sqlSpace, start: j, end: j + 1})
		}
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
	l.startlit()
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
	if (l.before == lexXQ || l.before == lexXE) && l.sawNonASCII && !verifymbstr(l.literal()) {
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
	l.copylit()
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
	l.addlitchar('\'')
	l.pos = i + n
}

func actAddLit(l *lexer, i, n int) {
	l.addlit(i, n)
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
	l.addlitchar(c)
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
	l.startlit()
	l.state = lexXD
	l.pos = i + n
}

func actXuistart(l *lexer, i, n int) {
	l.start = i
	l.kind = sqlUnicodeEscape
	l.startlit()
	l.state = lexXUI
	l.pos = i + n
}

func actXufailed(l *lexer, i, n int) {
	l.start = i
	l.ret(sqlWord, i+1)
}

func actXdstop(l *lexer, i, n int) {
	if l.literal() == "" {
		l.fail()
	}
	l.ret(l.kind, i+n)
}

func actXddouble(l *lexer, i, n int) {
	l.addlitchar('"')
	l.pos = i + n
}

func actXdinside(l *lexer, i, n int) {
	l.addlit(i, n)
	l.pos = i + n
}

func actSkip(l *lexer, i, n int) { l.pos = i + n }

// actOneToken is the action of a rule that returns one token of kind, the text it matched.
func actOneToken(l *lexer, i, n int, kind sqlTokenKind) {
	l.start = i
	l.ret(kind, i+n)
}

func actParam(l *lexer, i, n int) {
	l.start = i
	if _, err := strconv.ParseInt(l.text[i+1:i+n], 10, 32); err != nil {
		l.fail()
	}
	l.ret(sqlParam, i+n)
}

// actJunk is the action of a rule scan.l raises an error from and reads nothing further after,
// which returns one token of kind: {param_junk}, {hexfail}, {octfail}, {binfail}, {realfail},
// {integer_junk}, {numeric_junk} and {real_junk}. Postgres stops here; lexSQL records where and
// reads on, so that a reader which only wants tokens is not cut short by a text Postgres would
// have refused.
func actJunk(l *lexer, i, n int, kind sqlTokenKind) {
	l.start = i
	l.fail()
	l.ret(kind, i+n)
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

// lexAction is one action of lexRules, the action function above that its act calls by name
// (lexMatcher says why by name). actionOther, actionNumber and actionWord are actOneToken of
// sqlOther, sqlNumber and sqlWord; actionParamJunk and actionNumberJunk are actJunk of sqlParam
// and sqlNumber.
type lexAction uint8

const (
	actionWhitespace lexAction = iota
	actionXcstart
	actionXbstart
	actionXhstart
	actionXnstart
	actionXqstart
	actionXestart
	actionXusstart
	actionDolqdelim
	actionDolqfailed
	actionXdstart
	actionXuistart
	actionXufailed
	actionOther
	actionOperator
	actionParam
	actionParamJunk
	actionNumber
	actionNumberJunk
	actionNumericfail
	actionWord
	actionXcDeeper
	actionXcstop
	actionSkip
	actionQuoteStop
	actionXqdouble
	actionAddLit
	actionXeunicode
	actionXeunicodefail
	actionXeescape
	actionXeoctesc
	actionXehexesc
	actionXeuSecond
	actionXeuFail
	actionXdolqDelim
	actionXdstop
	actionXddouble
	actionXdinside
)

// act takes a's action on the n bytes matched at i (lexRule.act).
func (a lexAction) act(l *lexer, i, n int) {
	switch a {
	case actionWhitespace:
		actWhitespace(l, i, n)
	case actionXcstart:
		actXcstart(l, i, n)
	case actionXbstart:
		actXbstart(l, i, n)
	case actionXhstart:
		actXhstart(l, i, n)
	case actionXnstart:
		actXnstart(l, i, n)
	case actionXqstart:
		actXqstart(l, i, n)
	case actionXestart:
		actXestart(l, i, n)
	case actionXusstart:
		actXusstart(l, i, n)
	case actionDolqdelim:
		actDolqdelim(l, i, n)
	case actionDolqfailed:
		actDolqfailed(l, i, n)
	case actionXdstart:
		actXdstart(l, i, n)
	case actionXuistart:
		actXuistart(l, i, n)
	case actionXufailed:
		actXufailed(l, i, n)
	case actionOther:
		actOneToken(l, i, n, sqlOther)
	case actionOperator:
		actOperator(l, i, n)
	case actionParam:
		actParam(l, i, n)
	case actionParamJunk:
		actJunk(l, i, n, sqlParam)
	case actionNumber:
		actOneToken(l, i, n, sqlNumber)
	case actionNumberJunk:
		actJunk(l, i, n, sqlNumber)
	case actionNumericfail:
		actNumericfail(l, i, n)
	case actionWord:
		actOneToken(l, i, n, sqlWord)
	case actionXcDeeper:
		actXcDeeper(l, i, n)
	case actionXcstop:
		actXcstop(l, i, n)
	case actionSkip:
		actSkip(l, i, n)
	case actionQuoteStop:
		actQuoteStop(l, i, n)
	case actionXqdouble:
		actXqdouble(l, i, n)
	case actionAddLit:
		actAddLit(l, i, n)
	case actionXeunicode:
		actXeunicode(l, i, n)
	case actionXeunicodefail:
		actXeunicodefail(l, i, n)
	case actionXeescape:
		actXeescape(l, i, n)
	case actionXeoctesc:
		actXeoctesc(l, i, n)
	case actionXehexesc:
		actXehexesc(l, i, n)
	case actionXeuSecond:
		actXeuSecond(l, i, n)
	case actionXeuFail:
		actXeuFail(l, i, n)
	case actionXdolqDelim:
		actXdolqDelim(l, i, n)
	case actionXdstop:
		actXdstop(l, i, n)
	case actionXddouble:
		actXddouble(l, i, n)
	case actionXdinside:
		actXdinside(l, i, n)
	default:
		panic("pgmigrate: lexAction " + strconv.Itoa(int(a)) + " has no action")
	}
}
