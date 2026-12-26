package proof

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

func newWalker(t *testing.T) *enum.Walker {
	t.Helper()
	walker, err := enum.New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	return walker
}

// TestExhaustiveShippedMatchesProvedRule gives every request of the bound to the shipped decision
// and to the proved rule, and fails on the first case they decide differently.
func TestExhaustiveShippedMatchesProvedRule(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := MaterializeSources(dir); err != nil {
		t.Fatalf("materialize lean sources: %v", err)
	}
	built, err := Build(t.Context(), dir, t.TempDir())
	if err != nil {
		t.Fatalf("build proof: %v", err)
	}
	seen, err := newWalker(t).Compare(nil, func(lines []string) ([]enum.Outcome, error) {
		return NewOracle(built).Outcomes(t.Context(), lines)
	})
	if err != nil {
		t.Fatalf("after %d of %d requests: %v", seen.Requests, enum.Product, err)
	}
	t.Logf("%d requests, %d distinct oracle lines, 0 disagreements", seen.Requests, len(seen.Proved))
}

// TestExhaustiveCountsMeetTheCheck counts the classes, combinations and reasons of the whole bound,
// and shows that a walk which leaves a part of it out is incomplete and names the part.
func TestExhaustiveCountsMeetTheCheck(t *testing.T) {
	t.Parallel()
	walker := newWalker(t)
	whole := enum.NewCounts()
	lost := map[string]struct {
		change func(reuse.Request, reuse.Decision) (reuse.Request, bool)
		names  string
		counts *enum.Counts
	}{
		"no case": {func(req reuse.Request, _ reuse.Decision) (reuse.Request, bool) {
			return req, false
		}, "0 cases", enum.NewCounts()},
		"only refused cases":   {onlyRefused, `class "reused"`, enum.NewCounts()},
		"only one record each": {onlyLastRecord, `"several-records"`, enum.NewCounts()},
		"no foreign record":    {onlyOwnUnit, `"foreign-name-would-win"`, enum.NewCounts()},
		"no absent read":       {noAbsentRead, `"absent-answer"`, enum.NewCounts()},
		"no pipeline or analysis": {func(req reuse.Request, _ reuse.Decision) (reuse.Request, bool) {
			return req, req.Unit.Kind != reuse.UnitPipelineStage && req.Unit.Kind != reuse.UnitAnalysisStep
		}, `"kind-pipeline-stage"`, enum.NewCounts()},
	}
	var fault error
	if _, err := walker.Walk(func(req reuse.Request) bool {
		whole.Count(walker, req)
		decision, err := walker.Decide(req)
		if err != nil {
			fault = fmt.Errorf("%w\n%s", err, walker.Describe(req))
			return false
		}
		whole.Decided(decision)
		for _, control := range lost {
			if changed, sent := control.change(req, decision); sent {
				control.counts.Count(walker, changed)
			}
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if fault != nil {
		t.Fatal(fault)
	}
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
	for name, control := range lost {
		err := control.counts.Check()
		if !errors.Is(err, enum.ErrIncomplete) || !strings.Contains(fmt.Sprint(err), control.names) {
			t.Errorf("a walk with %s gives %v, want incomplete naming %s", name, err, control.names)
		}
	}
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
