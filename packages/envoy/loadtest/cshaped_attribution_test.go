package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strconv"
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

// cshapedAttribSynth makes an attribution Job's read records, Postgres log and BOUNDARY lines over
// its plan: each minute's reads 100 ms apart, each read 50 ms long with one logged execute of the
// list's statement (db_calls=1) whose duration is the read's judged time, ending 40 ms after the
// read's start; every boundary quiet but those of the pairs in unquiet, and none for the pairs in
// missing.
type cshapedAttribSynth struct {
	plan   cshapedPlan
	judged func(cshapedAttribRow) int
	// change edits a read's record; false leaves the read out of the records.
	change           func(cshapedAttribRow, *cshapedRead) bool
	unquiet, missing []int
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
	reads, log, boundaries := s.records(t)
	list := cshapedTestList(t, cshapedTestStatement)
	var steps cshapedStatementLog
	if err := steps.read(strings.NewReader(log), "pg.log", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	return cshapedAttribute(s.plan, reads, steps, list, cshapedTestDBs, boundaries)
}

// records makes the synthetic Job's read records, its Postgres log and its boundaries.
func (s cshapedAttribSynth) records(t *testing.T) ([]cshapedRead, string, map[int]cshapedAttribBoundary) {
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
					ElapsedMs: 50, DbCalls: 1, RequestStartedAt: start.Format(time.RFC3339Nano), CurlUs: 51234}
				if s.change != nil && !s.change(row, &r) {
					continue
				}
				reads = append(reads, r)
			}
		}
	}
	boundaries := map[int]cshapedAttribBoundary{}
	for p := range s.plan.Sizes.MinutePairs {
		if !slices.Contains(s.missing, p) {
			boundaries[p] = cshapedAttribBoundary{Quiet: !slices.Contains(s.unquiet, p), Waited: "12s"}
		}
	}
	return reads, log.String(), boundaries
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

// cshapedSixthsOf is microseconds in sixths, the unit o_k and c_k are kept in.
func cshapedSixthsOf(us ...int) []int {
	out := make([]int, len(us))
	for i, u := range us {
		out[i] = 6 * u
	}
	return out
}

// TestCshapedAttributionHodgesLehmann holds the head's cost to the Hodges-Lehmann estimate of the
// c_k, exactly, and the one-sided p for a cost above 0.
func TestCshapedAttributionHodgesLehmann(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		c6   []int
		want string
	}{
		// The Walsh averages' median, not the median 0 or the mean.
		{cshapedSixthsOf(0, 0, 10), "2+1/2"},
		// 1/3, 1/2 and 7/6 µs: the averages 1/3, 5/12, 1/2, 3/4, 5/6, 7/6, median (1/2 + 3/4)/2 = 5/8.
		{[]int{2, 3, 7}, "5/8"},
		{[]int{-7, -7, -7}, "-1-1/6"},
	} {
		if got := cshapedFrac(cshapedAttribHL24(c.c6), 24); got != c.want {
			t.Errorf("estimate of %v sixths: %s µs, want %s", c.c6, got, c.want)
		}
	}
	if _, upper, n := cshapedSignedRankTails([]float64{-1, 1, 1, 2, 3, 4}); math.Abs(upper-4.0/64) > 1e-12 || n != 6 {
		t.Errorf("one-sided p for a cost above 0 of -1 1 1 2 3 4: %g over %d, want 4/64 over 6", upper, n)
	}
}

// TestCshapedAttributionCostInterval holds the cost's 95% interval to the inverse of the offset
// tests' signed-rank test: every shift δ at which the exact two-sided test of c_k − δ, zeros left out
// and tied magnitudes at their mean rank, gives p > 0.05. Hand-checked cases, the Walsh averages'
// order statistics where nothing ties, and every sign assignment on random small sets with zeros and
// ties.
func TestCshapedAttributionCostInterval(t *testing.T) {
	t.Parallel()
	us := func(iv cshapedInterval) string { return iv.String() }
	for _, c := range []struct {
		name string
		us   []int
		want string
	}{
		// n = 8, untied: from the 4th smallest of the 36 Walsh averages, (1+4)/2, to the 4th largest,
		// (16+128)/2.
		{"powers of two", []int{1, 2, 4, 8, 16, 32, 64, 128}, "[2+1/2, 72]"},
		// Zeros and ties: past δ = 2 the test refuses, where the Walsh averages' order statistics an
		// untied null would take run to 2+1/2.
		{"zeros and ties", []int{-1, 0, 0, 0, 0, 1, 1, 1, 2, 5}, "[0, 2]"},
		// Ties: below 2+1/2 the test refuses, where those order statistics start at 2.
		{"ties", []int{0, 2, 3, 3, 4, 5, 5, 8, 8}, "[2+1/2, 6+1/2]"},
		// Every block alike: the test refuses every shift but the one that makes each c_k zero.
		{"alike", []int{1300, 1300, 1300, 1300, 1300, 1300, 1300}, "[1300, 1300]"},
		// Too few blocks for the test to refuse any shift.
		{"three", []int{3, 9, 4}, "[-inf, +inf]"},
	} {
		if got := us(cshapedAttribInterval(cshapedSixthsOf(c.us...), 0.95)); got != c.want {
			t.Errorf("%s %v: %s, want %s", c.name, c.us, got, c.want)
		}
	}
	brute := func(x []int, d int) float64 {
		diffs := make([]int, len(x))
		for i, v := range x {
			diffs[i] = v - d
		}
		up := cshapedBruteSignedRank(diffs)
		for i := range diffs {
			diffs[i] = -diffs[i]
		}
		return min(1, 2*min(up, cshapedBruteSignedRank(diffs)))
	}
	r := rand.New(rand.NewPCG(7, 8))
	for range 60 {
		c6 := make([]int, 6+r.IntN(5))
		for i := range c6 {
			c6[i] = 6 * []int{-1, 0, 0, 1, 1, 2, 3, 5}[r.IntN(8)]
		}
		// In 24ths every Walsh average is even, so each whole shift is an average or lies strictly
		// between two.
		x := make([]int, len(c6))
		lo, hi := 4*c6[0], 4*c6[0]
		for i, c := range c6 {
			x[i] = 4 * c
			lo, hi = min(lo, x[i]), max(hi, x[i])
		}
		average := func(d int) bool {
			for i := range x {
				for j := i; j < len(x); j++ {
					if x[i]+x[j] == 2*d {
						return true
					}
				}
			}
			return false
		}
		var kept []int
		for d := lo - 2; d <= hi+2; d++ {
			if brute(x, d) > 0.05 {
				kept = append(kept, d)
			}
		}
		want := cshapedInterval{Kept: len(kept) > 0, Convex: true}
		if len(kept) > 0 {
			first, last := kept[0], kept[len(kept)-1]
			want.Convex = last-first+1 == len(kept)
			if first > lo-2 {
				want.Low24, want.LowOK = first, true
				if !average(first) {
					want.Low24--
				}
			}
			if last < hi+2 {
				want.High24, want.HighOK = last, true
				if !average(last) {
					want.High24++
				}
			}
		}
		if got := cshapedAttribInterval(c6, 0.95); got != want {
			t.Fatalf("%v sixths: %s, every sign assignment gives %s", c6, got, want)
		}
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
				if b.DBB != c.offset || b.DH1 != c.cost+c.offset || b.DH2 != c.cost-c.offset || b.O6 != 6*c.offset || b.C6 != 6*c.cost {
					t.Fatalf("offset %d cost %d: %s block %d: d_bb %d d_h1 %d d_h2 %d o %d/6 c %d/6", c.offset, c.cost, s.key(), b.Block, b.DBB, b.DH1, b.DH2, b.O6, b.C6)
				}
			}
		}
		if len(a.Pooled) != 15 || math.Abs(a.Pooled[0].O-float64(c.offset)) > 1e-9 {
			t.Errorf("offset %d: pooled %v", c.offset, a.Pooled)
		}
		if found := c.offset != 0; a.FailingTest.Found != found || a.PooledTest.Found != found || a.OffsetMeasured != found {
			t.Errorf("offset %d: failing found %t (p %g), pooled found %t, measured %t, want %t", c.offset, a.FailingTest.Found, a.FailingTest.P, a.PooledTest.Found, a.OffsetMeasured, found)
		}
		e := a.Cost.Estimate
		if !a.Cost.Result || e == nil {
			t.Fatalf("cost %d: result %t, estimate %v", c.cost, a.Cost.Result, e)
		}
		if iv := e.Interval.String(); e.HL != float64(c.cost) || iv != fmt.Sprintf("[%d, %d]", c.cost, c.cost) {
			t.Errorf("cost %d: hl %g in %s", c.cost, e.HL, iv)
		}
		if p := 1.0 / 32768; c.cost > 0 && math.Abs(e.POneSided-p) > 1e-15 || c.cost == 0 && e.POneSided != 1 {
			t.Errorf("cost %d: one-sided p %g", c.cost, e.POneSided)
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
	c, e := a.Cost, a.Cost.Estimate
	if !c.Result || c.Blocks != 15 || e == nil {
		t.Fatalf("cost %+v, want a result over 15 blocks", c)
	}
	if e.HL != 2500 || e.Interval.String() != "[1000, 2500]" || *e.Low != 1000 || *e.High != 2500 || math.Abs(e.POneSided-1.0/32768) > 1e-15 {
		t.Errorf("cost %+v (interval %s), want estimate 2500 µs in [1000, 2500], one-sided p 1/32768", *e, e.Interval)
	}
}

