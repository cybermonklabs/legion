package enum_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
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

// TestExhaustiveCountsMeetTheCheck counts the classes, combinations and reasons of the whole
// bound, and shows that a walk which leaves a part of it out is incomplete and names the part.
// Each walk is its own, so a part left out of one cannot reach another.
func TestExhaustiveCountsMeetTheCheck(t *testing.T) {
	t.Parallel()
	t.Run("the whole bound", func(t *testing.T) {
		t.Parallel()
		whole := countsOf(t, nil)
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
	})
	for name, control := range walksThatLoseAPart {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := countsOf(t, control.change).Check()
			if !errors.Is(err, enum.ErrIncomplete) || !strings.Contains(fmt.Sprint(err), control.names) {
				t.Errorf("a walk with %s gives %v, want incomplete naming %s", name, err, control.names)
			}
		})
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
