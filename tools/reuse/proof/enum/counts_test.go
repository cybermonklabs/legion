package enum_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

// degraded is one walk of the bound with a part of it taken away: change is what it does to each
// request, what names the part it loses for a reader, and names is the text the check must give.
// Each is keyed by the name of the test that runs it, so the test and the walk it runs are one
// thing and no test can be left running a walk other than the one it is named for.
type degraded struct {
	change func(*enum.Walker, reuse.Request) (reuse.Request, bool)
	what   string
	names  string
}

var walksThatLoseAPart = map[string]degraded{
	"TestAWalkWithNoCaseIsIncomplete": {change: func(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
		return req, false
	}, what: "no case", names: "0 cases, under the floor of"},
	"TestAWalkOfOnlyRefusedCasesIsIncomplete":  {change: onlyRefused, what: "only refused cases", names: `class "reused"`},
	"TestAWalkOfOneRecordEachIsIncomplete":     {change: onlyLastRecord, what: "only the last record of each case", names: `"several-records"`},
	"TestAWalkWithNoForeignRecordIsIncomplete": {change: onlyOwnUnit, what: "no foreign record", names: `"foreign-name-would-win"`},
	"TestAWalkWithNoAbsentReadIsIncomplete":    {change: noAbsentRead, what: "no absent read", names: `"absent-answer"`},
	"TestAWalkWithNoRecordOfAnotherUnitIsIncomplete": {change: func(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
		return req, len(req.Records.Records()) > 0
	}, what: "no record of another unit", names: `class "no-record"`},
	"TestAWalkWithNoPipelineOrAnalysisIsIncomplete": {change: func(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
		return req, req.Unit.Kind != reuse.UnitPipelineStage && req.Unit.Kind != reuse.UnitAnalysisStep
	}, what: "no pipeline or analysis", names: `"kind-pipeline-stage"`},
}

// TestExhaustiveCountsMeetTheCheck counts the classes and combinations of the whole bound in one
// walk, and holds them to the floors and the combinations the check names. It is never split: a
// floor or a combination held to each part of the bound would be another check. The reasons are
// counted from decisions, so each part of the comparison in tools/reuse/proof holds them.
func TestExhaustiveCountsMeetTheCheck(t *testing.T) {
	t.Parallel()
	whole := countsOf(t, nil)
	if whole.Cases != enum.Product {
		t.Errorf("the counts saw %d cases, the bound declares %d", whole.Cases, enum.Product)
	}
	t.Logf("%d cases", whole.Cases)
	for _, class := range slices.Sorted(maps.Keys(whole.Classes)) {
		t.Logf("class %-45s %d", class, whole.Classes[class])
	}
	for _, combo := range enum.RequiredCombos {
		t.Logf("combination %-39s %d", combo, whole.Combos[combo])
	}
	if err := whole.Check(); err != nil {
		t.Error(err)
	}
}

// TestAWalkWithNoCaseIsIncomplete and the tests beside it each walk the bound with a part of it
// left out, and hold the check to calling that walk incomplete and naming the part. Each is its
// own test so it runs in a shard of its own, and each runs the walk that walksThatLoseAPart
// holds under the test's own name; TestEveryWalkThatLosesAPartHasATest holds each control to a
// test of that name whose body is the one call loses(t).
func TestAWalkWithNoCaseIsIncomplete(t *testing.T)                { loses(t) }
func TestAWalkOfOnlyRefusedCasesIsIncomplete(t *testing.T)        { loses(t) }
func TestAWalkOfOneRecordEachIsIncomplete(t *testing.T)           { loses(t) }
func TestAWalkWithNoForeignRecordIsIncomplete(t *testing.T)       { loses(t) }
func TestAWalkWithNoAbsentReadIsIncomplete(t *testing.T)          { loses(t) }
func TestAWalkWithNoRecordOfAnotherUnitIsIncomplete(t *testing.T) { loses(t) }
func TestAWalkWithNoPipelineOrAnalysisIsIncomplete(t *testing.T)  { loses(t) }

