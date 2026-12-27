package pgmigrate

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/pglex"
)

const (
	concurrentBuildHead = buildShape + " <name> ON [ONLY] <table>"
	concurrentDropHead  = dropShape + " [RESTRICT]"
)

func scanConcurrentIndex(sql string) (concurrentStatement, error) {
	var admitted concurrentStatement
	var statement []pglex.Lexeme
	ended := false
	if err := pglex.Scan(sql, func(token pglex.Lexeme) error {
		switch {
		case token.Kind == pglex.Space || token.Kind == pglex.Comment:
			return nil
		case ended:
			return errors.New(oneStatementRefusal + ": another token follows its semicolon")
		case token.Kind == pglex.Other && sql[token.Start:token.End] == ";":
			ended = true
			return nil
		}
		statement = append(statement, token)
		return nil
	}); err != nil {
		return admitted, err
	}
	if len(statement) == 0 {
		return admitted, errors.New(oneStatementRefusal + ": it holds none")
	}
	r := headReader{sql: sql, tokens: statement, head: concurrentBuildHead + " or " + concurrentDropHead}
	if r.keyword("drop") {
		r.head = concurrentDropHead
		if err := r.keywords("index", "concurrently", "if", "exists"); err != nil {
			return admitted, err
		}
		for {
			if err := r.skipName("the index's name"); err != nil {
				return admitted, err
			}
			if !r.punctuation(".") {
				break
			}
		}
		r.keyword("restrict")
		if r.at != len(r.tokens) {
			return admitted, r.refusal("the end of the DROP statement after one index and optional RESTRICT")
		}
		return concurrentStatement{Drop: true}, nil
	}
	if !r.keyword("create") {
		return admitted, r.refusal("CREATE or DROP")
	}
	r.head = concurrentBuildHead
	unique := r.keyword("unique")
	if err := r.keywords("index", "concurrently", "if", "not", "exists"); err != nil {
		return admitted, err
	}
	if r.peekKeyword("on") {
		return admitted, r.refusal("the index's name")
	}
	name, err := r.name("the index's name")
	if err != nil {
		return admitted, err
	}
	if !r.keyword("on") {
		return admitted, r.refusal("ON")
	}
	parenthesized := r.keyword("only") && r.punctuation("(")
	var parts []string
	for {
		part, err := r.name("the table's name")
		if err != nil {
			return admitted, err
		}
		parts = append(parts, part)
		if !r.punctuation(".") {
			break
		}
	}
	if len(parts) > 2 {
		return admitted, fmt.Errorf("non-transactional migration must begin %s, its table named <table> or <schema>.<table>: it names the table in %d dotted parts", concurrentBuildHead, len(parts))
	}
	if parenthesized && !r.punctuation(")") {
		return admitted, r.refusal("the ) after ONLY (<table>")
	}
	index := &admitted.Build
	index.Idxname = name
	index.Concurrent = true
	index.Unique = unique
	index.IfNotExists = true
	index.Relation.Relname = parts[len(parts)-1]
	if len(parts) == 2 {
		index.Relation.Schemaname = parts[0]
	}
	return admitted, nil
}

type headReader struct {
	sql    string
	tokens []pglex.Lexeme
	at     int
	head   string
}

func (r *headReader) peekKeyword(word string) bool {
	if r.at == len(r.tokens) || r.tokens[r.at].Kind != pglex.Word {
		return false
	}
	text := r.sql[r.tokens[r.at].Start:r.tokens[r.at].End]
	if len(text) != len(word) {
		return false
	}
	for i := range len(text) {
		c := text[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != word[i] {
			return false
		}
	}
	return true
}

func (r *headReader) keyword(word string) bool {
	if !r.peekKeyword(word) {
		return false
	}
	r.at++
	return true
}

func (r *headReader) keywords(words ...string) error {
	for _, word := range words {
		if !r.keyword(word) {
			return r.refusal(strings.ToUpper(word))
		}
	}
	return nil
}

func (r *headReader) punctuation(mark string) bool {
	if r.at == len(r.tokens) || r.tokens[r.at].Kind != pglex.Other || r.sql[r.tokens[r.at].Start:r.tokens[r.at].End] != mark {
		return false
	}
	r.at++
	return true
}

func (r *headReader) name(what string) (string, error) {
	if err := r.skipName(what); err != nil {
		return "", err
	}
	token := r.tokens[r.at-1]
	if token.Kind == pglex.QuotedIdentifier {
		return pglex.TruncateIdentifier(token.Identifier), nil
	}
	return pglex.TruncateIdentifier(downcaseIdentifier(r.sql[token.Start:token.End])), nil
}

func (r *headReader) skipName(what string) error {
	if r.at == len(r.tokens) {
		return r.refusal(what)
	}
	token := r.tokens[r.at]
	switch token.Kind {
	case pglex.Word:
	case pglex.QuotedIdentifier:
		if token.Identifier == "" || token.End-token.Start != len(token.Identifier)+strings.Count(token.Identifier, `"`)+2 {
			return fmt.Errorf("non-transactional migration must begin %s: %s is an empty or unterminated quoted name, which Postgres refuses", r.head, what)
		}
	case pglex.UnicodeEscape:
		return fmt.Errorf("non-transactional migration must begin %s: %s is written with Unicode escapes (U&), which this reader does not decode; write it as a plain or quoted name", r.head, what)
	default:
		return r.refusal(what)
	}
	r.at++
	return nil
}

func (r *headReader) refusal(want string) error {
	found := "the end of the statement"
	if r.at < len(r.tokens) {
		found = fmt.Sprintf("%q", r.sql[r.tokens[r.at].Start:r.tokens[r.at].End])
	}
	return fmt.Errorf("non-transactional migration must begin %s: it has %s where %s goes", r.head, found, want)
}

func downcaseIdentifier(word string) string {
	var lowered []byte
	for i := range len(word) {
		if c := word[i]; 'A' <= c && c <= 'Z' {
			if lowered == nil {
				lowered = []byte(word)
			}
			lowered[i] = c + ('a' - 'A')
		}
	}
	if lowered == nil {
		return word
	}
	return string(lowered)
}
