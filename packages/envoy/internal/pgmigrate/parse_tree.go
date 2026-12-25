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

var errNotUTF8 = errors.New("the text is not valid UTF-8")

var errParserPanicked = errors.New("the parser panicked")

var trappedLine atomic.Pointer[string]

type parserTrappedError struct{ first string }

func (e parserTrappedError) Error() string {
	return fmt.Sprintf("the parser trapped earlier in this process, on a text whose first line of SQL is %q", e.first)
}

// ParseTree reads SQL using PostgreSQL's parser. It rejects invalid UTF-8 and
// refuses further parses in this process after a parser panic.
func ParseTree(sql string) (tree *pg_query.ParseResult, err error) {
	if first := trappedLine.Load(); first != nil {
		return nil, parserTrappedError{first: *first}
	}
	if !utf8.ValidString(sql) {
		return nil, errNotUTF8
	}
	defer func() {
		if recover() != nil {
			line := firstLine(sql)
			trappedLine.CompareAndSwap(nil, &line)
			tree, err = nil, errParserPanicked
		}
	}()
	return pgquery.Parse(sql)
}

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

// StatementsOf returns the statement nodes after checking their byte spans in
// the SQL passed to ParseTree. It returns false for a missing node or invalid span.
func StatementsOf(sql string, tree *pg_query.ParseResult) ([]*pg_query.Node, bool) {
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
