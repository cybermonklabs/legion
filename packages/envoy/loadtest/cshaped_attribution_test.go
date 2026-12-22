package main

import (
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

var cshapedTestDBs = cshapedAttribDBs{P1Head: "live", P1Base: "base_a", P2Head: "head_b", P2Base: "live_b"}

const cshapedTestStatement = "select count(*) from comments where issue_key = $1"

func cshapedTestDBNames() map[string]bool {
	return map[string]bool{"live": true, "base_a": true, "head_b": true, "live_b": true}
}

func cshapedAttribTestPlan(t *testing.T, seed uint64, blocks int) cshapedPlan {
	t.Helper()
	plan, err := cshapedMakePlan(seed, "rerun", cshapedTestIssues, cshapedTestForms, []string{cshapedMinute}, false, nil, cshapedCommentAll)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.attribute(blocks); err != nil {
		t.Fatal(err)
	}
	return plan
}

func cshapedTestList(t *testing.T, texts ...string) cshapedStatementList {
	t.Helper()
	list, err := cshapedReadStatementList(strings.NewReader(strings.Join(texts, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// cshapedAttribRow is one read the synthetic attribution Job makes.
type cshapedAttribRow struct {
	set, assignment, side, instance string
	pair, minute                    int
}

// cshapedAttribSynth makes an attribution Job's read records and Postgres log over its plan: each
// minute's reads 100 ms apart, each read 50 ms long with one logged step of the list's statement
// whose duration is the read's judged time, ending 40 ms after the read's start.
type cshapedAttribSynth struct {
	plan   cshapedPlan
	judged func(cshapedAttribRow) int
	// change edits a read's record; false leaves the read out of the records.
	change func(cshapedAttribRow, *cshapedRead) bool
}

func (s cshapedAttribSynth) judge(t *testing.T) cshapedAttribution {
	t.Helper()
	a, err := s.run(t)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (s cshapedAttribSynth) run(t *testing.T) (cshapedAttribution, error) {
	t.Helper()
	t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	var reads []cshapedRead
	var log strings.Builder
	for _, round := range s.plan.Minute {
		minuteAt := t0.Add(time.Duration(round.Pair*s.plan.Sizes.MinuteReads+round.Minute) * time.Minute)
		for i, hp := range round.Reads {
			order := []string{"head", "base"}
			if !hp.HeadFirst {
				order = []string{"base", "head"}
			}
			for k, side := range order {
				db, instance, err := cshapedTestDBs.of(round.Assignment, side)
				if err != nil {
					t.Fatal(err)
				}
				row := cshapedAttribRow{set: hp.Issue + "|" + hp.Form, assignment: round.Assignment, side: side, instance: instance, pair: round.Pair, minute: round.Minute}
				us := s.judged(row)
				if us <= 1000 || us >= 39000 {
					t.Fatalf("%+v: judged %d µs, outside the synthetic read", row, us)
				}
				start := minuteAt.Add(time.Duration(2*i+k) * 100 * time.Millisecond)
				end := start.Add(40 * time.Millisecond)
				fmt.Fprintf(&log, "%s UTC [%d] %s 00000 LOG:  duration: %d.%03d ms  execute <unnamed>: %s\n", end.Format("2006-01-02 15:04:05.000"), 100+k, db, us/1000, us%1000, cshapedTestStatement)
				fmt.Fprintf(&log, "%s UTC [%d] %s 00000 DETAIL:  Parameters: $1 = '%s'\n", end.Format("2006-01-02 15:04:05.000"), 100+k, db, hp.Issue)
				r := cshapedRead{Side: side, Kind: cshapedMinute, Pair: round.Pair, Issue: hp.Issue, Form: hp.Form, StartKind: cshapedMinute, StartPair: round.Pair,
					UA: fmt.Sprintf("cs26-%s-minute-%d-%s-%s-%d", side[:1], round.Pair, hp.Issue, hp.Form, round.Minute), Status: 200, Logged: true,
					ElapsedMs: 50, RequestStartedAt: start.Format(time.RFC3339Nano), CurlUs: 51234}
				if s.change != nil && !s.change(row, &r) {
					continue
				}
				reads = append(reads, r)
			}
		}
	}
	list := cshapedTestList(t, cshapedTestStatement)
	var steps cshapedStatementLog
	if err := steps.read(strings.NewReader(log.String()), "pg.log", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	return cshapedAttribute(s.plan, reads, steps, list, cshapedTestDBs)
}

func cshapedAttribSetOf(t *testing.T, a cshapedAttribution, key string) cshapedAttribSet {
	t.Helper()
	for _, s := range a.Sets {
		if s.key() == key {
			return s
		}
	}
	t.Fatalf("no set %s", key)
	return cshapedAttribSet{}
}

const cshapedTestFailing = cshapedAttribFailingIssue + "|" + cshapedAttribFailingForm

// TestCshapedAttributionSignedRank holds the offset tests' Wilcoxon signed-rank p to hand-checked
// cases: exact and two-sided, zeros left out, tied magnitudes at their mean rank.
func TestCshapedAttributionSignedRank(t *testing.T) {
	t.Parallel()
	two := func(values ...float64) (float64, int) {
		lower, upper, n := cshapedSignedRankTails(values)
		return min(1, 2*min(lower, upper)), n
	}
	for _, c := range []struct {
		name    string
		values  []float64
		p       float64
		nonzero int
	}{
		// Five positive values: one sign assignment of 32 reaches W+ = 15.
		{"five above", []float64{1, 2, 3, 4, 5}, 2.0 / 32, 5},
		{"six above", []float64{1, 2, 3, 4, 5, 6}, 2.0 / 64, 6},
		{"six below", []float64{-1, -2, -3, -4, -5, -6}, 2.0 / 64, 6},
		// The zeros leave the six values of the case above.
		{"zeros", []float64{0, 0, 1, 2, 3, 4, 5, 6}, 2.0 / 64, 6},
		// Three tied magnitudes at mean rank 2 (doubled ranks 4 4 4 8 10 12); W- = 4 is reached by
		// the empty set and each single 4: 4 of 64, two-sided 8/64. Ordinal ranks 1, 2 or 3 for the
		// -1 give 4/64, 6/64 or 10/64.
		{"ties", []float64{-1, 1, 1, 2, 3, 4}, 8.0 / 64, 6},
		{"no value but zero", []float64{0, 0}, 1, 0},
		{"pooled fractions", []float64{0.25, 0.5, 0.75, 1, 1.25, 1.5}, 2.0 / 64, 6},
	} {
		if p, n := two(c.values...); math.Abs(p-c.p) > 1e-12 || n != c.nonzero {
			t.Errorf("%s %v: p = %g over %d nonzero, want %g over %d", c.name, c.values, p, n, c.p, c.nonzero)
		}
	}
	if _, upper, _ := cshapedSignedRankTails([]float64{-1, 1, 1, 2, 3, 4}); math.Abs(upper-4.0/64) > 1e-12 {
		t.Errorf("ties: the upper tail is %g, want 4/64", upper)
	}
	r := rand.New(rand.NewPCG(5, 6))
	for range 200 {
		diffs := make([]int, 1+r.IntN(12))
		values := make([]float64, len(diffs))
		for i := range diffs {
			diffs[i] = r.IntN(9) - 4
			values[i] = float64(diffs[i])
		}
		_, upper, _ := cshapedSignedRankTails(values)
		if want := cshapedBruteSignedRank(diffs); math.Abs(upper-want) > 1e-12 {
			t.Fatalf("%v: upper tail %g, every sign assignment gives %g", diffs, upper, want)
		}
	}
	a := cshapedAttribTestOf([]float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14})
	if a.Result || a.Found {
		t.Errorf("14 blocks: result %t found %t, want no result", a.Result, a.Found)
	}
	a = cshapedAttribTestOf([]float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})
	if !a.Result || !a.Found || math.Abs(a.P-2.0/32768) > 1e-15 {
		t.Errorf("15 blocks above: result %t found %t p %g, want a result found at 2/32768", a.Result, a.Found, a.P)
	}
	// Fifteen ranks, those of the negative values summing to 20 or 21: 353 or 419 of the 32768 sign
	// assignments reach that W-, so p is 706/32768 (0.0215, an offset) or 838/32768 (0.0256, none).
	for _, c := range []struct {
		negative []int
		p        float64
		found    bool
	}{{[]int{5, 15}, 706.0 / 32768, true}, {[]int{6, 15}, 838.0 / 32768, false}} {
		values := make([]float64, 15)
		for i := range values {
			values[i] = float64(i + 1)
			if slices.Contains(c.negative, i+1) {
				values[i] = -values[i]
			}
		}
		if a = cshapedAttribTestOf(values); !a.Result || a.Found != c.found || math.Abs(a.P-c.p) > 1e-15 {
			t.Errorf("15 blocks, ranks %v below: found %t at p %g, want %t at %g (p <= 0.025)", c.negative, a.Found, a.P, c.found, c.p)
		}
	}
}

// TestCshapedAttributionHodgesLehmann holds the head's cost to the Hodges-Lehmann estimate of the
// c_k, its exact 95% interval from the signed-rank test, and the one-sided p for a cost above 0.
func TestCshapedAttributionHodgesLehmann(t *testing.T) {
	t.Parallel()
	if hl := cshapedHodgesLehmann([]int{0, 0, 10}); hl != 2.5 {
		t.Errorf("estimate of 0 0 10: %g, want 2.5 (the Walsh averages' median, not the median 0 or the mean)", hl)
	}
	// n = 8: P(T+ <= 3) = 5/256 < 0.025 <= P(T+ <= 4) = 7/256, so the interval runs from the 4th
	// smallest of the 36 Walsh averages to the 4th largest. Powers of two make every average distinct:
	// 4th smallest (1+4)/2, 4th largest (16+128)/2.
	if lo, hi := cshapedSignedRankInterval([]int{1, 2, 4, 8, 16, 32, 64, 128}, 0.95); lo != 2.5 || hi != 72 {
		t.Errorf("interval of 1, 2, 4 ... 128: [%g, %g], want [2.5, 72]", lo, hi)
	}
	// n = 15: the 26th smallest and the 26th largest of 120.
	fifteen := []int{-7, 1, 3, 4, 6, 9, 12, 15, 20, 26, 33, 41, 50, 60, 71}
	var walsh []float64
	for i := range fifteen {
		for j := i; j < len(fifteen); j++ {
			walsh = append(walsh, float64(fifteen[i]+fifteen[j])/2)
		}
	}
	slices.Sort(walsh)
	if lo, hi := cshapedSignedRankInterval(fifteen, 0.95); lo != walsh[25] || hi != walsh[120-26] {
		t.Errorf("15 values: [%g, %g], want the 26th smallest and largest Walsh averages [%g, %g]", lo, hi, walsh[25], walsh[94])
	}
	// Too few values for 95%: the interval is every average.
	if lo, hi := cshapedSignedRankInterval([]int{3, 9, 4}, 0.95); lo != 3 || hi != 9 {
		t.Errorf("three values: [%g, %g], want [3, 9]", lo, hi)
	}
	if _, upper, n := cshapedSignedRankTails([]float64{-1, 1, 1, 2, 3, 4}); math.Abs(upper-4.0/64) > 1e-12 || n != 6 {
		t.Errorf("one-sided p for a cost above 0 of -1 1 1 2 3 4: %g over %d, want 4/64 over 6", upper, n)
	}
}

// TestCshapedAttributionCancels plants an offset (P1 slower than P2 by O) and a cost (the head
// slower than the base by C) in every read's judged time, logged as Postgres logs a step, and holds
// every block's o_k to O and c_k to C: d_BB = O, d_H1 = C + O, d_H2 = C - O.
func TestCshapedAttributionCancels(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 15)
	for _, c := range []struct{ offset, cost int }{{700, 1300}, {0, 1300}, {-450, 0}} {
		synth := cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int {
			// Blocks alternate between two levels, so neither half of an instance's base reads is
			// slower and the noise test finds nothing.
			us := 25000 + 300*(r.pair/3%2) + 100*r.minute
			if r.instance == "P1" {
				us += c.offset
			}
			if r.side == "head" && r.assignment != cshapedAssignBB {
				us += c.cost
			}
			return us
		}}
		a := synth.judge(t)
		for _, s := range a.Sets {
			if s.Whole != 15 {
				t.Fatalf("offset %d cost %d: %s has %d whole blocks, want 15", c.offset, c.cost, s.key(), s.Whole)
			}
			for _, b := range s.Blocks {
				if b.DBB != c.offset || b.DH1 != c.cost+c.offset || b.DH2 != c.cost-c.offset || b.O != c.offset || b.C != c.cost {
					t.Fatalf("offset %d cost %d: %s block %d: d_bb %d d_h1 %d d_h2 %d o %d c %d", c.offset, c.cost, s.key(), b.Block, b.DBB, b.DH1, b.DH2, b.O, b.C)
				}
			}
		}
		if len(a.Pooled) != 15 || math.Abs(a.Pooled[0].O-float64(c.offset)) > 1e-9 {
			t.Errorf("offset %d: pooled %v", c.offset, a.Pooled)
		}
		if found := c.offset != 0; a.FailingTest.Found != found || a.PooledTest.Found != found || a.OffsetMeasured != found {
			t.Errorf("offset %d: failing found %t (p %g), pooled found %t, measured %t, want %t", c.offset, a.FailingTest.Found, a.FailingTest.P, a.PooledTest.Found, a.OffsetMeasured, found)
		}
		if a.Cost.HL != float64(c.cost) || a.Cost.Low != float64(c.cost) || a.Cost.High != float64(c.cost) || !a.Cost.Result {
			t.Errorf("cost %d: hl %g in [%g, %g] (result %t)", c.cost, a.Cost.HL, a.Cost.Low, a.Cost.High, a.Cost.Result)
		}
		if p := 1.0 / 32768; c.cost > 0 && math.Abs(a.Cost.POneSided-p) > 1e-15 || c.cost == 0 && a.Cost.POneSided != 1 {
			t.Errorf("cost %d: one-sided p %g", c.cost, a.Cost.POneSided)
		}
		if len(a.Rerun) != 0 || !a.ScheduleEnded {
			t.Errorf("offset %d cost %d: rerun %v, schedule ended %t", c.offset, c.cost, a.Rerun, a.ScheduleEnded)
		}
	}
}

// TestCshapedAttributionPairP90 holds each instance's statistic in a pair to the nearest-rank p90 of
// its 10 reads, the 9th smallest: one slow read of H1's head leaves d where it was, two move it.
func TestCshapedAttributionPairP90(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 15)
	for _, c := range []struct {
		slow  []int
		first int
		d     int
	}{{nil, 25800, 0}, {[]int{9}, 25800, 0}, {[]int{8, 9}, 30800, 5000}} {
		a := cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int {
			us := 25000 + 100*r.minute
			if r.assignment == cshapedAssignH1 && r.side == "head" && slices.Contains(c.slow, r.minute) {
				us += 5000
			}
			return us
		}}.judge(t)
		for _, p := range cshapedAttribSetOf(t, a, cshapedTestFailing).Pairs {
			first, d := 25800, 0
			if p.Assignment == cshapedAssignH1 {
				first, d = c.first, c.d
			}
			if p.FirstP90 != first || p.SecondP90 != 25800 || p.D != d {
				t.Fatalf("slow minutes %v: pair %d (%s) p90s %d and %d, d %d, want %d, 25800 and %d", c.slow, p.Pair, p.Assignment, p.FirstP90, p.SecondP90, p.D, first, d)
			}
		}
	}
}

// TestCshapedAttributionPooledWeights holds the pooled offset per block to the weighted mean of the
// six sets' o_k, each set's weight 1/σ² with the σ the rule fixed from the record Job pr95z, and an
// offset that the pooled test finds, though the failing set's finds none, to a measured one.
func TestCshapedAttributionPooledWeights(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 15)
	sigma := map[string]float64{"PRJA-1|noform": 1.491, "PRJA-1|stored_or_live": 1.975, "PRJB-1|noform": 1.029,
		"PRJB-1|stored_or_live": 1.369, "PRJC-1|noform": 0.697, "PRJC-1|stored_or_live": 1.058}
	offset := map[string]int{"PRJA-1|noform": 300, "PRJA-1|stored_or_live": -600, "PRJB-1|noform": 900,
		"PRJB-1|stored_or_live": 1200, "PRJC-1|noform": 0, "PRJC-1|stored_or_live": 2400}
	a := cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int {
		us := 25000 + 300*(r.pair/3%2) + 100*r.minute
		if r.instance == "P1" {
			us += offset[r.set]
		}
		return us
	}}.judge(t)
	var sum, weights float64
	for set, s := range sigma {
		sum += float64(offset[set]) / (s * s)
		weights += 1 / (s * s)
	}
	if len(a.Pooled) != 15 {
		t.Fatalf("%d pooled blocks, want 15", len(a.Pooled))
	}
	for _, p := range a.Pooled {
		if math.Abs(p.O-sum/weights) > 1e-9 {
			t.Fatalf("block %d: pooled o %g µs, want the 1/σ² weighted mean %g", p.Block, p.O, sum/weights)
		}
	}
	if a.FailingTest.Found || !a.PooledTest.Found || !a.OffsetMeasured {
		t.Errorf("failing set found %t (p %g), pooled found %t (p %g), measured %t: want the pooled test's offset measured",
			a.FailingTest.Found, a.FailingTest.P, a.PooledTest.Found, a.PooledTest.P, a.OffsetMeasured)
	}
}

