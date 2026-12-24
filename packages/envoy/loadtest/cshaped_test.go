package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	cshapedTestIssues = []string{"PRJA-1", "PRJB-1", "PRJC-1"}
	cshapedTestForms  = []string{"stored_or_live", "noform"}
)

func cshapedTestPlan(t *testing.T, role string, forms []string, delays *cshapedDelayFile) cshapedPlan {
	t.Helper()
	plan, err := cshapedMakePlan(7290, role, cshapedTestIssues, forms, cshapedRunKinds, false, delays, cshapedCommentAll)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return plan
}

// TestCshapedPlanSizes holds the schedule to its sizes: 32 starts of the first reads and 16 of the
// reads after a comment per form and side, the form going through the run's forms in turn, 16
// pairs of 30 reads after 5 warm-ups and 12 pairs of ten minutes for each judged set, and m with
// its share of the 5% at two forms and at three.
func TestCshapedPlanSizes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		forms          []string
		m              int
		first, comment int
	}{
		{cshapedTestForms, 30, 64, 32},
		{[]string{"stored_or_live", "noform", "landing"}, 45, 96, 48},
	} {
		plan := cshapedTestPlan(t, "record", c.forms, nil)
		if plan.M != c.m || math.Abs(plan.Alpha-0.05/float64(c.m)) > 1e-15 {
			t.Errorf("%d forms: m = %d and alpha = %g, want %d and %g", len(c.forms), plan.M, plan.Alpha, c.m, 0.05/float64(c.m))
		}
		if len(plan.First) != c.first || len(plan.Comment) != c.comment {
			t.Errorf("%d forms: %d starts of the first reads and %d after a comment a side, want %d and %d", len(c.forms), len(plan.First), len(plan.Comment), c.first, c.comment)
		}
		for i, p := range plan.First {
			if p.Pair != i || p.Form != c.forms[i%len(c.forms)] {
				t.Fatalf("first start %d is pair %d in form %s, want pair %d in %s", i, p.Pair, p.Form, i, c.forms[i%len(c.forms)])
			}
		}
		for i, p := range plan.Comment {
			if p.Pair != i || p.Form != c.forms[i%len(c.forms)] {
				t.Fatalf("comment start %d is pair %d in form %s, want pair %d in %s", i, p.Pair, p.Form, i, c.forms[i%len(c.forms)])
			}
		}
		warm := map[string][]int{}
		for _, p := range plan.Warm {
			key := p.Issue + "|" + p.Form
			warm[key] = append(warm[key], p.Pair)
		}
		if len(warm) != len(cshapedTestIssues)*len(c.forms) {
			t.Errorf("%d forms: the warm reads hold %d sets, want %d", len(c.forms), len(warm), len(cshapedTestIssues)*len(c.forms))
		}
		for key, pairs := range warm {
			if !slices.Equal(pairs, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}) {
				t.Errorf("%d forms: set %s's warm pairs are %v, want 16 in order", len(c.forms), key, pairs)
			}
		}
		if len(plan.Minute) != 12*10 {
			t.Errorf("%d forms: %d minute rounds, want 120", len(c.forms), len(plan.Minute))
		}
		for i, round := range plan.Minute {
			if round.Pair != i/10 || round.Minute != i%10 || len(round.Reads) != len(cshapedTestIssues)*len(c.forms) {
				t.Fatalf("minute round %d is pair %d minute %d with %d reads, want pair %d minute %d with every set's", i, round.Pair, round.Minute, len(round.Reads), i/10, i%10)
			}
		}
		if s := plan.Sizes; s.WarmUps != 5 || s.WarmReads != 30 || s.MinuteReads != 10 || s.MinuteSeconds != 60 || s.CommentReads != 5 || s.BaseFirstSeconds != 180 || s.WarmUpStartReads != 5 {
			t.Errorf("sizes %+v", s)
		}
	}
}

func cshapedHeadFirst(pairs []cshapedStartPair) []bool {
	out := make([]bool, len(pairs))
	for i, p := range pairs {
		out[i] = p.HeadFirst
	}
	return out
}

// TestCshapedPlanIsTheSeeds holds the order within each pair to the seed: the same seed gives the
// same plan, another seed another order, each kind's order is the same whatever kinds the Job
// runs, and over many pairs about half put the head first.
func TestCshapedPlanIsTheSeeds(t *testing.T) {
	t.Parallel()
	a, b := cshapedTestPlan(t, "record", cshapedTestForms, nil), cshapedTestPlan(t, "record", cshapedTestForms, nil)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Error("two plans of one seed differ")
	}
	other, err := cshapedMakePlan(7291, "record", cshapedTestIssues, cshapedTestForms, cshapedRunKinds, false, nil, cshapedCommentAll)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Equal(cshapedHeadFirst(a.First), cshapedHeadFirst(other.First)) {
		t.Error("seeds 7290 and 7291 put the head first in the same pairs")
	}
	alone, err := cshapedMakePlan(7290, "rerun", cshapedTestIssues, cshapedTestForms, []string{cshapedComment}, false, nil, cshapedCommentAll)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cshapedHeadFirst(alone.Comment), cshapedHeadFirst(a.Comment)) || alone.First != nil || alone.Warm != nil || alone.Minute != nil {
		t.Error("a Job of the comment starts alone drew another order, or planned other kinds")
	}
	heads, all := 0, 0
	for seed := uint64(1); seed <= 40; seed++ {
		p, err := cshapedMakePlan(seed, "record", cshapedTestIssues, cshapedTestForms, cshapedRunKinds, false, nil, cshapedCommentAll)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range cshapedHeadFirst(append(p.First, p.Comment...)) {
			all++
			if h {
				heads++
			}
		}
		for _, w := range p.Warm {
			all++
			if w.HeadFirst {
				heads++
			}
		}
	}
	if share := float64(heads) / float64(all); share < 0.45 || share > 0.55 {
		t.Errorf("the head went first in %d of %d pairs (%.3f), want about half", heads, all, share)
	}
}

// TestCshapedPlanAlternatesSlots holds the alternation of the head's instance: off, a plan is
// byte for byte what it was; on, each kind's pairs split half and half between the two slots in an
// order the seed fixes, a held pair's instances and a minute pair's ten rounds share one slot, the
// within-pair orders stay the seed's, and the judge reads a held kind's per-pair starts.
func TestCshapedPlanAlternatesSlots(t *testing.T) {
	t.Parallel()
	plain := cshapedTestPlan(t, "record", cshapedTestForms, nil)
	data, _ := json.Marshal(plain)
	if strings.Contains(string(data), "head_slot") || strings.Contains(string(data), "alternate_slots") {
		t.Fatal("a plan without the alternation names a slot")
	}
	alt := cshapedTestPlan(t, "record", cshapedTestForms, nil)
	alt.alternateSlots()
	if !slices.Equal(cshapedHeadFirst(alt.First), cshapedHeadFirst(plain.First)) || !slices.Equal(cshapedHeadFirst(alt.Comment), cshapedHeadFirst(plain.Comment)) {
		t.Error("the alternation changed which side goes first in a start pair")
	}
	count := func(pairs []cshapedStartPair) int {
		n := 0
		for _, p := range pairs {
			if p.HeadSlot != cshapedSlotA && p.HeadSlot != cshapedSlotB {
				t.Fatalf("pair %d's slot is %q", p.Pair, p.HeadSlot)
			}
			if p.HeadSlot == cshapedSlotB {
				n++
			}
		}
		return n
	}
	if b := count(alt.First); b != len(alt.First)/2 {
		t.Errorf("the head on the second instance in %d of %d first pairs, want half", b, len(alt.First))
	}
	if b := count(alt.Comment); b != len(alt.Comment)/2 {
		t.Errorf("the head on the second instance in %d of %d comment pairs, want half", b, len(alt.Comment))
	}
	warm := map[int]string{}
	for i, w := range alt.Warm {
		if w.HeadFirst != plain.Warm[i].HeadFirst {
			t.Fatal("the alternation changed a warm instance's order")
		}
		if s, ok := warm[w.Pair]; ok && s != w.HeadSlot {
			t.Fatalf("warm pair %d's instances name slots %s and %s", w.Pair, s, w.HeadSlot)
		}
		warm[w.Pair] = w.HeadSlot
	}
	minute := map[int]string{}
	for i, round := range alt.Minute {
		if s, ok := minute[round.Pair]; ok && s != round.HeadSlot {
			t.Fatalf("minute pair %d's rounds name slots %s and %s", round.Pair, s, round.HeadSlot)
		}
		minute[round.Pair] = round.HeadSlot
		for j, r := range round.Reads {
			if r.HeadSlot != round.HeadSlot || r.HeadFirst != plain.Minute[i].Reads[j].HeadFirst {
				t.Fatalf("minute pair %d round %d: a read's slot or order is not its round's", round.Pair, round.Minute)
			}
		}
	}
	for name, slots := range map[string]map[int]string{"warm": warm, "minute": minute} {
		b := 0
		for _, s := range slots {
			if s == cshapedSlotB {
				b++
			}
		}
		if b != len(slots)/2 {
			t.Errorf("the head on the second instance in %d of %d %s pairs, want half", b, len(slots), name)
		}
	}
	again := cshapedTestPlan(t, "record", cshapedTestForms, nil)
	again.alternateSlots()
	ja, _ := json.Marshal(alt)
	jb, _ := json.Marshal(again)
	if string(ja) != string(jb) {
		t.Error("two alternated plans of one seed differ")
	}
	other, err := cshapedMakePlan(7291, "record", cshapedTestIssues, cshapedTestForms, cshapedRunKinds, false, nil, cshapedCommentAll)
	if err != nil {
		t.Fatal(err)
	}
	other.alternateSlots()
	if slices.Equal(cshapedSlotOrder(other.First), cshapedSlotOrder(alt.First)) {
		t.Error("seeds 7290 and 7291 put the head on the same instance in the same first pairs")
	}

	alike := &cshapedSynth{plan: alt, elapsed: cshapedAlike}
	alike.build()
	j := cshapedJudge(alt, alike.starts, alike.reads)
	if m := cshapedSetOf(t, j, "minute|PRJC-1|noform"); m.Pairs != 12 || m.BaseReads != 120 || m.Verdict != cshapedPass {
		t.Errorf("alternated minute|PRJC-1|noform: %d pairs, %d base reads, %s", m.Pairs, m.BaseReads, m.Verdict)
	}
	if w := cshapedSetOf(t, j, "warm|PRJB-1|noform"); w.Pairs != 16 || w.Verdict != cshapedPass {
		t.Errorf("alternated warm|PRJB-1|noform: %d pairs, %s", w.Pairs, w.Verdict)
	}
	oneStart := &cshapedSynth{plan: plain, elapsed: cshapedAlike}
	oneStart.build()
	j = cshapedJudge(alt, oneStart.starts, oneStart.reads)
	if m := cshapedSetOf(t, j, "minute|PRJC-1|noform"); m.Verdict != cshapedUnfinished {
		t.Errorf("an alternated plan judged over one minute start a side: %s, want unfinished", m.Verdict)
	}
}

func cshapedSlotOrder(pairs []cshapedStartPair) []string {
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.HeadSlot
	}
	return out
}

func TestCshapedPlanRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                string
		role                string
		issues, forms, kind []string
		comment             string
	}{
		{"role", "timed", cshapedTestIssues, cshapedTestForms, cshapedRunKinds, cshapedCommentAll},
		{"issue twice", "record", []string{"A", "A", "B"}, cshapedTestForms, cshapedRunKinds, cshapedCommentAll},
		{"form", "record", cshapedTestIssues, []string{"stored"}, cshapedRunKinds, cshapedCommentAll},
		{"kind", "record", cshapedTestIssues, cshapedTestForms, []string{"until"}, cshapedCommentAll},
		{"no kind", "record", cshapedTestIssues, cshapedTestForms, nil, cshapedCommentAll},
		{"control without delays", "control", cshapedTestIssues, cshapedTestForms, cshapedRunKinds, cshapedCommentAll},
		{"calibration cuts of two issues", "calibration", []string{"A", "B"}, cshapedTestForms, cshapedRunKinds, cshapedCommentAll},
		{"comment per start", "record", cshapedTestIssues, cshapedTestForms, cshapedRunKinds, "two"},
	} {
		if _, err := cshapedMakePlan(1, c.role, c.issues, c.forms, c.kind, false, nil, c.comment); err == nil {
			t.Errorf("%s: no refusal", c.name)
		}
	}
}

// TestCshapedCalibrationCuts holds the base in the head's place to the recorded cuts: each start
// takes one run's three, drawn from the seed, both runs are drawn, and no other role has cuts.
func TestCshapedCalibrationCuts(t *testing.T) {
	t.Parallel()
	plan := cshapedTestPlan(t, "calibration", cshapedTestForms, nil)
	drawn := map[string]int{}
	for _, p := range plan.First {
		var run *cshapedCutRun
		for i := range cshapedRecordedCuts {
			if cshapedRecordedCuts[i].Run == p.CutRun {
				run = &cshapedRecordedCuts[i]
			}
		}
		if run == nil || !slices.Equal(p.Cuts, run.Cuts) {
			t.Fatalf("pair %d takes cuts %v of %q, none of the recorded runs'", p.Pair, p.Cuts, p.CutRun)
		}
		drawn[p.CutRun]++
	}
	if drawn["H6"] == 0 || drawn["b00709fd"] == 0 {
		t.Errorf("the cuts drawn: %v, want both runs'", drawn)
	}
	if !slices.Equal(cshapedRecordedCuts[0].Cuts, []int64{1386, 1617, 1834}) || !slices.Equal(cshapedRecordedCuts[1].Cuts, []int64{1848, 2263, 2612}) {
		t.Errorf("recorded cuts %v", cshapedRecordedCuts)
	}
	for _, p := range cshapedTestPlan(t, "record", cshapedTestForms, nil).First {
		if p.Cuts != nil {
			t.Fatalf("the record's pair %d has plan cuts %v", p.Pair, p.Cuts)
		}
	}
}

func cshapedTestDelays() *cshapedDelayFile {
	var file cshapedDelayFile
	if err := json.Unmarshal([]byte(`{"source": "test", "m": {"30": {"max_passing": 3, "delays": {
		"first": [[16, 46], [9, 60], [5, 54]], "until": [[8, 34], [6, 34], [4, 48]], "comment": [[10, 32], [9, 42], [4, 44]],
		"warm": [[6, 26], [5, 24], [4, 38]], "minute": [[9, 30], [8, 38], [4, 42]]}}}}`), &file); err != nil {
		panic(err)
	}
	return &file
}

// TestCshapedControlDelays holds the second control to the larger of each set's two delays at the
// run's m, and refuses a table that lacks the run's m or an issue.
func TestCshapedControlDelays(t *testing.T) {
	t.Parallel()
	plan := cshapedTestPlan(t, "control", cshapedTestForms, cshapedTestDelays())
	want := map[string][]int{"first": {46, 60, 54}, "until": {34, 34, 48}, "comment": {32, 42, 44}, "warm": {26, 24, 38}, "minute": {30, 38, 42}}
	for kind, delays := range want {
		for i, issue := range cshapedTestIssues {
			if got := plan.Delays[kind][issue]; got != delays[i] {
				t.Errorf("%s %s delay %d, want %d", kind, issue, got, delays[i])
			}
		}
	}
	if plan.MaxPassing != 3 || plan.DelaysSource != "test" {
		t.Errorf("max passing %d from %q", plan.MaxPassing, plan.DelaysSource)
	}
	if _, err := cshapedMakePlan(1, "control", cshapedTestIssues, []string{"stored_or_live", "noform", "landing"}, cshapedRunKinds, false, cshapedTestDelays(), cshapedCommentAll); err == nil {
		t.Error("a table with no m = 45 gave a plan at m = 45")
	}
	if _, err := cshapedMakePlan(1, "control", []string{"A", "B"}, cshapedTestForms, cshapedRunKinds, false, cshapedTestDelays(), cshapedCommentAll); err == nil {
		t.Error("a table of three issues gave a plan of two")
	}
}

func TestCshapedNearestRank(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		values []int
		q      int
		want   int
	}{
		{[]int{10, 9, 8, 7, 6, 5, 4, 3, 2, 1}, 90, 9},
		{[]int{5}, 90, 5},
		{[]int{1, 2}, 90, 2},
		{[]int{4, 1, 3, 2}, 50, 2},
		{[]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, 90, 10},
	} {
		if got := cshapedNearestRank(c.values, c.q); got != c.want {
			t.Errorf("p%d of %v = %d, want %d", c.q, c.values, got, c.want)
		}
	}
}

func TestCshapedMidRanks(t *testing.T) {
	t.Parallel()
	if got := cshapedMidRanks2([]int{2, 1, 4, 2, 3, 2}); !slices.Equal(got, []int{6, 2, 12, 6, 10, 6}) {
		t.Errorf("doubled mid-ranks %v", got)
	}
}

// cshapedBruteSignedRank is the signed-rank p-value by every assignment of signs to the nonzero
// magnitudes.
func cshapedBruteSignedRank(diffs []int) float64 {
	var abs []int
	observed := 0
	for _, d := range diffs {
		if d != 0 {
			abs = append(abs, max(d, -d))
		}
	}
	ranks := cshapedMidRanks2(abs)
	k := 0
	for _, d := range diffs {
		if d != 0 {
			if d > 0 {
				observed += ranks[k]
			}
			k++
		}
	}
	at := 0
	for mask := range 1 << len(ranks) {
		w := 0
		for i, r := range ranks {
			if mask&(1<<i) != 0 {
				w += r
			}
		}
		if w >= observed {
			at++
		}
	}
	return float64(at) / float64(int(1)<<len(ranks))
}

func TestCshapedSignedRank(t *testing.T) {
	t.Parallel()
	if p, n := cshapedSignedRankUpperP([]int{1, -2, 2, 3, 0}); p != 0.25 || n != 4 {
		t.Errorf("p = %g over %d nonzero differences, want 0.25 over 4", p, n)
	}
	if p, _ := cshapedSignedRankUpperP([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}); p != 1.0/1024 {
		t.Errorf("ten positive differences: p = %g, want 1/1024", p)
	}
	if p, n := cshapedSignedRankUpperP([]int{0, 0}); p != 1 || n != 0 {
		t.Errorf("zero differences: p = %g over %d, want 1 over 0", p, n)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		diffs := make([]int, 1+r.IntN(12))
		for i := range diffs {
			diffs[i] = r.IntN(9) - 4
		}
		got, _ := cshapedSignedRankUpperP(diffs)
		if want := cshapedBruteSignedRank(diffs); math.Abs(got-want) > 1e-12 {
			t.Fatalf("%v: p = %g, every sign assignment gives %g", diffs, got, want)
		}
	}
}

func TestCshapedHodgesLehmann(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		diffs []int
		want  float64
	}{
		{[]int{1, 2, 3}, 2},
		{[]int{0, 0, 10}, 2.5},
		{[]int{5}, 5},
		{[]int{-4, 4}, 0},
		{[]int{3, 1}, 2},
	} {
		if got := cshapedHodgesLehmann(c.diffs); got != c.want {
			t.Errorf("%v: %g, want %g", c.diffs, got, c.want)
		}
	}
}

// cshapedBruteRankSum is the two-sided rank-sum p-value over every split of the values.
func cshapedBruteRankSum(a, b []int) float64 {
	ranks := cshapedMidRanks2(append(slices.Clone(a), b...))
	observed := 0
	for i := range a {
		observed += ranks[i]
	}
	var all, lower, upper int
	n := len(ranks)
	for mask := range 1 << n {
		if bitsSet(mask) != len(a) {
			continue
		}
		w := 0
		for i := range n {
			if mask&(1<<i) != 0 {
				w += ranks[i]
			}
		}
		all++
		if w <= observed {
			lower++
		}
		if w >= observed {
			upper++
		}
	}
	return min(1, 2*float64(min(lower, upper))/float64(all))
}

func bitsSet(mask int) int {
	n := 0
	for ; mask != 0; mask &= mask - 1 {
		n++
	}
	return n
}

func TestCshapedRankSum(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4))
	for range 100 {
		a, b := make([]int, 1+r.IntN(6)), make([]int, 1+r.IntN(6))
		for i := range a {
			a[i] = r.IntN(6)
		}
		for i := range b {
			b[i] = r.IntN(6) + r.IntN(2)
		}
		got, exact := cshapedRankSumP(a, b)
		if want := cshapedBruteRankSum(a, b); !exact || math.Abs(got-want) > 1e-12 {
			t.Fatalf("%v against %v: p = %g (exact %t), every split gives %g", a, b, got, exact, want)
		}
	}
	if p := cshapedRankSumNormalP([]int{1, 2, 2}, []int{2, 3, 4}); math.Abs(p-0.10457099306437283) > 1e-12 {
		t.Errorf("normal approximation with ties: p = %.17g, want 0.10457099306437283", p)
	}
	at := func(n int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out
	}
	if _, exact := cshapedRankSumP(at(25), at(25)); !exact {
		t.Error("25 reads a half took the normal approximation")
	}
	if _, exact := cshapedRankSumP(at(26), at(25)); exact {
		t.Error("26 reads in one half took the exact distribution")
	}
	low, high := at(26), at(26)
	for i := range high {
		high[i] += 26
	}
	if p, _ := cshapedRankSumP(low, high); p > 1e-8 {
		t.Errorf("two halves that do not overlap: p = %g", p)
	}
	same := make([]int, 30)
	if p, _ := cshapedRankSumP(same, same); p != 1 {
		t.Errorf("two halves of one value: p = %g, want 1", p)
	}
}

func TestCshapedLogFields(t *testing.T) {
	t.Parallel()
	f := cshapedLogFields(`time=2026-12-20T07:02:14.525Z level=INFO msg="dispatch: request" user_agent=cs-v26-head-first-0-PRJA-1-noform-1 status=200 read_shape="referenced_by_count=stored_or_live" note="a \"quoted\" word" elapsed_ms=108`)
	for key, want := range map[string]string{"msg": "dispatch: request", "user_agent": "cs-v26-head-first-0-PRJA-1-noform-1", "status": "200",
		"read_shape": "referenced_by_count=stored_or_live", "note": `a "quoted" word`, "elapsed_ms": "108"} {
		if f[key] != want {
			t.Errorf("%s = %q, want %q", key, f[key], want)
		}
	}
}

