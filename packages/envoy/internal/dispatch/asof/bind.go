package asof

import (
	"fmt"
	"strings"
)

const refusedStatementLength = 80

// Through is the last time a statement reads events of, for an argument of a function that searches public.events:
// Bind writes the cut in its place, and no time ends the read of a statement it does not bind. The events shadow still
// decides which events a bound statement reads, so the argument only keeps the function from finding those after the cut.
const Through = `('infinity'::timestamptz /* the cut */)`

type RefusedError struct {
	Statement string
	Reason    string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("asof: a read at a cut does not run %q: %s", e.Statement, e.Reason)
}

// CutArgument is the timestamp a statement gives a function that reads history itself. It is null
// in a read of the present, and Bind writes the cut in its place.
const CutArgument = "nullif('dispatch_read_cut', 'dispatch_read_cut')::timestamptz"

func Bind(sql string, cut Cut) (string, error) {
	sql = strings.ReplaceAll(sql, CutArgument, cut.Literal())
	scan := scanner{sql: sql}
	first := scan.next()
	if first.kind == tokenEnd {
		return sql, nil
	}
	head := scan.head(first)
	if reason := scan.single(); reason != "" {
		return "", refuse(sql, first, reason)
	}
	if scan.unicodeIdentifier {
		return "", refuse(sql, first, `it holds a U&"..." identifier, whose escapes can spell the name of any table`)
	}
	if !head.with && head.main.kind == tokenWord && passes(sql[head.main.start:head.main.end]) {
		rest := scanner{sql: sql, pos: head.main.end}
		if reason := rest.leavesReadOnly(head.main); reason != "" {
			return "", refuse(sql, first, reason)
		}
		return sql, nil
	}
	if head.write != "" {
		return "", refuse(sql, first, "its WITH list holds a data-modifying "+head.write)
	}
	if !head.reads(sql) {
		return "", refuse(sql, first, head.notARead(sql))
	}
	sql = bindRankRevisionCut(sql, cut)
	if scan.named == ([len(shadows)]bool{}) {
		return sql, nil
	}
	list := shadowList(cut, &scan.named)
	bound := sql[:first.start] + "with " + list + "\n" + sql[first.start:]
	if head.with {
		bound = sql[:head.headerEnd] + " " + list + "," + sql[head.headerEnd:]
	}
	return strings.ReplaceAll(bound, Through, cut.Literal()), nil
}

func bindRankRevisionCut(sql string, cut Cut) string {
	const expression = "nullif('dispatch_rank_revision_cut', 'dispatch_rank_revision_cut')::timestamptz"
	if !strings.Contains(sql, expression) {
		return sql
	}
	scan := scanner{sql: sql}
	var bound strings.Builder
	literal := ""
	copied := 0
	for t := scan.next(); t.kind != tokenEnd; t = scan.next() {
		if t.kind != tokenWord || t.end-t.start != len("nullif") || !strings.HasPrefix(sql[t.start:], expression) {
			continue
		}
		end := t.start + len(expression)
		if end < len(sql) && isIdentifierPart(sql[end]) {
			continue
		}
		if literal == "" {
			literal = cut.Literal()
		}
		bound.WriteString(sql[copied:t.start])
		bound.WriteString(literal)
		copied, scan.pos = end, end
	}
	if copied == 0 {
		return sql
	}
	bound.WriteString(sql[copied:])
	return bound.String()
}

func passes(word string) bool {
	for _, keyword := range [...]string{"set", "show", "savepoint", "release", "rollback"} {
		if strings.EqualFold(word, keyword) {
			return true
		}
	}
	return false
}

func (s *scanner) leavesReadOnly(first token) string {
	switch {
	case s.isWord(first, "set"):
		t := s.next()
		for s.isWord(t, "session") || s.isWord(t, "local") {
			t = s.next()
		}
		if s.isWord(t, "transaction") || s.isWord(t, "characteristics") {
			return "it sets the modes of a transaction, and read write can make a read at a cut read-write"
		}
		for _, parameter := range [...]string{"transaction_read_only", "default_transaction_read_only"} {
			if s.isWord(t, parameter) || s.isQuoted(t, parameter) {
				return "it sets " + parameter + ", and off can make a read at a cut read-write"
			}
		}
	case s.isWord(first, "rollback"):
		t := s.next()
		if s.isWord(t, "work") || s.isWord(t, "transaction") {
			t = s.next()
		}
		if !s.isWord(t, "to") {
			return "it ends the transaction rather than roll back to a savepoint, and the statements after it run outside the read-only transaction of the cut"
		}
	}
	return ""
}

func refuse(sql string, first token, reason string) *RefusedError {
	statement := sql[first.start:]
	characters := 0
	for index := range statement {
		if characters == refusedStatementLength {
			statement = statement[:index]
			break
		}
		characters++
	}
	return &RefusedError{Statement: statement, Reason: reason}
}

type statementHead struct {
	with      bool
	headerEnd int
	main      token
	write     string
}

