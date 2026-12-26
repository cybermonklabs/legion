package proof

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/reuse"
)

func freshNow() reuse.Freshness {
	now := time.Now()
	return reuse.Freshness{Newest: now, Complete: true, Now: now}
}

const (
	diffCaseCount   = 12000
	diffCaseMinimum = 10000
	classFloor      = 1000
)

// TestDifferenceShippedMatchesProvedRule is the shipped half of c-core-proof: the Go decision and
// the proved rule give the same decision and result for every generated case. It fails on any
// disagreement, and reports incomplete (t.Fatal naming the gap) when a class is under its floor or
// a required combination never occurred, so a run that enumerated nothing cannot read as a pass.
// Every class and combination is counted from the request the shipped decision receives, read
// back from it, and a case whose request and whose line for the proved rule describe different
// cases fails the run: a generator that describes a case it does not send certifies nothing.
func TestDifferenceShippedMatchesProvedRule(t *testing.T) {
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

	cases := generateCases(diffCaseCount)
	if v := judgeCounts(cases); v.state != "pass" {
		t.Fatalf("%s", v)
	}
	classCount, comboCount := countCases(cases)

	lines := make([]string, len(cases))
	for i, c := range cases {
		lines[i] = c.wire()
	}

	answers, err := oracle.Answer(ctx, lines)
	if err != nil {
		t.Fatalf("oracle answering %d cases: %v", len(lines), err)
	}
	if len(answers) != len(cases) {
		t.Fatalf("incomplete: oracle answered %d cases of %d", len(answers), len(cases))
	}

	mismatch := 0
	for i, c := range cases {
		proved := answers[i]
		if proved.ID != c.id {
			t.Fatalf("oracle answer %d is for %q, sent %q", i, proved.ID, c.id)
		}
		reuseIt, shippedResult := shippedResult(reuse.Decide(c.request()))
		if reuseIt && shippedResult == "" {
			t.Fatalf("case %s: Decide reuses but names no record", c.id)
		}
		if reuseIt != proved.Reuse || shippedResult != proved.Result {
			mismatch++
			if mismatch <= 10 {
				t.Errorf("case %s class=%s: shipped=(reuse=%v,result=%q) proved=(reuse=%v,result=%q)\nwire=%q",
					c.id, c.class(), reuseIt, shippedResult, proved.Reuse, proved.Result, c.wire())
			}
		}
	}
	if mismatch > 0 {
		t.Fatalf("%d of %d cases disagreed between the shipped decision and the proved rule", mismatch, len(cases))
	}

	for _, combo := range requiredCombos {
		t.Logf("combination %q: %d cases", combo, comboCount[combo])
	}
	t.Logf("difference test: %d cases, classes %v", len(cases), classCount)
}