const cshapedTestLog = `time=2026-12-20T07:02:14.372Z level=INFO msg="dispatch: backlink count fill passes" passes=2
time=2026-12-20T07:02:14.525Z level=INFO msg="dispatch: request" method=GET user_agent=ua-1 status=200 elapsed_ms=108 db_ms=104 db_calls=19 db_wait_ms=1 roster_wait_ms=2 count_source=live
time=2026-12-20T07:02:14.649Z level=INFO msg="dispatch: request" method=GET user_agent=ua-2 status=200 elapsed_ms=98 db_ms=96 db_calls=19 db_wait_ms=0 roster_wait_ms=0 count_source=stored
time=2026-12-20T07:02:15.362Z level=INFO msg="dispatch: backlink count stored" issue=A generation=1 claimed_at=2026-12-20T07:02:15.021Z committed_at=2026-12-20T07:02:15.362Z
time=2026-12-20T07:02:15.900Z level=INFO msg="dispatch: backlink count stored" issue=A generation=2 claimed_at=2026-12-20T07:02:15.800Z committed_at=2026-12-20T07:02:15.900Z
time=2026-12-20T07:02:15.400Z level=INFO msg="dispatch: backlink count unchanged" issue=B generation=1 claimed_at=2026-12-20T07:02:15.300Z committed_at=2026-12-20T07:02:15.400Z
`

// TestCshapedStartJoinsTheLog holds one start's records: each read's times after /healthz and its
// access line's fields, a read with no line counted, each issue's cut the first commit of its count,
// and an issue counted before its comment was sent named so.
func TestCshapedStartJoinsTheLog(t *testing.T) {
	t.Parallel()
	healthz := int64(1797750134000) // 2026-12-20T07:02:14.000Z
	client := strings.Join([]string{
		fmt.Sprintf("ua-1\tfirst\t3\tA\tnoform\t1\t%d\t%d\t200\t17\t0", healthz+400, healthz+530),
		fmt.Sprintf("ua-2\tloop\t3\tA\tnoform\t2\t%d\t%d\t200\t17\t5", healthz+540, healthz+650),
		fmt.Sprintf("ua-3\tloop\t3\tB\tnoform\t3\t%d\t%d\t000\t\t0", healthz+660, healthz+670),
	}, "\n") + "\n"
	meta := cshapedStartMeta{Kind: "first", Pair: 3, Side: "head", Form: "noform", Name: "h", HealthzMs: healthz, FirstEndMs: healthz + 530,
		CommentSentMs: map[string]int64{"A": healthz + 1000, "B": healthz + 1400}, CutsFrom: "log", Ended: true}
	record, reads, err := cshapedMakeStart(meta, []string{"A", "B", "C"}, strings.NewReader(client), strings.NewReader(cshapedTestLog))
	if err != nil {
		t.Fatal(err)
	}
	if record.FirstEndMs != 530 || record.Reads != 3 || record.Unlogged != 1 || !record.Ended {
		t.Errorf("record %+v", record)
	}
	if record.Cuts["A"] != 1362 || record.Cuts["B"] != 1400 || len(record.Cuts) != 2 {
		t.Errorf("cuts %v, want A at 1362 and B at 1400, C none", record.Cuts)
	}
	if record.CountedBeforeComment["A"] || !record.CountedBeforeComment["B"] {
		t.Errorf("counted before the comment %v, want A no and B (counted at the ms it was sent) yes", record.CountedBeforeComment)
	}
	if r := reads[0]; r.StartMs != 400 || r.EndMs != 530 || !r.Logged || r.ElapsedMs != 108 || r.DbMs != 104 || r.DbCalls != 19 || r.DbWaitMs != 1 ||
		r.RosterWaitMs != 2 || r.CountSource != "live" || r.Answer != "17" || r.Side != "head" || r.StartKind != "first" || r.StartPair != 3 {
		t.Errorf("first read %+v", r)
	}
	if r := reads[1]; r.Kind != "loop" || r.DelayMs != 5 || r.CountSource != "stored" || r.Seq != 2 {
		t.Errorf("second read %+v", r)
	}
	if r := reads[2]; r.Logged || r.Status != 0 {
		t.Errorf("third read %+v, want unlogged with status 0", r)
	}
	meta.CutsFrom, meta.PlanCuts = "plan", []int64{1386, 1617, 1834}
	record, _, err = cshapedMakeStart(meta, []string{"A", "B", "C"}, strings.NewReader(client), strings.NewReader(cshapedTestLog))
	if err != nil || record.Cuts["A"] != 1386 || record.Cuts["C"] != 1834 || record.CutSource != "plan" {
		t.Errorf("plan cuts %v (%v)", record.Cuts, err)
	}
	meta.CutsFrom = "guess"
	if _, _, err := cshapedMakeStart(meta, []string{"A"}, strings.NewReader(client), strings.NewReader(cshapedTestLog)); err == nil {
		t.Error("cuts_from guess gave no refusal")
	}
	dup := cshapedTestLog + `time=2026-12-20T07:02:16.000Z level=INFO msg="dispatch: request" user_agent=ua-1 status=200 elapsed_ms=1` + "\n"
	if _, _, err := cshapedMakeStart(meta, []string{"A"}, strings.NewReader(client), strings.NewReader(dup)); err == nil {
		t.Error("two lines of one user agent gave no refusal")
	}
}

// cshapedSynth builds a Job's records from a plan: every planned start, and each read's time from
// elapsed, which a case changes to make the head slower, the base noisy or a read wrong. seq counts
// each side's reads of one issue, form and pair apart, so both sides see the same times.
type cshapedSynth struct {
	plan    cshapedPlan
	starts  []cshapedStartRecord
	reads   []cshapedRead
	elapsed func(side, kind, issue, form string, pair, seq int) int
	seqs    map[string]int
}

func (s *cshapedSynth) read(side, kind, startKind string, startPair, pair int, issue, form string, at int64) {
	if s.seqs == nil {
		s.seqs = map[string]int{}
	}
	key := fmt.Sprintf("%s|%s|%d|%s|%s", side, kind, pair, issue, form)
	s.seqs[key]++
	seq := s.seqs[key]
	s.reads = append(s.reads, cshapedRead{Side: side, Kind: kind, Pair: pair, Issue: issue, Form: form, Seq: seq,
		UA: fmt.Sprintf("%s-%s-%d-%s-%s-%d", side, kind, pair, issue, form, seq), StartKind: startKind, StartPair: startPair,
		StartMs: at, EndMs: at + 40, Status: 200, Answer: "17", Logged: true, CountSource: map[string]string{"head": "live", "base": ""}[side],
		ElapsedMs: s.elapsed(side, kind, issue, form, pair, seq)})
}

var cshapedSynthCuts = map[string]int64{"PRJA-1": 1400, "PRJB-1": 1600, "PRJC-1": 1800}

func (s *cshapedSynth) build() {
	qnull := map[string]int64{"PRJA-1": 17, "PRJB-1": 17, "PRJC-1": 17}
	for _, p := range s.plan.First {
		for _, side := range []string{"head", "base"} {
			start := cshapedStartRecord{Kind: cshapedFirst, Pair: p.Pair, Side: side, Form: p.Form, FirstEndMs: 300, Qnull: qnull, Ended: true}
			if side == "head" {
				start.Cuts = cshapedSynthCuts
			}
			s.starts = append(s.starts, start)
			for i, issue := range s.plan.Issues {
				s.read(side, cshapedFirst, cshapedFirst, p.Pair, p.Pair, issue, p.Form, int64(i*100))
			}
			// The base reads past the last cut; reads at and after an issue's cut leave its instance.
			for at := int64(300); at < 2200; at += 50 {
				for _, issue := range s.plan.Issues {
					for _, form := range s.plan.Forms {
						s.read(side, cshapedLoop, cshapedFirst, p.Pair, p.Pair, issue, form, at)
					}
				}
			}
		}
	}
	for _, p := range s.plan.Comment {
		for _, side := range []string{"head", "base"} {
			start := cshapedStartRecord{Kind: cshapedComment, Pair: p.Pair, Side: side, Form: p.Form, Qnull: qnull, Ended: true,
				CountedBeforeComment: map[string]bool{"PRJC-1": side == "head" && (p.Pair/2)%2 == 0}}
			s.starts = append(s.starts, start)
			for _, issue := range p.issues(s.plan.Issues) {
				for range s.plan.Sizes.CommentReads {
					s.read(side, cshapedComment, cshapedComment, p.Pair, p.Pair, issue, p.Form, 100)
				}
			}
		}
	}
	// A held kind's start pair: -1 for its one start a side, or the pair where the plan alternates
	// slots and each pair has a start a side.
	heldStart := func(pair int) int {
		if s.plan.AlternateSlots {
			return pair
		}
		return -1
	}
	heldPairs := func(kind string, n int) {
		if !s.plan.AlternateSlots {
			n = 1
		}
		for p := range n {
			for _, side := range []string{"head", "base"} {
				s.starts = append(s.starts, cshapedStartRecord{Kind: kind, Pair: heldStart(p), Side: side, Qnull: qnull, Ended: true})
			}
		}
	}
	heldPairs(cshapedWarm, s.plan.Sizes.WarmPairs)
	heldPairs(cshapedMinute, s.plan.Sizes.MinutePairs)
	for _, p := range s.plan.Warm {
		for _, side := range []string{"head", "base"} {
			for range s.plan.Sizes.WarmUps {
				s.read(side, cshapedWarmUp, cshapedWarm, heldStart(p.Pair), p.Pair, p.Issue, p.Form, 0)
			}
			for range s.plan.Sizes.WarmReads {
				s.read(side, cshapedWarm, cshapedWarm, heldStart(p.Pair), p.Pair, p.Issue, p.Form, 0)
			}
		}
	}
	for _, round := range s.plan.Minute {
		for _, r := range round.Reads {
			for _, side := range []string{"head", "base"} {
				s.read(side, cshapedMinute, cshapedMinute, heldStart(r.Pair), r.Pair, r.Issue, r.Form, 0)
			}
		}
	}
}

func cshapedAlike(side, kind, issue, form string, pair, seq int) int {
	return 40 + (pair*7+seq*3)%11
}

func cshapedSetOf(t *testing.T, j cshapedJudgement, key string) cshapedSetResult {
	t.Helper()
	for _, s := range j.Sets {
		if (cshapedSetKey{s.Kind, s.Issue, s.Form}).String() == key {
			return s
		}
	}
	t.Fatalf("no set %s", key)
	return cshapedSetResult{}
}

