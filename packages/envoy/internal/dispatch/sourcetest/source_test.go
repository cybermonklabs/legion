package sourcetest

import (
	"go/ast"
	"strings"
	"testing"
)

func TestSQLCandidatesUseBuilderArgumentsAtTheirCallsites(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
const tail = ") select issue_key from scoped"
func scoped(rows string) string { return "with scoped as materialized (" + rows + tail }
func read() { query(scoped("select issue_key from priority_members")) }
func forbidden() { query(scoped("select issue_key, inherited from priority_members")) }
func unresolved(rows string) { query(scoped(rows)) }
func owner() { switched(func() { query(scoped("select rule_projects from priority_members")) }) }
func fragment() { _ = "fragment as (" + scoped("select issue_key, inherited from priority_members") + ")" }
func composed() { query("with fragment as (" + scoped("select issue_key, inherited from priority_members") + ") select issue_key from fragment") }
`,
	})
	constants, err := StringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources)
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		candidates := SQLCandidatesIn(fn.Body, "reader", constants, builders)
		switch fn.Name.Name {
		case "scoped", "owner", "fragment":
			if len(candidates) != 0 {
				t.Errorf("%s has %d standalone candidates, want none", fn.Name, len(candidates))
			}
		case "read", "forbidden", "composed":
			if len(candidates) != 1 {
				t.Fatalf("%s has %d candidates, want one", fn.Name, len(candidates))
			}
			candidate := candidates[0]
			if candidate.Err != nil {
				t.Fatalf("%s: %v", fn.Name, candidate.Err)
			}
			problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, false)
			if err != nil {
				t.Fatalf("%s: %v: %s", fn.Name, err, candidate.SQL)
			}
			if got := len(problems) > 0; got != (fn.Name.Name != "read") {
				t.Errorf("%s copy reads = %v", fn.Name, problems)
			}
		case "unresolved":
			if len(candidates) != 1 || candidates[0].Err == nil {
				t.Errorf("unresolved builder argument must remain an error: %+v", candidates)
			}
		}
	}
}

func TestStringTextExpandsNestedBuildersWithoutDroppingUnknowns(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func projection(alias string) string { return alias + ".issue_key" }
func selection(alias, predicate string) string { return "select " + projection(alias) + " from priority_members " + alias + " where " + predicate }
`,
	})
	builders := StringBuilders(sources)
	for _, test := range []struct {
		name, call, want string
		wantError        bool
	}{
		{"base projection", `selection("m", "m.own")`, "select m.issue_key from priority_members m where m.own", false},
		{"copy predicate", `selection("m", "m.inherited")`, "select m.issue_key from priority_members m where m.inherited", false},
		{"unknown argument", `selection("m", runtimePredicate())`, "select m.issue_key from priority_members m where ", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := requestFixtureSources(t, map[string]string{"reader/call.go": "package reader; var sql = " + test.call})
			expression := fixture[0].File.Decls[0].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Values[0]
			text, err := StringText(expression, "reader", nil, builders)
			if (err != nil) != test.wantError || strings.TrimSpace(text) != strings.TrimSpace(test.want) {
				t.Errorf("StringText = %q, %v; want %q, error=%t", text, err, test.want, test.wantError)
			}
		})
	}
}

func TestSQLCandidatesCheckAClosureInItsOwnExecutionContext(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func read() { transaction(func() { query("select to_jsonb(m) from priority_members m") }) }
`,
	})
	fn := sources[0].File.Decls[0].(*ast.FuncDecl)
	var closure *ast.FuncLit
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if literal, ok := node.(*ast.FuncLit); ok {
			closure = literal
			return false
		}
		return true
	})
	if closure == nil {
		t.Fatal("fixture has no closure")
	}
	candidates := SQLCandidatesIn(closure.Body, "reader", nil, nil)
	if len(candidates) != 1 || candidates[0].Err != nil {
		t.Fatalf("closure candidates = %+v", candidates)
	}
	problems, err := CopyReads(candidates[0].SQL, map[string]bool{"priority_members": true}, nil, false)
	if err != nil || len(problems) == 0 {
		t.Fatalf("closure whole-row read = %v, %v", problems, err)
	}
}
