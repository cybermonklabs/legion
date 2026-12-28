package eventidtest

import (
	"os/exec"
	"path/filepath"
	"testing"

	pganalyze "github.com/pganalyze/pg_query_go/v6"
)

func TestTheParserHelperAnswersAsThisProcess(t *testing.T) {
	t.Parallel()
	helper, err := startParserHelper(builtParserHelper(t))
	if err != nil {
		t.Fatalf("start the parser helper: %v", err)
	}
	function := `create function f() returns void language plpgsql as $$ begin insert into comments (author) values ('a'); end $$`
	for _, asked := range []struct{ op, input string }{
		{"sql", "select 1"},
		{"sql", "insert into comments (id, author) values ('a', 'b'); update comments set author = 'c'"},
		{"sql", "select from where"},
		{"sql", "do $$ begin perform 1; end $$"},
		{"plpgsql", function},
		{"plpgsql", `create function f() returns void language plpgsql as $$ begin perfrom; end $$`},
		{"scan", "select 'a' -- the end"},
		{"scan", "select 'a"},
	} {
		parse := func(parser pgParser) func() (string, *pganalyze.ScanResult, error) {
			return func() (string, *pganalyze.ScanResult, error) {
				switch asked.op {
				case "sql":
					tree, err := parser.sql(asked.input)
					return tree, nil, err
				case "plpgsql":
					tree, err := parser.plpgsql(asked.input)
					return tree, nil, err
				}
				result, err := parser.scan(asked.input)
				return "", result, err
			}
		}
		inHelper, inProcess := outcomeOf(parse(helper)), outcomeOf(parse(inProcessParser{}))
		if !sameOutcome(inHelper, inProcess) {
			t.Errorf("%s of %q:\nhelper:  %s\nprocess: %s", asked.op, asked.input, inHelper, inProcess)
		}
		changed := inHelper
		changed.tree += " "
		if sameOutcome(changed, inProcess) {
			t.Errorf("%s of %q: a tree one space longer compares the same", asked.op, asked.input)
		}
	}
}

func builtParserHelper(t *testing.T) string {
	t.Helper()
	if path := parserHelperPath(); path != "" {
		return path
	}
	path := filepath.Join(t.TempDir(), "pgqueryhelper")
	build := exec.Command("go", "build", "-o", path, "github.com/sjawhar/envoy/internal/dispatch/eventidtest/pgqueryhelper")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the parser helper: %v\n%s", err, out)
	}
	return path
}