// TestCshapedJudge holds the assembly of pairs and the verdicts over a whole record's schedule:
// identical sides pass every set; a head slower in one set fails that set alone; a base that
// changes during the Job leaves the set no verdict and its kind to run again; a head counted
// before its comment gives no pair and a set with fewer than 10 pairs goes to the architect; an
// unfinished start leaves its sets no verdict; and the traces name a wrong read.
func TestCshapedJudge(t *testing.T) {
	t.Parallel()
	plan := cshapedTestPlan(t, "record", cshapedTestForms, nil)
	alike := &cshapedSynth{plan: plan, elapsed: cshapedAlike}
	alike.build()
	j := cshapedJudge(plan, alike.starts, alike.reads)
	if len(j.Sets) != 30 {
		t.Fatalf("%d sets, want 30", len(j.Sets))
	}
	for _, s := range j.Sets {
		if s.Kind == cshapedComment && s.Issue == "PRJC-1" {
			if s.Verdict != cshapedFewPairs || s.Pairs != 8 {
				t.Errorf("%s|%s|%s: %s with %d pairs, want no verdict with 8 (the head counted before half its comments)", s.Kind, s.Issue, s.Form, s.Verdict, s.Pairs)
			}
			continue
		}
		if s.Verdict != cshapedPass {
			t.Errorf("identical sides: %s|%s|%s %s (p %g, hl %g, tolerance %d, noise %g)", s.Kind, s.Issue, s.Form, s.Verdict, s.P, s.HL, s.Tolerance, s.NoiseP)
		}
	}
	if j.TracesFailed {
		t.Errorf("identical sides fail a trace: %+v", j)
	}
	until := cshapedSetOf(t, j, "until|PRJA-1|noform")
	if until.Pairs != 64 || until.Planned != 64 {
		t.Errorf("until|PRJA-1|noform holds %d of %d pairs, want 64 of 64: every start of the first reads reads every form", until.Pairs, until.Planned)
	}
	// From 300, every 50 ms: reads at 300 to 1350 are before PRJA-1's cut at 1400, the read at 1400
	// is not.
	for _, p := range until.pairs {
		if len(p.Head.Reads) != 22 || len(p.Base.Reads) != 22 {
			t.Fatalf("pair %d's instances hold %d and %d reads, want the 22 started from 300 to before 1400", p.Pair, len(p.Head.Reads), len(p.Base.Reads))
		}
	}
	if first := cshapedSetOf(t, j, "first|PRJB-1|stored_or_live"); first.Pairs != 32 || first.BaseReads != 32 || !first.NoiseExact {
		t.Errorf("first|PRJB-1|stored_or_live: %d pairs, %d base reads, exact noise test %t", first.Pairs, first.BaseReads, first.NoiseExact)
	}
	if warm := cshapedSetOf(t, j, "warm|PRJB-1|noform"); warm.Pairs != 16 || warm.BaseReads != 16*30 || warm.NoiseExact {
		t.Errorf("warm|PRJB-1|noform: %d pairs, %d base reads, exact noise test %t", warm.Pairs, warm.BaseReads, warm.NoiseExact)
	}
	if minute := cshapedSetOf(t, j, "minute|PRJC-1|noform"); minute.Pairs != 12 || minute.BaseReads != 120 {
		t.Errorf("minute|PRJC-1|noform: %d pairs, %d base reads", minute.Pairs, minute.BaseReads)
	}
	if len(j.Architect) != 2 {
		t.Errorf("to the architect: %v, want the two comment sets of PRJC-1", j.Architect)
	}
	var printed strings.Builder
	j.print(&printed)
	for _, want := range []string{
		"LIVE-SUMMARY role=record m=30 sets=30 pass=28 FAIL=0 too_noisy=0 fewer_than_10_pairs=2 unfinished=0 traces=pass rerun_kinds=[] dry_run=false\n",
		"LIVE-SET until|PRJA-1|noform pairs=64 planned=64 finished=true ",
		"LIVE-INSTANCE first|PRJA-1|stored_or_live pair=0 ",
		"LIVE-TRACE reads that answered other than 200: 0 pass\n",
	} {
		if !strings.Contains(printed.String(), want) {
			t.Errorf("the printed judgement holds no %q", want)
		}
	}

	slow := &cshapedSynth{plan: plan, elapsed: func(side, kind, issue, form string, pair, seq int) int {
		ms := cshapedAlike(side, kind, issue, form, pair, seq)
		if side == "head" && kind == cshapedLoop && issue == "PRJA-1" && form == "noform" {
			ms += 30
		}
		return ms
	}}
	slow.build()
	j = cshapedJudge(plan, slow.starts, slow.reads)
	for _, s := range j.Sets {
		failed := s.Verdict == cshapedFail
		if want := s.Kind == cshapedUntil && s.Issue == "PRJA-1" && s.Form == "noform"; failed != want {
			t.Errorf("a head 30 ms slower in until|PRJA-1|noform: %s|%s|%s %s (p %g, hl %g, tolerance %d)", s.Kind, s.Issue, s.Form, s.Verdict, s.P, s.HL, s.Tolerance)
		}
	}
	if s := cshapedSetOf(t, j, "until|PRJA-1|noform"); len(s.OverV25) != 64 {
		t.Errorf("until|PRJA-1|noform lists %d pairs above v25's bound %d, want 64", len(s.OverV25), s.V25Bound)
	}

	noisy := &cshapedSynth{plan: plan, elapsed: func(side, kind, issue, form string, pair, seq int) int {
		ms := cshapedAlike(side, kind, issue, form, pair, seq)
		if kind == cshapedWarm && issue == "PRJB-1" && form == "noform" && pair >= 8 {
			ms += 40
		}
		return ms
	}}
	noisy.build()
	j = cshapedJudge(plan, noisy.starts, noisy.reads)
	if s := cshapedSetOf(t, j, "warm|PRJB-1|noform"); s.Verdict != cshapedNoisy || !slices.Equal(j.RerunKinds, []string{cshapedWarm}) {
		t.Errorf("a base 40 ms slower in its second half: %s (noise p %g), rerun %v", s.Verdict, s.NoiseP, j.RerunKinds)
	}

	cut := &cshapedSynth{plan: plan, elapsed: cshapedAlike}
	cut.build()
	for i, s := range cut.starts {
		if s.Kind == cshapedFirst && s.Pair == 5 && s.Side == "head" {
			cut.starts[i].Ended = false
		}
	}
	cut.reads[0].Answer = "16"
	cut.reads[1].CountSource = "stored"
	cut.reads[2].Status = 500
	j = cshapedJudge(plan, cut.starts, cut.reads)
	for _, s := range j.Sets {
		unfinished := s.Verdict == cshapedUnfinished
		form := cshapedTestForms[5%2]
		if want := s.Kind == cshapedUntil || (s.Kind == cshapedFirst && s.Form == form); unfinished != want {
			t.Errorf("first start 5 unfinished: %s|%s|%s %s", s.Kind, s.Issue, s.Form, s.Verdict)
		}
	}
	if len(j.NotQnull) != 1 || len(j.NotLive) != 1 || len(j.Non200) != 1 || !j.TracesFailed {
		t.Errorf("traces: not Q(NULL) %v, not live %v, not 200 %v", j.NotQnull, j.NotLive, j.Non200)
	}
}

// TestCshapedJudgeControl holds the second control's count of passing sets to the table's most.
func TestCshapedJudgeControl(t *testing.T) {
	t.Parallel()
	plan := cshapedTestPlan(t, "control", cshapedTestForms, cshapedTestDelays())
	slow := &cshapedSynth{plan: plan, elapsed: func(side, kind, issue, form string, pair, seq int) int {
		ms := cshapedAlike(side, kind, issue, form, pair, seq)
		if side == "head" && kind != cshapedWarmUp {
			ms += 60
		}
		return ms
	}}
	slow.build()
	j := cshapedJudge(plan, slow.starts, slow.reads)
	if j.ControlOK == nil || !*j.ControlOK || j.Passing != 0 {
		t.Errorf("every judged set 60 ms slower: %d pass, as required %v", j.Passing, j.ControlOK)
	}
	if s := cshapedSetOf(t, j, "first|PRJB-1|noform"); s.DelayMs != 60 {
		t.Errorf("first|PRJB-1|noform names delay %d, want 60", s.DelayMs)
	}
	plan.MaxPassing = -1
	if j := cshapedJudge(plan, slow.starts, slow.reads); *j.ControlOK || len(j.Architect) == 0 {
		t.Errorf("more sets passing than the table allows went nowhere: %v", j.Architect)
	}
}

const cshapedStoredLog = `time=2026-12-21T01:00:00.000Z level=INFO msg="dispatch: listening" addr=127.0.0.1:8823
time=2026-12-21T01:00:01.100Z level=INFO msg="dispatch: request" method=GET user_agent=cs-warm#1 status=200 elapsed_ms=100
time=2026-12-21T01:00:02.000Z level=INFO msg="dispatch: backlink count stored" issue=A generation=2 committed_at=2026-12-21T01:00:02.000Z
time=2026-12-21T01:00:03.000Z level=INFO msg="dispatch: backlink count unchanged" issue=A generation=2 committed_at=2026-12-21T01:00:03.000Z
time=2026-12-21T01:00:04.000Z level=INFO msg="dispatch: backlink count stored" issue=B generation=3 committed_at=2026-12-21T01:00:04.000Z
time=2026-12-21T01:00:05.000Z level=INFO msg="dispatch: request" method=GET user_agent=cs-warm#2 status=200 elapsed_ms=50
`

