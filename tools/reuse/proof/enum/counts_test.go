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
