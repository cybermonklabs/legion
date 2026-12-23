package pgmigrate

import (
	"slices"
	"strings"
)

// stmt is one SQL statement the reader classifies: its significant tokens, the index base of the
// first in its text's tokens, and whether a PL/pgSQL body holds it, where a SELECT's INTO names
// variables, not a table.
type stmt struct {
	r    *statementReader
	sql  string
	toks []sqlToken
	base int
	pl   bool
}

// span is the tokens from up to to of a stmt.
type span struct{ from, to int }

func (s *stmt) word(i int) string             { return wordAt(s.sql, s.toks, i) }
func (s *stmt) punct(i int, mark string) bool { return punctAt(s.sql, s.toks, i, mark) }
func (s *stmt) closing(i int) int             { return closingIndex(s.sql, s.toks, i) }
func (s *stmt) name(i int) nameRef            { return s.r.nameAt(s.sql, s.toks, i) }
func (s *stmt) all() []span                   { return []span{{0, len(s.toks)}} }
func (r nameRef) span() span                  { return span{r.from, r.to} }

// is says whether the tokens from i are the unquoted words words.
func (s *stmt) is(i int, words ...string) bool {
	for k, word := range words {
		if s.word(i+k) != word {
			return false
		}
	}
	return true
}

// find is the index of the first token from from, outside parentheses and brackets, from which
// the unquoted words words begin, or -1.
func (s *stmt) find(from int, words ...string) int {
	depth := 0
	for i := from; i < len(s.toks); i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && s.is(i, words...):
			return i
		}
	}
	return -1
}

// items splits the tokens from up to to at each comma outside parentheses and brackets.
func (s *stmt) items(from, to int) []span {
	var items []span
	depth, start := 0, from
	for i := from; i < to; i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && s.punct(i, ","):
			items = append(items, span{start, i})
			start = i + 1
		}
	}
	if start < to {
		items = append(items, span{start, to})
	}
	return items
}

// words is the lower-case text of the first three tokens from from up to to, for an error.
func (s *stmt) words(from, to int) string {
	var words []string
	for i := from; i < to && i < from+3; i++ {
		words = append(words, strings.ToLower(s.sql[s.toks[i].start:s.toks[i].end]))
	}
	return strings.Join(words, " ")
}

// head is the statement's first words, lower case.
func (s *stmt) head() string { return s.words(0, min(2, len(s.toks))) }

// single is the one identifier at i, as Postgres reads it, or "".
func (s *stmt) single(i int) string { return identifierAt(s.sql, s.toks, i) }

// identifierAt is the one identifier tokens[i] is, as Postgres reads it, or "".
func identifierAt(sql string, tokens []sqlToken, i int) string {
	if i >= len(tokens) || !isNamePart(tokens[i].kind) {
		return ""
	}
	if tokens[i].kind == sqlQuotedIdentifier {
		return truncateIdentifier(tokens[i].identifier)
	}
	return truncateIdentifier(downcaseIdentifier(sql[tokens[i].start:tokens[i].end]))
}

// judged says whether a placeholder of st's statement decides what the guard or CI judges, so
// that one anywhere but the names st's kind keeps makes it DynamicSQL.
func judged(st Statement) bool {
	switch st.(type) {
	case DML, TableStatement, Truncate, NoTable, CreateType, DynamicSQL:
		return false
	}
	return true
}

// emit adds st, read from the tokens of scope. In a template, a statement of a judged kind with a
// placeholder in scope outside the names allowed is DynamicSQL.
func (s *stmt) emit(st Statement, scope []span, allowed ...span) {
	if s.r.template && judged(st) {
		for _, sp := range scope {
			for i := sp.from; i < sp.to; i++ {
				if s.r.placeholderAt(s.toks, i) != "" && !slices.ContainsFunc(allowed, func(a span) bool { return a.from <= i && i < a.to }) {
					st = DynamicSQL{}
				}
			}
		}
	}
	s.r.statements = append(s.r.statements, st)
}

// operandWords are the words that are no reserved keyword and after which an operand stands: the
// right side of like, ilike, similar to, escape, between, overlaps and at time zone.
var operandWords = wordSet("like ilike similar escape between overlaps zone")

// juxtaposed says whether the token at i stands right after an operand, with no operator or
// keyword between: after a ) or a ], a literal, a parameter, a quoted name, or a word that is no
// reserved keyword and no word of operandWords. Only a column's type, an index element's
// operator class or collation, or a clause's word (include, filter, over) stands there, and no
// operand: a typed literal's type or a call.
func (s *stmt) juxtaposed(i int) bool {
	if i < 1 {
		return false
	}
	switch prev := s.toks[i-1]; prev.kind {
	case sqlString, sqlDollarString, sqlUnicodeEscape, sqlNumber, sqlParam, sqlQuotedIdentifier:
		return true
	case sqlWord:
		word := s.word(i - 1)
		return !reservedKeywords[word] && !operandWords[word]
	}
	return s.punct(i-1, ")") || s.punct(i-1, "]")
}

func (s *stmt) unclassified() { s.emit(Unclassified{Head: s.head()}, s.all()) }
func (s *stmt) noTable()      { s.emit(NoTable{Head: s.head()}, s.all()) }

// headerSkips adds to skip the name of the function a create function or procedure defines, and of
// each function, procedure or routine a drop, alter, comment, grant, revoke or security label
// names, which no statement calls.
func (s *stmt) headerSkips(skip map[int]bool) {
	switch s.word(0) {
	case "create":
		i := 1
		if s.is(i, "or", "replace") {
			i += 2
		}
		if s.is(i, "function") || s.is(i, "procedure") {
			skip[s.base+i+1] = true
		}
	case "drop", "alter", "comment", "grant", "revoke", "security":
		for i := range s.toks {
			if !s.is(i, "function") && !s.is(i, "procedure") && !s.is(i, "routine") {
				continue
			}
			j := i + 1
			if s.is(j, "if", "exists") {
				j += 2
			}
			for j < len(s.toks) && isNamePart(s.toks[j].kind) {
				n := s.name(j)
				if !s.punct(n.to, "(") {
					break
				}
				skip[s.base+j] = true
				j = s.closing(n.to) + 1
				if !s.punct(j, ",") {
					break
				}
				j++
			}
		}
	}
}

func (s *stmt) classify() error {
	// format's %I writes an unreserved keyword unquoted, so a placeholder after the head word may
	// stand for the kind of object the statement is about.
	if s.r.template && slices.Contains([]string{"create", "alter", "drop", "reindex"}, s.word(0)) && s.r.placeholderAt(s.toks, 1) != "" {
		s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicKeyword})
		return nil
	}
	switch s.word(0) {
	case "select", "insert", "update", "delete", "merge", "values", "with", "table", "call":
		s.dml()
	case "create":
		return s.create()
	case "alter":
		s.alter()
	case "drop":
		s.drop()
	case "do":
		return s.do()
	case "truncate":
		s.truncate()
	case "reindex":
		s.reindex()
	case "cluster":
		s.cluster()
	case "lock":
		s.lock()
	case "analyze", "analyse":
		s.analyze()
	case "comment":
		s.comment()
	case "grant", "revoke":
		s.grant()
	case "set", "reset":
		s.setting()
	default:
		if s.punct(0, "(") {
			s.dml()
			return nil
		}
		s.unclassified()
	}
	return nil
}