// TestCshapedAttributionExact holds o_k and c_k exact, with no rounding before the tests or the
// pooled mean: the first side 1 µs slower in every pair makes d_BB, d_H1 and d_H2 each 1, so o_k is
// 1/3 µs, which the failing set's test and the pooled test find in all 15 blocks, and c_k 1 µs; the
// head 1 µs slower in H1 alone makes o_k 1/3 µs and c_k 1/2 µs. The printout gives µs with fractions.
func TestCshapedAttributionExact(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 15)
	for _, c := range []struct {
		name   string
		slower func(cshapedAttribRow) bool
		o6, c6 int
		block  string
		hl     float64
	}{
		{"every first side", func(r cshapedAttribRow) bool { return r.side == "head" }, 2, 6, " o_us=1/3 c_us=1\n", 1},
		{"H1's head", func(r cshapedAttribRow) bool { return r.side == "head" && r.assignment == cshapedAssignH1 }, 2, 3, " o_us=1/3 c_us=1/2\n", 0.5},
	} {
		a := cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int {
			us := 25000 + 300*(r.pair/3%2) + 100*r.minute
			if c.slower(r) {
				us++
			}
			return us
		}}.judge(t)
		for _, s := range a.Sets {
			for _, b := range s.Blocks {
				if b.O6 != c.o6 || b.C6 != c.c6 {
					t.Fatalf("%s: %s block %d: o %d/6 c %d/6 µs, want %d/6 and %d/6", c.name, s.key(), b.Block, b.O6, b.C6, c.o6, c.c6)
				}
			}
		}
		if e := a.Cost.Estimate; !a.FailingTest.Found || a.FailingTest.Nonzero != 15 || !a.PooledTest.Found || math.Abs(a.Pooled[0].O-1.0/3) > 1e-12 || e == nil || e.HL != c.hl {
			t.Errorf("%s: failing %+v, pooled %+v (block 0 %g µs), cost %+v: want both found over 15 blocks, the pooled o 1/3 µs and the cost %g",
				c.name, a.FailingTest, a.PooledTest, a.Pooled[0].O, e, c.hl)
		}
		var out strings.Builder
		a.print(&out)
		if !strings.Contains(out.String(), c.block) {
			t.Errorf("%s: no block line ending %q in the printout", c.name, c.block)
		}
	}
}

// TestCshapedAttributionRerunNoResult holds a Job that runs again, too noisy or ended before its
// schedule ended, to no result anywhere, though the same reads in a Job that ran to its end find an
// offset and a cost: both tests without a result or a finding, nothing measured, no cost and no
// estimate in the JSON; both ATTRIBUTION-OFFSET lines and the decision line's offset "no result:
// runs again in a new Job", and no estimate on the ATTRIBUTION-COST line or the decision line.
func TestCshapedAttributionRerunNoResult(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 16)
	measured := func(r cshapedAttribRow) int {
		us := 25000 + 300*(r.pair/3%2) + 100*r.minute
		if r.instance == "P1" {
			us += 700
		}
		if r.side == "head" && r.assignment != cshapedAssignBB {
			us += 1300
		}
		return us
	}
	if a := (cshapedAttribSynth{plan: plan, judged: measured}).judge(t); !a.FailingTest.Found || !a.PooledTest.Found || !a.OffsetMeasured || a.Cost.Estimate == nil || len(a.Rerun) != 0 {
		t.Fatalf("the Job that ran to its end: failing %+v, pooled %+v, measured %t, cost %+v, rerun %q: want the offset found and a cost",
			a.FailingTest, a.PooledTest, a.OffsetMeasured, a.Cost, a.Rerun)
	}
	for _, c := range []struct {
		name  string
		synth cshapedAttribSynth
		rerun string
	}{
		// P1's base reads, BB's first side and H2's second, 2 ms slower in the second half.
		{"too noisy", cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int {
			us := measured(r)
			if p1Base := (r.assignment == cshapedAssignBB && r.side == "head") || (r.assignment == cshapedAssignH2 && r.side == "base"); p1Base && r.pair/3 >= 8 {
				us += 2000
			}
			return us
		}}, "too noisy on P1"},
		{"ended early", cshapedAttribSynth{plan: plan, judged: measured, change: func(row cshapedAttribRow, _ *cshapedRead) bool { return row.pair < 47 }},
			"the schedule did not end: 47 of 48 pairs read"},
	} {
		a := c.synth.judge(t)
		if a.FailingTest.Result || a.FailingTest.Found || a.PooledTest.Result || a.PooledTest.Found || a.OffsetMeasured || a.Cost.Result || a.Cost.Estimate != nil || !slices.Equal(a.Rerun, []string{c.rerun}) {
			t.Errorf("%s: failing %+v, pooled %+v, measured %t, cost %+v, rerun %q: want no result, no finding, nothing measured, no cost, rerun %q",
				c.name, a.FailingTest, a.PooledTest, a.OffsetMeasured, a.Cost, a.Rerun, c.rerun)
		}
		data, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		if js := string(data); strings.Contains(js, `"found":true`) || !strings.Contains(js, `"estimate":null`) {
			t.Errorf("%s: the JSON holds a finding or an estimate", c.name)
		}
		var out strings.Builder
		a.print(&out)
		var offsets []string
		for _, line := range strings.Split(out.String(), "\n") {
			switch {
			case strings.HasPrefix(line, "ATTRIBUTION-OFFSET "):
				offsets = append(offsets, line)
				if !strings.HasSuffix(line, " no result: runs again in a new Job") {
					t.Errorf("%s: %s", c.name, line)
				}
			case strings.HasPrefix(line, "ATTRIBUTION-COST "):
				if !strings.Contains(line, " result=false hl_us=none ci95_us=none p_cost_above_0=none nonzero=none ") {
					t.Errorf("%s: %s", c.name, line)
				}
			case strings.HasPrefix(line, "ATTRIBUTION-DECISION "):
				if !strings.Contains(line, ` offset="no result: runs again in a new Job" cost_result=false cost_hl_us=none ci95_us=none p_cost_above_0=none `) {
					t.Errorf("%s: %s", c.name, line)
				}
			}
		}
		if len(offsets) != 2 || strings.Contains(out.String(), "offset found") {
			t.Errorf("%s: offset lines %q, and a finding in the printout: %t", c.name, offsets, strings.Contains(out.String(), "offset found"))
		}
	}
}

// TestCshapedAttributionBoundaryQuiet holds a pair whose boundary found autovacuum still running at
// the end of its wait (quiet=no on its BOUNDARY line) to a lost pair in every set, its block dropped
// in each with the reason; a pair with reads and no BOUNDARY line stops the judgement; and the
// BOUNDARY lines to the script's.
func TestCshapedAttributionBoundaryQuiet(t *testing.T) {
	t.Parallel()
	got, err := cshapedReadBoundaries(strings.NewReader("BOUNDARY pair=0 checkpoint=P1,P2 autovacuum_workers_seen=[] waited=10s quiet=yes\n" +
		"BOUNDARY pair=1 checkpoint=P1,P2 autovacuum_workers_seen=[P1:42:live P2:7:head_b] waited=1801s quiet=no\n"))
	if want := map[int]cshapedAttribBoundary{0: {true, "10s"}, 1: {false, "1801s"}}; err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("BOUNDARY lines read as %v (%v), want %v", got, err, want)
	}
	for _, bad := range []string{"BOUNDARY pair=0 quiet=yes\nBOUNDARY pair=0 quiet=no\n", "BOUNDARY pair=0 quiet=maybe\n", "BOUNDARY quiet=yes\n", "SCHEDULE pair=1\n"} {
		if _, err := cshapedReadBoundaries(strings.NewReader(bad)); err == nil {
			t.Errorf("%q read without an error", bad)
		}
	}
	plan := cshapedAttribTestPlan(t, 7290, 18)
	judged := func(r cshapedAttribRow) int { return 30000 + 100*r.minute }
	a := cshapedAttribSynth{plan: plan, judged: judged, unquiet: []int{4}}.judge(t)
	for _, s := range a.Sets {
		if lost := s.Pairs[4].Lost; !strings.Contains(lost, "autovacuum not quiet") || !strings.Contains(lost, "waited 12s") ||
			!strings.Contains(s.Blocks[1].Dropped, "pair 4") || s.Whole != 17 {
			t.Errorf("%s: pair 4 lost %q, block 1 dropped %q, %d whole blocks, want pair 4 lost for autovacuum and 17 whole", s.key(), lost, s.Blocks[1].Dropped, s.Whole)
		}
	}
	if _, err := (cshapedAttribSynth{plan: plan, judged: judged, missing: []int{7}}).run(t); err == nil || !strings.Contains(err.Error(), "pair 7 has reads but no BOUNDARY line") {
		t.Errorf("a pair with reads and no BOUNDARY line: %v, want the judgement stopped", err)
	}
}