// TestCshapedAttributionCostEstimate holds the head's cost to the Hodges-Lehmann estimate of the
// failing set's c_k, not their median or mean: ten blocks cost 1000 µs and five 4000 µs, so of the
// 120 Walsh averages 55 are 1000, 50 are 2500 and 15 are 4000; the estimate is 2500, the 95%
// interval the 26th smallest to the 26th largest, [1000, 2500], and the one-sided p 1/32768.
func TestCshapedAttributionCostEstimate(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 15)
	a := cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int {
		us := 25000 + 300*(r.pair/3%2) + 100*r.minute
		if r.side == "head" && r.assignment != cshapedAssignBB {
			us += 1000 + 3000*(r.pair/3/10)
		}
		return us
	}}.judge(t)
	if c := a.Cost; !c.Result || c.Blocks != 15 || c.HL != 2500 || c.Low != 1000 || c.High != 2500 || math.Abs(c.POneSided-1.0/32768) > 1e-15 {
		t.Errorf("cost %+v, want 15 blocks, estimate 2500 µs in [1000, 2500], one-sided p 1/32768", c)
	}
}

// TestCshapedAttributionBlocks holds the dropping of blocks to readings 1 and 4: a pair loses its
// set's block where an instance holds fewer than 10 reads answering 200 with an access line (a read
// answering 200 with none counts as lost); each set drops its own blocks; the failing set needs 15
// whole blocks of its own, and the pooled test 15 whole in all six or it gives no result and the
// failing set's test alone decides. And the tolerance to readings 2 and 3: over every base read of
// the failing set, dropped blocks too, with the nearest-rank median.
func TestCshapedAttributionBlocks(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 18)
	pairOf := func(block int, assignment string) int {
		for p := 3 * block; p < 3*block+3; p++ {
			if plan.Minute[p*plan.Sizes.MinuteReads].Assignment == assignment {
				return p
			}
		}
		t.Fatalf("block %d holds no %s", block, assignment)
		return -1
	}
	type loss struct {
		set, assignment, side string
		block                 int
		how                   string
	}
	run := func(losses []loss) cshapedAttribution {
		return cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int {
			if r.set != cshapedTestFailing {
				return 25000 + 100*r.minute + 200*r.pair%7
			}
			p1Base := (r.assignment == cshapedAssignBB && r.side == "head") || (r.assignment == cshapedAssignH2 && r.side == "base")
			p2Base := r.side == "base" && r.assignment != cshapedAssignH2
			switch {
			case p1Base && r.pair/3 == 0:
				return 36000
			case p1Base && r.minute == 9:
				return 30700
			case p2Base && r.minute >= 5:
				return 30200
			}
			return 30000
		}, change: func(row cshapedAttribRow, rec *cshapedRead) bool {
			for _, l := range losses {
				if row.set == l.set && row.pair == pairOf(l.block, l.assignment) && row.side == l.side && row.minute == 3 {
					switch l.how {
					case "status":
						rec.Status = 500
					case "no access line":
						rec.Logged = false
					case "missing":
						return false
					}
				}
			}
			return true
		}}.judge(t)
	}
	four := []loss{
		{cshapedTestFailing, cshapedAssignH1, "head", 0, "status"},
		{cshapedTestFailing, cshapedAssignBB, "base", 1, "no access line"},
		{cshapedTestFailing, cshapedAssignH2, "base", 2, "missing"},
		{cshapedTestFailing, cshapedAssignBB, "head", 3, "status"},
	}
	a := run(four)
	failing := cshapedAttribSetOf(t, a, cshapedTestFailing)
	if failing.Whole != 14 || a.FailingTest.Result || a.Cost.Result || a.OffsetMeasured || len(a.Rerun) != 1 || !strings.Contains(a.Rerun[0], "fewer than 15") {
		t.Errorf("four failing blocks lost: %d whole, result %t, cost result %t, measured %t, rerun %v", failing.Whole, a.FailingTest.Result, a.Cost.Result, a.OffsetMeasured, a.Rerun)
	}
	for k, l := range four {
		b := failing.Blocks[k]
		pair := pairOf(l.block, l.assignment)
		if b.Dropped == "" || !strings.Contains(b.Dropped, fmt.Sprintf("pair %d (%s) lost", pair, l.assignment)) || !strings.Contains(b.Dropped, "holds 9") {
			t.Errorf("block %d (%s %s read %s): dropped %q", k, l.assignment, l.side, l.how, b.Dropped)
		}
	}
	if a.PooledTest.Blocks != 14 || a.PooledTest.Result {
		t.Errorf("four failing blocks lost: pooled over %d blocks, result %t, want 14 and none", a.PooledTest.Blocks, a.PooledTest.Result)
	}
	if other := cshapedAttribSetOf(t, a, "PRJA-1|stored_or_live"); other.Whole != 18 {
		t.Errorf("the failing set's losses dropped %d blocks of another set", 18-other.Whole)
	}

	a = run(four[:3])
	if failing = cshapedAttribSetOf(t, a, cshapedTestFailing); failing.Whole != 15 || !a.FailingTest.Result || !a.Cost.Result || len(a.Rerun) != 0 {
		t.Errorf("three failing blocks lost: %d whole, result %t, cost result %t, rerun %v", failing.Whole, a.FailingTest.Result, a.Cost.Result, a.Rerun)
	}
	if !a.PooledTest.Result || a.PooledTest.Blocks != 15 {
		t.Errorf("three failing blocks lost: pooled over %d blocks, result %t", a.PooledTest.Blocks, a.PooledTest.Result)
	}

	// Another set's losses drop its own blocks and, from the pooled test, those blocks alone.
	a = run(append(slices.Clone(four[:3]),
		loss{"PRJA-1|stored_or_live", cshapedAssignH2, "head", 5, "status"},
		loss{"PRJB-1|noform", cshapedAssignBB, "base", 6, "no access line"}))
	other := cshapedAttribSetOf(t, a, "PRJA-1|stored_or_live")
	if failing = cshapedAttribSetOf(t, a, cshapedTestFailing); failing.Whole != 15 || other.Whole != 17 || other.Blocks[5].Dropped == "" || failing.Blocks[5].Dropped != "" {
		t.Errorf("another set's loss: failing %d whole, PRJA-1|stored_or_live %d whole (block 5 %q)", failing.Whole, other.Whole, other.Blocks[5].Dropped)
	}
	pooled := make([]int, len(a.Pooled))
	for i, p := range a.Pooled {
		pooled[i] = p.Block
	}
	if !slices.Equal(pooled, []int{3, 4, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}) || a.PooledTest.Result {
		t.Errorf("the pooled blocks are %v (result %t), want those whole in all six sets and no result", pooled, a.PooledTest.Result)
	}
	if !a.FailingTest.Result || a.OffsetMeasured != a.FailingTest.Found {
		t.Errorf("with no pooled result the failing set's test decides: result %t found %t, measured %t", a.FailingTest.Result, a.FailingTest.Found, a.OffsetMeasured)
	}

	// The tolerance: P1's base reads (BB's first side, H2's second) are 30000 µs but minute 9's
	// 30700, and block 0's (dropped) 36000, so its p90 is 30700 with block 0 and 30000 without; P2's
	// (BB's second side, H1's second) are 30000 then 30200 from minute 5, 180 of each, so the
	// nearest-rank median is 30000 and the interpolated one 30100.
	want := []cshapedAttribTolerance{{"P1", 360, 30700, 30000, 700}, {"P2", 360, 30200, 30000, 200}}
	if a = run(four[:1]); !slices.Equal(a.Cost.Tolerances, want) || a.Cost.Tolerance != 200 {
		t.Errorf("tolerances %+v (the smaller %d), want %+v and 200", a.Cost.Tolerances, a.Cost.Tolerance, want)
	}

	// A read with an access line has a window: one whose request_started_at does not parse stops
	// the judgement rather than count as lost.
	_, err := cshapedAttribSynth{plan: plan, judged: func(cshapedAttribRow) int { return 30000 }, change: func(row cshapedAttribRow, rec *cshapedRead) bool {
		if row.pair == 4 && row.side == "base" && row.minute == 2 && row.set == cshapedTestFailing {
			rec.RequestStartedAt = "2026-12-22 00:42:00"
		}
		return true
	}}.run(t)
	if err == nil || !strings.Contains(err.Error(), "request_started_at") {
		t.Errorf("a read whose access line's start does not parse: %v, want the judgement stopped", err)
	}
}

