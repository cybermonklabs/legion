package pgmigrate

import "strconv"

// The tables lexer.step reads to ask only the rules that can win at the scan position -
// lexCandidates and lexFollows - and what they are built from: each pattern's first bytes, whether
// it matches one byte alone, and its second bytes (lexMatcher.begins, oneByte and follows). None
// of it is a rule of scan.l, so it is kept apart from scanl.go, the transcription a reader diffs
// against scan.l.

// lexCandidate is one rule of lexCandidates: its pattern, its action, and whether the pattern
// can match one byte alone (lexMatcher.oneByte), which with the bytes the pattern can go on with
// (lexFollows) says where it cannot win before it is asked (mayWin).
type lexCandidate struct {
	matcher lexMatcher
	action  lexAction
	oneByte bool
}

// mayWin reports whether the candidate can match more than length bytes where next follows the
// byte it would begin with, next being -1 at the end of the text. flex takes the longest match
// and the earliest rule of the file in a tie, so after a match of length the candidate wins only
// with a longer one: a match of one byte where nothing has matched, or otherwise a match of two
// bytes or more, whose second byte is next.
func (c *lexCandidate) mayWin(length, next int) bool {
	if length == 0 && c.oneByte {
		return true
	}
	return next >= 0 && lexFollows[c.matcher][next>>6]&(1<<(next&63)) != 0
}

// lexFollows holds, for each pattern, the bytes that can follow its first in a match of two
// bytes or more (lexMatcher.follows), one bit for each.
var lexFollows = func() (follows [lexMatchers][4]uint64) {
	for m := range lexMatchers {
		for c := range 256 {
			if m.follows(byte(c)) {
				follows[m][c>>6] |= 1 << (c & 63)
			}
		}
	}
	return follows
}()

// lexCandidates holds, per start state and per byte, the rules of lexRules[state] whose pattern
// can begin with that byte, in scan.l's order. It is built from each pattern's own first bytes
// (lexMatcher.begins) and from nothing else, so a list leaves out only a rule that cannot match
// where the byte stands: the driver asks those it holds and no other, and reads the same longest
// match, and the same earliest rule of a tie, as asking all of them. INITIAL holds two of its 41
// rules at a letter that begins no literal, and fifteen at a 0. The bytes of a state whose lists
// hold the same rules share one list.
var lexCandidates = func() (candidates [lexStates][256][]lexCandidate) {
	built := map[string][]lexCandidate{}
	for state := range lexStates {
		for c := range 256 {
			rules := []byte{byte(state)}
			for r, rule := range lexRules[state] {
				if rule.matcher.begins(byte(c)) {
					rules = append(rules, byte(r))
				}
			}
			list, ok := built[string(rules)]
			if !ok {
				for _, r := range rules[1:] {
					rule := lexRules[state][r]
					list = append(list, lexCandidate{matcher: rule.matcher, action: rule.action, oneByte: rule.matcher.oneByte()})
				}
				built[string(rules)] = list
			}
			candidates[state][c] = list
		}
	}
	return candidates
}()

