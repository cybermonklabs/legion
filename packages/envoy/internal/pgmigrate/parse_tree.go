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

func parseTree(sql string) (tree *pg_query.ParseResult, err error) {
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