// TestCshapedAttributionNoise holds the noise test to v29's on each instance's base reads of the
// failing set: the kept pairs in which that instance's base ran, two a kept block, split into a
// first and a second half in their order; a dropped block's reads left out; m = 30.
func TestCshapedAttributionNoise(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 18)
	order := map[string]map[int]int{"P1": {}, "P2": {}}
	for _, round := range plan.Minute {
		if round.Minute != 0 || round.Pair/3 == 17 {
			continue
		}
		switch round.Assignment {
		case cshapedAssignBB:
			order["P1"][round.Pair], order["P2"][round.Pair] = len(order["P1"]), len(order["P2"])
		case cshapedAssignH1:
			order["P2"][round.Pair] = len(order["P2"])
		case cshapedAssignH2:
			order["P1"][round.Pair] = len(order["P1"])
		}
	}
	var lost int
	for p := 51; p < 54; p++ {
		if plan.Minute[p*plan.Sizes.MinuteReads].Assignment == cshapedAssignH1 {
			lost = p
		}
	}
	// P1's second half is slower by 100 µs at every minute, p = 0.0023, too noisy at m <= 21 alone;
	// or by 200 µs at minutes 0 to 4, p = 0.0013, too noisy at m <= 37: m = 30 is too noisy at the
	// second alone.
	for _, c := range []struct {
		name      string
		slower    func(minute int) int
		low, high float64
		noisy     bool
	}{
		{"100 µs at every minute", func(int) int { return 100 }, cshapedFamilyAlpha / 30, cshapedFamilyAlpha / 21, false},
		{"200 µs at minutes 0-4", func(m int) int { return 200 * min(1, max(0, 5-m)) }, cshapedFamilyAlpha / 38, cshapedFamilyAlpha / 30, true},
	} {
		a := cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int {
			if r.set != cshapedTestFailing || (r.side == "head" && r.assignment != cshapedAssignBB) {
				return 30000
			}
			if r.pair/3 == 17 {
				return 38000
			}
			i := order[r.instance][r.pair]
			switch {
			case r.instance == "P1" && i >= 17:
				return 30000 + 100*r.minute + c.slower(r.minute)
			case r.instance == "P1":
				return 30000 + 100*r.minute
			case i >= 17:
				return 31000
			}
			return 30000
		}, change: func(row cshapedAttribRow, rec *cshapedRead) bool {
			if row.set == cshapedTestFailing && row.pair == lost && row.side == "head" && row.minute == 0 {
				rec.Status = 500
			}
			return true
		}}.judge(t)
		var first, second []int
		for m := range 10 {
			for range 17 {
				first = append(first, 30000+100*m)
				second = append(second, 30000+100*m+c.slower(m))
			}
		}
		p1, _ := cshapedRankSumP(first, second)
		if p1 <= c.low || p1 > c.high {
			t.Fatalf("%s: the test's P1 halves give p = %g, not in (%g, %g]", c.name, p1, c.low, c.high)
		}
		n := a.Noise[0]
		if n.Instance != "P1" || n.Pairs != 34 || n.FirstReads != 170 || n.SecondReads != 170 || math.Abs(n.P-p1) > 1e-12 || n.Noisy != c.noisy {
			t.Errorf("%s: P1 %+v, want 34 kept pairs, 170 reads a half, p %g, too noisy at m = 30 %t", c.name, n, p1, c.noisy)
		}
		if n = a.Noise[1]; n.Instance != "P2" || n.Pairs != 34 || !n.Noisy {
			t.Errorf("%s: P2 %+v, want 34 kept pairs and too noisy", c.name, n)
		}
		want := []string{"too noisy on P2"}
		if c.noisy {
			want = []string{"too noisy on P1", "too noisy on P2"}
		}
		if !slices.Equal(a.Rerun, want) {
			t.Errorf("%s: rerun %v, want %v", c.name, a.Rerun, want)
		}
	}
}