func (h statementHead) reads(sql string) bool {
	switch h.main.kind {
	case tokenOpen:
		return true
	case tokenWord:
		word := sql[h.main.start:h.main.end]
		return strings.EqualFold(word, "select") || strings.EqualFold(word, "values") || strings.EqualFold(word, "table")
	}
	return false
}

func (h statementHead) notARead(sql string) string {
	word := "nothing"
	if h.main.kind != tokenEnd {
		word = strings.ToLower(sql[h.main.start:h.main.end])
	}
	if h.with {
		return "after its WITH list it goes on with " + word + ", not with select, values, table or ("
	}
	return "it begins with " + word + ", not with select, values, table or ("
}

func (s *scanner) head(first token) statementHead {
	if !s.isWord(first, "with") {
		return statementHead{main: first}
	}
	head := statementHead{with: true, headerEnd: first.end}
	t := s.next()
	if s.isWord(t, "recursive") {
		head.headerEnd = t.end
		t = s.next()
	}
	for {
		if t.kind != tokenWord && t.kind != tokenQuoted {
			head.main = t
			return head
		}
		t = s.next()
		if t.kind == tokenOpen {
			s.skipTo(t.depth)
			t = s.next()
		}
		if !s.isWord(t, "as") {
			head.main = t
			return head
		}
		t = s.next()
		if s.isWord(t, "not") {
			t = s.next()
		}
		if s.isWord(t, "materialized") {
			t = s.next()
		}
		if t.kind != tokenOpen {
			head.main = t
			return head
		}
		member := s.head(s.next())
		if head.write == "" {
			head.write = member.write
		}
		if member.main.kind == tokenWord && head.write == "" {
			word := s.sql[member.main.start:member.main.end]
			for _, keyword := range [...]string{"insert", "update", "delete", "merge"} {
				if strings.EqualFold(word, keyword) {
					head.write = keyword
				}
			}
		}
		if member.main.kind != tokenClose || member.main.depth != t.depth {
			s.skipTo(t.depth)
		}
		t = s.next()
		if s.isWord(t, "search") {
			s.next()
			s.next()
			s.next()
			s.columns()
			s.next()
			t = s.next()
		}
		if s.isWord(t, "cycle") {
			s.columns()
			s.next()
			t = s.next()
			if s.isWord(t, "to") {
				for t.kind != tokenEnd && !s.isWord(t, "using") {
					t = s.next()
				}
			}
			s.next()
			t = s.next()
		}
		if t.kind != tokenComma {
			head.main = t
			return head
		}
		t = s.next()
	}
}

func (s *scanner) columns() {
	s.next()
	for s.next().kind == tokenComma {
		s.next()
	}
}

func (s *scanner) skipTo(depth int) {
	for {
		t := s.next()
		if t.kind == tokenEnd || (t.kind == tokenClose && t.depth == depth) {
			return
		}
	}
}

func (s *scanner) single() string {
	for t := s.next(); t.kind != tokenEnd; t = s.next() {
		if t.kind != tokenSemicolon {
			continue
		}
		t = s.next()
		for t.kind == tokenSemicolon {
			t = s.next()
		}
		if t.kind != tokenEnd {
			return "it holds more than one statement"
		}
		return ""
	}
	return ""
}

func (s *scanner) isWord(t token, keyword string) bool {
	return t.kind == tokenWord && strings.EqualFold(s.sql[t.start:t.end], keyword)
}

func (s *scanner) isQuoted(t token, name string) bool {
	return t.kind == tokenQuoted && t.end-t.start == len(name)+2 && s.sql[t.end-1] == '"' &&
		strings.EqualFold(s.sql[t.start+1:t.end-1], name)
}

type tokenKind uint8

const (
	tokenEnd tokenKind = iota
	tokenWord
	tokenQuoted
	tokenString
	tokenOpen
	tokenClose
	tokenComma
	tokenSemicolon
	tokenOther
)

type token struct {
	kind       tokenKind
	start, end int
	depth      int
}

type scanner struct {
	sql               string
	pos               int
	depth             int
	named             [len(shadows)]bool
	unicodeIdentifier bool
}

func (s *scanner) mark(identifier string, quoted bool) {
	if index := shadowNamed(identifier, quoted); index >= 0 {
		s.named[index] = true
	}
}

