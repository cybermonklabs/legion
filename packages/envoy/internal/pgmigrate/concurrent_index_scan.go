package pgmigrate

import (
	"errors"
	"fmt"
	"strings"
)

// concurrentIndexHead is the head scanConcurrentIndex requires a marked migration's one statement
// to begin with, as its refusals name it.
const concurrentIndexHead = "CREATE INDEX CONCURRENTLY IF NOT EXISTS <name> ON [ONLY] <table>"

// errUniqueIndex is the refusal of a unique build, by scanConcurrentIndex and concurrentIndex alike,
// so the two readers refuse it in one text.
var errUniqueIndex = errors.New("non-transactional migration must create a non-unique index; UNIQUE builds cannot bypass the census size limit")

// scanConcurrentIndex is concurrentIndex's reading of a marked migration, made with this package's
// scanner (scanSQL, the transcription of Postgres's scan.l) rather than libpg_query, whose
// WebAssembly module costs about 1.7 s of CPU and 220 MiB of heap to compile at its first parse
// in a process (set.go, the doc of LoadBuilt). ExecNonTransactional reads a marked migration with
// it when the migration's turn comes, so a runner that applies one compiles nothing.
//
// Every token but space and comments must make exactly one statement: a semicolon may end it,
// and any token after that semicolon is a second statement, refused. The statement's tokens must
// begin CREATE INDEX CONCURRENTLY IF NOT EXISTS <name> ON [ONLY] <table>, its keywords matched in
// any case of A-Z, as Postgres matches a keyword (ScanKeywordLookup). In Postgres's grammar that
// head begins only a non-unique, idempotent, concurrent index build, so the refusals concurrentIndex
// makes follow from it: CREATE UNIQUE INDEX, a build without CONCURRENTLY, without IF NOT EXISTS
// or without a name, and every statement that is not an index build. The table is the grammar's
// relation_expr: a qualified name, alone, followed by *, after ONLY, or inside parentheses after
// ONLY. Nothing after the table is read: Postgres parses the whole statement when it runs it and
// refuses there what its grammar refuses, before anything is built. A second statement cannot
// reach Postgres, since this function refuses every token after the statement's semicolon, and
// Postgres also refuses CREATE INDEX CONCURRENTLY in a query string of several statements
// (SQLSTATE 25001).
//
// The index's name and the table's schema and name are read as Postgres reads an identifier: a
// quoted name as written, its doubled quotes undone, and an unquoted name with A-Z alone made
// lower case, as downcase_identifier does under a multibyte server encoding such as UTF-8; each is
// then cut to NAMEDATALEN - 1 bytes on a character boundary, as truncate_identifier does. A table
// named without a schema reads an empty schema, as libpg_query's does.
//
// What libpg_query reads and this refuses, since no migration of either set writes it: a table
// named catalog.schema.table, a Unicode-escaped name (U&"…"), and an empty statement before the
// index build or after its semicolon (;;). It refuses an unquoted ON where the index's name goes,
// since ON is a reserved keyword and no name, but it reads no other keyword list: a name that is
// another reserved keyword is read as a name, and Postgres refuses the statement when it runs it.
func scanConcurrentIndex(sql string) (indexStatement, error) {
	var index indexStatement
	var statement []sqlToken
	ended := false
	if err := scanSQL(sql, func(token sqlToken) error {
		switch {
		case token.kind == sqlSpace || token.kind == sqlComment:
			return nil
		case ended:
			return errors.New("non-transactional migration must contain exactly one CREATE INDEX CONCURRENTLY IF NOT EXISTS statement, and Postgres reads another after its semicolon")
		case token.kind == sqlOther && sql[token.start:token.end] == ";":
			ended = true
			return nil
		}
		statement = append(statement, token)
		return nil
	}); err != nil {
		return index, err
	}
	if len(statement) == 0 {
		return index, errors.New("non-transactional migration must contain exactly one CREATE INDEX CONCURRENTLY IF NOT EXISTS statement, and holds none")
	}
	r := headReader{sql: sql, tokens: statement}
	if !r.keyword("create") {
		return index, r.refusal("CREATE")
	}
	if r.keyword("unique") {
		return index, errUniqueIndex
	}
	for _, word := range []string{"index", "concurrently", "if", "not", "exists"} {
		if !r.keyword(word) {
			return index, r.refusal(strings.ToUpper(word))
		}
	}
	// ON is a reserved keyword, so an unquoted on here is the ON of a build that names no index.
	if r.peekKeyword("on") {
		return index, r.refusal("the index's name")
	}
	name, err := r.name("the index's name")
	if err != nil {
		return index, err
	}
	if !r.keyword("on") {
		return index, r.refusal("ON")
	}
	parenthesized := r.keyword("only") && r.punctuation("(")
	var parts []string
	for {
		part, err := r.name("the table's name")
		if err != nil {
			return index, err
		}
		parts = append(parts, part)
		if !r.punctuation(".") {
			break
		}
	}
	if len(parts) > 2 {
		return index, fmt.Errorf("non-transactional migration must begin %s, its table named <table> or <schema>.<table>: it names the table in %d dotted parts", concurrentIndexHead, len(parts))
	}
	if parenthesized && !r.punctuation(")") {
		return index, r.refusal("the ) after ONLY (<table>")
	}
	index.Idxname = name
	index.Concurrent = true
	index.IfNotExists = true
	index.Relation.Relname = parts[len(parts)-1]
	if len(parts) == 2 {
		index.Relation.Schemaname = parts[0]
	}
	return index, nil
}