// TestCshapedStoredTrace holds the trace rule of a start over the counts stored: its limit is 1 + R
// for each logged count, stored and unchanged alike, with R its issue's candidate readers; calls at
// the limit pass, below it leave the rule unproven and above it fail; a count logged after the
// calls were read raises nothing and is named late; each logged count is kept with its issue, line,
// generation and commit; a sweep anywhere in the start leaves it unjudged, placed against the read
// window; and a logged issue with no R is refused.
func TestCshapedStoredTrace(t *testing.T) {
	t.Parallel()
	whole := int64(len(cshapedStoredLog))
	readers := map[string]int{"A": 2, "B": 0}
	for _, c := range []struct {
		calls   int
		verdict string
	}{{7, "pass"}, {6, "unproven"}, {0, "unproven"}, {8, "FAIL"}} {
		trace, err := cshapedJudgeStored(strings.NewReader(cshapedStoredLog), whole, c.calls, readers)
		if err != nil {
			t.Fatal(err)
		}
		if trace.Limit != 2*(1+2)+1*(1+0) || trace.Counts["A"] != 2 || trace.Counts["B"] != 1 || len(trace.Late) != 0 || trace.Verdict() != c.verdict {
			t.Errorf("%d calls: %+v, want limit 7, A counted twice and B once, none late, %s", c.calls, trace, c.verdict)
		}
	}
	logged, _ := cshapedJudgeStored(strings.NewReader(cshapedStoredLog), whole, 7, readers)
	want := []cshapedStoredCount{
		{Issue: "A", Line: "stored", Generation: "2", CommittedAt: "2026-12-21T01:00:02.000Z"},
		{Issue: "A", Line: "unchanged", Generation: "2", CommittedAt: "2026-12-21T01:00:03.000Z"},
		{Issue: "B", Line: "stored", Generation: "3", CommittedAt: "2026-12-21T01:00:04.000Z"},
	}
	if !slices.Equal(logged.Logged, want) {
		t.Errorf("logged counts %+v, want %+v", logged.Logged, want)
	}
	beforeB := int64(strings.Index(cshapedStoredLog, "time=2026-12-21T01:00:04.000Z"))
	for _, readBytes := range []int64{beforeB, beforeB + 1, beforeB + int64(strings.Index(cshapedStoredLog[beforeB:], "\n"))} {
		late, err := cshapedJudgeStored(strings.NewReader(cshapedStoredLog), readBytes, 7, readers)
		if err != nil {
			t.Fatal(err)
		}
		if late.Limit != 6 || late.Counts["A"] != 2 || late.Counts["B"] != 0 || late.Late["B"] != 1 || !late.Logged[2].Late || late.Verdict() != "FAIL" {
			t.Errorf("the calls read at byte %d, before B's line ended: %+v, want limit 6 from A alone, B late, 7 calls failing", readBytes, late)
		}
	}
	if b, _ := cshapedJudgeStored(strings.NewReader(cshapedStoredLog), beforeB+int64(strings.Index(cshapedStoredLog[beforeB:], "\n"))+1, 7, readers); b.Limit != 7 || len(b.Late) != 0 {
		t.Errorf("the calls read just after B's line: %+v, want B in the limit", b)
	}
	trace, _ := cshapedJudgeStored(strings.NewReader(cshapedStoredLog), whole, 0, readers)
	if trace.Reads != 2 || !trace.ReadFrom.Equal(time.Date(2026, 12, 21, 1, 0, 1, 0, time.UTC)) || !trace.ReadTo.Equal(time.Date(2026, 12, 21, 1, 0, 5, 0, time.UTC)) {
		t.Errorf("read window %s..%s over %d reads, want 01:00:01..01:00:05 over 2", trace.ReadFrom, trace.ReadTo, trace.Reads)
	}
	sweep := func(started, ended string) string {
		lines := `time=` + started + ` level=INFO msg="dispatch: backlink count sweep started" process=p definition=d started_at=` + started + "\n"
		if ended != "" {
			lines += `time=` + ended + ` level=INFO msg="dispatch: backlink count sweep ended" process=p definition=d issues=3 parts=3 marked=0` + "\n"
		}
		return lines
	}
	for _, c := range []struct {
		log, place string
	}{
		{sweep("2026-12-21T01:00:00.200Z", "2026-12-21T01:00:00.900Z") + cshapedStoredLog, "before the reads"},
		{cshapedStoredLog + sweep("2026-12-21T01:00:03.500Z", "2026-12-21T01:00:04.500Z"), "during the reads"},
		{cshapedStoredLog + sweep("2026-12-21T01:00:06.000Z", ""), "after the reads"},
		{sweep("2026-12-21T01:00:00.200Z", "") + cshapedStoredLog, "during the reads"},
	} {
		trace, err := cshapedJudgeStored(strings.NewReader(c.log), int64(len(c.log)), 0, readers)
		if err != nil {
			t.Fatal(err)
		}
		if trace.Judged || trace.Verdict() != "not-judged:a-sweep-ran" || len(trace.Sweeps) != 1 || !strings.HasSuffix(trace.Sweeps[0], c.place) {
			t.Errorf("a sweep %s: %+v, want the start unjudged and the sweep placed %s", c.place, trace, c.place)
		}
	}
	if _, err := cshapedJudgeStored(strings.NewReader(cshapedStoredLog), whole, 0, map[string]int{"A": 0}); err == nil {
		t.Error("a logged count of B with no count of B's candidate readers gave no refusal")
	}
}