func (s *scanner) next() token {
	s.skipSpaceAndComments()
	start := s.pos
	if start >= len(s.sql) {
		return token{kind: tokenEnd, start: start, end: start, depth: s.depth}
	}
	c := s.sql[start]
	kind := tokenOther
	depth := s.depth
	switch {
	case c == '(':
		s.pos++
		s.depth++
		kind = tokenOpen
	case c == ')':
		s.pos++
		if s.depth > 0 {
			s.depth--
		}
		depth = s.depth
		kind = tokenClose
	case c == ',':
		s.pos++
		kind = tokenComma
	case c == ';':
		s.pos++
		kind = tokenSemicolon
	case c == '\'':
		s.skipString(false)
		kind = tokenString
	case c == '"':
		s.skipQuoted()
		kind = tokenQuoted
		if s.pos-start >= 2 && s.sql[s.pos-1] == '"' {
			s.mark(s.sql[start+1:s.pos-1], true)
		}
	case c == '$':
		if tag := s.dollarTag(); tag != "" {
			s.skipDollarQuoted(tag)
			kind = tokenString
		} else {
			s.pos++
			for s.pos < len(s.sql) && isDigit(s.sql[s.pos]) {
				s.pos++
			}
		}
	case isIdentifierStart(c):
		s.pos++
		for s.pos < len(s.sql) && isIdentifierPart(s.sql[s.pos]) {
			s.pos++
		}
		kind = tokenWord
		switch {
		case s.pos-start == 1 && (c == 'e' || c == 'E') && s.at(s.pos, '\''):
			s.skipString(true)
			kind = tokenString
		case s.pos-start == 1 && (c == 'u' || c == 'U') && s.at(s.pos, '&') && s.at(s.pos+1, '"'):
			s.unicodeIdentifier = true
		default:
			s.mark(s.sql[start:s.pos], false)
		}
	case isDigit(c):
		for s.pos < len(s.sql) && (isIdentifierPart(s.sql[s.pos]) || s.sql[s.pos] == '.') {
			s.pos++
		}
	default:
		s.pos++
	}
	return token{kind: kind, start: start, end: s.pos, depth: depth}
}

func (s *scanner) skipSpaceAndComments() {
	for s.pos < len(s.sql) {
		switch c := s.sql[s.pos]; {
		case isSpace(c):
			s.pos++
		case c == '-' && s.at(s.pos+1, '-'):
			s.pos = s.commentEnd(s.pos)
		case c == '/' && s.at(s.pos+1, '*'):
			s.pos += 2
			for nested := 1; nested > 0 && s.pos < len(s.sql); {
				switch {
				case s.sql[s.pos] == '/' && s.at(s.pos+1, '*'):
					nested++
					s.pos += 2
				case s.sql[s.pos] == '*' && s.at(s.pos+1, '/'):
					nested--
					s.pos += 2
				default:
					s.pos++
				}
			}
		default:
			return
		}
	}
}

func (s *scanner) commentEnd(start int) int {
	end := strings.IndexAny(s.sql[start+2:], "\n\r")
	if end < 0 {
		return len(s.sql)
	}
	return start + 2 + end
}

func (s *scanner) skipString(escapes bool) {
	s.pos++
	for s.pos < len(s.sql) {
		switch s.sql[s.pos] {
		case '\\':
			if escapes {
				s.pos++
			}
		case '\'':
			if !s.at(s.pos+1, '\'') {
				next := s.continuedAt(s.pos + 1)
				if next < 0 {
					s.pos++
					return
				}
				s.pos = next
			} else {
				s.pos++
			}
		}
		s.pos++
	}
	s.pos = len(s.sql)
}

func (s *scanner) continuedAt(from int) int {
	at := from
	for at < len(s.sql) {
		if c := s.sql[at]; c == ' ' || c == '\t' || c == '\f' || c == '\v' {
			at++
		} else if c == '-' && s.at(at+1, '-') {
			at = s.commentEnd(at)
		} else {
			break
		}
	}
	if at >= len(s.sql) || !isNewline(s.sql[at]) {
		return -1
	}
	for at++; at < len(s.sql); {
		c := s.sql[at]
		if isSpace(c) {
			at++
			continue
		}
		if c == '-' && s.at(at+1, '-') {
			if end := s.commentEnd(at); end < len(s.sql) {
				at = end + 1
				continue
			}
		}
		break
	}
	if !s.at(at, '\'') {
		return -1
	}
	return at
}

func (s *scanner) skipQuoted() {
	s.pos++
	for s.pos < len(s.sql) {
		if s.sql[s.pos] == '"' {
			if !s.at(s.pos+1, '"') {
				s.pos++
				return
			}
			s.pos++
		}
		s.pos++
	}
}

func (s *scanner) dollarTag() string {
	end := s.pos + 1
	if end < len(s.sql) && isIdentifierStart(s.sql[end]) {
		for end < len(s.sql) && isIdentifierPart(s.sql[end]) && s.sql[end] != '$' {
			end++
		}
	}
	if !s.at(end, '$') {
		return ""
	}
	return s.sql[s.pos : end+1]
}

func (s *scanner) skipDollarQuoted(tag string) {
	s.pos += len(tag)
	end := strings.Index(s.sql[s.pos:], tag)
	if end < 0 {
		s.pos = len(s.sql)
		return
	}
	s.pos += end + len(tag)
}

func (s *scanner) at(index int, c byte) bool {
	return index < len(s.sql) && s.sql[index] == c
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func isNewline(c byte) bool { return c == '\n' || c == '\r' }

func isIdentifierStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c >= 0x80
}

func isIdentifierPart(c byte) bool {
	return isIdentifierStart(c) || isDigit(c) || c == '$'
}
