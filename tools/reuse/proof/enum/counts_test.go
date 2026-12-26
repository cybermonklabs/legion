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
	change func(reuse.Request, reuse.Decision) (reuse.Request, bool)
	names  string
}

var walksThatLoseAPart = map[string]degraded{
	"no case": {func(req reuse.Request, _ reuse.Decision) (reuse.Request, bool) {
		return req, false
	}, "0 cases, under the floor of"},
	"only refused cases":   {onlyRefused, `class "reused"`},
	"only one record each": {onlyLastRecord, `"several-records"`},
	"no foreign record":    {onlyOwnUnit, `"foreign-name-would-win"`},
	"no absent read":       {noAbsentRead, `"absent-answer"`},
	"no record of another unit": {func(req reuse.Request, _ reuse.Decision) (reuse.Request, bool) {
		return req, len(req.Records.Records()) > 0
	}, `class "no-record"`},
	"no pipeline or analysis": {func(req reuse.Request, _ reuse.Decision) (reuse.Request, bool) {
		return req, req.Unit.Kind != reuse.UnitPipelineStage && req.Unit.Kind != reuse.UnitAnalysisStep
	}, `"kind-pipeline-stage"`},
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
		for _, reason := range enum.RequiredReasons {
			t.Logf("reason %-44s %d", reason, whole.Reasons[reason])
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

func countsOf(t *testing.T, change func(reuse.Request, reuse.Decision) (reuse.Request, bool)) *enum.Counts {
	t.Helper()
	walker, err := enum.New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	counts := enum.NewCounts()
	var fault error
	if _, err := walker.Walk(func(req reuse.Request) bool {
		decision, err := walker.Decide(req)
		if err != nil {
			fault = fmt.Errorf("%w\n%s", err, walker.Describe(req))
			return false
		}
		if change == nil {
			counts.Count(walker, req)
			counts.Decided(decision)
			return true
		}
		if changed, sent := change(req, decision); sent {
			counts.Count(walker, changed)
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if fault != nil {
		t.Fatal(fault)
	}
	return counts
}

func onlyRefused(req reuse.Request, decision reuse.Decision) (reuse.Request, bool) {
	_, plain := req.Answers.(reuse.AnswerMap)
	return req, plain && !decision.Reuse
}

func onlyLastRecord(req reuse.Request, _ reuse.Decision) (reuse.Request, bool) {
	if records := req.Records.Records(); len(records) > 1 {
		req.Records = reuse.RecordSetOf(records[len(records)-1])
	}
	_, plain := req.Answers.(reuse.AnswerMap)
	return req, plain
}

func onlyOwnUnit(req reuse.Request, _ reuse.Decision) (reuse.Request, bool) {
	_, plain := req.Answers.(reuse.AnswerMap)
	return req, plain && !slices.ContainsFunc(req.Records.Records(), func(rec reuse.Record) bool {
		return rec.Unit.Kind != req.Unit.Kind || !slices.Equal(rec.Unit.Name, req.Unit.Name)
	})
}

func noAbsentRead(req reuse.Request, _ reuse.Decision) (reuse.Request, bool) {
	_, plain := req.Answers.(reuse.AnswerMap)
	return req, plain && !slices.ContainsFunc(req.Records.Records(), func(rec reuse.Record) bool {
		return slices.ContainsFunc(rec.Reads, func(read reuse.Read) bool { return read.Answer.Absent })
	})
}