// headReader reads the tokens of one statement of sql from the first, a token at a time.
type headReader struct {
	sql    string
	tokens []sqlToken
	at     int
}

// peekKeyword says whether the reader's token is the unquoted keyword word, written in lower case,
// in any case of A-Z: the word downcaseIdentifier makes of it, compared byte by byte.
func (r *headReader) peekKeyword(word string) bool {
	if r.at == len(r.tokens) || r.tokens[r.at].kind != sqlWord {
		return false
	}
	text := r.sql[r.tokens[r.at].start:r.tokens[r.at].end]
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

// keyword reads the reader's token where it is the keyword word (peekKeyword), and says whether
// it was.
func (r *headReader) keyword(word string) bool {
	if !r.peekKeyword(word) {
		return false
	}
	r.at++
	return true
}

// punctuation reads the reader's token where it is the one-byte token mark, and says whether it
// was.
func (r *headReader) punctuation(mark string) bool {
	if r.at == len(r.tokens) || r.tokens[r.at].kind != sqlOther || r.sql[r.tokens[r.at].start:r.tokens[r.at].end] != mark {
		return false
	}
	r.at++
	return true
}

// name reads the reader's token as one part of a name, what, as Postgres reads an identifier: a
// word downcased (downcaseIdentifier) or a quoted identifier as written, each cut to NAMEDATALEN - 1
// bytes (truncateIdentifier). A quoted identifier scan.l refuses, one that is empty or that runs
// unterminated to the end of the text, is refused, and so is a Unicode-escaped one, which this
// reader does not decode.
func (r *headReader) name(what string) (string, error) {
	if r.at == len(r.tokens) {
		return "", r.refusal(what)
	}
	token := r.tokens[r.at]
	var name string
	switch token.kind {
	case sqlWord:
		name = downcaseIdentifier(r.sql[token.start:token.end])
	case sqlQuotedIdentifier:
		// scanSQL decodes a quoted identifier's doubled quotes, so a terminated one is two quotes
		// longer than its name with each of the name's quotes doubled; one that runs to the end of
		// the text unterminated is a quote shorter.
		if token.identifier == "" || token.end-token.start != len(token.identifier)+strings.Count(token.identifier, `"`)+2 {
			return "", fmt.Errorf("non-transactional migration must begin %s: %s is an empty or unterminated quoted name, which Postgres refuses", concurrentIndexHead, what)
		}
		name = token.identifier
	case sqlUnicodeEscape:
		return "", fmt.Errorf("non-transactional migration must begin %s: %s is written with Unicode escapes (U&), which this reader does not decode; write it as a plain or quoted name", concurrentIndexHead, what)
	default:
		return "", r.refusal(what)
	}
	r.at++
	return truncateIdentifier(name), nil
}

// refusal is the refusal of a statement whose head has another token, or none, where want goes.
func (r *headReader) refusal(want string) error {
	found := "the end of the statement"
	if r.at < len(r.tokens) {
		found = fmt.Sprintf("%q", r.sql[r.tokens[r.at].start:r.tokens[r.at].end])
	}
	return fmt.Errorf("non-transactional migration must begin %s: it has %s where %s goes", concurrentIndexHead, found, want)
}

// downcaseIdentifier is Postgres's downcase_identifier under a multibyte server encoding, UTF-8
// among them: A-Z become a-z and every other byte stays as it is. A word with no capital A-Z is
// answered as it is.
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

// truncateIdentifier is Postgres's truncate_identifier: a name of NAMEDATALEN bytes or more is cut
// to the longest prefix of at most NAMEDATALEN - 1 bytes that ends on a character boundary, as
// pg_mbcliplen cuts it under UTF-8, reading each character's length from its first byte
// (pg_utf_mblen).
func truncateIdentifier(name string) string {
	if len(name) < namedatalen {
		return name
	}
	clipped := 0
	for {
		n := utf8CharLength(name[clipped])
		if clipped+n > namedatalen-1 {
			return name[:clipped]
		}
		clipped += n
	}
}

// utf8CharLength is pg_utf_mblen: the length of the UTF-8 character whose first byte is c, and 1
// for a byte no character begins with.
func utf8CharLength(c byte) int {
	switch {
	case c&0x80 == 0:
		return 1
	case c&0xe0 == 0xc0:
		return 2
	case c&0xf0 == 0xe0:
		return 3
	case c&0xf8 == 0xf0:
		return 4
	}
	return 1
}
