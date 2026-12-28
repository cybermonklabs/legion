package eventidtest

import (
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	pganalyze "github.com/pganalyze/pg_query_go/v6"
)

func TestTheParserHelperAnswersAsThisProcess(t *testing.T) {
	t.Parallel()
	helper := startedParserHelper(t)
	function := `create function f() returns void language plpgsql as $$ begin insert into comments (author) values ('a'); end $$`
	for _, asked := range []struct{ op, input string }{
		{"sql", "select 1"},
		{"sql", "insert into comments (id, author) values ('a', 'b'); update comments set author = 'c'"},
		{"sql", "select from where"},
		{"sql", "create \xff"},
		{"sql", "do $$ begin perform 1; end $$"},
		{"plpgsql", function},
		{"plpgsql", `create function f() returns void language plpgsql as $$ begin perfrom; end $$`},
		{"scan", "select 'a' -- the end"},
		{"scan", "select 'a"},
	} {
		inHelper, inProcess := outcomeOf(parseWith(helper, asked.op, asked.input)), outcomeOf(parseWith(inProcessParser{}, asked.op, asked.input))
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

func TestAParserHelperWithOneWorkerAnswersManyLargeQuestionsAtOnce(t *testing.T) {
	t.Parallel()
	helper := startedParserHelper(t, "GOMAXPROCS=1")
	var asking sync.WaitGroup
	trees := make([]string, 16)
	for index := range trees {
		asking.Go(func() {
			tree, err := helper.sql(strings.Repeat("select 1;", 20000+index))
			if err != nil {
				t.Errorf("question %d: %v", index, err)
			}
			trees[index] = tree
		})
	}
	asking.Wait()
	for index, tree := range trees {
		if got := strings.Count(tree, `"SelectStmt"`); got != 20000+index {
			t.Errorf("question %d: the tree holds %d statements, want %d", index, got, 20000+index)
		}
	}
}

func parseWith(parser pgParser, op, input string) func() (string, *pganalyze.ScanResult, error) {
	return func() (string, *pganalyze.ScanResult, error) {
		switch op {
		case "sql":
			tree, err := parser.sql(input)
			return tree, nil, err
		case "plpgsql":
			tree, err := parser.plpgsql(input)
			return tree, nil, err
		}
		result, err := parser.scan(input)
		return "", result, err
	}
}

func startedParserHelper(t *testing.T, env ...string) *parserHelper {
	t.Helper()
	path := parserHelperPath()
	if path == "" {
		path = filepath.Join(t.TempDir(), "pgqueryhelper")
		build := exec.Command("go", "build", "-o", path, "github.com/sjawhar/envoy/internal/dispatch/eventidtest/pgqueryhelper")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build the parser helper: %v\n%s", err, out)
		}
	}
	helper, err := startParserHelper(path, env...)
	if err != nil {
		t.Fatalf("start the parser helper: %v", err)
	}
	t.Cleanup(func() {
		if err := helper.stop(); err != nil {
			t.Errorf("stop the parser helper: %v", err)
		}
	})
	return helper
}
