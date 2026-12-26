package enum_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

type degraded struct {
	change func(*enum.Walker, reuse.Request) (reuse.Request, bool)
	names  string
}

var walksThatLoseAPart = map[string]degraded{
	"no case": {change: func(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
		return req, false
	}, names: "0 cases, under the floor of"},
	"only refused cases":   {change: onlyRefused, names: `class "reused"`},
	"only one record each": {change: onlyLastRecord, names: `"several-records"`},
	"no foreign record":    {change: onlyOwnUnit, names: `"foreign-name-would-win"`},
	"no absent read":       {change: noAbsentRead, names: `"absent-answer"`},
	"no record of another unit": {change: func(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
		return req, len(req.Records.Records()) > 0
	}, names: `class "no-record"`},
	"no pipeline or analysis": {change: func(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
		return req, req.Unit.Kind != reuse.UnitPipelineStage && req.Unit.Kind != reuse.UnitAnalysisStep
	}, names: `"kind-pipeline-stage"`},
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
// own test so it runs in a shard of its own; TestEveryWalkThatLosesAPartHasATest holds each
// control to a test.
func TestAWalkWithNoCaseIsIncomplete(t *testing.T)          { loses(t, "no case") }
func TestAWalkOfOnlyRefusedCasesIsIncomplete(t *testing.T)  { loses(t, "only refused cases") }
func TestAWalkOfOneRecordEachIsIncomplete(t *testing.T)     { loses(t, "only one record each") }
func TestAWalkWithNoForeignRecordIsIncomplete(t *testing.T) { loses(t, "no foreign record") }
func TestAWalkWithNoAbsentReadIsIncomplete(t *testing.T)    { loses(t, "no absent read") }
func TestAWalkWithNoRecordOfAnotherUnitIsIncomplete(t *testing.T) {
	loses(t, "no record of another unit")
}
func TestAWalkWithNoPipelineOrAnalysisIsIncomplete(t *testing.T) {
	loses(t, "no pipeline or analysis")
}

func loses(t *testing.T, name string) {
	t.Helper()
	t.Parallel()
	control, named := walksThatLoseAPart[name]
	if !named {
		t.Fatalf("no walk loses the part %q", name)
	}
	err := countsOf(t, control.change).Check()
	if !errors.Is(err, enum.ErrIncomplete) || !strings.Contains(fmt.Sprint(err), control.names) {
		t.Errorf("a walk with %s gives %v, want incomplete naming %s", name, err, control.names)
	}
}

// TestEveryWalkThatLosesAPartHasATest reads this file for the test of each degraded walk, so a
// control that is deleted or never written fails here instead of running in no shard.
func TestEveryWalkThatLosesAPartHasATest(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "counts_test.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	tested := map[string]int{}
	ast.Inspect(file, func(node ast.Node) bool {
		call, isCall := node.(*ast.CallExpr)
		if !isCall {
			return true
		}
		callee, isName := call.Fun.(*ast.Ident)
		if !isName || callee.Name != "loses" || len(call.Args) != 2 {
			return true
		}
		if text, isText := call.Args[1].(*ast.BasicLit); isText && text.Kind == token.STRING {
			name, err := strconv.Unquote(text.Value)
			if err == nil {
				tested[name]++
			}
		}
		return true
	})
	for name := range walksThatLoseAPart {
		switch tested[name] {
		case 1:
		case 0:
			t.Errorf("no test runs the walk with %s", name)
		default:
			t.Errorf("%d tests run the walk with %s", tested[name], name)
		}
	}
	for name := range tested {
		if _, held := walksThatLoseAPart[name]; !held {
			t.Errorf("a test runs the walk with %s, which no control names", name)
		}
	}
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

func onlyLastRecord(_ *enum.Walker, req reuse.Request) (reuse.Request, bool) {
	if records := req.Records.Records(); len(records) > 1 {
		req.Records = reuse.RecordSetOf(records[len(records)-1])
	}
	_, plain := req.Answers.(reuse.AnswerMap)
	return req, plain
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