// TestCshapedAttributionReadsTable holds the judge's per-read table to its columns: each read's set,
// side, assignment, block, request_started_at, elapsed_ms, unwidened window, matched steps, matched
// executes against db_calls, and judged time, one line a read; a read with no access line has none
// of the start, the window and the judged time.
func TestCshapedAttributionReadsTable(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 15)
	var short string
	a := cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int { return 30000 + 100*r.minute }, change: func(row cshapedAttribRow, rec *cshapedRead) bool {
		switch {
		case row.set == cshapedTestFailing && row.minute == 3 && row.side == "head" && row.assignment == cshapedAssignH1 && row.pair/3 == 0:
			rec.DbCalls = 2
			short = rec.RequestStartedAt
		case row.set == cshapedTestFailing && row.minute == 4 && row.side == "base" && row.assignment == cshapedAssignBB && row.pair/3 == 1:
			rec.Logged, rec.RequestStartedAt, rec.ElapsedMs, rec.DbCalls = false, "", 0, 0
		}
		return true
	}}.judge(t)
	var b strings.Builder
	if err := a.writeReads(&b); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	const header = "set\tside\tassignment\tblock\trequest_started_at\telapsed_ms\twindow_from_us\twindow_to_us\tmatched_steps\tmatched_execs\tdb_calls\tjudged_us"
	if lines[0] != header || len(lines) != 1+15*3*6*20 {
		t.Fatalf("header %q and %d lines, want %q and %d", lines[0], len(lines), header, 1+15*3*6*20)
	}
	started, err := time.Parse(time.RFC3339Nano, short)
	if err != nil {
		t.Fatal(err)
	}
	from := started.UnixMicro()
	want := []string{
		fmt.Sprintf("PRJC-1|noform\tfirst\th1\t0\t%s\t50\t%d\t%d\t1\t1\t2\t30300", short, from, from+50000),
		"PRJC-1|noform\tsecond\tbb\t1\t-\t0\t-\t-\t0\t0\t0\t-",
	}
	for _, w := range want {
		if !slices.Contains(lines, w) {
			t.Errorf("no line %q", w)
		}
	}
	if n := len(slices.DeleteFunc(slices.Clone(lines[1:]), func(l string) bool { return strings.Count(l, "\t") == 11 })); n != 0 {
		t.Errorf("%d lines without the table's 12 columns", n)
	}
}

// cshapedFirstWrite records whether each of its paths exists when the first byte is written to it.
type cshapedFirstWrite struct {
	paths   []string
	existed []bool
	out     strings.Builder
}

func (w *cshapedFirstWrite) Write(p []byte) (int, error) {
	if w.existed == nil {
		for _, path := range w.paths {
			_, err := os.Stat(path)
			w.existed = append(w.existed, err == nil)
		}
	}
	return w.out.Write(p)
}

// cshapedAttribFiles writes a synthetic Job's plan, read records, statement list, Postgres log and
// BOUNDARY lines into a new directory, and returns cshaped-attribution's arguments for them.
func cshapedAttribFiles(t *testing.T, synth cshapedAttribSynth) (args []string, dir string) {
	t.Helper()
	reads, log, boundaries := synth.records(t)
	dir = t.TempDir()
	file := func(name string, data []byte) string {
		if err := os.WriteFile(dir+"/"+name, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir + "/" + name
	}
	planData, err := json.Marshal(synth.plan)
	if err != nil {
		t.Fatal(err)
	}
	var lines, bounds strings.Builder
	for _, r := range reads {
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(append(data, '\n'))
	}
	for p, b := range boundaries {
		fmt.Fprintf(&bounds, "BOUNDARY pair=%d waited=%s quiet=%s\n", p, b.Waited, map[bool]string{true: "yes", false: "no"}[b.Quiet])
	}
	return []string{"-plan", file("plan.json", planData), "-reads", file("reads.jsonl", []byte(lines.String())),
		"-statements", file("statements.txt", []byte(cshapedTestStatement+"\n")), "-pg-log", file("pg.log", []byte(log)),
		"-boundaries", file("boundaries.log", []byte(bounds.String()))}, dir
}

// TestCshapedAttributionWritesFirst runs cshaped-attribution over a synthetic Job's files: the
// per-read table and attribution.json exist before its first line, which names them, and the
// decision lines follow; a table or a JSON it cannot write stops it before it prints anything.
func TestCshapedAttributionWritesFirst(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 15)
	args, dir := cshapedAttribFiles(t, cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int { return 30000 + 100*r.minute }})
	table, js := dir+"/attribution-reads.tsv", dir+"/attribution.json"
	w := &cshapedFirstWrite{paths: []string{table, js}}
	if err := cshapedAttributionMain(append(slices.Clone(args), "-reads-table", table, "-out", js), w); err != nil {
		t.Fatal(err)
	}
	out := w.out.String()
	if first := "ATTRIBUTION-WRITTEN reads_table=" + table + " json=" + js + "\n"; !slices.Equal(w.existed, []bool{true, true}) || !strings.HasPrefix(out, first) || !strings.Contains(out, "\nATTRIBUTION-DECISION ") {
		t.Errorf("table and JSON there at the first line: %v; the printout begins %q, want %q and a decision line", w.existed, out[:min(len(out), 200)], first)
	}
	for _, c := range []struct{ name, table, js string }{
		{"table", dir + "/none/t.tsv", dir + "/b.json"},
		{"JSON", dir + "/b.tsv", dir + "/none/b.json"},
	} {
		var out strings.Builder
		if err := cshapedAttributionMain(append(slices.Clone(args), "-reads-table", c.table, "-out", c.js), &out); err == nil || out.Len() != 0 {
			t.Errorf("an unwritable %s: error %v and %d bytes printed, want an error and nothing printed", c.name, err, out.Len())
		}
	}
}

// TestCshapedAttributionPerTextFile runs cshaped-attribution over a synthetic Job's files with and
// without -per-text: the printout, the per-read table and the JSON are the same bytes either way,
// and the split holds one line for each read, its one execute of the list's one text, with the
// read's judged time.
func TestCshapedAttributionPerTextFile(t *testing.T) {
	t.Parallel()
	plan := cshapedAttribTestPlan(t, 7290, 15)
	args, dir := cshapedAttribFiles(t, cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int { return 30000 + 300*(r.pair%3) + 100*r.minute }})
	run := func(name string, extra ...string) (string, []byte, []byte) {
		var out strings.Builder
		table, js := dir+"/"+name+".tsv", dir+"/"+name+".json"
		if err := cshapedAttributionMain(append(append(slices.Clone(args), "-reads-table", table, "-out", js), extra...), &out); err != nil {
			t.Fatal(err)
		}
		tableData, err := os.ReadFile(table)
		if err != nil {
			t.Fatal(err)
		}
		jsData, err := os.ReadFile(js)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(out.String(), name, "NAME"), tableData, jsData
	}
	out, table, js := run("plain")
	out2, table2, js2 := run("split", "-per-text", dir+"/texts.tsv")
	if out != out2 || !bytes.Equal(table, table2) || !bytes.Equal(js, js2) {
		t.Fatalf("-per-text changed the printout %t, the table %t, the JSON %t", out != out2, !bytes.Equal(table, table2), !bytes.Equal(js, js2))
	}
	var a cshapedAttribution
	if err := json.Unmarshal(js, &a); err != nil {
		t.Fatal(err)
	}
	judged := map[string]int{}
	for _, s := range a.Sets {
		for _, p := range s.Pairs {
			for _, r := range append(slices.Clone(p.First), p.Second...) {
				judged[r.UA] = r.JudgedUs
			}
		}
	}
	data, err := os.ReadFile(dir + "/texts.tsv")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if lines[0] != "set\tside\tassignment\tblock\tpair\tdb\tua\tok\ttext\tkind\tsteps\tdur_us" || len(lines)-1 != len(judged) || len(judged) != 15*3*6*20 {
		t.Fatalf("header %q and %d lines for %d reads, want %d", lines[0], len(lines)-1, len(judged), 15*3*6*20)
	}
	for _, line := range lines[1:] {
		f := strings.Split(line, "\t")
		if len(f) != 12 || f[7] != "1" || f[8] != "1" || f[9] != "execute" || f[10] != "1" || f[11] != strconv.Itoa(judged[f[6]]) {
			t.Fatalf("line %q, want read %s's one execute of text 1 in %d µs, counted", line, f[6], judged[f[6]])
		}
	}
}