// begins reports whether m's pattern can match where the text holds c: whether c is a byte of
// the pattern's first character class, as scan.l defines the pattern beside each case.
// lexCandidates asks it, and the driver's tests.
func (m lexMatcher) begins(c byte) bool {
	if s := lexLiterals[m]; s != "" {
		return c == s[0]
	}
	switch m {
	case matcherWhitespace: // ({space}+|{comment}), and comment is ("--"{non_newline}*)
		return isLexSpace(c) || c == '-'
	case matcherXcstart: // \/\*{op_chars}*
		return c == '/'
	case matcherXbstart: // [bB]{quote}
		return c == 'b' || c == 'B'
	case matcherXhstart: // [xX]{quote}
		return c == 'x' || c == 'X'
	case matcherXnstart: // [nN]{quote}
		return c == 'n' || c == 'N'
	case matcherQuote: // '
		return c == '\''
	case matcherXestart: // [eE]{quote}
		return c == 'e' || c == 'E'
	case matcherXusstart, matcherXuistart, matcherXufailed: // [uU]&{quote}, [uU]&{dquote}, [uU]&
		return c == 'u' || c == 'U'
	case matcherDolqdelim, matcherDolqfailed: // \$({dolq_start}{dolq_cont}*)?\$, \${dolq_start}{dolq_cont}*
		return c == '$'
	case matcherParam, matcherParamJunk: // \${decdigit}+, \${decdigit}+{identifier}
		return c == '$'
	case matcherDquote: // \"
		return c == '"'
	case matcherSelf: // [,()\[\].;\:\+\-\*\/\%\^\<\>\=]
		return isSelfChar(c)
	case matcherOperator, matcherOpChar: // {op_chars}+, {op_chars}
		return isLexOpChar(c)
	case matcherDecinteger, matcherNumericfail, matcherIntegerJunk: // {decdigit}(_?{decdigit})*, {decinteger}\.\., {decinteger}{identifier}
		return isDigit(c)
	case matcherHexinteger, matcherHexfail: // 0[xX](_?{hexdigit})+, 0[xX]_?
		return c == '0'
	case matcherOctinteger, matcherOctfail: // 0[oO](_?{octdigit})+, 0[oO]_?
		return c == '0'
	case matcherBininteger, matcherBinfail: // 0[bB](_?{bindigit})+, 0[bB]_?
		return c == '0'
	case matcherNumeric: // (({decinteger}\.{decinteger}?)|(\.{decinteger}))
		return isDigit(c) || c == '.'
	case matcherReal, matcherRealfail: // ({decinteger}|{numeric})[Ee][-+]?{decinteger}, ({decinteger}|{numeric})[Ee][-+]
		return isDigit(c) || c == '.'
	case matcherNumericJunk, matcherRealJunk: // {numeric}{identifier}, {real}{identifier}
		return isDigit(c) || c == '.'
	case matcherIdentifier: // {ident_start}{ident_cont}*
		return isIdentStart(c)
	case matcherOther, matcherDot: // . , flex's [^\n]
		return c != '\n'
	case matcherXcstop, matcherStars: // \*+\/, \*+
		return c == '*'
	case matcherXcinside: // [^*/]+
		return c != '*' && c != '/'
	case matcherXbinside, matcherXhinside, matcherXqinside: // [^']*, [^']*, [^']+
		return c != '\''
	case matcherXeinside: // [^\\']+
		return c != '\\' && c != '\''
	case matcherXeunicode, matcherXeunicodefail: // [\\](u[0-9A-Fa-f]{4}|U[0-9A-Fa-f]{8}), [\\](u[0-9A-Fa-f]{0,3}|U[0-9A-Fa-f]{0,7})
		return c == '\\'
	case matcherXeescape, matcherXeoctesc, matcherXehexesc: // [\\][^0-7], [\\][0-7]{1,3}, [\\]x[0-9A-Fa-f]{1,2}
		return c == '\\'
	case matcherNewlineByte: // \n
		return c == '\n'
	case matcherDolqinside: // [^$]+
		return c != '$'
	case matcherXdinside: // [^"]+
		return c != '"'
	}
	panic("pgmigrate: lexMatcher " + strconv.Itoa(int(m)) + " has no first bytes")
}

// oneByte reports whether m's pattern can match one byte alone, as scan.l defines the pattern
// (begins has each definition beside its case). lexCandidates asks it, and the driver's tests.
func (m lexMatcher) oneByte() bool {
	switch m {
	case matcherWhitespace, matcherQuote, matcherDquote, matcherSelf, matcherOperator,
		matcherDecinteger, matcherIdentifier, matcherOther, matcherXcinside, matcherOpChar,
		matcherStars, matcherXbinside, matcherXhinside, matcherXqinside, matcherXeinside,
		matcherDot, matcherNewlineByte, matcherDolqinside, matcherXdinside:
		return true
	}
	return false
}