func loses(t *testing.T) {
	t.Helper()
	t.Parallel()
	control, named := walksThatLoseAPart[t.Name()]
	if !named {
		t.Fatalf("no degraded walk of the bound is held under the name of the test %s", t.Name())
	}
	err := countsOf(t, control.change).Check()
	if !errors.Is(err, enum.ErrIncomplete) || !strings.Contains(fmt.Sprint(err), control.names) {
		t.Errorf("a walk with %s gives %v, want incomplete naming %s", control.what, err, control.names)
	}
	t.Logf("a walk with %s: %v", control.what, err)
}

// TestEveryWalkThatLosesAPartHasATest reads this file for the test of each degraded walk, so a
// control that is deleted or never written fails here instead of running in no shard. A test
// runs the walk held under its own name, so this check over the names is a check over the walks
// that run: each control has a test of its name whose body is the one call loses with its own
// testing.T, and no other function of the file calls loses at all.
func TestEveryWalkThatLosesAPartHasATest(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "counts_test.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	tested := map[string]bool{}
	for _, declared := range file.Decls {
		function, isFunction := declared.(*ast.FuncDecl)
		if !isFunction {
			continue
		}
		_, control := walksThatLoseAPart[function.Name.Name]
		switch {
		case control && !bodyIsTheWalkCall(function):
			t.Errorf("the body of %s is not the one call loses(t), so the walk it runs is not the walk held under its name", function.Name.Name)
		case !control && callsTheWalk(function):
			t.Errorf("%s calls loses, and no degraded walk is held under that name", function.Name.Name)
		case control:
			tested[function.Name.Name] = true
		}
	}
	for name := range walksThatLoseAPart {
		if !tested[name] {
			t.Errorf("no test named %s runs the walk held under that name", name)
		}
	}
}

// callsTheWalk reports whether a function calls loses anywhere in its body.
func callsTheWalk(function *ast.FuncDecl) bool {
	called := false
	ast.Inspect(function.Body, func(node ast.Node) bool {
		call, isCall := node.(*ast.CallExpr)
		if !isCall {
			return true
		}
		if callee, isName := call.Fun.(*ast.Ident); isName && callee.Name == "loses" {
			called = true
		}
		return true
	})
	return called
}

// bodyIsTheWalkCall reports whether a function's whole body is the call loses with the function's
// own testing.T, which is the one shape that runs the walk held under the function's name.
func bodyIsTheWalkCall(function *ast.FuncDecl) bool {
	params := function.Type.Params.List
	if function.Body == nil || len(function.Body.List) != 1 || len(params) != 1 || len(params[0].Names) != 1 {
		return false
	}
	statement, isExpression := function.Body.List[0].(*ast.ExprStmt)
	if !isExpression {
		return false
	}
	call, isCall := statement.X.(*ast.CallExpr)
	if !isCall || len(call.Args) != 1 {
		return false
	}
	callee, isName := call.Fun.(*ast.Ident)
	given, isGivenName := call.Args[0].(*ast.Ident)
	return isName && callee.Name == "loses" && isGivenName && given.Name == params[0].Names[0].Name
}