// cshapedTestRead is a read of the given window for the step tests.
func cshapedTestRead(ua, db string, from time.Time, elapsedMs int) *cshapedAttribRead {
	return &cshapedAttribRead{UA: ua, Status: 200, Windowed: true, FromUs: from.UnixMicro(), ToUs: from.UnixMicro() + int64(elapsedMs)*1000, ElapsedMs: elapsedMs, db: db}
}

// cshapedPgLog writes one Postgres log line ending at t, with the Job's log_line_prefix.
func cshapedPgLog(t time.Time, pid int, db, level, message string) string {
	return fmt.Sprintf("%s UTC [%d] %s 00000 %s:  %s\n", t.UTC().Format("2006-01-02 15:04:05.000"), pid, db, level, message)
}

// TestCshapedAttributionSteps holds a read's judged time to the rule's steps: every logged parse,
// bind, execute and simple-protocol statement of the read's own statements, its text normalized, on
// the read's database, whose start (the log's time less its duration) falls in the read's window
// widened by 1 ms each side.
func TestCshapedAttributionSteps(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	ms := func(f float64) time.Time { return t0.Add(time.Duration(f * float64(time.Millisecond))) }
	list := cshapedTestList(t, "select url, kind from issue_external_links where issue_key = $1 order by url", "select set_config($1, $2, true)", "begin")
	var b strings.Builder
	// The read's window is [10 ms, 30 ms]; each step's start is its line's time less its duration.
	b.WriteString(cshapedPgLog(ms(13), 7, "live", "LOG", "duration: 0.250 ms  parse <unnamed>: select url, kind\n\t\tfrom issue_external_links\n\t where issue_key = $1 order by url"))
	b.WriteString(cshapedPgLog(ms(14), 7, "live", "LOG", "duration: 0.125 ms  bind <unnamed>: select url, kind from issue_external_links where issue_key = $1 order by url"))
	b.WriteString(cshapedPgLog(ms(14), 7, "live", "DETAIL", "Parameters: $1 = 'PRJC-1'"))
	b.WriteString(cshapedPgLog(ms(15), 7, "live", "LOG", "duration: 0.040 ms  execute <unnamed>: select url, kind from issue_external_links where issue_key = 'PRJC-1' order by url"))
	b.WriteString(cshapedPgLog(ms(16), 7, "live", "LOG", "duration: 0.004 ms  execute stmtcache_9f: select set_config($1, $2, true)"))
	b.WriteString(cshapedPgLog(ms(17), 7, "live", "LOG", "duration: 0.012 ms  statement: begin"))
	// Starts 0.9 ms before the window and 0.9 ms after it: in the widened window.
	b.WriteString(cshapedPgLog(ms(10), 7, "live", "LOG", "duration: 0.900 ms  execute <unnamed>: select set_config($1, $2, true)"))
	b.WriteString(cshapedPgLog(ms(31), 7, "live", "LOG", "duration: 0.100 ms  execute <unnamed>: select set_config($1, $2, true)"))
	// Starts 1.1 ms outside the window: not the read's.
	b.WriteString(cshapedPgLog(ms(10), 7, "live", "LOG", "duration: 1.100 ms  execute <unnamed>: select set_config($1, $2, true)"))
	b.WriteString(cshapedPgLog(ms(32), 7, "live", "LOG", "duration: 0.900 ms  execute <unnamed>: select set_config($1, $2, true)"))
	// Inside the window on another database, and with another text: not the read's.
	b.WriteString(cshapedPgLog(ms(20), 8, "live_b", "LOG", "duration: 3.000 ms  execute <unnamed>: select set_config($1, $2, true)"))
	b.WriteString(cshapedPgLog(ms(20), 7, "live", "LOG", "duration: 5.000 ms  execute <unnamed>: select repo from pull_request_heads where issue_key = $1"))
	b.WriteString(cshapedPgLog(ms(20), 7, "live", "LOG", "statement: select set_config($1, $2, true)"))
	b.WriteString(cshapedPgLog(ms(21), 7, "live", "ERROR", "canceling statement due to statement timeout"))
	var log cshapedStatementLog
	if err := log.read(strings.NewReader(b.String()), "pg.log", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	if log.Parsed["live"] != 10 || log.Parsed["live_b"] != 1 || len(log.Steps) != 10 {
		t.Fatalf("parsed %v, %d steps of the list, want 10 on live, 1 on live_b, 10 listed", log.Parsed, len(log.Steps))
	}
	read := cshapedTestRead("r", "live", ms(10), 20)
	cshapedAssignSteps([]*cshapedAttribRead{read}, log.Steps)
	if want := 250 + 125 + 40 + 4 + 12 + 900 + 100; read.JudgedUs != want || read.Steps != 7 {
		t.Errorf("judged %d µs over %d steps, want %d over 7", read.JudgedUs, read.Steps, want)
	}
}

// TestCshapedAttributionTieBreak holds a step whose start falls in two reads' widened windows to the
// rule: the read whose unwidened window holds it; else the read whose window's edge is nearer; on a
// tie, the earlier read.
func TestCshapedAttributionTieBreak(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	ms := func(f float64) time.Time { return t0.Add(time.Duration(f * float64(time.Millisecond))) }
	list := cshapedTestList(t, cshapedTestStatement)
	for _, c := range []struct {
		name         string
		secondFrom   float64
		start        float64
		first, other int
	}{
		// A is [0, 10] ms; B begins at secondFrom.
		{"nearer A's end", 11.5, 10.6, 1, 0},
		{"nearer B's start", 11.5, 10.9, 0, 1},
		{"edges alike: the earlier read", 12, 11, 1, 0},
		{"B's own window holds it, though A's widened one does too", 10.5, 10.7, 0, 1},
		{"in both widened windows, nearer A", 10.5, 10.2, 1, 0},
	} {
		// The step's line is logged at a whole millisecond; its duration puts its start.
		end := math.Ceil(c.start + 0.01)
		dur := end - c.start
		line := cshapedPgLog(ms(end), 9, "live", "LOG", fmt.Sprintf("duration: %.3f ms  execute <unnamed>: %s", dur, cshapedTestStatement))
		var log cshapedStatementLog
		if err := log.read(strings.NewReader(line), "pg.log", cshapedTestDBNames(), list); err != nil {
			t.Fatal(err)
		}
		a, b := cshapedTestRead("A", "live", ms(0), 10), cshapedTestRead("B", "live", ms(c.secondFrom), 8)
		cshapedAssignSteps([]*cshapedAttribRead{b, a}, log.Steps)
		if a.Steps != c.first || b.Steps != c.other {
			t.Errorf("%s: A took %d steps, B %d, want %d and %d", c.name, a.Steps, b.Steps, c.first, c.other)
		}
	}
}

// TestCshapedAttributionNormalize holds the texts compared to reading 5: whitespace collapsed, each
// $n parameter, quoted literal and number one placeholder, on a logged text and on
// pg_stat_statements' text of the same statement alike.
func TestCshapedAttributionNormalize(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ logged, stat, want string }{
		{"select a.id from asks a\n\twhere a.kind = 'approval'  and a.n < 32 and md5(a.x) = $1",
			"select a.id from asks a where a.kind = $2 and a.n < $3 and md5(a.x) = $1",
			"select a.id from asks a where a.kind = $? and a.n < $? and md5(a.x) = $?"},
		{"select pg_catalog.concat_ws(E'\\n', r.rel_name || ' ' || 'it''s')", "select pg_catalog.concat_ws($4, r.rel_name || $5 || $6)",
			"select pg_catalog.concat_ws($?, r.rel_name || $? || $?)"},
		{"select 1 from graph_nodes live where /* the row's own kind */ live.visibility <> 'author'",
			"select $1 from graph_nodes live where /* the row's own kind */ live.visibility <> $2",
			"select $? from graph_nodes live where /* the row's own kind */ live.visibility <> $?"},
		{"select p_3.key, c_1.depth + 1 from t collate \"C\" where x = 0.5", "select p_3.key, c_1.depth + $1 from t collate \"C\" where x = $2",
			"select p_3.key, c_1.depth + $? from t collate \"C\" where x = $?"},
		{"  select now()\n", "select now()", "select now()"},
	} {
		logged, stat := cshapedNormalizeSQL(c.logged), cshapedNormalizeSQL(c.stat)
		if logged != c.want || stat != c.want {
			t.Errorf("%q and %q normalized to %q and %q, want %q", c.logged, c.stat, logged, stat, c.want)
		}
		if again := cshapedNormalizeSQL(logged); again != logged {
			t.Errorf("%q normalized again: %q", logged, again)
		}
	}
	if cshapedNormalizeSQL("select 1 from t where issue_key = $1") == cshapedNormalizeSQL("select 1 from t where issue_id = $1") {
		t.Error("two statements normalized alike")
	}
}

