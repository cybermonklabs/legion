package store

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// StatementFingerprint returns the first 8 lowercase hex digits of the SHA-256 of sql after
// normalizeStatement.
func StatementFingerprint(sql string) string {
	normalized := normalizeStatement(sql)
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:4])
}

type sqlTokKind uint8

const (
	tokWord sqlTokKind = iota
	tokPlaceholder
	tokPunct
	tokGroup
)

type sqlToken struct {
	kind sqlTokKind
	text string
}

// normalizeStatement normalizes SQL text so statements that differ only in values, quoted names,
// list lengths, tuple counts, comments, casing of keywords/unquoted identifiers, whitespace, or
// loop-repeated terms normalize to the same canonical string:
//   - line (-- ...) and nested block (/* ... */) comments are dropped;
//   - string literals (single-quoted, E'/B'/X'/N'/U&', dollar-quoted), number literals, and
//     positional parameters ($1, $2, ...) become ?;
//   - unquoted keywords and identifiers are lowercased;
//   - every double-quoted identifier becomes "?", which no literal's ? matches: the server quotes
//     each name it builds from the data (pgx.Identifier.Sanitize), such as a project's partition
//     of meaning_vectors, its constraint and its index, so one statement keeps one name however
//     many projects it is sent for; a name static SQL quotes, as the collation "C", folds too,
//     which merges only two statements of one function that differ in that name alone;
//   - inside every parenthesized/bracketed group and at top level, contiguous repetitions of a
//     sequence of terms joined by +, and, or, comma (,), or union all, or of CASE WHEN...THEN
//     arms separated by whitespace only, are folded to a single copy;
//   - tokens are joined by single spaces with no space immediately inside () or [].
func normalizeStatement(sql string) string {
	raw := lexSQL(sql)
	tokens, _ := parseSQLGroups(raw, 0, "")
	folded := foldSQLTokens(tokens)
	return renderSQLTokens(folded)
}

