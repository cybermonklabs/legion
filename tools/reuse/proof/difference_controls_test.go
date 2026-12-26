package proof

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
)

// verdict is what c-core-proof reports: pass, fail or incomplete, with the reason.
type verdict struct {
	state  string
	reason string
}

func (v verdict) String() string { return v.state + ": " + v.reason }

// judgeCounts applies the check's incomplete conditions to a set of cases, before any comparison.
func judgeCounts(cases []genCase) verdict {
	if len(cases) < 10000 {
		return verdict{"incomplete", "fewer than 10000 cases"}
	}
	classCount := map[string]int{}
	comboCount := map[string]int{}
	for _, c := range cases {
		classCount[c.class]++
		for _, combo := range c.combos {
			comboCount[combo]++
		}
	}
	for _, class := range requiredClasses {
		if classCount[class] < classFloor {
			return verdict{"incomplete", "class " + class + " is under the floor"}
		}
	}
	for _, combo := range requiredCombos {
		if comboCount[combo] == 0 {
			return verdict{"incomplete", "combination " + combo + " never occurred"}
		}
	}
	return verdict{"pass", "every class and combination present"}
}

// compare runs decide over the cases against the proved answers and reports the check's verdict.
func compare(cases []genCase, answers []Answer, decide func(genCase) (bool, string)) verdict {
	if len(answers) != len(cases) {
		return verdict{"incomplete", "the oracle answered a different number of cases"}
	}
	for i, c := range cases {
		reuseIt, result := decide(c)
		if reuseIt != answers[i].Reuse || result != answers[i].Result {
			return verdict{"fail", "case " + c.id + " disagreed with the proved rule"}
		}
	}
	return verdict{"pass", "every case agreed"}
}

func shippedDecide(c genCase) (bool, string) {
	dec := reuse.Decide(c.request())
	if dec.Reuse && dec.Record != nil {
		return true, dec.Record.Result.Hash
	}
	return dec.Reuse, ""
}

// firstRecordOnly is the mutant c-core-proof names: a decision that reads only the first record.
func firstRecordOnly(c genCase) (bool, string) {
	req := c.request()
	records := req.Records.Records()
	if len(records) > 1 {
		req.Records = reuse.RecordSetOf(records[0])
	}
	dec := reuse.Decide(req)
	if dec.Reuse && dec.Record != nil {
		return true, dec.Record.Result.Hash
	}
	return dec.Reuse, ""
}

// oneDifferenceAllowed is the other mutant: it reuses a record refused for exactly one differing
// answer. It is built from the shipped decision's own verdicts, so it mutates the shipped rule.
func oneDifferenceAllowed(c genCase) (bool, string) {
	req := c.request()
	dec := reuse.Decide(req)
	if dec.Reuse && dec.Record != nil {
		return true, dec.Record.Result.Hash
	}
	records := req.Records.Records()
	for i, v := range dec.Verdicts {
		if v.Reason == reuse.ReasonAnswerDiffers && i < len(records) {
			return true, records[i].Result.Hash
		}
	}
	return false, ""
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
			if c.class != "reused" {
				refused = append(refused, c)
			}
		}
		for len(refused) < 10000 {
			refused = append(refused, refused...)
		}
		v := judgeCounts(refused)
		if v.state != "incomplete" || !strings.Contains(v.reason, "reused") {
			t.Fatalf("want incomplete naming the reused class, got %s", v)
		}
	})

	t.Run("a generator with one record for each case is incomplete", func(t *testing.T) {
		single := make([]genCase, 0, len(good))
		for _, c := range good {
			c := c
			if len(c.records) > 1 {
				c.records = c.records[len(c.records)-1:]
			}
			var combos []string
			for _, combo := range c.combos {
				if combo != "several-records" {
					combos = append(combos, combo)
				}
			}
			c.combos = combos
			single = append(single, c)
		}
		v := judgeCounts(single)
		if v.state != "incomplete" || !strings.Contains(v.reason, "several-records") {
			t.Fatalf("want incomplete naming several-records, got %s", v)
		}
	})

	t.Run("a decision that reads only the first record fails", func(t *testing.T) {
		if v := compare(good, answers, firstRecordOnly); v.state != "fail" {
			t.Fatalf("want fail for the first-record-only decision, got %s", v)
		}
	})

	t.Run("a decision that reuses a record with one differing answer fails", func(t *testing.T) {
		if v := compare(good, answers, oneDifferenceAllowed); v.state != "fail" {
			t.Fatalf("want fail for the one-difference decision, got %s", v)
		}
	})
}