// TestCshapedStoredTraceErrors holds what lets an excess be traced to its count: the count loops'
// error and warning lines of the server's log, and each ERROR of the start's database in the
// Postgres log with its SQLSTATE, whether the worker retries it, and its backend's DETAIL, CONTEXT
// (parameters) and STATEMENT lines, a statement over several lines included; another database's
// errors and other backends' lines are left out.
func TestCshapedStoredTraceErrors(t *testing.T) {
	t.Parallel()
	server := cshapedStoredLog + `time=2026-12-21T01:00:06.000Z level=ERROR msg="dispatch: backlink count pass" definition=d error="count the backlinks of A: boom"
time=2026-12-21T01:00:06.500Z level=ERROR msg="dispatch: request failed" status=500
`
	trace, err := cshapedJudgeStored(strings.NewReader(server), int64(len(server)), 0, map[string]int{"A": 2, "B": 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(trace.WorkerErrors) != 1 || !strings.Contains(trace.WorkerErrors[0], "count the backlinks of A") {
		t.Errorf("worker errors %q, want the count pass's line alone", trace.WorkerErrors)
	}
	pg := `2026-12-21 01:00:02.100 UTC [41] cs_stored 40001 ERROR:  could not serialize access due to concurrent update
2026-12-21 01:00:02.100 UTC [41] cs_stored 40001 CONTEXT:  unnamed portal with parameters: $1 = 'A', $2 = 'def'
2026-12-21 01:00:02.100 UTC [42] cs_stored 00000 LOG:  checkpoint starting
2026-12-21 01:00:02.100 UTC [41] cs_stored 40001 STATEMENT:  insert into public.issue_backlink_counts
	select $1, $2
2026-12-21 01:00:03.000 UTC [43] cs_other 23505 ERROR:  duplicate key value violates unique constraint "x"
2026-12-21 01:00:03.000 UTC [43] cs_other 23505 STATEMENT:  insert into t values ($1)
2026-12-21 01:00:04.000 UTC [44] cs_stored 42P01 ERROR:  relation "nope" does not exist
2026-12-21 01:00:04.000 UTC [44] cs_stored 42P01 STATEMENT:  select * from nope
2026-12-21 01:00:05.000 UTC [45]  00000 LOG:  automatic vacuum of table "x"
`
	errs, err := cshapedPgErrors(strings.NewReader(pg), "cs_stored")
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 2 {
		t.Fatalf("errors %q, want the two of cs_stored", errs)
	}
	for _, want := range []string{`pid=41 sqlstate=40001 kind=retry error="could not serialize access due to concurrent update"`, `context="unnamed portal with parameters: $1 = 'A', $2 = 'def'"`, `statement="insert into public.issue_backlink_counts select $1, $2"`} {
		if !strings.Contains(errs[0], want) {
			t.Errorf("the retry %q holds no %q", errs[0], want)
		}
	}
	if !strings.Contains(errs[1], "sqlstate=42P01 kind=error") || strings.Contains(errs[1], "checkpoint") || strings.Contains(errs[1], "vacuum") {
		t.Errorf("the error %q, want 42P01 as an error with its own lines alone", errs[1])
	}
}

// TestCshapedScriptCutsFrom runs the Job script's live_cuts_from for each role, side and kind: the
// head's starts take their cuts from its count log, the base's take none, and in the calibration
// role the head's first reads take the plan's drawn cuts and its comment starts none, since the plan
// draws cuts for the first reads alone and cshaped-start refuses a plan start with no cuts.
func TestCshapedScriptCutsFrom(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile("cshaped/cshaped-v26.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	start := strings.Index(text, "\nlive_cuts_from() {\n")
	if start < 0 {
		t.Fatal("the script defines no live_cuts_from")
	}
	end := strings.Index(text[start:], "\n}\n")
	fn := text[start+1 : start+end+3]
	for _, c := range []struct{ role, side, kind, want string }{
		{"record", "head", "first", "log"},
		{"record", "head", "comment", "log"},
		{"record", "base", "first", "none"},
		{"record", "base", "comment", "none"},
		{"control", "head", "first", "log"},
		{"control", "head", "comment", "log"},
		{"control", "base", "comment", "none"},
		{"rerun", "head", "comment", "log"},
		{"calibration", "head", "first", "plan"},
		{"calibration", "head", "comment", "none"},
		{"calibration", "base", "first", "none"},
		{"calibration", "base", "comment", "none"},
	} {
		cmd := exec.Command("bash", "-c", fn+"\nROLE="+c.role+"\nlive_cuts_from "+c.side+" "+c.kind)
		out, err := cmd.Output()
		if got := strings.TrimSpace(string(out)); err != nil || got != c.want {
			t.Errorf("role %s, %s %s start: cuts from %q (%v), want %q", c.role, c.side, c.kind, got, err, c.want)
		}
	}
}

func cshapedOnePlan(t *testing.T, seed uint64, forms []string, dry bool) cshapedPlan {
	t.Helper()
	plan, err := cshapedMakePlan(seed, "record", cshapedTestIssues, forms, cshapedRunKinds, dry, nil, cshapedCommentOne)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return plan
}

func cshapedCommentOrder(plan cshapedPlan) []string {
	out := make([]string, len(plan.Comment))
	for i, p := range plan.Comment {
		out[i] = p.Issue + "|" + p.Form
	}
	return out
}

// TestCshapedPlanOneCommentPerStart holds the plan with one comment instance a start to its sizes:
// 32 head and 32 base starts of the first reads per form and 16 comment starts per issue per form,
// so 160 starts a side at m = 30 and 240 at m = 45, the first reads' starts as with three instances
// a start; and to the seed's draw: each start one issue in one form, each issue 16 starts in each
// form, one seed one order, another seed another, and not the issues in a fixed turn.
func TestCshapedPlanOneCommentPerStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		forms     []string
		m, starts int
	}{
		{cshapedTestForms, 30, 160},
		{[]string{"stored_or_live", "noform", "landing"}, 45, 240},
	} {
		plan := cshapedOnePlan(t, 7290, c.forms, false)
		if plan.M != c.m || len(plan.First)+len(plan.Comment) != c.starts || plan.CommentPerStart != cshapedCommentOne {
			t.Errorf("%d forms: m = %d with %d starts a side (%d first, %d comment) at %q, want m = %d with %d", len(c.forms), plan.M,
				len(plan.First)+len(plan.Comment), len(plan.First), len(plan.Comment), plan.CommentPerStart, c.m, c.starts)
		}
		starts := map[string]int{}
		for i, p := range plan.Comment {
			if p.Pair != i || !slices.Contains(cshapedTestIssues, p.Issue) || !slices.Contains(c.forms, p.Form) {
				t.Fatalf("%d forms: comment start %d is pair %d of %q in %q, want pair %d of one issue in one form", len(c.forms), i, p.Pair, p.Issue, p.Form, i)
			}
			starts[p.Issue+"|"+p.Form]++
		}
		if len(starts) != len(cshapedTestIssues)*len(c.forms) {
			t.Errorf("%d forms: the comment starts hold %d sets, want %d", len(c.forms), len(starts), len(cshapedTestIssues)*len(c.forms))
		}
		for set, n := range starts {
			if n != 16 {
				t.Errorf("%d forms: set %s has %d comment starts, want 16", len(c.forms), set, n)
			}
		}
		all, err := cshapedMakePlan(7290, "record", cshapedTestIssues, c.forms, cshapedRunKinds, false, nil, cshapedCommentAll)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(plan.First) != fmt.Sprint(all.First) || fmt.Sprint(plan.Warm) != fmt.Sprint(all.Warm) || fmt.Sprint(plan.Minute) != fmt.Sprint(all.Minute) {
			t.Errorf("%d forms: one comment a start changed the other kinds' starts", len(c.forms))
		}
	}
	a, b, other := cshapedOnePlan(t, 7290, cshapedTestForms, false), cshapedOnePlan(t, 7290, cshapedTestForms, false), cshapedOnePlan(t, 7291, cshapedTestForms, false)
	if !slices.Equal(cshapedCommentOrder(a), cshapedCommentOrder(b)) || !slices.Equal(cshapedHeadFirst(a.Comment), cshapedHeadFirst(b.Comment)) {
		t.Error("two plans of one seed drew other comment starts")
	}
	if slices.Equal(cshapedCommentOrder(a), cshapedCommentOrder(other)) {
		t.Error("seeds 7290 and 7291 drew the same comment starts")
	}
	var turn []string
	for range 16 {
		for _, issue := range cshapedTestIssues {
			for _, form := range cshapedTestForms {
				turn = append(turn, issue+"|"+form)
			}
		}
	}
	grouped := slices.Clone(turn)
	slices.Sort(grouped)
	if order := cshapedCommentOrder(a); slices.Equal(order, turn) || slices.Equal(order, grouped) {
		t.Error("the comment starts take the issues in a fixed turn, not drawn from the seed")
	}
	if dry := cshapedOnePlan(t, 7290, cshapedTestForms, true); len(dry.Comment) != len(cshapedTestIssues)*len(cshapedTestForms) {
		t.Errorf("the dry run has %d comment starts, want one per issue and form", len(dry.Comment))
	}
}

// TestCshapedScriptOneCommentPerStart runs the Job script's live_comment_kind over a plan with one
// comment a start: both sides of each pair cite the pair's one issue in its form, in the plan's
// order, the head first where the pair draws it; over a plan with three a start, no issue is named,
// so each side cites the three.
func TestCshapedScriptOneCommentPerStart(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile("cshaped/cshaped-v26.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	start := strings.Index(text, "\nlive_comment_kind() {\n")
	if start < 0 {
		t.Fatal("the script defines no live_comment_kind")
	}
	end := strings.Index(text[start:], "\n}\n")
	for _, c := range []struct {
		mode      string
		alternate bool
	}{{cshapedCommentOne, false}, {cshapedCommentAll, false}, {cshapedCommentOne, true}} {
		mode := c.mode
		plan, err := cshapedMakePlan(7290, "record", cshapedTestIssues, cshapedTestForms, []string{cshapedComment}, false, nil, mode)
		if err != nil {
			t.Fatal(err)
		}
		if c.alternate {
			plan.alternateSlots()
		}
		path := t.TempDir() + "/plan.json"
		data, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		fn := strings.ReplaceAll(text[start+1:start+end+3], "/work/plan.json", path)
		stub := "live_slot() { SLOT=$1; }\nlive_side_start() { echo \"$1 $3 $4 ${7:--} $SLOT\"; }\n"
		out, err := exec.Command("bash", "-c", stub+fn+"\nlive_comment_kind").Output()
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) != 2*len(plan.Comment) {
			t.Fatalf("%s: %d starts, want %d", mode, len(lines), 2*len(plan.Comment))
		}
		for i, p := range plan.Comment {
			issue := cmp.Or(p.Issue, "-")
			slot := cmp.Or(p.HeadSlot, cshapedSlotA)
			first, second := "head", "base"
			if !p.HeadFirst {
				first, second = second, first
			}
			want := []string{fmt.Sprintf("%s %d %s %s %s", first, p.Pair, p.Form, issue, slot), fmt.Sprintf("%s %d %s %s %s", second, p.Pair, p.Form, issue, slot)}
			if got := lines[2*i : 2*i+2]; !slices.Equal(got, want) {
				t.Fatalf("%s (alternate %t): pair %d started %q, want %q", mode, c.alternate, p.Pair, got, want)
			}
		}
	}
}

// TestCshapedCommentCounts holds the record's lines of a head instance after a comment: its own
// issue's first count claimed and committed after the comment, how the start's wait for it after
// the reads ended, whether its reads ended before that count's claim, and as a figure that gates
// nothing the counts of the others of the three issues whose claim to commit overlapped its reads;
// a count of another issue than the three, or one outside its reads, is in no line.
func TestCshapedCommentCounts(t *testing.T) {
	t.Parallel()
	healthz := int64(1797750134000) // 2026-12-20T07:02:14.000Z
	log := strings.Join([]string{
		`time=2026-12-20T07:02:14.090Z level=INFO msg="dispatch: backlink count stored" issue=B generation=1 oldest_mark_at=2026-12-20T07:02:13.780Z claimed_at=2026-12-20T07:02:14.030Z committed_at=2026-12-20T07:02:14.090Z`,
		`time=2026-12-20T07:02:14.110Z level=INFO msg="dispatch: backlink count stored" issue=AAA-1 generation=1 oldest_mark_at=none claimed_at=2026-12-20T07:02:14.100Z committed_at=2026-12-20T07:02:14.110Z`,
		`time=2026-12-20T07:02:14.400Z level=INFO msg="dispatch: backlink count stored" issue=A generation=1 oldest_mark_at=2026-12-20T07:02:14.012Z claimed_at=2026-12-20T07:02:14.300Z committed_at=2026-12-20T07:02:14.400Z`,
		`time=2026-12-20T07:02:14.900Z level=INFO msg="dispatch: backlink count stored" issue=A generation=2 oldest_mark_at=2026-12-20T07:02:14.500Z claimed_at=2026-12-20T07:02:14.800Z committed_at=2026-12-20T07:02:14.900Z`,
		`time=2026-12-20T07:02:15.500Z level=INFO msg="dispatch: backlink count stored" issue=C generation=1 oldest_mark_at=none claimed_at=2026-12-20T07:02:15.200Z committed_at=2026-12-20T07:02:15.500Z`,
	}, "\n") + "\n"
	client := strings.Join([]string{
		fmt.Sprintf("ua-1\tcomment\t5\tA\tnoform\t1\t%d\t%d\t200\t17\t0", healthz+50, healthz+110),
		fmt.Sprintf("ua-2\tcomment\t5\tA\tnoform\t2\t%d\t%d\t200\t17\t0", healthz+52, healthz+120),
	}, "\n") + "\n"
	meta := cshapedStartMeta{Kind: cshapedComment, Pair: 5, Side: "head", Form: "noform", Name: "h-comment-5", HealthzMs: healthz,
		CommentSentMs: map[string]int64{"A": healthz + 10}, CommentWait: map[string]string{"A": "committed"}, CutsFrom: "log", Ended: true}
	three := []string{"A", "B", "C"}
	record, reads, err := cshapedMakeStart(meta, three, strings.NewReader(client), strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	if own := record.CommentCount["A"]; own != (cshapedCount{Issue: "A", By: "mark loop", ClaimedMs: 300, CommittedMs: 400}) || record.CountedBeforeComment["A"] ||
		record.CommentWait["A"] != "committed" || len(record.Counts) != 5 {
		t.Fatalf("own count %+v, counted before %v, wait %v, counts %+v: want A's first count after its comment, 300..400, and the log's 5 counts",
			record.CommentCount, record.CountedBeforeComment, record.CommentWait, record.Counts)
	}
	if c := record.Counts[0]; c != (cshapedCount{Issue: "B", By: "mark loop", ClaimedMs: 30, CommittedMs: 90}) || record.Counts[1].By != "fill" {
		t.Errorf("counts %+v, want B by the mark loop at 30..90 and AAA-1 by the fill", record.Counts)
	}
	got := cshapedCommentCountOf(record, three, "A", "noform", 5, reads)
	if got.SentMs != 10 || got.ReadsFromMs != 50 || got.ReadsToMs != 120 || got.OwnCount == nil || got.OwnCount.ClaimedMs != 300 ||
		got.OwnCount.CommittedMs != 400 || got.Wait != "committed" || len(got.OtherCounts) != 1 || got.OtherCounts[0].Issue != "B" {
		t.Fatalf("instance %+v, want reads 50..120, its own count 300..400 waited for, and B alone of the three beside its reads", got)
	}
	met := got
	met.Pair, met.OwnCount, met.OtherCounts = 7, &cshapedCount{Issue: "A", By: "mark loop", ClaimedMs: 100, CommittedMs: 130}, nil
	none := met
	none.Pair, none.OwnCount, none.Wait = 9, nil, "none-in-2s"
	all := got
	all.Pair, all.Wait = 11, ""
	var out strings.Builder
	cshapedJudgement{CommentCounts: []cshapedCommentCount{got, met, none, all}}.print(&out)
	for _, want := range []string{
		"LIVE-COMMENT-OWN-COUNT comment|A|noform pair=5 sent_ms=10 reads_ms=50..120 own_count_claimed_ms=300 own_count_committed_ms=400 kept_up=committed reads_ended_before_its_claim=true\n",
		"LIVE-COMMENT-OTHER-COUNTS comment|A|noform pair=5 n=1 counts=[B:mark-loop:30..90] (beside the verdict; gates nothing)\n",
		"LIVE-COMMENT-OWN-COUNT comment|A|noform pair=7 sent_ms=10 reads_ms=50..120 own_count_claimed_ms=100 own_count_committed_ms=130 kept_up=committed reads_ended_before_its_claim=false\n",
		"LIVE-COMMENT-OTHER-COUNTS comment|A|noform pair=7 n=0 counts=[] (beside the verdict; gates nothing)\n",
		"LIVE-COMMENT-OWN-COUNT comment|A|noform pair=9 sent_ms=10 reads_ms=50..120 own_count_claimed_ms=none-before-the-stop own_count_committed_ms=none-before-the-stop kept_up=none-in-2s reads_ended_before_its_claim=true\n",
		"LIVE-COMMENT-OWN-COUNT comment|A|noform pair=11 sent_ms=10 reads_ms=50..120 own_count_claimed_ms=300 own_count_committed_ms=400 kept_up=no reads_ended_before_its_claim=true\n",
		"LIVE-COMMENT-COUNTS instances=4 own_count_met_by_reads=1 kept_up=[committed:2 no:1 none-in-2s:1] with_another_of_the_three_beside=2 (the last beside the verdict; gates nothing)\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the record lacks %q:\n%s", want, out.String())
		}
	}
}

// TestCshapedScriptAwaitCount runs the Job script's live_await_count: it ends at once where the log
// names a count of the issue committed after the comment, waits for one the server logs during the
// wait, and ends after 2 s naming none where the issue's only count committed before the comment
// and another issue's after it.
func TestCshapedScriptAwaitCount(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile("cshaped/cshaped-v26.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	var fns []string
	for _, name := range []string{"now_ms", "live_await_count"} {
		start := strings.Index(text, "\n"+name+"() {")
		if start < 0 {
			t.Fatalf("the script defines no %s", name)
		}
		rest := text[start+1:]
		if first := rest[:strings.Index(rest, "\n")]; strings.HasSuffix(first, "}") {
			fns = append(fns, first)
			continue
		}
		fns = append(fns, rest[:strings.Index(rest, "\n}\n")+2])
	}
	sent := "1797750134010" // 2026-12-20T07:02:14.010Z
	line := func(issue, committed string) string {
		return `time=x level=INFO msg="dispatch: backlink count stored" process=p definition=d issue=` + issue +
			` generation=1 oldest_mark_at=none claimed_at=2026-12-20T07:02:14.000Z committed_at=` + committed
	}
	for _, c := range []struct {
		name, log, later, want string
		least, most            time.Duration
	}{
		{"committed", line("A", "2026-12-20T07:02:14.4Z") + "\n", "", "committed", 0, time.Second},
		{"committed during the wait", line("A", "2026-12-20T07:02:14.009Z") + "\n", line("A", "2026-12-20T07:02:15.1Z"), "committed", 300 * time.Millisecond, 1500 * time.Millisecond},
		{"none", line("A", "2026-12-20T07:02:14.010Z") + "\n" + line("B", "2026-12-20T07:02:14.5Z") + "\n", "", "none-in-2s", 2 * time.Second, 3500 * time.Millisecond},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(dir+"/server-h-comment-1.log", []byte(c.log), 0o644); err != nil {
			t.Fatal(err)
		}
		body := strings.ReplaceAll(strings.Join(fns, "\n"), "/work/", dir+"/") + "\n"
		if c.later != "" {
			body += fmt.Sprintf("(sleep 0.3; echo '%s' >> %s/server-h-comment-1.log) &\n", c.later, dir)
		}
		began := time.Now()
		out, err := exec.Command("bash", "-c", body+"live_await_count h-comment-1 A "+sent).Output()
		took := time.Since(began)
		if got := strings.TrimSpace(string(out)); err != nil || got != c.want || took < c.least || took > c.most {
			t.Errorf("%s: %q after %s (%v), want %q after %s to %s", c.name, got, took, err, c.want, c.least, c.most)
		}
	}
}

// TestCshapedJudgeOneCommentPerStart holds the judge over a plan with one comment a start: each
// comment set takes its 16 starts' instances alone, identical sides pass, an instance whose issue was
// counted before its comment gives no pair, and each judged head instance has its two lines.
func TestCshapedJudgeOneCommentPerStart(t *testing.T) {
	t.Parallel()
	plan := cshapedOnePlan(t, 7290, cshapedTestForms, false)
	alike := &cshapedSynth{plan: plan, elapsed: cshapedAlike}
	alike.build()
	j := cshapedJudge(plan, alike.starts, alike.reads)
	judged := 0
	for _, issue := range cshapedTestIssues {
		for _, form := range cshapedTestForms {
			s := cshapedSetOf(t, j, "comment|"+issue+"|"+form)
			dropped := 0
			for _, p := range plan.Comment {
				if p.Issue == issue && p.Form == form && issue == "PRJC-1" && (p.Pair/2)%2 == 0 {
					dropped++
				}
			}
			if s.Planned != 16 || s.Pairs != 16-dropped || !s.Finished {
				t.Errorf("set comment|%s|%s planned %d with %d pairs (finished %t), want 16 with %d", issue, form, s.Planned, s.Pairs, s.Finished, 16-dropped)
			}
			if s.Pairs >= cshapedMinPairs && s.Verdict != cshapedPass {
				t.Errorf("set comment|%s|%s of identical sides: %s", issue, form, s.Verdict)
			}
			judged += s.Pairs
		}
	}
	if len(j.CommentCounts) != judged {
		t.Errorf("%d head instances with their counts, want one per judged pair, %d", len(j.CommentCounts), judged)
	}
}

// cshapedScriptFunc is the shell function name as the script at path defines it.
func cshapedScriptFunc(t *testing.T, path, name string) string {
	t.Helper()
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	start := strings.Index(text, "\n"+name+"() {\n")
	if start < 0 {
		t.Fatalf("%s defines no %s", path, name)
	}
	end := strings.Index(text[start:], "\n}\n")
	return text[start+1 : start+end+3]
}

// cshapedSettleStubs stand in for the servers and the database: each prints what it was asked,
// and kept_settle answers KEPT_STATUS.
const cshapedSettleStubs = `
q() { case $2 in *pg_stat_activity*) echo 0 ;; *) echo 7 ;; esac; }
pg_port() { case $1 in *_b) echo 5433 ;; *) echo 5432 ;; esac; }
say() { :; }
owed() { :; }
table_writes() { :; }
live_read() { :; }
live_record() { :; }
live_meta() { :; }
live_qnull() { :; }
live_start() { LIVE_HEALTHZ=0; echo "start $1 $3"; }
start_server() { echo "start $1 $3"; }
settle_traced() { echo "settle $*"; }
version_read() { echo "version $*"; }
kept_settle() { echo "kept $*"; return "${KEPT_STATUS:-0}"; }
stop_server() { echo "stop $1"; }
fail() { echo "FAILED $*"; exit 1; }
`

// cshapedSettleOrder runs body after the stubs and returns its lines that name a start, a settle,
// the kept count's wait, a stop or a failure, in order.
func cshapedSettleOrder(t *testing.T, body, keptStatus string) []string {
	t.Helper()
	cmd := exec.Command("bash", "-c", cshapedSettleStubs+body)
	cmd.Env = append(os.Environ(), "KEPT_STATUS="+keptStatus)
	out, _ := cmd.Output()
	var lines []string
	for line := range strings.Lines(string(out)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "start ") || strings.HasPrefix(line, "settle ") ||
			strings.HasPrefix(line, "kept ") || strings.HasPrefix(line, "stop ") || strings.HasPrefix(line, "FAILED ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestCshapedScriptWarmupWaitsForASettledKeptCount runs the Job script's live_warmup for each side:
// its server stays up after its settle until the ask kept count of that side's database is settled
// (kept_settle on that database's own Postgres, the bound KEPT_SETTLE_SECONDS), then stops; a wait
// that ends unsettled fails the Job before the stop, so no timed start follows it.
func TestCshapedScriptWarmupWaitsForASettledKeptCount(t *testing.T) {
	t.Parallel()
	fn := cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_slot") + cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_port") +
		cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_warmup")
	vars := "HEAD_PASSES_ENV=()\nALT_HEAD_DB=head_b ALT_BASE_DB=base_a HEAD_BIN=h BASE_BIN=b THREE=A LIVE_FORMS=noform SZ_WARMUP_START=1 LIVE_SEQ=0 KEPT_SETTLE_SECONDS=1800\n"
	for _, c := range []struct{ side, slot, name, db, port string }{
		{"head", "", "h-warmup", "live", "5432"}, {"base", "", "b-warmup", "live_b", "5433"},
		{"head", " b", "h-warmup-b", "head_b", "5433"}, {"base", " b", "b-warmup-a", "base_a", "5432"},
	} {
		run := vars + fn + "live_warmup " + c.side + c.slot + "\n"
		got := cshapedSettleOrder(t, run, "0")
		want := []string{"start " + c.name + " " + c.db, "settle " + c.db,
			"kept " + c.name + " 1800 -h 127.0.0.1 -p " + c.port + " -U postgres -d " + c.db, "stop " + c.name}
		if !slices.Equal(got, want) {
			t.Errorf("%s%s warm-up: %q, want %q", c.side, c.slot, got, want)
		}
		got = cshapedSettleOrder(t, run, "1")
		if len(got) != 4 || !strings.HasPrefix(got[3], "FAILED the ask kept count of "+c.db+" did not settle") {
			t.Errorf("%s%s warm-up with an unsettled count: %q, want the Job failed before the stop", c.side, c.slot, got)
		}
	}
}

// TestCshapedScriptWarmupReadsVersionsOnceEachSide runs the Job script's live_warmup for each side
// and slot: every warm-up reads the block-index loop's version of every document (version_read)
// exactly once, on its own database, after its settle and before the kept count's wait, so both
// sides' timed starts begin after the same read.
func TestCshapedScriptWarmupReadsVersionsOnceEachSide(t *testing.T) {
	t.Parallel()
	fn := cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_slot") + cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_port") +
		cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_warmup")
	vars := "HEAD_PASSES_ENV=()\nALT_HEAD_DB=head_b ALT_BASE_DB=base_a HEAD_BIN=h BASE_BIN=b THREE=A LIVE_FORMS=noform SZ_WARMUP_START=1 LIVE_SEQ=0 KEPT_SETTLE_SECONDS=1800\n"
	for _, c := range []struct{ side, slot, name, db, port string }{
		{"head", "", "h-warmup", "live", "5432"}, {"base", "", "b-warmup", "live_b", "5433"},
		{"head", " b", "h-warmup-b", "head_b", "5433"}, {"base", " b", "b-warmup-a", "base_a", "5432"},
	} {
		out, err := exec.Command("bash", "-c", cshapedSettleStubs+vars+fn+"live_warmup "+c.side+c.slot+"\n").Output()
		if err != nil {
			t.Fatalf("%s%s warm-up: %v: %s", c.side, c.slot, err, out)
		}
		var got []string
		for line := range strings.Lines(string(out)) {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "settle ") || strings.HasPrefix(line, "version ") || strings.HasPrefix(line, "kept ") {
				got = append(got, line)
			}
		}
		want := []string{"settle " + c.db, "version " + c.name + " " + c.db, "kept " + c.name + " 1800 -h 127.0.0.1 -p " + c.port + " -U postgres -d " + c.db}
		if !slices.Equal(got, want) {
			t.Errorf("%s%s warm-up: %q, want %q", c.side, c.slot, got, want)
		}
	}
}

// TestCshapedPieceBootSettleWaitsForASettledKeptCount runs copy-templates-h6.sh's boot_settle: the
// record's first start of the base on copy and of the head on copy_head stays up after its settle
// until the ask kept count is settled, so every clone of either starts on a settled count; a wait
// that ends unsettled fails the Job before the stop.
func TestCshapedPieceBootSettleWaitsForASettledKeptCount(t *testing.T) {
	t.Parallel()
	fn := cshapedScriptFunc(t, "cshaped/copy-templates-h6.sh", "boot_settle")
	for _, c := range []struct{ name, db, fill, settle string }{{"settle-base", "copy", "", "settle copy"}, {"settle-head", "copy_head", " fill", "settle copy_head fill"}} {
		run := fn + "boot_settle " + c.name + " bin " + c.db + " 8801 7" + c.fill + "\n"
		got := cshapedSettleOrder(t, run, "0")
		want := []string{"start " + c.name + " " + c.db, c.settle, "kept " + c.name + " 1800 -h 127.0.0.1 -U postgres -d " + c.db, "stop " + c.name}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", c.name, got, want)
		}
		got = cshapedSettleOrder(t, run, "2")
		if len(got) != 4 || !strings.HasPrefix(got[3], "FAILED the ask kept count of "+c.db+" did not settle") {
			t.Errorf("%s with a failed reading: %q, want the Job failed before the stop", c.name, got)
		}
	}
}

// TestCshapedPieceDryCopyAnalyzedBeforeItsGate runs copy-templates-h6.sh's build_copy_templates: a
// dry run analyzes its restored copy before the copy's gate and fails the Job where it cannot, and a
// run over a pinned copy gates the copy as restored.
func TestCshapedPieceDryCopyAnalyzedBeforeItsGate(t *testing.T) {
	t.Parallel()
	fn := cshapedScriptFunc(t, "cshaped/copy-templates-h6.sh", "build_copy_templates")
	const stubs = `
say() { :; }
main_change() { :; }
newest_migration() { echo 7; }
restore_copy() { echo "restore $1"; }
q() { case $2 in 'select max(version)'*) echo 3 ;; *) echo "q $1 $2" >&2; [ -z "${Q_FAILS:-}" ] ;; esac; }
copy_gate() { echo "gate $1"; }
boot_settle() { echo "boot $1"; exit 0; }
fail() { echo "FAILED $*"; exit 1; }
BASE_NEWEST=7 DUMP_SCHEMA=3
`
	for _, c := range []struct {
		dry, fails string
		want       []string
	}{
		{"1", "", []string{"restore copy", "q copy analyze", "gate copy", "boot settle-base"}},
		{"1", "1", []string{"restore copy", "q copy analyze", "FAILED analyze the dry run's restored copy"}},
		{"0", "", []string{"restore copy", "gate copy", "boot settle-base"}},
	} {
		cmd := exec.Command("bash", "-c", stubs+"DRY_RUN="+c.dry+"\n"+fn+"build_copy_templates\n")
		cmd.Env = append(os.Environ(), "Q_FAILS="+c.fails)
		out, _ := cmd.CombinedOutput()
		var got []string
		for line := range strings.Lines(string(out)) {
			got = append(got, strings.TrimSpace(line))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("DRY_RUN=%s Q_FAILS=%q: %q, want %q", c.dry, c.fails, got, c.want)
		}
	}
}

// TestCshapedPieceSettleReadsUnversionedAndDrainsAtItsStartAndEnd runs copy-templates-h6.sh's
// settle_traced: it reads the block index owed to documents with no version (corpus.sh's
// owed_unversioned) and the drain tables (corpus.sh's drains) before its first read of what the
// database owes, and both again, the first against the count at its start, before it says the
// database settled.
func TestCshapedPieceSettleReadsUnversionedAndDrainsAtItsStartAndEnd(t *testing.T) {
	t.Parallel()
	fn := strings.ReplaceAll(cshapedScriptFunc(t, "cshaped/copy-templates-h6.sh", "settle_traced"), "/work/", t.TempDir()+"/")
	const stubs = `
say() { echo "$*"; }
owed() { echo owed; }
owed_zero() { :; }
sleep() { :; }
owed_unversioned() { echo "unversioned $*"; OWED_UNVERSIONED=5; }
drains() { echo "drains $*"; }
fail() { echo "FAILED $*"; exit 1; }
`
	out, err := exec.Command("bash", "-c", stubs+fn+"settle_traced copy\n").Output()
	if err != nil {
		t.Fatalf("settle_traced: %v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	want := []string{"unversioned copy start", "drains settle-start copy", "unversioned copy end 5", "drains settle-end copy"}
	if len(lines) != 5 || !slices.Equal(lines[:4], want) || !strings.HasPrefix(lines[4], "SETTLED copy ") {
		t.Errorf("settle_traced said %q, want %q, then SETTLED", lines, want)
	}
}

// cshapedCorpusOwed is corpus.sh's owed and the functions and tables it and drains read, for a run
// with q stubbed.
func cshapedCorpusOwed(t *testing.T) string {
	t.Helper()
	const path = "frozen/inputs/freeze/shaped/jobs/corpus.sh"
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	start := strings.Index(text, "\nDRAIN_TABLES=(")
	end := strings.Index(text[max(start, 0):], "\n)\n")
	if start < 0 || end < 0 {
		t.Fatalf("%s declares no DRAIN_TABLES and UNWAITED", path)
	}
	fns := text[start+1 : start+end+3]
	for _, name := range []string{"window_owed", "block_index_version", "block_index_owed", "rows_of", "one_source_owed", "owed", "owed_zero", "drains"} {
		if name == "owed_zero" {
			line := text[strings.Index(text, "\nowed_zero() {")+1:]
			fns += line[:strings.Index(line, "\n")+1]
			continue
		}
		fns += cshapedScriptFunc(t, path, name)
	}
	return fns
}

// TestCshapedPieceOwedWaitsForTheOneSourceDrains runs corpus.sh's owed, owed_zero and drains with q
// stubbed: owed counts the one source rule's two queues and its seed's unread kinds where the
// database holds their tables and answers absent where it holds none; owed_zero takes 0 or absent
// there and nothing else; drains names each drain table's rows, or its absence, and whether a settle
// waits on it, with the reason where none does; and owed fails where it cannot read which tables
// the database holds.
func TestCshapedPieceOwedWaitsForTheOneSourceDrains(t *testing.T) {
	t.Parallel()
	fns := cshapedCorpusOwed(t)
	const stubs = `
say() { echo "$*"; }
q() {
  case $2 in
    *unnest*)
      [ -z "${Q_FAILS:-}" ] || return 1
      local t out=''
      for t in refs_one_source_owed refs_one_source_seed_cursor refs_one_source_seed_owed; do [[ " $PRESENT " != *" $t "* ]] || out+="${out:+ }$t"; done
      echo "$out" ;;
    *to_regclass*) local t=${2#*public.}; t=${t%%\'*}; [[ " $PRESENT " != *" $t "* ]] || echo "$t" ;;
    "select count(*) from public.refs_one_source_seed_cursor where done_at is null") echo 1 ;;
    "select count(*) from public.refs_one_source_owed") echo 3 ;;
    "select count(*) from public.refs_one_source_seed_owed") echo 2 ;;
    "select count(*) from public."*) echo 4 ;;
    *) echo "SQL $2" ;;
  esac
}
`
	run := func(present, fails, body string) string {
		cmd := exec.Command("bash", "-c", stubs+fns+body)
		cmd.Env = append(os.Environ(), "PRESENT="+present, "Q_FAILS="+fails)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s with PRESENT=%q: %v: %s", body, present, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	const all = "refs_one_source_owed refs_one_source_seed_cursor refs_one_source_seed_owed delivery_owed_envelopes merge_window_base_moves_owed"
	sum := "(select count(*) from public.refs_one_source_owed) + (select count(*) from public.refs_one_source_seed_cursor where done_at is null) + (select count(*) from public.refs_one_source_seed_owed)"
	if got := run(all, "", "owed db\n"); !strings.HasSuffix(got, "|| ' one_source=' || ("+sum+")") {
		t.Errorf("owed over a database with the one source tables sent %q, want its one_source term %q", got, sum)
	}
	if got := run("delivery_owed_envelopes", "", "owed db\n"); !strings.HasSuffix(got, "|| ' one_source=' || ('absent')") {
		t.Errorf("owed over a database without the one source tables sent %q, want one_source absent", got)
	}
	if got := run(all, "1", "owed db && echo read || echo failed\n"); got != "failed" {
		t.Errorf("owed where q cannot read the tables said %q, want it failed", got)
	}
	const settled = "grammar=0 forms=0 block_grammar=0 excerpts=0 search_queue=0 search_fill=0 priority_fill=0 document_index=0 windows=0"
	for _, c := range []struct {
		line, want string
	}{
		{settled + " one_source=0", "zero"},
		{settled + " one_source=absent", "zero"},
		{settled + " one_source=1", "owes"},
		{settled + " one_source=10", "owes"},
		{settled, "owes"},
		{strings.Replace(settled, "forms=0", "forms=2", 1) + " one_source=0", "owes"},
	} {
		if got := run("", "", "owed_zero '"+c.line+"' && echo zero || echo owes\n"); got != c.want {
			t.Errorf("owed_zero %q said %s, want %s", c.line, got, c.want)
		}
	}
	unwaitedEnvelopes := "not waited on: its drain, the delivery reconcile, idles without a GitHub App key"
	unwaitedMoves := "not waited on: its drain, the merge window reconcile, starts only with DISPATCH_MERGE_WINDOW_REPOS"
	got := strings.Split(run("refs_one_source_owed refs_one_source_seed_cursor refs_one_source_seed_owed delivery_owed_envelopes", "", "drains settle-start db\n"), "\n")
	want := []string{
		"DRAIN settle-start db refs_one_source_owed=3 waited on",
		"DRAIN settle-start db refs_one_source_seed_owed=2 seed_kinds_unread=1 waited on",
		"DRAIN settle-start db delivery_owed_envelopes=4 " + unwaitedEnvelopes,
		"DRAIN settle-start db merge_window_base_moves_owed absent",
	}
	if len(got) != len(want) {
		t.Fatalf("drains said %q, want %d lines", got, len(want))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("drains line %d %q, want it to start %q", i, got[i], want[i])
		}
	}
	if got := run("merge_window_base_moves_owed", "", "drains after-runs db_b\n"); !strings.Contains(got, "merge_window_base_moves_owed=") || !strings.Contains(got, unwaitedMoves) ||
		strings.Count(got, " absent") != 3 {
		t.Errorf("drains over a database with one unwaited table said %q, want three absent and that table with its reason", got)
	}
}

// TestCshapedScriptSweepVerdictReadsCut runs the Job script's sweep_line and sweep_verdict over the
// sweep's end line: a sweep that compared every counted issue within 24 hours passes only where its
// statement bound cut none (cut=0); cut=1 fails the verdict with the count, since an issue whose
// comparison was cut was not compared; a line that names no cut is refused, and no line fails.
func TestCshapedScriptSweepVerdictReadsCut(t *testing.T) {
	t.Parallel()
	fn := cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "sweep_line") + cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "sweep_verdict")
	const ended = `time=2026-12-24T00:00:00.000Z level=INFO msg="dispatch: backlink count sweep ended" process=p definition=d length=1m9s issues=26130 parts=41000 marked=0`
	for _, c := range []struct {
		name, line, within, want string
	}{
		{"cut=0", ended + " cut=0", "t", "VERDICT sweep compared=26130 cut=0 counted=26130 within=24h pass"},
		{"cut=1", ended + " cut=1", "t", "VERDICT sweep compared=26130 cut=1 counted=26130 within=24h FAIL (the statement bound cut the comparison of 1 issues, so they were not compared)"},
		{"late", ended + " cut=0", "f", "VERDICT sweep compared=26130 cut=0 counted=26130 within=24h FAIL"},
		{"short", strings.Replace(ended, "issues=26130", "issues=100", 1) + " cut=0", "t", "VERDICT sweep compared=100 cut=0 counted=26130 within=24h FAIL"},
		{"no line", "", "t", "VERDICT sweep compared=none cut=none counted=26130 within=24h FAIL"},
		{"no cut", ended, "t", "FAILED the sweep's end line names no cut (the issues whose comparison its statement bound cut), which the tested head logs: " + ended},
	} {
		cmd := exec.Command("bash", "-c", `say() { echo "$*"; }
fail() { echo "FAILED $*"; exit 1; }
`+fn+`SWEEP_COUNTED=26130
sweep_line "$LINE"
sweep_verdict "$WITHIN"`)
		cmd.Env = append(os.Environ(), "LINE="+c.line, "WITHIN="+c.within)
		out, _ := cmd.Output()
		if got := strings.TrimSpace(string(out)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// TestCshapedKeptSettleKeysTheWorkersRow holds the wait's reading to the kept count worker's key
// (refs/kept_counts_worker.go at b57518e8): an ask's row is target_kind 'ask' and its id as text.
func TestCshapedKeptSettleKeysTheWorkersRow(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("bash", "-c", "source cshaped/kept-settle.sh && declare -F kept_settle > /dev/null && printf '%s' \"$KEPT_SETTLE_SQL\"").Output()
	if err != nil {
		t.Fatalf("source kept-settle.sh: %v", err)
	}
	for _, want := range []string{"c.target_kind = 'ask' and c.target_id = a.id::text", "s.missing = 0 and s.marks = 0 and s.pending = 0", "'kept=absent settled=t'"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the wait's SQL holds no %q", want)
		}
	}
}
