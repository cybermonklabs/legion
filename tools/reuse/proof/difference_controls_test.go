package proof

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
)

func shippedResult(dec reuse.Decision) (bool, string) {
	if !dec.Reuse || dec.Record == nil {
		return dec.Reuse, ""
	}
	return true, string(dec.Record.Result.Kind) + "~" + dec.Record.Result.Hash
}

func shippedDecide(c genCase) (bool, string) {
	return shippedResult(reuse.Decide(c.request()))
}

func firstRecordOnly(c genCase) (bool, string) {
	req := c.request()
	records := req.Records.Records()
	if len(records) > 1 {
		req.Records = reuse.RecordSetOf(records[0])
	}
	return shippedResult(reuse.Decide(req))
}

func lastMatchingRecord(c genCase) (bool, string) {
	req := c.request()
	records := req.Records.Records()
	for i := len(records) - 1; i >= 0; i-- {
		one := req
		one.Records = reuse.RecordSetOf(records[i])
		if dec := reuse.Decide(one); dec.Reuse {
			return shippedResult(dec)
		}
	}
	return false, ""
}

func oneDifferenceAllowed(c genCase) (bool, string) {
	req := c.request()
	dec := reuse.Decide(req)
	if dec.Reuse && dec.Record != nil {
		return shippedResult(dec)
	}
	records := req.Records.Records()
	for i, v := range dec.Verdicts {
		if v.Reason == reuse.ReasonAnswerDiffers && i < len(records) {
			return true, string(records[i].Result.Kind) + "~" + records[i].Result.Hash
		}
	}
	return false, ""
}

func failureResult(c genCase) (bool, string) {
	reuseIt, result := shippedDecide(c)
	if !reuseIt {
		return reuseIt, result
	}
	_, hash, _ := strings.Cut(result, "~")
	return true, string(reuse.ResultFailure) + "~" + hash
}

// TestDifferenceControlsFailTheCheck plants each negative control of c-core-proof that concerns the
// generator and the shipped decision, and shows the check then does not pass. The two Lean
// controls (a proof step replaced by sorry, a changed definition of a truthful record) are in
// controls_test.go.
func TestDifferenceControlsFailTheCheck(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := MaterializeSources(dir); err != nil {
		t.Fatalf("materialize lean sources: %v", err)
	}
	built, err := Build(ctx, dir, t.TempDir())
	if err != nil {
		t.Fatalf("build proof: %v", err)
	}
	oracle := NewOracle(built)

	good := generateCases(diffCaseCount)
	if v := judgeCounts(good); v.state != "pass" {
		t.Fatalf("the unplanted generator must pass the counts, got %s", v)
	}
	lines := make([]string, len(good))
	for i, c := range good {
		lines[i] = c.wire()
	}
	answers, err := oracle.Answer(ctx, lines)
	if err != nil {
		t.Fatalf("oracle: %v", err)
	}
	if v := compare(good, answers, shippedDecide); v.state != "pass" {
		t.Fatalf("the unplanted comparison must pass, got %s", v)
	}

	t.Run("a generator that makes no case is incomplete", func(t *testing.T) {
		v := judgeCounts(nil)
		if v.state != "incomplete" || !strings.Contains(v.reason, "10000") {
			t.Fatalf("want incomplete for an empty generator, got %s", v)
		}
	})

	t.Run("a generator that makes only refused cases is incomplete", func(t *testing.T) {
		var refused []genCase
		for _, c := range good {
			if c.class() != "reused" {
				refused = append(refused, c)
			}
		}
		for len(refused) < diffCaseMinimum {
			refused = append(refused, refused...)
		}
		v := judgeCounts(refused)
		if v.state != "incomplete" || !strings.Contains(v.reason, "reused") {
			t.Fatalf("want incomplete naming the reused class, got %s", v)
		}
	})

	t.Run("a generator whose cases keep only their last record is incomplete", func(t *testing.T) {
		truncated := make([]genCase, 0, len(good))
		for _, c := range good {
			if len(c.records) > 1 {
				c.records = c.records[len(c.records)-1:]
			}
			truncated = append(truncated, c)
		}
		v := judgeCounts(truncated)
		if v.state != "incomplete" {
			t.Fatalf("want incomplete for cases truncated to their last record, got %s", v)
		}
		t.Logf("truncation control: %s", v)
	})

	t.Run("a generator with no absent answer is incomplete", func(t *testing.T) {
		present := make([]genCase, 0, len(good))
		for _, c := range good {
			world := map[string]genAnswer{}
			for q, a := range c.world {
				if a.absent {
					a = genAnswer{hash: "present-" + q}
				}
				world[q] = a
			}
			c.world = world
			present = append(present, c)
		}
		v := judgeCounts(present)
		if v.state != "incomplete" || !strings.Contains(v.reason, "absent-answer") {
			t.Fatalf("want incomplete naming absent-answer, got %s", v)
		}
	})

	for name, decide := range map[string]func(genCase) (bool, string){
		"a decision that reads only the first record":                firstRecordOnly,
		"a decision that takes the last matching record":             lastMatchingRecord,
		"a decision that reuses a record with one differing answer":  oneDifferenceAllowed,
		"a decision that keeps the result hash but changes its kind": failureResult,
	} {
		t.Run(name+" fails", func(t *testing.T) {
			if v := compare(good, answers, decide); v.state != "fail" {
				t.Fatalf("want fail for %s, got %s", name, v)
			}
		})
	}
}
