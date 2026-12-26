package proof

import (
	"context"
	"slices"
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
// generator and the shipped decision, and shows the check then does not pass. Its planted
// generator faults leave the line sent to the proved rule as it stood and change only the request
// sent to the shipped decision, so each one passes both difference tests unless the counts are
// read back from that request. The two Lean controls (a proof step replaced by sorry, a changed
// definition of a truthful record) are in controls_test.go.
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

	t.Run("a generator with no absent recorded read is incomplete", func(t *testing.T) {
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
			records := make([]genRecord, 0, len(c.records))
			for _, r := range c.records {
				reads := make([]genRead, 0, len(r.reads))
				for _, rd := range r.reads {
					if rd.answer.absent {
						rd.answer = genAnswer{hash: "present-" + rd.question}
					}
					reads = append(reads, rd)
				}
				r.reads = reads
				records = append(records, r)
			}
			c.records = records
			present = append(present, c)
		}
		v := judgeCounts(present)
		if v.state != "incomplete" || !strings.Contains(v.reason, "absent-answer") {
			t.Fatalf("want incomplete naming absent-answer, got %s", v)
		}
	})

	t.Run("a generator that gives one unit's records one run identity is incomplete", func(t *testing.T) {
		v := judgeCounts(sameRunCases(good))
		if v.state != "incomplete" || !strings.Contains(v.reason, "several-records-of-one-unit") {
			t.Fatalf("want incomplete naming several-records-of-one-unit, got %s", v)
		}
	})

	t.Run("a generator with no record of another unit is incomplete", func(t *testing.T) {
		ours := make([]genCase, 0, len(good))
		for _, c := range good {
			records := make([]genRecord, 0, len(c.records))
			for _, r := range c.records {
				if r.foreign == ownUnit {
					records = append(records, r)
				}
			}
			c.records = records
			ours = append(ours, c)
		}
		v := judgeCounts(ours)
		if v.state != "incomplete" || !strings.Contains(v.reason, "foreign-") {
			t.Fatalf("want incomplete naming a foreign combination, got %s", v)
		}
	})

	for name, tc := range map[string]struct {
		plant func([]genCase) []genCase
		state string
		names string
	}{
		"a generator that leaves the records of another unit out of the request it sends": {
			plant: func(cases []genCase) []genCase { return withFault(cases, dropForeignRecords) },
			state: "incomplete",
			names: "foreign-",
		},
		"a generator whose record of another unit never stands where it would be reused": {
			plant: foreignNeverWins,
			state: "incomplete",
			names: "foreign-",
		},
		"a generator that leaves an absent recorded read out of the request it sends": {
			plant: func(cases []genCase) []genCase { return withFault(cases, dropAbsentReads) },
			state: "mismatched",
			names: "different cases",
		},
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			v := judgeCounts(tc.plant(good))
			if v.state != tc.state || !strings.Contains(v.reason, tc.names) {
				t.Fatalf("want %s naming %q, got %s", tc.state, tc.names, v)
			}
		})
	}

	for name, decide := range map[string]func(genCase) (bool, string){
		"a decision that reads only the first record":                firstRecordOnly,
		"a decision that takes the last matching record":             lastMatchingRecord,
		"a decision that reuses a record with one differing answer":  oneDifferenceAllowed,
		"a decision that keeps the result hash but changes its kind": failureResult,
		"a decision that ignores the unit a record belongs to":       ignoresTheUnit,
		"a decision that compares unit names and not their kinds":    ignoresTheUnitKind,
		"a decision that passes over the parent parts of a name":     ignoresTheParentName,
		"a decision that compares only the last recorded answer":     onlyTheLastAnswer,
	} {
		t.Run(name+" fails", func(t *testing.T) {
			if v := compare(good, answers, decide); v.state != "fail" {
				t.Fatalf("want fail for %s, got %s", name, v)
			}
		})
	}
}

func sameRunCases(cases []genCase) []genCase {
	same := make([]genCase, 0, len(cases))
	for _, c := range cases {
		c.oneRun = true
		same = append(same, c)
	}
	return same
}

func withFault(cases []genCase, fault genFault) []genCase {
	planted := make([]genCase, 0, len(cases))
	for _, c := range cases {
		c.fault = fault
		planted = append(planted, c)
	}
	return planted
}

func foreignNeverWins(cases []genCase) []genCase {
	planted := make([]genCase, 0, len(cases))
	for _, c := range cases {
		ours := slices.ContainsFunc(c.records, func(r genRecord) bool { return r.foreign == ownUnit })
		if len(c.records) > 0 && !ours {
			continue
		}
		c.fault = foreignLast
		planted = append(planted, c)
	}
	for len(planted) < len(cases) {
		planted = append(planted, planted...)
	}
	return planted
}

func ignoresTheUnit(c genCase) (bool, string) {
	req := c.request()
	req.Records = reuse.RecordSetOf(withUnit(req.Records.Records(), func(reuse.Unit) reuse.Unit { return req.Unit })...)
	return shippedResult(reuse.Decide(req))
}

func ignoresTheUnitKind(c genCase) (bool, string) {
	req := c.request()
	req.Records = reuse.RecordSetOf(withUnit(req.Records.Records(), func(u reuse.Unit) reuse.Unit {
		u.Kind = req.Unit.Kind
		return u
	})...)
	return shippedResult(reuse.Decide(req))
}

func ignoresTheParentName(c genCase) (bool, string) {
	req := c.request()
	req.Records = reuse.RecordSetOf(withUnit(req.Records.Records(), func(u reuse.Unit) reuse.Unit {
		if u.Kind == req.Unit.Kind && len(u.Name) == len(req.Unit.Name) &&
			u.Name[len(u.Name)-1] == req.Unit.Name[len(req.Unit.Name)-1] {
			u.Name = req.Unit.Name
		}
		return u
	})...)
	return shippedResult(reuse.Decide(req))
}

func withUnit(records []reuse.Record, unitOf func(reuse.Unit) reuse.Unit) []reuse.Record {
	rebuilt := make([]reuse.Record, 0, len(records))
	for _, rec := range records {
		rebuilt = append(rebuilt, reuse.NewRecord(unitOf(rec.Unit), rec.Result, rec.Run, rec.Commit, rec.Writer, rec.Reads, rec.Complete))
	}
	return rebuilt
}

func onlyTheLastAnswer(c genCase) (bool, string) {
	req := c.request()
	for _, rec := range req.Records.Records() {
		if rec.Unit.Kind != req.Unit.Kind || len(rec.Unit.Name) != len(req.Unit.Name) {
			continue
		}
		if !rec.Complete || len(rec.Reads) == 0 {
			continue
		}
		last := rec.Reads[len(rec.Reads)-1]
		if last.Answer.Equal(req.Answers.Answer(last.Question)) {
			return true, string(rec.Result.Kind) + "~" + rec.Result.Hash
		}
	}
	return false, ""
}