// follows reports whether c can be the second byte of a match of m's pattern that is two bytes
// or longer, as scan.l defines the pattern beside each case: the bytes the pattern can go on with
// after any byte it begins with. A pattern that matches one byte at most is followed by none.
// lexFollows asks it, once for each pattern and byte, and the driver's tests.
func (m lexMatcher) follows(c byte) bool {
	if s := lexLiterals[m]; s != "" {
		return c == s[1]
	}
	switch m {
	case matcherWhitespace: // ({space}+|{comment}), and comment is ("--"{non_newline}*)
		return isLexSpace(c) || c == '-'
	case matcherXcstart: // \/\*{op_chars}*
		return c == '*'
	case matcherXbstart, matcherXhstart, matcherXnstart, matcherXestart: // [bB]{quote}, [xX]{quote}, [nN]{quote}, [eE]{quote}
		return c == '\''
	case matcherXusstart, matcherXuistart, matcherXufailed: // [uU]&{quote}, [uU]&{dquote}, [uU]&
		return c == '&'
	case matcherDolqdelim: // \$({dolq_start}{dolq_cont}*)?\$
		return isDolqStart(c) || c == '$'
	case matcherDolqfailed: // \${dolq_start}{dolq_cont}*
		return isDolqStart(c)
	case matcherOperator: // {op_chars}+
		return isLexOpChar(c)
	case matcherParam, matcherParamJunk: // \${decdigit}+, \${decdigit}+{identifier}
		return isDigit(c)
	case matcherDecinteger: // {decdigit}(_?{decdigit})*
		return isDigit(c) || c == '_'
	case matcherHexinteger, matcherHexfail: // 0[xX](_?{hexdigit})+, 0[xX]_?
		return c == 'x' || c == 'X'
	case matcherOctinteger, matcherOctfail: // 0[oO](_?{octdigit})+, 0[oO]_?
		return c == 'o' || c == 'O'
	case matcherBininteger, matcherBinfail: // 0[bB](_?{bindigit})+, 0[bB]_?
		return c == 'b' || c == 'B'
	case matcherNumeric, matcherNumericfail, matcherNumericJunk: // (({decinteger}\.{decinteger}?)|(\.{decinteger})), {decinteger}\.\., {numeric}{identifier}
		return isDigit(c) || c == '_' || c == '.'
	case matcherReal, matcherRealfail, matcherRealJunk: // ({decinteger}|{numeric})[Ee][-+]?{decinteger}, ({decinteger}|{numeric})[Ee][-+], {real}{identifier}
		return isDigit(c) || c == '_' || c == '.' || c == 'e' || c == 'E'
	case matcherIntegerJunk: // {decinteger}{identifier}
		return isDigit(c) || isIdentStart(c)
	case matcherIdentifier: // {ident_start}{ident_cont}*
		return isIdentCont(c)
	case matcherXcstop: // \*+\/
		return c == '*' || c == '/'
	case matcherXcinside: // [^*/]+
		return c != '*' && c != '/'
	case matcherStars: // \*+
		return c == '*'
	case matcherXbinside, matcherXhinside, matcherXqinside: // [^']*, [^']*, [^']+
		return c != '\''
	case matcherXeinside: // [^\\']+
		return c != '\\' && c != '\''
	case matcherXeunicode, matcherXeunicodefail: // [\\](u[0-9A-Fa-f]{4}|U[0-9A-Fa-f]{8}), [\\](u[0-9A-Fa-f]{0,3}|U[0-9A-Fa-f]{0,7})
		return c == 'u' || c == 'U'
	case matcherXeescape: // [\\][^0-7]
		return c < '0' || c > '7'
	case matcherXeoctesc: // [\\][0-7]{1,3}
		return '0' <= c && c <= '7'
	case matcherXehexesc: // [\\]x[0-9A-Fa-f]{1,2}
		return c == 'x'
	case matcherDolqinside: // [^$]+
		return c != '$'
	case matcherXdinside: // [^"]+
		return c != '"'
	case matcherQuote, matcherDquote, matcherSelf, matcherOther, matcherOpChar, matcherDot, matcherNewlineByte:
		return false // ', \", {self}, ., {op_chars}, . and \n: one byte each
	}
	panic("pgmigrate: lexMatcher " + strconv.Itoa(int(m)) + " has no second bytes")
}
