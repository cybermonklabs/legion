package proof

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/reuse"
)

// freshNow is a Freshness that passes the full-run gate, so Decide exercises only the record rule
// the Lean theorems prove.
func freshNow() reuse.Freshness {
	now := time.Now()
	return reuse.Freshness{Newest: now, Complete: true, Now: now}
}

const (
	diffCaseCount = 12000
	classFloor    = 1000
)

// TestDifferenceShippedMatchesProvedRule is the shipped half of c-core-proof: the Go decision and
// the proved rule give the same decision and result for every generated case. It fails on any
// disagreement, and reports incomplete (t.Fatal naming the gap) when a class is under its floor or
// a required combination never occurred, so a run that enumerated nothing cannot read as a pass.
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
	if len(cases) < 10000 {
		t.Fatalf("incomplete: generated %d cases, c-core-proof needs at least 10000", len(cases))
	}

	classCount := map[string]int{}
	comboCount := map[string]int{}
	lines := make([]string, len(cases))
	for i, c := range cases {
		classCount[c.class]++
		for _, combo := range c.combos {
			comboCount[combo]++
		}
		lines[i] = c.wire()
	}

	for _, class := range requiredClasses {
		if classCount[class] < classFloor {
			t.Fatalf("incomplete: class %q has %d cases, under the floor of %d", class, classCount[class], classFloor)
		}
	}
	for _, combo := range requiredCombos {
		if comboCount[combo] == 0 {
			t.Fatalf("incomplete: required combination %q never occurred", combo)
		}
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
		dec := reuse.Decide(c.request())
		shippedResult := ""
		if dec.Reuse {
			if dec.Record == nil {
				t.Fatalf("case %s: Decide reuses but names no record", c.id)
			}
			shippedResult = dec.Record.Result.Hash
		}
		if dec.Reuse != proved.Reuse || shippedResult != proved.Result {
			mismatch++
			if mismatch <= 10 {
				t.Errorf("case %s class=%s: shipped=(reuse=%v,result=%q) proved=(reuse=%v,result=%q)\nwire=%q",
					c.id, c.class, dec.Reuse, shippedResult, proved.Reuse, proved.Result, c.wire())
			}
		}
	}
	if mismatch > 0 {
		t.Fatalf("%d of %d cases disagreed between the shipped decision and the proved rule", mismatch, len(cases))
	}

	t.Logf("difference test: %d cases, classes %v, every required combination present", len(cases), classCount)
}
