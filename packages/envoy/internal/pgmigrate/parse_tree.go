package pgmigrate

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

// errNotUTF8 is the error parseTree answers for a text that is not valid UTF-8, wherever the bad
// byte is, a comment included: PostgreSQL refuses such a text too.
var errNotUTF8 = errors.New("the text is not valid UTF-8")

// errParserPanicked is the error parseTree and ScanSQL answer where go-pgquery's Parse or Scan
// panics on a text.
var errParserPanicked = errors.New("the parser panicked")

// trappedLine is the firstLine of the first text on which go-pgquery's Parse or Scan panicked in
// this process, nil until one has. go-pgquery turns a wasm trap into a panic and puts the trapped
// instance back into its pool, where later calls on it answer wrong or trap again; so the runner
// refuses every later text as a text that does not parse.
var trappedLine atomic.Pointer[string]

// parserTrappedError is the error parseTree and ScanSQL answer for every text once Parse or Scan
// has panicked in this process (trappedLine): first is the firstLine of the text that trapped.
type parserTrappedError struct{ first string }

func (e parserTrappedError) Error() string {
	return fmt.Sprintf("the parser trapped earlier in this process, on a text whose first line of SQL is %q", e.first)
}

// ParseTree is parseTree for the store's later-migrations rule, which only its test and the
// release-order command run.
func ParseTree(sql string) (*pg_query.ParseResult, error) {
	return parseTree(sql)
}

// ScanSQL reads sql into Postgres's own scanner's tokens, a string and a comment each one token,
// with go-pgquery's Scan under parseTree's rule: once Parse or Scan has panicked in this process it
// answers parserTrappedError, it answers errNotUTF8 for a text that is not valid UTF-8, and a panic
// of its own is errParserPanicked, after which both answer parserTrappedError. pg_query_go's own
// Scan needs cgo, which the server's build leaves out.
func ScanSQL(sql string) (*pg_query.ScanResult, error) {
	return underTrapRule(sql, pgquery.Scan)
}

// parseTree reads sql with Postgres's own parser into its typed parse tree. Once go-pgquery's
// Parse or Scan has panicked in this process, it answers every text a parserTrappedError, naming
// the firstLine of the text that trapped, and calls Parse no more (trappedLine). Otherwise it first
// checks the whole text with utf8.ValidString and answers errNotUTF8 for a text that is not valid
// UTF-8, wherever the bad byte is, a comment included: without the check, Parse refuses a bad byte
// in a literal, a quoted name or a dollar-quoted body and reads one in a comment. It then calls
// go-pgquery's Parse and turns a panic into errParserPanicked. The first panic in the process keeps
// the text's firstLine, which the check has made valid UTF-8. Parse here and Scan in ScanSQL are the
// two calls of go-pgquery outside the tests, and both run under this rule (underTrapRule).
func parseTree(sql string) (*pg_query.ParseResult, error) {
	return underTrapRule(sql, pgquery.Parse)
}

// underTrapRule calls call, go-pgquery's Parse or Scan, on sql as parseTree says.
func underTrapRule[T any](sql string, call func(string) (T, error)) (result T, err error) {
	var none T
	if first := trappedLine.Load(); first != nil {
		return none, parserTrappedError{first: *first}
	}
	if !utf8.ValidString(sql) {
		return none, errNotUTF8
	}
	defer func() {
		if recover() != nil {
			line := firstLine(sql)
			trappedLine.CompareAndSwap(nil, &line)
			result, err = none, errParserPanicked
		}
	}()
	return call(sql)
}

// firstLine is the first line of sql that is neither blank nor, once its leading white space is
// removed, a `--` comment, so that it names no marker line of a marked migration; or the first line
// of sql where every line is blank or a comment. It is cut to at most 80 bytes on a rune boundary.
func firstLine(sql string) string {
	chosen, _, _ := strings.Cut(sql, "\n")
	for rest := sql; ; {
		line, after, hasNL := strings.Cut(rest, "\n")
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			chosen = line
			break
		}
		if !hasNL {
			break
		}
		rest = after
	}
	if len(chosen) <= 80 {
		return chosen
	}
	end := 80
	for end > 0 && !utf8.RuneStart(chosen[end]) {
		end--
	}
	return chosen[:end]
}

// statementsOf checks the parser's statement locations and returns their nodes. ok is false for
// a statement node with no member (a member these generated types do not declare lands in the
// node's unknown bytes) and for a location below 0, above its end, or an end above len(sql).
func statementsOf(sql string, tree *pg_query.ParseResult) ([]*pg_query.Node, bool) {
	statements := make([]*pg_query.Node, len(tree.GetStmts()))
	for i, s := range tree.GetStmts() {
		location := int(s.GetStmtLocation())
		end := len(sql)
		if s.GetStmtLen() > 0 {
			end = location + int(s.GetStmtLen())
		}
		if s.GetStmt().GetNode() == nil || location < 0 || location > end || end > len(sql) {
			return nil, false
		}
		statements[i] = s.GetStmt()
	}
	return statements, true
}
