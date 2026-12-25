package pgmigrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	pgparser "github.com/wasilibs/go-pgquery/parser"
)

var errNotUTF8 = errors.New("the text is not valid UTF-8")

var errParserPanicked = errors.New("the parser panicked")

var trappedLine atomic.Pointer[string]

type parserTrappedError struct{ first string }

func (e parserTrappedError) Error() string {
	return fmt.Sprintf("the parser trapped earlier in this process, on a text whose first line of SQL is %q", e.first)
}

// GuardParse runs parse, a parse of sql with libpg_query's WebAssembly, under the guard every such
// parse in the process shares: it refuses a text that is not valid UTF-8, answers a trap of the
// parser with an error, and refuses every later text once the parser has trapped.
func GuardParse(sql string, parse func(sql string) error) (err error) {
	if first := trappedLine.Load(); first != nil {
		return parserTrappedError{first: *first}
	}
	if !utf8.ValidString(sql) {
		return errNotUTF8
	}
	defer func() {
		if recover() != nil {
			line := firstLine(sql)
			trappedLine.CompareAndSwap(nil, &line)
			err = errParserPanicked
		}
	}()
	return parse(sql)
}

type parseResult struct {
	Stmts []struct {
		Stmt         node `json:"stmt"`
		StmtLocation int  `json:"stmt_location"`
		StmtLen      int  `json:"stmt_len"`
	} `json:"stmts"`
}

type node map[string]json.RawMessage

func parseTree(sql string) (*parseResult, error) {
	var tree *parseResult
	err := GuardParse(sql, func(sql string) error {
		out, err := pgparser.ParseToJSON(sql)
		if err != nil {
			return err
		}
		tree = &parseResult{}
		return json.Unmarshal([]byte(out), tree)
	})
	if err != nil {
		return nil, err
	}
	return tree, nil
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

func statementsOf(sql string, tree *parseResult) ([]node, bool) {
	statements := make([]node, len(tree.Stmts))
	for i, s := range tree.Stmts {
		location := s.StmtLocation
		end := len(sql)
		if s.StmtLen > 0 {
			end = location + s.StmtLen
		}
		if len(s.Stmt) == 0 || location < 0 || location > end || end > len(sql) {
			return nil, false
		}
		statements[i] = s.Stmt
	}
	return statements, true
}