func countsOf(t *testing.T, change func(*enum.Walker, reuse.Request) (reuse.Request, bool)) *enum.Counts {
	t.Helper()
	walker, err := enum.New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	counts := enum.NewCounts()
	if _, err := walker.Walk(func(req reuse.Request) bool {
		if change == nil {
			counts.Count(walker, req)
			return true
		}
		if changed, sent := change(walker, req); sent {
			counts.Count(walker, changed)
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	return counts
}

func onlyRefused(w *enum.Walker, req reuse.Request) (reuse.Request, bool) {
	_, plain := req.Answers.(reuse.AnswerMap)
	return req, plain && w.Class(req) != "reused"
}

// onlyLastRecord truncates every case to the last record its store held, and changes nothing
// else: every request of the bound is counted, with the caller it carries and the names its
// store could not read, so the walk loses the records before the last one and no other part of
// the bound. It is the control the approved check names, "truncate every case to its last
// record, labels untouched": the labels of the case are counted from the request as it is sent,
// never from where the walk built it.
func onlyLastRecord(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
	if records := req.Records.Records(); len(records) > 1 {
		req.Records = reuse.RecordSetFrom(records[len(records)-1:], req.Records.Unreadable())
	}
	return req, true
}

func onlyOwnUnit(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
	_, plain := req.Answers.(reuse.AnswerMap)
	return req, plain && !slices.ContainsFunc(req.Records.Records(), func(rec reuse.Record) bool {
		return rec.Unit.Kind != req.Unit.Kind || !slices.Equal(rec.Unit.Name, req.Unit.Name)
	})
}

func noAbsentRead(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
	_, plain := req.Answers.(reuse.AnswerMap)
	return req, plain && !slices.ContainsFunc(req.Records.Records(), func(rec reuse.Record) bool {
		return slices.ContainsFunc(rec.Reads, func(read reuse.Read) bool { return read.Answer.Absent })
	})
}

// TestEveryLineNamesOneRequest holds the rendering to the pairs of requests a line that lost a
// tag or a separator would collapse into one case: an answer that is absent beside one whose
// hash is the word that names it, a question whose kind holds the separator of its name, and an
// answer whose hash holds the separator of one read from the next. The proved rule answers a
// line, so two requests the shipped decision may answer differently cannot share one.
func TestEveryLineNamesOneRequest(t *testing.T) {
	t.Parallel()
	walker, err := enum.New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	unit := reuse.Unit{Kind: reuse.UnitModuleBuild, Name: []string{"u"}}
	asked := reuse.Question{Kind: "file", Name: "q"}
	reading := func(reads ...reuse.Read) reuse.Request {
		rec := reuse.NewRecord(unit, reuse.Result{Kind: reuse.ResultValue, Hash: "v"}, "run", "commit", "w", reads, true)
		if err := rec.Valid(); err != nil {
			t.Fatalf("the control built a record no store would hold: %v", err)
		}
		return reuse.Request{Unit: unit, Records: reuse.RecordSetOf(rec), Trust: reuse.TrustedWriters{"w"}}
	}
	for name, two := range map[string][2]reuse.Request{
		"an absent answer and the hash that names it": {
			reading(reuse.Read{Question: asked, Answer: reuse.Answer{Absent: true}}),
			reading(reuse.Read{Question: asked, Answer: reuse.Answer{Hash: "absent"}}),
		},
		"a question whose kind holds the separator of its name": {
			reading(reuse.Read{Question: reuse.Question{Kind: "file_x", Name: "q"}, Answer: reuse.Answer{Hash: "h"}}),
			reading(reuse.Read{Question: reuse.Question{Kind: "file", Name: "x_q"}, Answer: reuse.Answer{Hash: "h"}}),
		},
		"an answer whose hash holds the separator of one read from the next": {
			reading(reuse.Read{Question: asked, Answer: reuse.Answer{Hash: "h"}},
				reuse.Read{Question: reuse.Question{Kind: "file", Name: "r"}, Answer: reuse.Answer{Hash: "i"}}),
			reading(reuse.Read{Question: asked, Answer: reuse.Answer{Hash: "h,file_r=i"}}),
		},
		"two hashes that differ only in which separator they hold": {
			reading(reuse.Read{Question: asked, Answer: reuse.Answer{Hash: "a,b"}}),
			reading(reuse.Read{Question: asked, Answer: reuse.Answer{Hash: "a;b"}}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, second := walker.Line(two[0]), walker.Line(two[1])
			if first == second {
				t.Errorf("two requests that differ in %s render the one line %q", name, first)
			}
		})
	}
}