// TestCshapedAttributionLoops holds the list of the count loops' statements: every step of a
// transaction that sends the count statement or a loop's write, and such a write outside one; a
// read's count statement outside a transaction, and the reporter's write of the definition, are
// none; a loop's count statement inside a read's window counts for that read.
func TestCshapedAttributionLoops(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	ms := func(f float64) time.Time { return t0.Add(time.Duration(f * float64(time.Millisecond))) }
	count := "select to_id, count(*)::int from (select r.to_id from refs r where r.to_kind = 'issue' and r.to_id = $1 offset 0) edge (to_id) group by to_id"
	list := cshapedTestList(t, count)
	var b strings.Builder
	// The fill's count, in a read's window [100, 150] ms.
	b.WriteString(cshapedPgLog(ms(101), 300, "live", "LOG", "duration: 0.010 ms  statement: begin isolation level repeatable read"))
	b.WriteString(cshapedPgLog(ms(102), 300, "live", "LOG", "duration: 0.200 ms  execute <unnamed>: with held as (select c.issue_key from public.issue_backlink_count_claims c where c.issue_key = $1 for update skip locked) update public.issue_backlink_count_claims c set issue_key = held.issue_key from held where c.issue_key = held.issue_key"))
	b.WriteString(cshapedPgLog(ms(130), 300, "live", "LOG", "duration: 20.000 ms  execute <unnamed>: "+count))
	b.WriteString(cshapedPgLog(ms(131), 300, "live", "LOG", "duration: 0.300 ms  execute <unnamed>: insert into public.issue_backlink_counts (issue_key, definition_id, part, count) select $1, $2, p.part, p.count from p"))
	b.WriteString(cshapedPgLog(ms(132), 300, "live", "LOG", "duration: 0.020 ms  statement: commit"))
	// The fill's claims, outside a transaction.
	b.WriteString(cshapedPgLog(ms(400), 301, "live", "LOG", "duration: 0.150 ms  execute <unnamed>: insert into public.issue_backlink_count_claims (issue_key) select k.key from unnest($1::text[]) k (key)"))
	// The read's own count, outside a transaction.
	b.WriteString(cshapedPgLog(ms(140), 302, "live", "LOG", "duration: 25.000 ms  execute <unnamed>: "+count))
	// The reporter's write of the definition and an idle transaction.
	b.WriteString(cshapedPgLog(ms(500), 303, "live", "LOG", "duration: 0.010 ms  statement: begin isolation level read committed"))
	b.WriteString(cshapedPgLog(ms(501), 303, "live", "LOG", "duration: 0.100 ms  execute <unnamed>: update public.issue_backlink_count_definitions set seen_at = pg_catalog.now() where id = $1"))
	b.WriteString(cshapedPgLog(ms(502), 303, "live", "LOG", "duration: 0.010 ms  statement: commit"))
	var log cshapedStatementLog
	if err := log.read(strings.NewReader(b.String()), "pg.log", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	read := cshapedTestRead("cs26-h-minute-4-PRJC-1-noform-1", "live", ms(100), 50)
	read.read.Pair = 4
	later := cshapedTestRead("cs26-h-minute-5-PRJC-1-noform-1", "live", ms(300), 50)
	later.read.Pair = 5
	reads := []*cshapedAttribRead{read, later}
	loops := cshapedLoopsByPair(log.Loops, reads, cshapedAssignSteps(reads, log.Steps))
	var got []string
	for _, l := range loops {
		got = append(got, fmt.Sprintf("%d %s %s %s", l.Pair, l.Pid, l.Kind, l.CountedFor))
	}
	want := []string{"4 300 statement ", "4 300 execute ", "4 300 execute cs26-h-minute-4-PRJC-1-noform-1", "4 300 execute ", "4 300 statement ", "5 301 execute "}
	if !slices.Equal(got, want) {
		t.Errorf("loop steps %q, want %q", got, want)
	}
	if read.JudgedUs != 20000+25000 || read.Steps != 2 {
		t.Errorf("the read took %d µs over %d steps, want its count and the fill's, 45000 over 2", read.JudgedUs, read.Steps)
	}
}

// TestCshapedPlanAttribution holds the attribution plan to the seed: each block of three pairs one
// BB, one H1 and one H2 in an order drawn from its own stream, each minute's two reads in the order
// the minute kind draws (stream 4), the posted seed's order fixed here, and every pair's slot the
// script's.
func TestCshapedPlanAttribution(t *testing.T) {
	t.Parallel()
	const posted = 15993632327669348462
	plan := cshapedAttribTestPlan(t, posted, 18)
	if plan.Sizes.MinutePairs != 54 || len(plan.Minute) != 540 || plan.AttributionBlocks != 18 {
		t.Fatalf("%d pairs, %d minute rounds, %d blocks, want 54, 540 and 18", plan.Sizes.MinutePairs, len(plan.Minute), plan.AttributionBlocks)
	}
	var order []string
	for i, round := range plan.Minute {
		if round.Assignment != plan.Minute[round.Pair*10].Assignment || round.HeadSlot != cshapedAssignSlot[round.Assignment] {
			t.Fatalf("round %d of pair %d: %s/%s, its pair's first round %s", i, round.Pair, round.Assignment, round.HeadSlot, plan.Minute[round.Pair*10].Assignment)
		}
		for _, r := range round.Reads {
			if r.HeadSlot != round.HeadSlot {
				t.Fatalf("pair %d: a read's slot %s, its round's %s", round.Pair, r.HeadSlot, round.HeadSlot)
			}
		}
		if round.Minute == 0 {
			order = append(order, round.Assignment)
		}
	}
	for b := range 18 {
		block := slices.Sorted(slices.Values(order[3*b : 3*b+3]))
		if !slices.Equal(block, []string{cshapedAssignBB, cshapedAssignH1, cshapedAssignH2}) {
			t.Errorf("block %d holds %v", b, order[3*b:3*b+3])
		}
	}
	want := "h1 bb h2 bb h1 h2 h2 bb h1 h2 h1 bb h1 h2 bb bb h2 h1 bb h1 h2 h1 bb h2 h2 bb h1 h2 h1 bb h1 h2 bb h2 h1 bb h2 h1 bb h1 h2 bb h2 bb h1 h1 bb h2 bb h2 h1 h2 bb h1"
	if got := strings.Join(order, " "); got != want {
		t.Errorf("seed %d orders the blocks %s, want %s", uint64(posted), got, want)
	}
	plain, err := cshapedMakePlan(posted, "rerun", cshapedTestIssues, cshapedTestForms, []string{cshapedMinute}, false, nil, cshapedCommentAll)
	if err != nil {
		t.Fatal(err)
	}
	for i, round := range plain.Minute {
		for j, r := range round.Reads {
			if plan.Minute[i].Reads[j].HeadFirst != r.HeadFirst {
				t.Fatalf("pair %d minute %d: the attribution plan's read order is not the minute kind's", round.Pair, round.Minute)
			}
		}
	}
	other := cshapedAttribTestPlan(t, posted+1, 18)
	var otherOrder []string
	for _, round := range other.Minute {
		if round.Minute == 0 {
			otherOrder = append(otherOrder, round.Assignment)
		}
	}
	if slices.Equal(order, otherOrder) {
		t.Error("two seeds order the blocks alike")
	}
	if again := cshapedAttribTestPlan(t, posted, 18); fmt.Sprint(again.Minute) != fmt.Sprint(plan.Minute) {
		t.Error("two plans of one seed differ")
	}
	full, err := cshapedMakePlan(posted, "rerun", cshapedTestIssues, cshapedTestForms, cshapedRunKinds, false, nil, cshapedCommentAll)
	if err != nil {
		t.Fatal(err)
	}
	if err := full.attribute(18); err == nil {
		t.Error("an attribution plan of every kind was made")
	}
	if err := plain.attribute(0); err == nil {
		t.Error("an attribution plan of no block was made")
	}
}

// TestCshapedClientCurlMicroseconds reads the attribution Job's twelfth client column, curl's
// time_total, as whole microseconds.
func TestCshapedClientCurlMicroseconds(t *testing.T) {
	t.Parallel()
	line := "cs26-h-minute-0-PRJC-1-noform-7\tminute\t0\tPRJC-1\tnoform\t7\t1797800000000\t1797800000041\t200\t12\t0"
	reads, err := cshapedReadClient(strings.NewReader(line + "\t41234\n" + line + "\n"))
	if err != nil || len(reads) != 2 || reads[0].CurlUs != 41234 || reads[1].CurlUs != 0 {
		t.Fatalf("reads %+v (%v), want curl 41234 µs and none", reads, err)
	}
	if _, err := cshapedReadClient(strings.NewReader(line + "\t0.041234\n")); err == nil {
		t.Error("curl's time in seconds was read as microseconds")
	}
}

// cshapedScriptRun runs body in bash with env added and returns its output's lines, stdout and
// stderr together in the order written.
func cshapedScriptRun(t *testing.T, body string, env ...string) []string {
	t.Helper()
	cmd := exec.Command("bash", "-c", body)
	cmd.Env = append(os.Environ(), env...)
	out, _ := cmd.CombinedOutput()
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n")
}

// TestCshapedScriptAttributionBoundary runs the Job script's live_boundary: both instances take a
// CHECKPOINT, the boundary waits while either runs an autovacuum worker, at most
// ATTRIBUTION_QUIET_SECONDS, and both take one more CHECKPOINT where a worker ran; a worker list it
// cannot read stops the Job.
func TestCshapedScriptAttributionBoundary(t *testing.T) {
	t.Parallel()
	fn := cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_av_workers") + cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_boundary")
	// P1 runs a worker in the first BUSY1 polls, P2 in the first BUSY2.
	const stubs = `
q() {
  case $2 in
    checkpoint) echo "checkpoint $1" >&2 ;;
    *"'autovacuum worker'"*)
      [ -z "$Q_FAILS" ] || return 1
      if [ "$1" = postgres ]; then
        n=$(($(cat "$POLLS") + 1))
        echo "$n" > "$POLLS"
        echo poll >&2
        [ "$n" -gt "$BUSY1" ] || echo P1:42:live
      else
        [ "$(cat "$POLLS")" -gt "$BUSY2" ] || echo P2:7:head_b
      fi ;;
    *) echo "q $1 $2" >&2; return 1 ;;
  esac
}
sleep() { :; }
say() { echo "say $*"; }
fail() { echo "FAILED $*"; exit 1; }
`
	for _, c := range []struct {
		busy1, busy2, quiet, fails string
		want                       []string
	}{
		{"0", "0", "600", "", []string{"checkpoint postgres", "checkpoint admin_b", "poll",
			"say BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[] waited=0s quiet=yes"}},
		{"2", "1", "600", "", []string{"checkpoint postgres", "checkpoint admin_b", "poll", "poll", "poll", "checkpoint postgres", "checkpoint admin_b",
			"say BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[P1:42:live P2:7:head_b] waited=2s quiet=yes"}},
		{"100", "0", "3", "", []string{"checkpoint postgres", "checkpoint admin_b", "poll", "poll", "poll", "poll", "checkpoint postgres", "checkpoint admin_b",
			"say BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[P1:42:live] waited=3s quiet=no"}},
		{"0", "0", "600", "1", []string{"checkpoint postgres", "checkpoint admin_b",
			"FAILED read the autovacuum workers before pair 3: FAILED read P1's autovacuum workers"}},
	} {
		polls := t.TempDir() + "/polls"
		if err := os.WriteFile(polls, []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := cshapedScriptRun(t, stubs+"ATTRIBUTION_QUIET_SECONDS="+c.quiet+"\n"+fn+"live_boundary 3\n",
			"POLLS="+polls, "BUSY1="+c.busy1, "BUSY2="+c.busy2, "Q_FAILS="+c.fails)
		if !slices.Equal(got, c.want) {
			t.Errorf("P1 busy %s polls, P2 %s, bound %s s, q fails %q:\n got %q\nwant %q", c.busy1, c.busy2, c.quiet, c.fails, got, c.want)
		}
	}
}

// TestCshapedScriptAttributionStatementLog runs the Job script's live_log_statements: each of the
// four databases logs every statement (log_min_duration_statement = 0, set on its own instance),
// and the harness's own sessions, the script's and its children's, opt out through PGOPTIONS.
func TestCshapedScriptAttributionStatementLog(t *testing.T) {
	t.Parallel()
	fn := cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_log_statements")
	const stubs = `
pg_port() { case $1 in *_b) echo 5433 ;; *) echo 5432 ;; esac; }
q() { case $2 in alter*) echo "q $1 $2" >&2 ;; select*) echo log_min_duration_statement=0 ;; *) return 1 ;; esac; }
say() { echo "say $*"; }
fail() { echo "FAILED $*"; exit 1; }
LIVE_HEAD_DB=live LIVE_BASE_DB=live_b ALT_HEAD_DB=head_b ALT_BASE_DB=base_a
`
	got := cshapedScriptRun(t, stubs+fn+"live_log_statements\nbash -c 'echo \"child PGOPTIONS=$PGOPTIONS\"'\n", "PGOPTIONS=")
	var want []string
	for _, d := range []struct{ db, admin, port string }{{"live", "postgres", "5432"}, {"base_a", "postgres", "5432"}, {"live_b", "admin_b", "5433"}, {"head_b", "admin_b", "5433"}} {
		want = append(want, "q "+d.admin+" alter database "+d.db+" set log_min_duration_statement = 0",
			"say STATEMENT-LOG db="+d.db+" port="+d.port+" settings=log_min_duration_statement=0")
	}
	want = append(want, "child PGOPTIONS=-c log_min_duration_statement=-1")
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// TestCshapedScriptAttributionHeldStart runs the Job script's live_held over an attribution plan of
// one block: each pair starts only its two servers, for BB the base over base_a on P1's port in the
// head's place and the base over live_b, for H1 the head over live with its worker off and the base
// over live_b, for H2 the head over head_b and the base over base_a; the head's database is reset
// before H1 and H2 alone; the boundary runs after the reset and before the servers; each minute's
// reads fall on the minute schedule, and a boundary that ends after its pair's first read was due
// moves the rest of the schedule later by its overrun.
func TestCshapedScriptAttributionHeldStart(t *testing.T) {
	t.Parallel()
	plan, err := cshapedMakePlan(7290, "rerun", []string{"PRJC-1"}, []string{"noform"}, []string{cshapedMinute}, false, nil, cshapedCommentAll)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.attribute(1); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/plan.json", data, 0o644); err != nil {
		t.Fatal(err)
	}
	var fn string
	for _, name := range []string{"live_slot", "live_port", "live_held", "live_held_start"} {
		fn += cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", name)
	}
	fn = strings.ReplaceAll(fn, "/work/", dir+"/")
	// The boundary before pair 1 takes 70 s, 10.2 s past its first read's minute.
	const stubs = `
CLOCK=1000000
now_ms() { NOW_MS=$CLOCK; }
sleep() { CLOCK=$((CLOCK + 10#${1%.*} * 1000 + 10#${1#*.})); }
pg_port() { case $1 in *_b) echo 5433 ;; *) echo 5432 ;; esac; }
live_reset() { echo "reset $1 $LIVE_HEAD_DB"; }
live_boundary() { echo "boundary $1"; [ "$1" != 1 ] || CLOCK=$((CLOCK + 70000)); }
live_autovacuum() { echo "autovacuum $1 $2"; }
live_start() { echo "start $1 $2 $3 $4${5:+ $5}"; LIVE_HEALTHZ=$CLOCK; }
live_read() { echo "read $1 $2 $4 $((CLOCK - 1000000))"; CLOCK=$((CLOCK + 100)); }
stop_server() { echo "stop $1"; }
live_trace_reset() { :; }
live_trace() { :; }
live_record() { :; }
live_meta() { :; }
live_qnull() { :; }
say() { echo "say $*"; }
fail() { echo "FAILED $*"; exit 1; }
ROLE=rerun ATTRIBUTION_BLOCKS=1 ALTERNATE_SLOTS=1 HEAD_SIDE_BASE=0 HEAD_BIN=hbin BASE_BIN=bbin ALT_HEAD_DB=head_b ALT_BASE_DB=base_a
SZ_MINUTE_READS=10 SZ_MINUTE_SECONDS=60 LIVE_SEQ=0
declare -A DELAY=()
`
	got := cshapedScriptRun(t, stubs+fn+"live_held minute\n")
	servers := map[string][2]string{
		cshapedAssignBB: {"bbin base_a 8873", "bbin live_b 8874"},
		cshapedAssignH1: {"hbin live 8873 DISPATCH_TEST_BACKLINK_WORKER=0", "bbin live_b 8874"},
		cshapedAssignH2: {"hbin head_b 8874 DISPATCH_TEST_BACKLINK_WORKER=0", "bbin base_a 8873"},
	}
	var want []string
	for _, round := range plan.Minute {
		p, as := round.Pair, round.Assignment
		h, b := fmt.Sprintf("h-minute-%d", p), fmt.Sprintf("b-minute-%d", p)
		if round.Minute == 0 {
			if as != cshapedAssignBB {
				head := map[string]string{cshapedAssignH1: "live", cshapedAssignH2: "head_b"}[as]
				want = append(want, "reset "+h+" "+head)
			}
			want = append(want, fmt.Sprintf("boundary %d", p))
			if as != cshapedAssignBB {
				want = append(want, "autovacuum "+h+" before")
			}
			want = append(want, "start "+h+" "+servers[as][0], "start "+b+" "+servers[as][1])
			if p == 1 {
				want = append(want, "say SCHEDULE pair=1 its boundary ended 10200 ms after its first read was due: the schedule moves that much later")
			}
		}
		at := (p*10 + round.Minute) * 60000
		if p > 0 {
			at += 10200
		}
		hPort, bPort := strings.Fields(servers[as][0])[2], strings.Fields(servers[as][1])[2]
		first, second := fmt.Sprintf("read %s %s %d %d", h, hPort, p, at), fmt.Sprintf("read %s %s %d %d", b, bPort, p, at+100)
		if !round.Reads[0].HeadFirst {
			first, second = fmt.Sprintf("read %s %s %d %d", b, bPort, p, at), fmt.Sprintf("read %s %s %d %d", h, hPort, p, at+100)
		}
		want = append(want, first, second)
		if round.Minute == 9 {
			if as != cshapedAssignBB {
				want = append(want, "autovacuum "+h+" after")
			}
			want = append(want, "stop "+h, "stop "+b)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the attribution's held starts:\n got %q\nwant %q", got, want)
	}
}

// TestCshapedScriptLiveReadCurlMicroseconds runs the Job script's live_read: its client line holds
// curl's time_total in whole microseconds as a twelfth column, which loadgen reads, and the head's
// side asks for its count form except where a BB pair runs the base in the head's place.
func TestCshapedScriptLiveReadCurlMicroseconds(t *testing.T) {
	t.Parallel()
	const stubs = `
curl() {
  local a prev='' out=''
  for a; do [ "$prev" != -o ] || out=$a; prev=$a; done
  printf '{"referenced_by_count":7}' > "$out"
  echo "url ${!#}" >> "$URLS"
  printf '200 0.061234'
}
ROLE=rerun
`
	for _, c := range []struct{ name, headSideBase, url string }{
		{"h-minute-4", "0", "url http://127.0.0.1:8873/api/v1/issues/PRJC-1?referenced_by_count=stored_or_live"},
		{"h-minute-4", "1", "url http://127.0.0.1:8873/api/v1/issues/PRJC-1"},
		{"b-minute-4", "0", "url http://127.0.0.1:8873/api/v1/issues/PRJC-1"},
	} {
		dir := t.TempDir()
		fn := strings.ReplaceAll(cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_read"), "/work/", dir+"/")
		if err := os.Mkdir(dir+"/tmp", 0o755); err != nil {
			t.Fatal(err)
		}
		got := cshapedScriptRun(t, stubs+"HEAD_SIDE_BASE="+c.headSideBase+"\n"+fn+"live_read "+c.name+" 8873 minute 4 PRJC-1 stored_or_live 0 9\n", "URLS="+dir+"/urls")
		urls, err := os.ReadFile(dir + "/urls")
		if err != nil || len(got) != 1 || got[0] != "" || string(urls) != c.url+"\n" {
			t.Errorf("%s (HEAD_SIDE_BASE=%s): output %q, curl asked for %q (%v), want %q", c.name, c.headSideBase, got, urls, err, c.url)
		}
		f, err := os.Open(dir + "/client-" + c.name + ".tsv")
		if err != nil {
			t.Fatal(err)
		}
		reads, err := cshapedReadClient(f)
		f.Close()
		if err != nil || len(reads) != 1 || reads[0].CurlUs != 61234 || reads[0].Status != 200 || reads[0].Answer != "7" || reads[0].Seq != 9 {
			t.Errorf("%s: client line read as %+v (%v), want curl 61234 µs, status 200, answer 7, sequence 9", c.name, reads, err)
		}
	}
}