// TestCshapedAttributionSplitByText holds the per-text split to the judge's assignment: a read's
// parse, bind and execute steps of each listed text, a text sent twice summed, its issue row
// statement, and the unlisted steps on its own connection inside its window; not an unlisted step
// on another connection, nor a listed step outside every window, nor another database's step.
func TestCshapedAttributionSplitByText(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	ms := func(f float64) time.Time { return t0.Add(time.Duration(f * float64(time.Millisecond))) }
	row := "with recursive subjects as (select $1::text as key) select key from subjects"
	list := cshapedTestList(t, cshapedTestStatement, row)
	var b strings.Builder
	b.WriteString(cshapedPgLog(ms(12), 7, "live", "LOG", "duration: 0.100 ms  parse <unnamed>: "+cshapedTestStatement))
	b.WriteString(cshapedPgLog(ms(13), 7, "live", "LOG", "duration: 0.200 ms  bind <unnamed>: "+cshapedTestStatement))
	b.WriteString(cshapedPgLog(ms(15), 7, "live", "LOG", "duration: 1.000 ms  execute <unnamed>: "+cshapedTestStatement))
	b.WriteString(cshapedPgLog(ms(20), 7, "live", "LOG", "duration: 2.000 ms  execute <unnamed>: "+row))
	b.WriteString(cshapedPgLog(ms(22), 7, "live", "LOG", "duration: 0.500 ms  execute <unnamed>: "+cshapedTestStatement))
	b.WriteString(cshapedPgLog(ms(25), 7, "live", "LOG", "duration: 0.300 ms  statement: select 1"))
	b.WriteString(cshapedPgLog(ms(26), 8, "live", "LOG", "duration: 0.400 ms  execute <unnamed>: select 2"))
	b.WriteString(cshapedPgLog(ms(80), 7, "live", "LOG", "duration: 9.000 ms  execute <unnamed>: "+cshapedTestStatement))
	b.WriteString(cshapedPgLog(ms(18), 9, "live_b", "LOG", "duration: 3.000 ms  execute <unnamed>: "+cshapedTestStatement))
	var log cshapedStatementLog
	if err := log.read(strings.NewReader(b.String()), "pg.log", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	head, base := cshapedTestRead("H", "live", ms(10), 30), cshapedTestRead("B", "live_b", ms(10), 30)
	reads := []*cshapedAttribRead{head, base}
	split := cshapedSplitByText(reads, cshapedAssignSteps(reads, log.Steps), log.Steps)
	show := func(r *cshapedAttribRead) string {
		var parts []string
		for _, s := range split[r] {
			parts = append(parts, fmt.Sprintf("%d:%s:%d:%d", s.Text, s.Kind, s.Steps, s.DurUs))
		}
		return strings.Join(parts, " ")
	}
	if got, want := show(head), "0:parse:1:100 0:bind:1:200 0:execute:2:1500 1:execute:1:2000 -1:statement:1:300"; got != want {
		t.Errorf("the head read's split %q, want %q", got, want)
	}
	if got, want := show(base), "0:execute:1:3000"; got != want {
		t.Errorf("the base read's split %q, want %q", got, want)
	}
	var listed int64
	for _, s := range split[head] {
		if s.Text >= 0 {
			listed += s.DurUs
		}
	}
	if listed != int64(head.JudgedUs) {
		t.Errorf("the head read's listed steps sum to %d µs, its judged time is %d", listed, head.JudgedUs)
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
	listed := 0
	for _, s := range log.Steps {
		if s.Text >= 0 {
			listed++
		}
	}
	if log.Parsed["live"] != 10 || log.Parsed["live_b"] != 1 || len(log.Steps) != 11 || listed != 10 {
		t.Fatalf("parsed %v, %d steps, %d of the list, want 10 on live, 1 on live_b, 11 steps, 10 listed", log.Parsed, len(log.Steps), listed)
	}
	read := cshapedTestRead("r", "live", ms(10), 20)
	cshapedAssignSteps([]*cshapedAttribRead{read}, log.Steps)
	if want := 250 + 125 + 40 + 4 + 12 + 900 + 100; read.JudgedUs != want || read.Steps != 7 || read.Execs != 5 {
		t.Errorf("judged %d µs over %d steps, %d of them executes, want %d over 7, 5 executes", read.JudgedUs, read.Steps, read.Execs, want)
	}
}

// TestCshapedAttributionDbCalls holds a read to the db_calls rule: it counts only when its matched
// execute steps, each extended-protocol execute and each simple-protocol statement, are as many as
// its access line's db_calls, parse and bind steps not counted, though its judged time sums them
// all; a read with one execute missing, or one more, is lost and its pair with it.
func TestCshapedAttributionDbCalls(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	ms := func(f float64) time.Time { return t0.Add(time.Duration(f * float64(time.Millisecond))) }
	url := "select url, kind from issue_external_links where issue_key = $1 order by url"
	list := cshapedTestList(t, url, "select set_config($1, $2, true)")
	var b strings.Builder
	// A, [10, 30] ms: a parse, a bind and two executes.
	b.WriteString(cshapedPgLog(ms(12), 7, "live", "LOG", "duration: 0.200 ms  parse <unnamed>: "+url))
	b.WriteString(cshapedPgLog(ms(13), 7, "live", "LOG", "duration: 0.100 ms  bind <unnamed>: "+url))
	b.WriteString(cshapedPgLog(ms(14), 7, "live", "LOG", "duration: 0.050 ms  execute <unnamed>: "+url))
	b.WriteString(cshapedPgLog(ms(15), 7, "live", "LOG", "duration: 0.010 ms  execute stmtcache_1: select set_config($1, $2, true)"))
	// B, [100, 120] ms: one execute of the two its db_calls counts.
	b.WriteString(cshapedPgLog(ms(104), 7, "live", "LOG", "duration: 0.050 ms  execute <unnamed>: "+url))
	// C, [200, 220] ms: one execute more than its db_calls.
	b.WriteString(cshapedPgLog(ms(204), 7, "live", "LOG", "duration: 0.050 ms  execute <unnamed>: "+url))
	b.WriteString(cshapedPgLog(ms(205), 7, "live", "LOG", "duration: 0.010 ms  execute stmtcache_1: select set_config($1, $2, true)"))
	b.WriteString(cshapedPgLog(ms(206), 7, "live", "LOG", "duration: 0.010 ms  execute stmtcache_1: select set_config($1, $2, true)"))
	// D, [300, 320] ms: a simple-protocol statement and an execute.
	b.WriteString(cshapedPgLog(ms(304), 7, "live", "LOG", "duration: 0.070 ms  statement: select url, kind from issue_external_links where issue_key = 'PRJC-1' order by url"))
	b.WriteString(cshapedPgLog(ms(305), 7, "live", "LOG", "duration: 0.010 ms  execute stmtcache_1: select set_config($1, $2, true)"))
	var log cshapedStatementLog
	if err := log.read(strings.NewReader(b.String()), "pg.log", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	reads := []*cshapedAttribRead{cshapedTestRead("A", "live", ms(10), 20), cshapedTestRead("B", "live", ms(100), 20),
		cshapedTestRead("C", "live", ms(200), 20), cshapedTestRead("D", "live", ms(300), 20)}
	for _, r := range reads {
		r.DbCalls = 2
	}
	cshapedAssignSteps(reads, log.Steps)
	for i, c := range []struct {
		steps, execs, judged int
		ok                   bool
	}{{4, 2, 360, true}, {1, 1, 50, false}, {3, 3, 70, false}, {2, 2, 80, true}} {
		if r := reads[i]; r.Steps != c.steps || r.Execs != c.execs || r.JudgedUs != c.judged || r.ok() != c.ok {
			t.Errorf("read %s: %d steps, %d executes against db_calls 2, judged %d µs, counts %t; want %d, %d, %d µs, %t",
				r.UA, r.Steps, r.Execs, r.JudgedUs, r.ok(), c.steps, c.execs, c.judged, c.ok)
		}
	}

	plan := cshapedAttribTestPlan(t, 7290, 18)
	a := cshapedAttribSynth{plan: plan, judged: func(r cshapedAttribRow) int { return 30000 + 100*r.minute }, change: func(row cshapedAttribRow, rec *cshapedRead) bool {
		if row.set == cshapedTestFailing && row.minute == 3 && row.side == "head" {
			switch row.pair / 3 {
			case 0:
				rec.DbCalls = 2
			case 1:
				rec.DbCalls = 0
			}
		}
		return true
	}}.judge(t)
	failing := cshapedAttribSetOf(t, a, cshapedTestFailing)
	for k := range 2 {
		if d := failing.Blocks[k].Dropped; !strings.Contains(d, "the first side") || !strings.Contains(d, "holds 9") {
			t.Errorf("block %d with a read whose db_calls is not its executes: dropped %q", k, d)
		}
	}
	if failing.Whole != 16 {
		t.Errorf("%d whole blocks, want 16", failing.Whole)
	}
}

// TestCshapedAttributionUnlisted holds the figure of unlisted steps to the steps of no listed text
// that start inside a read's widened window on its own connection, the backend that ran its issue
// row statement, on its database; another backend's, a loop's whose listed statement counted for the
// read, another database's and a later step are none.
func TestCshapedAttributionUnlisted(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	ms := func(f float64) time.Time { return t0.Add(time.Duration(f * float64(time.Millisecond))) }
	row := "with recursive subjects as (select $1::text as key) select key from subjects"
	list := cshapedTestList(t, row, cshapedTestStatement)
	var b strings.Builder
	b.WriteString(cshapedPgLog(ms(12), 7, "live", "LOG", "duration: 0.500 ms  execute <unnamed>: "+row))
	b.WriteString(cshapedPgLog(ms(20), 7, "live", "LOG", "duration: 0.300 ms  execute <unnamed>: "+cshapedTestStatement))
	b.WriteString(cshapedPgLog(ms(25), 7, "live", "LOG", "duration: 0.100 ms  execute <unnamed>: insert into route_roster (answered) values ($1)"))
	b.WriteString(cshapedPgLog(ms(22), 9, "live", "LOG", "duration: 0.200 ms  execute <unnamed>: "+cshapedTestStatement))
	b.WriteString(cshapedPgLog(ms(23), 9, "live", "LOG", "duration: 0.100 ms  execute <unnamed>: insert into public.issue_backlink_counts (count) values ($1)"))
	b.WriteString(cshapedPgLog(ms(30), 8, "live", "LOG", "duration: 0.100 ms  execute <unnamed>: select now()"))
	b.WriteString(cshapedPgLog(ms(30), 7, "live_b", "LOG", "duration: 0.100 ms  execute <unnamed>: select now()"))
	b.WriteString(cshapedPgLog(ms(50), 7, "live", "LOG", "duration: 0.100 ms  execute <unnamed>: select now()"))
	var log cshapedStatementLog
	if err := log.read(strings.NewReader(b.String()), "pg.log", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	read := cshapedTestRead("R", "live", ms(10), 30)
	reads := []*cshapedAttribRead{read}
	cshapedAssignSteps(reads, log.Steps)
	cshapedCountUnlisted(reads, log.Steps)
	if read.Execs != 3 || read.Unlisted != 1 {
		t.Errorf("%d executes, %d unlisted steps, want 3 and the roster's insert alone", read.Execs, read.Unlisted)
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
// transaction that sends a loop's write and such a write outside one, and a count statement, alone or
// in a transaction, outside the windows of the reads whose connection its backend is. A backend that
// ran a read's issue row statement inside its window is that read's connection inside its window
// only: its count statement there is not listed, alone or in a transaction, and a count statement in
// a transaction on it after the window is. A transaction begun and committed through the extended
// protocol, as a pgx batch sends it, is one too. The reporter's write of the definition is not
// listed; a loop's count statement inside a read's window counts for that read.
func TestCshapedAttributionLoops(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	ms := func(f float64) time.Time { return t0.Add(time.Duration(f * float64(time.Millisecond))) }
	count := "select to_id, count(*)::int from (select r.to_id from refs r where r.to_kind = 'issue' and r.to_id = $1 offset 0) edge (to_id) group by to_id"
	row := "with recursive subjects as (select $1::text as key) select key from subjects"
	list := cshapedTestList(t, count, row)
	var b strings.Builder
	// The fill's count, in a read's window [100, 150] ms.
	b.WriteString(cshapedPgLog(ms(101), 300, "live", "LOG", "duration: 0.010 ms  statement: begin isolation level repeatable read"))
	b.WriteString(cshapedPgLog(ms(102), 300, "live", "LOG", "duration: 0.200 ms  execute <unnamed>: with held as (select c.issue_key from public.issue_backlink_count_claims c where c.issue_key = $1 for update skip locked) update public.issue_backlink_count_claims c set issue_key = held.issue_key from held where c.issue_key = held.issue_key"))
	b.WriteString(cshapedPgLog(ms(130), 300, "live", "LOG", "duration: 20.000 ms  execute <unnamed>: "+count))
	b.WriteString(cshapedPgLog(ms(131), 300, "live", "LOG", "duration: 0.300 ms  execute <unnamed>: insert into public.issue_backlink_counts (issue_key, definition_id, part, count) select $1, $2, p.part, p.count from p"))
	b.WriteString(cshapedPgLog(ms(132), 300, "live", "LOG", "duration: 0.020 ms  statement: commit"))
	// The fill's claims, outside a transaction.
	b.WriteString(cshapedPgLog(ms(400), 301, "live", "LOG", "duration: 0.150 ms  execute <unnamed>: insert into public.issue_backlink_count_claims (issue_key) select k.key from unnest($1::text[]) k (key)"))
	// The read's issue row and its own count outside a transaction; after its window, on its
	// connection, a count in a transaction.
	b.WriteString(cshapedPgLog(ms(105), 302, "live", "LOG", "duration: 1.000 ms  execute <unnamed>: "+row))
	b.WriteString(cshapedPgLog(ms(140), 302, "live", "LOG", "duration: 25.000 ms  execute <unnamed>: "+count))
	b.WriteString(cshapedPgLog(ms(600), 302, "live", "LOG", "duration: 0.010 ms  statement: begin"))
	b.WriteString(cshapedPgLog(ms(620), 302, "live", "LOG", "duration: 15.000 ms  execute <unnamed>: "+count))
	b.WriteString(cshapedPgLog(ms(621), 302, "live", "LOG", "duration: 0.010 ms  statement: commit"))
	// The reporter's write of the definition and an idle transaction.
	b.WriteString(cshapedPgLog(ms(500), 303, "live", "LOG", "duration: 0.010 ms  statement: begin isolation level read committed"))
	b.WriteString(cshapedPgLog(ms(501), 303, "live", "LOG", "duration: 0.100 ms  execute <unnamed>: update public.issue_backlink_count_definitions set seen_at = pg_catalog.now() where id = $1"))
	b.WriteString(cshapedPgLog(ms(502), 303, "live", "LOG", "duration: 0.010 ms  statement: commit"))
	// A loop's count outside a transaction, on no read's connection.
	b.WriteString(cshapedPgLog(ms(720), 304, "live", "LOG", "duration: 12.000 ms  execute <unnamed>: "+count))
	// A loop's count in a transaction a pgx batch sends: every statement parsed first, then each bound
	// and executed, begin and commit too.
	b.WriteString(cshapedPgLog(ms(800.0), 305, "live", "LOG", "duration: 0.100 ms  parse stmtcache_b: begin"))
	b.WriteString(cshapedPgLog(ms(800.1), 305, "live", "LOG", "duration: 0.100 ms  parse stmtcache_c: "+count))
	b.WriteString(cshapedPgLog(ms(800.2), 305, "live", "LOG", "duration: 0.100 ms  parse stmtcache_e: commit"))
	b.WriteString(cshapedPgLog(ms(800.3), 305, "live", "LOG", "duration: 0.010 ms  bind stmtcache_b: begin"))
	b.WriteString(cshapedPgLog(ms(800.4), 305, "live", "LOG", "duration: 0.010 ms  execute stmtcache_b: begin"))
	b.WriteString(cshapedPgLog(ms(800.5), 305, "live", "LOG", "duration: 0.010 ms  bind stmtcache_c: "+count))
	b.WriteString(cshapedPgLog(ms(812), 305, "live", "LOG", "duration: 10.000 ms  execute stmtcache_c: "+count))
	b.WriteString(cshapedPgLog(ms(812.1), 305, "live", "LOG", "duration: 0.010 ms  bind stmtcache_e: commit"))
	b.WriteString(cshapedPgLog(ms(812.2), 305, "live", "LOG", "duration: 0.010 ms  execute stmtcache_e: commit"))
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
		got = append(got, fmt.Sprintf("%d %d %s %s", l.Pair, l.Pid, l.Kind, l.CountedFor))
	}
	want := []string{"4 300 statement ", "4 300 execute ", "4 300 execute cs26-h-minute-4-PRJC-1-noform-1", "4 300 execute ", "4 300 statement ", "5 301 execute ",
		"5 302 statement ", "5 302 execute ", "5 302 statement ", "5 304 execute ",
		"5 305 parse ", "5 305 execute ", "5 305 bind ", "5 305 execute ", "5 305 bind ", "5 305 execute "}
	if !slices.Equal(got, want) {
		t.Errorf("loop steps %q, want %q", got, want)
	}
	if read.JudgedUs != 1000+20000+25000 || read.Steps != 3 {
		t.Errorf("the read took %d µs over %d steps, want its issue row, its count and the fill's, 46000 over 3", read.JudgedUs, read.Steps)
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
// CHECKPOINT, then the boundary waits for a quiet 10 s window: from a snapshot of every table's
// autovacuum and autoanalyze counts in every database of both instances (each snapshot's
// AUTOVACUUM-COUNTS line names them), no autovacuum worker at a check a second apart, no count moved
// at its end, and no worker at one more check after that snapshot (its AUTOVACUUM-END-CHECK line).
// A worker seen starts a new window, a count moved starts one from the snapshot that saw it, and
// after more than 1,800 s the wait ends unquiet; both take one more CHECKPOINT where a worker ran or
// a count moved; its BOUNDARY line, with the workers seen and the counts that moved, goes to the
// file the judge reads; a worker list or counts it cannot read stop the Job.
func TestCshapedScriptAttributionBoundary(t *testing.T) {
	t.Parallel()
	fn := ""
	for _, f := range []string{"live_av_workers", "live_av_counts", "live_av_moved", "live_boundary"} {
		fn += cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", f)
	}
	// P1 runs a worker at the polls BUSY1 lists, P2 at those BUSY2 lists; each sleep moves the clock
	// STEP ms; past 200 polls the worker list fails, so a wait that never ends stops. A P1 table's
	// autovacuum count is the number of polls in MOVES1 already made (all: every poll), a P2 table's
	// the same of MOVES2; another P2 table's counts never move.
	const stubs = `
busy() { [ "$1" = all ] || [[ " $1 " == *" $2 "* ]]; }
made() { local n m k=0; n=$(cat "$POLLS"); [ "$1" != all ] || { echo "$n"; return; }; for m in $1; do [ "$m" -gt "$n" ] || k=$((k + 1)); done; echo $k; }
q() {
  case $2 in
    checkpoint) echo "checkpoint $1" >&2 ;;
    *"'autovacuum worker'"*)
      [ -z "$Q_FAILS" ] || return 1
      n=$(cat "$POLLS")
      if [ "$1" = postgres ]; then
        n=$((n + 1))
        echo "$n" > "$POLLS"
        echo poll >&2
        [ "$n" -le 200 ] || return 1
        if busy "$BUSY1" "$n"; then echo P1:42:live; fi
      elif busy "$BUSY2" "$n"; then
        echo P2:7:head_b
      fi ;;
    *) echo "q $1 $2" >&2; return 1 ;;
  esac
}
pg_port() { case $1 in *_b) echo 5433 ;; *) echo 5432 ;; esac; }
psql() {
  local port db sql
  while [ $# -gt 0 ]; do case $1 in -p) port=$2; shift ;; -d) db=$2; shift ;; -c) sql=$2; shift ;; esac; shift; done
  case $port:$sql in
    5432:*pg_database*) printf 'postgres\nlive\n' ;;
    5433:*pg_database*) printf 'admin_b\nhead_b\nlive_b\n' ;;
    *pg_stat_all_tables*)
      [ -z "$C_FAILS" ] || return 1
      case $port:$db in
        5432:live) m=$(made "$MOVES1"); [ "$m" = 0 ] || echo "P1:live:public.issue_backlink_counts $m 0" ;;
        5433:head_b) echo "P2:head_b:public.duty_passes $(made "$MOVES2") 3" ;;
        5433:live_b) echo "P2:live_b:pg_catalog.pg_class 2 5" ;;
      esac ;;
    *) echo "psql $port $db $sql" >&2; return 1 ;;
  esac
}
CLOCK=5000000
now_ms() { NOW_MS=$CLOCK; }
sleep() { CLOCK=$((CLOCK + STEP)); }
say() { echo "say $*"; }
fail() { echo "FAILED $*"; exit 1; }
`
	// steps spells the output: k both checkpoints, c a snapshot of the counts, pN N polls, e the check
	// after a matching snapshot finding no worker, E that check finding P1's.
	steps := func(spec, line string) []string {
		var out []string
		for _, s := range strings.Fields(spec) {
			switch {
			case s == "k":
				out = append(out, "checkpoint postgres", "checkpoint admin_b")
			case s == "c":
				out = append(out, "say AUTOVACUUM-COUNTS pair=3 databases=[P1:postgres,live P2:admin_b,head_b,live_b]")
			case s == "e":
				out = append(out, "poll", "say AUTOVACUUM-END-CHECK pair=3 workers=[]")
			case s == "E":
				out = append(out, "poll", "say AUTOVACUUM-END-CHECK pair=3 workers=[P1:42:live]")
			default:
				n, err := strconv.Atoi(s[1:])
				if err != nil {
					t.Fatal(err)
				}
				for range n {
					out = append(out, "poll")
				}
			}
		}
		if strings.HasPrefix(line, "FAILED") {
			return append(out, line)
		}
		return append(out, "say "+line)
	}
	const p1Moved, p2Moved = "P1:live:public.issue_backlink_counts:vacuum=0->", "P2:head_b:public.duty_passes:vacuum=0->1,analyze=3->3"
	for _, c := range []struct {
		name, busy1, busy2, moves1, moves2, step, fails string
		spec, line                                      string
	}{
		{"quiet throughout", "", "", "", "", "1000", "", "k c p11 c e",
			"BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[] autovacuum_counts_moved=[] waited=10s quiet=yes"},
		{"workers at first", "1 2", "1", "", "", "1000", "", "k c p3 c p10 c e k",
			"BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[P1:42:live P2:7:head_b] autovacuum_counts_moved=[] waited=12s quiet=yes"},
		{"a worker within the 10 s", "1 6", "", "", "", "1000", "", "k c p2 c p5 c p10 c e k",
			"BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[P1:42:live] autovacuum_counts_moved=[] waited=16s quiet=yes"},
		{"a worker during the end snapshot", "12", "", "", "", "1000", "", "k c p11 c E p1 c p10 c e k",
			"BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[P1:42:live] autovacuum_counts_moved=[] waited=21s quiet=yes"},
		{"never quiet", "all", "", "", "", "60000", "", "k c p32 c k",
			"BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[P1:42:live] autovacuum_counts_moved=[] waited=1860s quiet=no"},
		{"a P2 worker between two checks", "", "", "", "5", "1000", "", "k c p11 c p10 c e k",
			"BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[] autovacuum_counts_moved=[" + p2Moved + "] waited=20s quiet=yes"},
		{"a P1 worker between two checks", "", "", "3", "", "1000", "", "k c p11 c p10 c e k",
			"BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[] autovacuum_counts_moved=[" + p1Moved + "1,analyze=0->0] waited=20s quiet=yes"},
		{"counts moving throughout", "", "", "all", "", "60000", "", "k c p1" + strings.Repeat(" p1 c", 31) + " c k",
			"BOUNDARY pair=3 checkpoint=P1,P2 autovacuum_workers_seen=[] autovacuum_counts_moved=[" + p1Moved + "32,analyze=0->0] waited=1860s quiet=no"},
		{"no worker list", "", "", "", "", "1000", "Q_FAILS=1", "k c", "FAILED read the autovacuum workers before pair 3: FAILED read P1's autovacuum workers"},
		{"no counts", "", "", "", "", "1000", "C_FAILS=1", "k", "FAILED read the autovacuum counts before pair 3"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(dir+"/polls", []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		env := []string{"POLLS=" + dir + "/polls", "BUSY1=" + c.busy1, "BUSY2=" + c.busy2, "MOVES1=" + c.moves1, "MOVES2=" + c.moves2, "STEP=" + c.step, "Q_FAILS=", "C_FAILS="}
		if c.fails != "" {
			env = append(env, c.fails)
		}
		got := cshapedScriptRun(t, stubs+strings.ReplaceAll(fn, "/work/", dir+"/")+"live_boundary 3\n", env...)
		if want := steps(c.spec, c.line); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, want)
		}
		kept, _ := os.ReadFile(dir + "/attribution-boundaries.log")
		if want := c.line + "\n"; strings.HasPrefix(c.line, "FAILED") && len(kept) != 0 || !strings.HasPrefix(c.line, "FAILED") && string(kept) != want {
			t.Errorf("%s: the judge's BOUNDARY file holds %q, want %q", c.name, kept, c.line)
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

// TestCshapedScriptAttributionSmallEvidence runs the Job script's evidence trap for the attribution
// Job under set -euo pipefail on a failing exit: the small archive is uploaded first, on its own,
// named by its line with its object, generation and sha256, holding the per-read table, the judge's
// output, the plan printout and the pg_stat_statements snapshots and nothing else; then the evidence
// archive, with the script's exit status. An upload of the small archive that fails says so, and an
// unset name in the trap stops nothing: the evidence archive still follows.
func TestCshapedScriptAttributionSmallEvidence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, f := range []string{"attribution-reads.tsv", "attribution.out", "plan-printout.txt", "trace-h-minute-0.txt", "trace-b-minute-0.txt",
		"pg.log", "pg-b.log", "attribution.json", "client-h-minute-0.tsv"} {
		if err := os.WriteFile(dir+"/"+f, []byte(f+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fn := cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_small_evidence") + cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "live_attribution_evidence_trap")
	const stubs = `set -euo pipefail
SHAPED_OUTPUT=out/infra/infra-7290/shaped/pod-x COPY_BUCKET=bucket-x
say() { echo "say $*"; }
gcs_curl() {
  local a prev='' src='' url=''
  [ -z "$UPLOAD_FAILS" ] || return 1
  for a; do [ "$prev" != -T ] || src=$a; prev=$a; url=$a; done
  cp "$src" "$KEPT/uploaded.tar.gz"
  echo "upload ${url##*name=}" >&2
  printf '{"generation":"1797999"}'
}
preserve_shaped_evidence() { local status=$?; echo "upload evidence.tar.gz script_exit=$status"; }
`
	const call = "live_attribution_evidence_trap\nexit 3\n"
	body := stubs + strings.ReplaceAll(fn, "/work/", dir+"/") + call
	kept := t.TempDir()
	got := cshapedScriptRun(t, body, "KEPT="+kept, "UPLOAD_FAILS=")
	data, err := os.ReadFile(kept + "/uploaded.tar.gz")
	if err != nil {
		t.Fatalf("no small archive uploaded: %q", got)
	}
	files := "attribution-reads.tsv attribution.out plan-printout.txt trace-b-minute-0.txt trace-h-minute-0.txt"
	want := []string{
		"upload out%2Finfra%2Finfra-7290%2Fshaped%2Fpod-x%2Fattribution-small.tar.gz",
		fmt.Sprintf("say EVIDENCE-SMALL gs://bucket-x/out/infra/infra-7290/shaped/pod-x/attribution-small.tar.gz generation=1797999 sha256=%x bytes=%d files=%s",
			sha256.Sum256(data), len(data), files),
		"upload evidence.tar.gz script_exit=3",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the evidence trap:\n got %q\nwant %q", got, want)
	}
	members, err := exec.Command("tar", "-tzf", kept+"/uploaded.tar.gz").Output()
	if err != nil || strings.Join(strings.Fields(string(members)), " ") != files {
		t.Errorf("the small archive holds %q (%v), want %s", members, err, files)
	}
	got = cshapedScriptRun(t, body, "KEPT="+t.TempDir(), "UPLOAD_FAILS=1")
	if want := []string{"say EVIDENCE-SMALL FAILED upload", "upload evidence.tar.gz script_exit=3"}; !slices.Equal(got, want) {
		t.Errorf("the evidence trap with the small upload failing:\n got %q\nwant %q", got, want)
	}
	got = cshapedScriptRun(t, strings.TrimSuffix(body, call)+"unset SHAPED_OUTPUT\n"+call, "KEPT="+t.TempDir(), "UPLOAD_FAILS=")
	if len(got) == 0 || got[len(got)-1] != "upload evidence.tar.gz script_exit=3" {
		t.Errorf("the evidence trap with SHAPED_OUTPUT unset: %q, want the evidence archive's upload last", got)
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

// TestCshapedPlaceAttribution runs place-attribution.sh with stand-ins for kubectl, submit.sh and the
// follower: six tries in all; each of the first five deleted where it lands on another machine type
// or has no node after 30 minutes; each delete checked, the Job gone from the manager and its pod
// from the worker cluster, and made again where the check fails; the runner stopped, exit 2, where
// three deletes leave one unconfirmed; the sixth try kept where it lands.
func TestCshapedPlaceAttribution(t *testing.T) {
	t.Parallel()
	// A Job of a try in STUCK is never deleted, and a delete of a try in FLAKY fails the first time;
	// the pod of a try in LINGER outlasts its Job's first delete; a try in NONODE gets no node; from
	// try TYPE_AT on, tries land on c4d-highmem-96.
	const kubectl = `#!/usr/bin/env bash
st=$STUB_DIR
echo "kubectl $*" >> "$st/calls.log"
n=$(cat "$st/n" 2> /dev/null || echo 0) args="$*"
named() { sed -E "s/.*$1 ([^ ]+).*/\1/" <<< "$2"; }
case "$*" in
  *"delete job "*)
    job=$(named 'delete job' "$*") t=${job##*try}
    d=$(($(cat "$st/deletes-$job" 2> /dev/null || echo 0) + 1))
    echo "$d" > "$st/deletes-$job"
    if [[ " $FLAKY " == *" $t "* ]] && [ "$d" = 1 ]; then exit 1; fi
    [[ " $STUCK " == *" $t "* ]] || touch "$st/gone-$job" ;;
  *"get job "*) job=$(named 'get job' "$*"); [ -e "$st/gone-$job" ] || echo "job.batch/$job" ;;
  *spec.nodeName*) [[ " $NONODE " == *" $n "* ]] || printf node-%s "$n" ;;
  *metadata.name*) printf pod-%s "$n" ;;
  *"get pods -l"*)
    job=${args##*job-name=} job=${job%% *}
    if [ ! -e "$st/gone-$job" ] || { [[ " $LINGER " == *" ${job##*try} "* ]] && [ "$(cat "$st/deletes-$job")" -lt 2 ]; }; then echo "pod/$job-x"; fi ;;
  *"get nodes -l"*) echo node/zone-b-node ;;
  *instance-type*) if [ "$n" -ge "$TYPE_AT" ]; then printf c4d-highmem-96; else printf n2d-standard-64; fi ;;
  *zone*) printf us-west1-a ;;
  *gke-nodepool*) printf nap-x ;;
  *"logs pod/"*) echo "CSHAPED-V26-JOB pod=pod-$n node=node-$n cpu='AMD EPYC 9B45'" ;;
esac
`
	const submit = `#!/usr/bin/env bash
n=$(($(cat "$STUB_DIR/n" 2> /dev/null || echo 0) + 1))
echo "$n" > "$STUB_DIR/n"
echo "infra-7290-cshaped-h14-attribution-try$n cpu: run 16 16;"
`
	write := func(path, body string, mode os.FileMode) {
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, typeAt, noNode, stuck, flaky, linger string
		code                                       int
		want                                       []string
		deletes                                    map[int]int
	}{
		{"c4d at the third try", "3", "", "", "", "", 0, []string{"1 type deleted", "2 type deleted", "3 kept", "3 job line"}, map[int]int{1: 1, 2: 1}},
		{"never c4d", "99", "", "", "", "", 0, []string{"1 type deleted", "2 type deleted", "3 type deleted", "4 type deleted", "5 type deleted", "6 kept", "6 job line"},
			map[int]int{1: 1, 2: 1, 3: 1, 4: 1, 5: 1, 6: 0}},
		{"no node at the second try", "4", "2", "", "", "", 0, []string{"1 type deleted", "2 no node deleted", "3 type deleted", "4 kept", "4 job line"}, map[int]int{2: 1}},
		{"a delete never confirmed", "99", "", "2", "", "", 2, []string{"1 type deleted", "2 stopped"}, map[int]int{1: 1, 2: 3}},
		{"a delete failing once", "2", "", "", "1", "", 0, []string{"1 type deleted", "2 kept", "2 job line"}, map[int]int{1: 2}},
		{"a pod outlasting its Job", "2", "", "", "", "1", 0, []string{"1 type deleted", "2 kept", "2 job line"}, map[int]int{1: 2}},
	} {
		dir := t.TempDir()
		if err := os.Mkdir(dir+"/bin", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir+"/out", 0o755); err != nil {
			t.Fatal(err)
		}
		write(dir+"/bin/kubectl", kubectl, 0o755)
		write(dir+"/bin/sleep", "#!/bin/sh\n", 0o755)
		write(dir+"/submit.sh", submit, 0o644)
		write(dir+"/follow.sh", "echo follow \"$@\"\n", 0o644)
		write(dir+"/job.json", "{}\n", 0o644)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		cmd := exec.CommandContext(ctx, "bash", "cshaped/place-attribution.sh", dir+"/job.json", dir+"/out")
		cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"), "STUB_DIR="+dir, "TMPDIR="+dir,
			"PLACE_SUBMIT="+dir+"/submit.sh", "PLACE_FOLLOW="+dir+"/follow.sh",
			"TYPE_AT="+c.typeAt, "NONODE="+c.noNode, "STUCK="+c.stuck, "FLAKY="+c.flaky, "LINGER="+c.linger)
		out, err := cmd.CombinedOutput()
		cancel()
		code := cmd.ProcessState.ExitCode()
		log, _ := os.ReadFile(dir + "/out/place-attribution.log")
		var got []string
		for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
			f := strings.Fields(line)
			tag := "?"
			switch {
			case len(f) < 2:
			case strings.HasSuffix(line, " kept"):
				tag = "kept"
			case strings.Contains(line, " pod=pod-"):
				tag = "job line"
			case strings.HasSuffix(line, "another machine type, before any read; deleted and checked"):
				tag = "type deleted"
			case strings.HasSuffix(line, "no node after 30 min; deleted and checked"):
				tag = "no node deleted"
			case strings.Contains(line, "; FAILED: three deletes"):
				tag = "stopped"
			}
			if len(f) > 1 {
				got = append(got, f[1]+" "+tag)
			}
		}
		if !slices.Equal(got, c.want) || code != c.code {
			t.Errorf("%s: exit %d (%v), log %q, want exit %d and %q\n%s\n%s", c.name, code, err, got, c.code, c.want, log, out)
		}
		for try, n := range c.deletes {
			data, _ := os.ReadFile(fmt.Sprintf("%s/deletes-infra-7290-cshaped-h14-attribution-try%d", dir, try))
			if got := strings.TrimSpace(string(data)); got != strconv.Itoa(n) && !(n == 0 && got == "") {
				t.Errorf("%s: try %d deleted %q times, want %d", c.name, try, got, n)
			}
		}
	}
}

func TestCshapedAttributionReuseHistories(t *testing.T) {
	row := "with recursive subjects as (select $1::text as key) select key from subjects"
	list := cshapedTestList(t, row, "select 1")
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	line := func(ms, pid int, db, kind, text string) string {
		return cshapedPgLog(t0.Add(time.Duration(ms)*time.Millisecond), pid, db, "LOG", "duration: 0.100 ms  "+kind+" same: "+text)
	}
	var log cshapedStatementLog
	log.reuse = &cshapedReuseLog{}
	first := line(1, 7, "live", "parse", row) + line(2, 7, "live", "bind", row) +
		strings.Replace(line(3, 7, "live", "execute", row), "execute same:", "execute same/C_1:", 1) + line(12, 7, "live", "bind", row) +
		strings.Replace(line(13, 7, "live", "execute", row), "execute same:", "execute same/C_2:", 1) + line(14, 7, "base_a", "bind", row) +
		line(15, 8, "live", "bind", row) + line(16, 7, "live", "parse", row) +
		line(17, 7, "live", "bind", row) + line(18, 7, "live", "execute", row) +
		line(19, 7, "live", "parse", "select 1") + line(20, 7, "live", "bind", row)
	if err := log.read(strings.NewReader(first), "P1", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	if err := log.read(strings.NewReader(line(114, 7, "live", "bind", row)), "P2", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range log.reuse.events {
		h := log.reuse.histories[e.history]
		got = append(got, fmt.Sprintf("%s/%s/%d/%s/%d/%s/%s/%d", h.log, h.db, h.pid, h.name, h.epoch, h.coverage, e.kind, e.position))
	}
	want := []string{
		"P1/live/7/same/1/observed_parse/parse/0",
		"P1/live/7/same/1/observed_parse/bind/1",
		"P1/live/7/same/1/observed_parse/execute/1",
		"P1/live/7/same/1/observed_parse/bind/2",
		"P1/live/7/same/1/observed_parse/execute/2",
		"P1/base_a/7/same/6/left_censored/bind/1",
		"P1/live/8/same/7/left_censored/bind/1",
		"P1/live/7/same/8/observed_parse/parse/0",
		"P1/live/7/same/8/observed_parse/bind/1",
		"P1/live/7/same/8/observed_parse/execute/1",
		"P1/live/7/same/12/unknown/bind/1",
		"P2/live/7/same/1/left_censored/bind/1",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("histories:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	r := cshapedTestRead("judged", "live", t0.Add(10*time.Millisecond), 3)
	r.read = cshapedRead{Issue: "PRJC-1", Form: "noform", Pair: 0, Side: "head"}
	assigned := cshapedAssignSteps([]*cshapedAttribRead{r}, log.Steps)
	a := cshapedAttribution{reads: []*cshapedAttribRead{r}, assigned: assigned}
	var events, reads strings.Builder
	if err := a.writeReuse(&events, &reads, log.reuse); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(events.String(), "\t2\tjudged\t") || !strings.Contains(events.String(), "\tunassigned\t") {
		t.Fatalf("reuse positions must include the bind outside the window: %s", events.String())
	}
	if !strings.Contains(reads.String(), "\tmatched\t1\t") {
		t.Fatalf("one judged row bind must match: %s", reads.String())
	}
	if !strings.Contains(events.String(), "\tsame/C_1\n") || !strings.Contains(events.String(), "\tsame/C_2\n") {
		t.Fatalf("raw execute names must retain their portals: %s", events.String())
	}
}

func TestCshapedAttributionReuseCoverage(t *testing.T) {
	row := "with recursive subjects as (select $1::text as key) select key from subjects"
	list := cshapedTestList(t, row)
	t0 := time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)
	body := cshapedPgLog(t0.Add(12*time.Millisecond), 7, "live", "LOG", "duration: 0.100 ms  bind same: "+row) +
		cshapedPgLog(t0.Add(13*time.Millisecond), 8, "live", "LOG", "duration: 0.100 ms  bind same: "+row)
	log := cshapedStatementLog{reuse: &cshapedReuseLog{}}
	if err := log.read(strings.NewReader(body), "P1", cshapedTestDBNames(), list); err != nil {
		t.Fatal(err)
	}
	ambiguous := cshapedTestRead("two", "live", t0.Add(10*time.Millisecond), 5)
	missing := cshapedTestRead("none", "live", t0.Add(30*time.Millisecond), 5)
	rs := []*cshapedAttribRead{ambiguous, missing}
	a := cshapedAttribution{reads: rs, assigned: cshapedAssignSteps(rs, log.Steps)}
	var events, reads strings.Builder
	if err := a.writeReuse(&events, &reads, log.reuse); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(reads.String(), "\tambiguous\t2\t"); n != 2 {
		t.Fatalf("two candidate binds must remain ambiguous, got %d: %s", n, reads.String())
	}
	if n := strings.Count(reads.String(), "\tmissing\t0\t"); n != 1 {
		t.Fatalf("one missing read must stay missing, got %d: %s", n, reads.String())
	}
	log = cshapedStatementLog{reuse: &cshapedReuseLog{}}
	err := log.read(&cshapedReuseBrokenReader{body: strings.NewReader(body)}, "broken", cshapedTestDBNames(), list)
	if err == nil || !strings.Contains(err.Error(), "raw stream failed") {
		t.Fatalf("raw stream error was not retained: %v", err)
	}
}

type cshapedReuseBrokenReader struct{ body *strings.Reader }

func (r *cshapedReuseBrokenReader) Read(p []byte) (int, error) {
	if r.body.Len() == 0 {
		return 0, fmt.Errorf("raw stream failed")
	}
	return r.body.Read(p)
}

func TestCshapedAttributionReuseFile(t *testing.T) {
	plan := cshapedAttribTestPlan(t, 7290, 1)
	args, dir := cshapedAttribFiles(t, cshapedAttribSynth{plan: plan, judged: func(cshapedAttribRow) int { return 30000 }})
	run := func(extra ...string) (string, []byte, []byte) {
		var out strings.Builder
		all := append(slices.Clone(args), "-out", dir+"/judge.json", "-reads-table", dir+"/judge.tsv")
		if err := cshapedAttributionMain(append(all, extra...), &out); err != nil {
			t.Fatal(err)
		}
		js, err := os.ReadFile(dir + "/judge.json")
		if err != nil {
			t.Fatal(err)
		}
		table, err := os.ReadFile(dir + "/judge.tsv")
		if err != nil {
			t.Fatal(err)
		}
		return out.String(), js, table
	}
	out, js, table := run()
	out2, js2, table2 := run("-reuse-prefix", dir+"/reuse")
	if out != out2 || !bytes.Equal(js, js2) || !bytes.Equal(table, table2) {
		t.Fatal("reuse diagnostic changed judge output")
	}
	data, err := os.ReadFile(dir + "/reuse-reads.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\tmissing\t0\t"); n != 360 {
		t.Fatalf("missing row-bind coverage = %d, want 360", n)
	}
	var bad strings.Builder
	err = cshapedAttributionMain(append(slices.Clone(args), "-reuse-prefix", dir+"/absent/reuse"), &bad)
	if err == nil || bad.Len() != 0 {
		t.Fatalf("unwritable diagnostic: error %v, printed %d bytes", err, bad.Len())
	}
	if fixture := os.Getenv("CSHAPED_REUSE_FIXTURE"); fixture != "" {
		var events strings.Builder
		all := append(slices.Clone(args), "-reuse-prefix", fixture+"/reuse")
		if err := cshapedAttributionMain(all, &events); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fixture+"/fixture.out", []byte(events.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
