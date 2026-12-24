package pgmigrate

import "strconv"

type lexCandidate struct {
	matcher lexMatcher
	action  lexAction
	oneByte bool
}

func (c *lexCandidate) mayWin(length, next int) bool {
	if length == 0 && c.oneByte {
		return true
	}
	return next >= 0 && lexFollows[c.matcher][next>>6]&(1<<(next&63)) != 0
}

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

func (m lexMatcher) begins(c byte) bool {
	if s := lexLiterals[m]; s != "" {
		return c == s[0]
	}
	switch m {
	case matcherWhitespace:
		return isLexSpace(c) || c == '-'
	case matcherXcstart:
		return c == '/'
	case matcherXbstart:
		return c == 'b' || c == 'B'
	case matcherXhstart:
		return c == 'x' || c == 'X'
	case matcherXnstart:
		return c == 'n' || c == 'N'
	case matcherQuote:
		return c == '\''
	case matcherXestart:
		return c == 'e' || c == 'E'
	case matcherXusstart, matcherXuistart, matcherXufailed:
		return c == 'u' || c == 'U'
	case matcherDolqdelim, matcherDolqfailed:
		return c == '$'
	case matcherParam, matcherParamJunk:
		return c == '$'
	case matcherDquote:
		return c == '"'
	case matcherSelf:
		return isSelfChar(c)
	case matcherOperator, matcherOpChar:
		return isLexOpChar(c)
	case matcherDecinteger, matcherNumericfail, matcherIntegerJunk:
		return isDigit(c)
	case matcherHexinteger, matcherHexfail:
		return c == '0'
	case matcherOctinteger, matcherOctfail:
		return c == '0'
	case matcherBininteger, matcherBinfail:
		return c == '0'
	case matcherNumeric:
		return isDigit(c) || c == '.'
	case matcherReal, matcherRealfail:
		return isDigit(c) || c == '.'
	case matcherNumericJunk, matcherRealJunk:
		return isDigit(c) || c == '.'
	case matcherIdentifier:
		return isIdentStart(c)
	case matcherOther, matcherDot:
		return c != '\n'
	case matcherXcstop, matcherStars:
		return c == '*'
	case matcherXcinside:
		return c != '*' && c != '/'
	case matcherXbinside, matcherXhinside, matcherXqinside:
		return c != '\''
	case matcherXeinside:
		return c != '\\' && c != '\''
	case matcherXeunicode, matcherXeunicodefail:
		return c == '\\'
	case matcherXeescape, matcherXeoctesc, matcherXehexesc:
		return c == '\\'
	case matcherNewlineByte:
		return c == '\n'
	case matcherDolqinside:
		return c != '$'
	case matcherXdinside:
		return c != '"'
	}
	panic("pgmigrate: lexMatcher " + strconv.Itoa(int(m)) + " has no first bytes")
}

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

func (m lexMatcher) follows(c byte) bool {
	if s := lexLiterals[m]; s != "" {
		return c == s[1]
	}
	switch m {
	case matcherWhitespace:
		return isLexSpace(c) || c == '-'
	case matcherXcstart:
		return c == '*'
	case matcherXbstart, matcherXhstart, matcherXnstart, matcherXestart:
		return c == '\''
	case matcherXusstart, matcherXuistart, matcherXufailed:
		return c == '&'
	case matcherDolqdelim:
		return isDolqStart(c) || c == '$'
	case matcherDolqfailed:
		return isDolqStart(c)
	case matcherOperator:
		return isLexOpChar(c)
	case matcherParam, matcherParamJunk:
		return isDigit(c)
	case matcherDecinteger:
		return isDigit(c) || c == '_'
	case matcherHexinteger, matcherHexfail:
		return c == 'x' || c == 'X'
	case matcherOctinteger, matcherOctfail:
		return c == 'o' || c == 'O'
	case matcherBininteger, matcherBinfail:
		return c == 'b' || c == 'B'
	case matcherNumeric, matcherNumericfail, matcherNumericJunk:
		return isDigit(c) || c == '_' || c == '.'
	case matcherReal, matcherRealfail, matcherRealJunk:
		return isDigit(c) || c == '_' || c == '.' || c == 'e' || c == 'E'
	case matcherIntegerJunk:
		return isDigit(c) || isIdentStart(c)
	case matcherIdentifier:
		return isIdentCont(c)
	case matcherXcstop:
		return c == '*' || c == '/'
	case matcherXcinside:
		return c != '*' && c != '/'
	case matcherStars:
		return c == '*'
	case matcherXbinside, matcherXhinside, matcherXqinside:
		return c != '\''
	case matcherXeinside:
		return c != '\\' && c != '\''
	case matcherXeunicode, matcherXeunicodefail:
		return c == 'u' || c == 'U'
	case matcherXeescape:
		return c < '0' || c > '7'
	case matcherXeoctesc:
		return '0' <= c && c <= '7'
	case matcherXehexesc:
		return c == 'x'
	case matcherDolqinside:
		return c != '$'
	case matcherXdinside:
		return c != '"'
	case matcherQuote, matcherDquote, matcherSelf, matcherOther, matcherOpChar, matcherDot, matcherNewlineByte:
		return false
	}
	panic("pgmigrate: lexMatcher " + strconv.Itoa(int(m)) + " has no second bytes")
}