func lexSQL(s string) []sqlToken {
	var out []sqlToken
	n := len(s)
	i := 0
	for i < n {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' {
			i++
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' {
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if s[i] == '/' && i+1 < n && s[i+1] == '*' {
					depth++
					i += 2
				} else if s[i] == '*' && i+1 < n && s[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			continue
		}
		if c == '\'' {
			i = scanSingleQuoted(s, i, false)
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			continue
		}
		if (c == 'e' || c == 'E' || c == 'b' || c == 'B' || c == 'x' || c == 'X' || c == 'n' || c == 'N') &&
			i+1 < n && s[i+1] == '\'' {
			i = scanSingleQuoted(s, i+1, c == 'e' || c == 'E')
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			continue
		}
		if (c == 'u' || c == 'U') && i+2 < n && s[i+1] == '&' && s[i+2] == '\'' {
			i = scanSingleQuoted(s, i+2, false)
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			continue
		}
		if c == '"' {
			i++
			for i < n {
				if s[i] == '"' {
					if i+1 < n && s[i+1] == '"' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			out = append(out, sqlToken{kind: tokWord, text: `"?"`})
			continue
		}
		if c == '$' {
			if i+1 < n && isASCIIDigit(s[i+1]) {
				i += 2
				for i < n && isASCIIDigit(s[i]) {
					i++
				}
				out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
				continue
			}
			if end, ok := scanDollarQuoted(s, i); ok {
				i = end
				out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
				continue
			}
			out = append(out, sqlToken{kind: tokPunct, text: "$"})
			i++
			continue
		}
		if isASCIIDigit(c) || (c == '.' && i+1 < n && isASCIIDigit(s[i+1])) {
			i = scanNumber(s, i)
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			continue
		}
		if isIdentStart(c) {
			start := i
			i++
			for i < n && isIdentCont(s[i]) {
				i++
			}
			out = append(out, sqlToken{kind: tokWord, text: strings.ToLower(s[start:i])})
			continue
		}
		// Standalone '?' placeholder (not ?& or ?| JSONB operator).
		if c == '?' {
			if i+1 < n && (s[i+1] == '&' || s[i+1] == '|') {
				out = append(out, sqlToken{kind: tokPunct, text: s[i : i+2]})
				i += 2
				continue
			}
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			i++
			continue
		}
		if opLen := matchMultiCharOp(s, i); opLen > 1 {
			out = append(out, sqlToken{kind: tokPunct, text: s[i : i+opLen]})
			i += opLen
			continue
		}
		out = append(out, sqlToken{kind: tokPunct, text: s[i : i+1]})
		i++
	}
	return out
}

func scanSingleQuoted(s string, start int, backslashEscape bool) int {
	n := len(s)
	i := start + 1
	for i < n {
		if backslashEscape && s[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if s[i] == '\'' {
			if i+1 < n && s[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

func scanDollarQuoted(s string, start int) (int, bool) {
	n := len(s)
	endTag := start + 1
	if endTag < n && s[endTag] != '$' {
		if !isIdentStart(s[endTag]) {
			return 0, false
		}
		endTag++
		for endTag < n && isIdentCont(s[endTag]) && s[endTag] != '$' {
			endTag++
		}
	}
	if endTag >= n || s[endTag] != '$' {
		return 0, false
	}
	tag := s[start : endTag+1]
	rest := s[endTag+1:]
	closeIdx := strings.Index(rest, tag)
	if closeIdx < 0 {
		return n, true
	}
	return endTag + 1 + closeIdx + len(tag), true
}

func scanNumber(s string, start int) int {
	n := len(s)
	i := start
	if s[i] == '0' && i+2 < n {
		switch s[i+1] {
		case 'x', 'X':
			if isHexDigit(s[i+2]) {
				i += 2
				for i < n && (isHexDigit(s[i]) || s[i] == '_') {
					i++
				}
				return i
			}
		case 'b', 'B':
			if s[i+2] == '0' || s[i+2] == '1' {
				i += 2
				for i < n && (s[i] == '0' || s[i] == '1' || s[i] == '_') {
					i++
				}
				return i
			}
		case 'o', 'O':
			if s[i+2] >= '0' && s[i+2] <= '7' {
				i += 2
				for i < n && ((s[i] >= '0' && s[i] <= '7') || s[i] == '_') {
					i++
				}
				return i
			}
		}
	}
	for i < n && (isASCIIDigit(s[i]) || s[i] == '_') {
		i++
	}
	if i < n && s[i] == '.' && (i+1 >= n || s[i+1] != '.') {
		i++
		for i < n && (isASCIIDigit(s[i]) || s[i] == '_') {
			i++
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < n && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < n && isASCIIDigit(s[j]) {
			i = j + 1
			for i < n && (isASCIIDigit(s[i]) || s[i] == '_') {
				i++
			}
		}
	}
	return i
}

func matchMultiCharOp(s string, i int) int {
	rem := len(s) - i
	if rem >= 3 {
		switch s[i : i+3] {
		case "<=>", "#>>", "!~*":
			return 3
		}
	}
	if rem >= 2 {
		switch s[i : i+2] {
		case "::", "->", "->>", "#>", "<>", "!=", "<=", ">=", "||", "@>", "<@", "&&", "<<", ">>", "!~", "~*", ":=", "=>":
			return 2
		}
	}
	return 1
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHexDigit(c byte) bool {
	return isASCIIDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c >= 0x80
}

func isIdentCont(c byte) bool {
	return isIdentStart(c) || isASCIIDigit(c) || c == '$'
}

// parseSQLGroups recursively turns matching (...) and [...] pairs into single tokGroup tokens
// whose inner tokens have already been folded and rendered, so outer folding treats each group as
// one atomic term.
func parseSQLGroups(raw []sqlToken, start int, closeDelim string) ([]sqlToken, int) {
	var out []sqlToken
	i := start
	for i < len(raw) {
		tok := raw[i]
		if closeDelim != "" && tok.kind == tokPunct && tok.text == closeDelim {
			return out, i + 1
		}
		if tok.kind == tokPunct && (tok.text == "(" || tok.text == "[") {
			wantClose := ")"
			if tok.text == "[" {
				wantClose = "]"
			}
			inner, next := parseSQLGroups(raw, i+1, wantClose)
			if next > i+1 && next <= len(raw) && raw[next-1].kind == tokPunct && raw[next-1].text == wantClose {
				foldedInner := foldSQLTokens(inner)
				rendered := tok.text + renderSQLTokens(foldedInner) + wantClose
				out = append(out, sqlToken{kind: tokGroup, text: rendered})
				i = next
				continue
			}
		}
		out = append(out, tok)
		i++
	}
	return out, i
}

type foldOperator struct {
	tokens []string
	prec   int
}

// foldOperators ordered from tightest to loosest so inner folds simplify outer repetitions.
var foldOperators = []foldOperator{
	{tokens: []string{"+"}, prec: 6},
	{tokens: []string{"and"}, prec: 4},
	{tokens: []string{"or"}, prec: 3},
	{tokens: []string{","}, prec: 2},
	{tokens: []string{"union", "all"}, prec: 1},
}

func foldSQLTokens(tokens []sqlToken) []sqlToken {
	if len(tokens) < 2 {
		return tokens
	}
	for {
		changed := false
		for _, op := range foldOperators {
			var did bool
			tokens, did = foldByOperator(tokens, op)
			if did {
				changed = true
			}
		}
		var didWhen bool
		tokens, didWhen = foldWhenArms(tokens)
		if didWhen {
			changed = true
		}
		if !changed {
			return tokens
		}
	}
}

// tokenPrecedence returns the binding level of a token:
//   - 0: clause keyword or statement delimiter (lowest; separates clauses)
//   - 1: union / intersect / except
//   - 2: comma (,)
//   - 3: or
//   - 4: and
//   - 5: comparison / boolean prefix (not, =, <>, <, <=, >, >=, is, in, like, ilike, between, ...)
//   - 6: additive (+, -)
//   - 7: multiplicative / member / cast (*, /, %, ||, ->, ->>, ::, ., ^)
//   - 8: value / identifier / group (highest; never a boundary delimiter on its own)
func tokenPrecedence(tok sqlToken) int {
	if tok.kind == tokGroup || tok.kind == tokPlaceholder {
		return 8
	}
	switch tok.text {
	case ";", "select", "distinct", "from", "where", "having", "values", "returning", "set",
		"by", "on", "when", "then", "else", "end", "as", "case", "limit", "offset", "fetch",
		"for", "order", "group", "window", "into", "with", "recursive", "using", "join",
		"left", "right", "inner", "outer", "full", "cross", "natural", "lateral", "conflict",
		"do", "nothing", "update", "delete", "insert", "filter", "over", "partition", "within":
		return 0
	case "union", "intersect", "except":
		return 1
	case ",":
		return 2
	case "or":
		return 3
	case "and":
		return 4
	case "not", "=", "<>", "!=", "<", "<=", ">", ">=", "is", "in", "like", "ilike", "similar",
		"between", "~", "~*", "!~", "!~*", "@>", "<@", "?&", "?|", "<=>":
		return 5
	case "+", "-":
		return 6
	case "*", "/", "%", "||", "->", "->>", "#>", "#>>", "^", "::", ".", "<<", ">>", "&", "|", "#":
		return 7
	default:
		return 8
	}
}

func matchesOp(tokens []sqlToken, idx int, op []string) bool {
	if idx+len(op) > len(tokens) {
		return false
	}
	for k, w := range op {
		if tokens[idx+k].kind == tokGroup || tokens[idx+k].text != w {
			return false
		}
	}
	return true
}

func validLeftBoundary(tokens []sqlToken, start int, op foldOperator) bool {
	if start == 0 {
		return true
	}
	if start >= len(op.tokens) && matchesOp(tokens, start-len(op.tokens), op.tokens) {
		return true
	}
	prev := tokens[start-1]
	if op.prec == 1 {
		// union all: a query branch may follow a CTE's closing group, "as", ";", or set op.
		return prev.kind == tokGroup || tokenPrecedence(prev) <= 1
	}
	return tokenPrecedence(prev) < op.prec
}

func validRightBoundary(tokens []sqlToken, end int, op foldOperator) bool {
	if end == len(tokens) {
		return true
	}
	if matchesOp(tokens, end, op.tokens) {
		return true
	}
	next := tokens[end]
	if op.prec == 1 {
		// union all: right boundary may be ;, order, limit, offset, fetch, for, union, intersect, except.
		return tokenPrecedence(next) <= 1
	}
	return tokenPrecedence(next) < op.prec
}

func termContainsLooserToken(tokens []sqlToken, start, end int, op foldOperator) bool {
	for i := start; i < end; i++ {
		if op.prec == 1 {
			if tokens[i].text == ";" {
				return true
			}
			continue
		}
		if tokenPrecedence(tokens[i]) < op.prec {
			return true
		}
	}
	return false
}

func tokensEqual(a, b []sqlToken) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].kind != b[i].kind || a[i].text != b[i].text {
			return false
		}
	}
	return true
}

func foldByOperator(tokens []sqlToken, op foldOperator) ([]sqlToken, bool) {
	opLen := len(op.tokens)
	var opPositions []int
	for i := 0; i <= len(tokens)-opLen; i++ {
		if matchesOp(tokens, i, op.tokens) {
			opPositions = append(opPositions, i)
		}
	}
	if len(opPositions) == 0 {
		return tokens, false
	}

	changed := false
	var out []sqlToken
	n := len(tokens)
	i := 0
	for i < n {
		if !validLeftBoundary(tokens, i, op) {
			if changed {
				out = append(out, tokens[i])
			}
			i++
			continue
		}
		// For union all, a branch must start with select, values, table, or a parenthesized group.
		if op.prec == 1 && tokens[i].kind != tokGroup &&
			tokens[i].text != "select" && tokens[i].text != "values" && tokens[i].text != "table" {
			if changed {
				out = append(out, tokens[i])
			}
			i++
			continue
		}

		folded := false
		for _, opIdx := range opPositions {
			if opIdx <= i {
				continue
			}
			termLen := opIdx - i
			secondStart := opIdx + opLen
			if secondStart+termLen > n {
				break
			}
			if tokens[secondStart].kind != tokens[i].kind || tokens[secondStart].text != tokens[i].text {
				continue
			}
			if termContainsLooserToken(tokens, i, opIdx, op) {
				break
			}
			term := tokens[i:opIdx]
			if !tokensEqual(term, tokens[secondStart:secondStart+termLen]) {
				continue
			}
			end := secondStart + termLen
			for end+opLen+termLen <= n &&
				matchesOp(tokens, end, op.tokens) &&
				tokensEqual(term, tokens[end+opLen:end+opLen+termLen]) {
				end += opLen + termLen
			}
			if !validRightBoundary(tokens, end, op) {
				continue
			}
			if !changed {
				out = make([]sqlToken, 0, n)
				out = append(out, tokens[:i]...)
				changed = true
			}
			out = append(out, term...)
			i = end
			folded = true
			break
		}
		if !folded {
			if changed {
				out = append(out, tokens[i])
			}
			i++
		}
	}
	if !changed {
		return tokens, false
	}
	return out, true
}

// foldWhenArms folds contiguous repetitions of CASE `when ... then ...` arms separated only by
// whitespace.
func foldWhenArms(tokens []sqlToken) ([]sqlToken, bool) {
	n := len(tokens)
	changed := false
	var out []sqlToken
	i := 0
	for i < n {
		if tokens[i].kind != tokWord || tokens[i].text != "when" {
			if changed {
				out = append(out, tokens[i])
			}
			i++
			continue
		}
		folded := false
		maxLen := (n - i) / 2
		for L := 2; L <= maxLen; L++ {
			if tokens[i+L].kind != tokWord || tokens[i+L].text != "when" {
				continue
			}
			if !containsWord(tokens[i:i+L], "then") {
				continue
			}
			if containsWord(tokens[i:i+L], "else") || containsWord(tokens[i:i+L], "end") {
				break
			}
			term := tokens[i : i+L]
			if !tokensEqual(term, tokens[i+L:i+2*L]) {
				continue
			}
			end := i + 2*L
			for end+L <= n && tokensEqual(term, tokens[end:end+L]) {
				end += L
			}
			if !changed {
				out = make([]sqlToken, 0, n)
				out = append(out, tokens[:i]...)
				changed = true
			}
			out = append(out, term...)
			i = end
			folded = true
			break
		}
		if !folded {
			if changed {
				out = append(out, tokens[i])
			}
			i++
		}
	}
	if !changed {
		return tokens, false
	}
	return out, true
}

func containsWord(tokens []sqlToken, word string) bool {
	for _, tok := range tokens {
		if tok.kind == tokWord && tok.text == word {
			return true
		}
	}
	return false
}

func renderSQLTokens(tokens []sqlToken) string {
	if len(tokens) == 0 {
		return ""
	}
	if len(tokens) == 1 {
		return tokens[0].text
	}
	total := len(tokens) - 1
	for _, tok := range tokens {
		total += len(tok.text)
	}
	var b strings.Builder
	b.Grow(total)
	for i, tok := range tokens {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(tok.text)
	}
	return b.String()
}
