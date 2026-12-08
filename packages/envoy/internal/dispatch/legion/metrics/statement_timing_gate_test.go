// statement_timing_gate_test.go holds the gate and the quantiles of the measurements of
// statement_timing_test.go (TestStatementTimings, TestEventInsertCost), and their tests, which
// need no database: the measurements need the seeded database DISPATCH_BENCH_DATABASE_URL names,
// which CI never starts, and build only under the benchdb tag, where these run in every build.
package metrics

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/benchtime"
)

// measuredPlan is one plan of a reading: its name as the summary table prints it and benchtime's
// reading of it.
type measuredPlan struct {
	name string
	benchtime.PlanBuffers
}

// plansOf names the two plans of a reading in the order benchtime holds them.
func plansOf(buffers benchtime.Buffers) []measuredPlan {
	return []measuredPlan{{"custom", buffers.ForValues}, {"generic", buffers.Generic}}
}

// buffersNotBelow describes each plan under which the new statement's top node does not read fewer
// shared buffers than main's text did, one line each, and none where it reads fewer under both:
// the gate of TestStatementTimings, as benchtime.Runner.PairBuffers holds a pair of texts to it.
func buffersNotBelow(name string, main, head benchtime.Buffers) []string {
	var failures []string
	mainPlans := plansOf(main)
	for number, plan := range plansOf(head) {
		if before := mainPlans[number]; plan.Shared() >= before.Shared() {
			failures = append(failures, fmt.Sprintf("%s: under the %s plan the new statement reads %d shared buffers at its top node, not below main's %d",
				name, plan.name, plan.Shared(), before.Shared()))
		}
	}
	return failures
}

// medianTime is the median of times, the mean of the two in the middle where their number is even.
func medianTime(times []time.Duration) time.Duration {
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

// percentileTime is the nearest-rank percentile of times: the smallest time at or above percent of
// them.
func percentileTime(times []time.Duration, percent int) time.Duration {
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	rank := (percent*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}

// The median and the 95th percentile the insert-cost table prints are the nearest-rank and the
// middle ones: a list of 200 readings has its 95th percentile at the 190th, and its median is the
// mean of the 100th and 101st.
func TestInsertCostQuantiles(t *testing.T) {
	t.Parallel()
	times := make([]time.Duration, 0, 200)
	for i := 200; i >= 1; i-- {
		times = append(times, time.Duration(i)*time.Millisecond)
	}
	if got, want := medianTime(times), 100500*time.Microsecond; got != want {
		t.Errorf("the median of 1..200 ms is %v, want %v", got, want)
	}
	if got, want := percentileTime(times, 95), 190*time.Millisecond; got != want {
		t.Errorf("the 95th percentile of 1..200 ms is %v, want %v", got, want)
	}
	if got, want := medianTime(times[:3]), 199*time.Millisecond; got != want {
		t.Errorf("the median of 200, 199, 198 ms is %v, want %v", got, want)
	}
	if got, want := percentileTime(times[:1], 95), 200*time.Millisecond; got != want {
		t.Errorf("the 95th percentile of one reading is %v, want that reading, %v", got, want)
	}
	if times[0] != 200*time.Millisecond {
		t.Errorf("the quantiles sorted their caller's list: it starts with %v", times[0])
	}
}

// TestTheBufferGateFailsWhereTheNewTextReadsNoFewerThanMains holds TestStatementTimings' gate to
// its words: the new statement must read fewer shared buffers at its top node than main's text
// under each plan, so a plan where it reads as many, or more, is a failure of its own, and one plan
// below main's does not cover the other. The controls are those readings: equal, above, and one
// plan below with the other not, each of which must be reported.
func TestTheBufferGateFailsWhereTheNewTextReadsNoFewerThanMains(t *testing.T) {
	t.Parallel()
	reading := func(shared int64) benchtime.PlanBuffers { return benchtime.PlanBuffers{Hit: shared - 1, Read: 1} }
	buffers := func(custom, generic int64) benchtime.Buffers {
		return benchtime.Buffers{ForValues: reading(custom), Generic: reading(generic)}
	}
	main := buffers(289, 289)
	if failures := buffersNotBelow("readStatusMarks", main, buffers(140, 145)); len(failures) != 0 {
		t.Errorf("a statement reading 140 and 145 buffers against main's 289 is reported: %v", failures)
	}
	for _, control := range []struct {
		name          string
		head          benchtime.Buffers
		failingPlans  []string
		readingsBelow string
	}{
		{"as many buffers under both plans", buffers(289, 289), []string{"custom", "generic"}, "none"},
		{"more buffers under both plans", buffers(300, 400), []string{"custom", "generic"}, "none"},
		{"fewer under the custom plan alone", buffers(100, 289), []string{"generic"}, "the custom plan"},
		{"fewer under the generic plan alone", buffers(289, 100), []string{"custom"}, "the generic plan"},
	} {
		failures := buffersNotBelow("readAskTurns", main, control.head)
		if len(failures) != len(control.failingPlans) {
			t.Errorf("%s (below main's under %s): %d plans are reported, want %d: %v", control.name, control.readingsBelow, len(failures), len(control.failingPlans), failures)
			continue
		}
		for number, plan := range control.failingPlans {
			if !strings.Contains(failures[number], "under the "+plan+" plan") {
				t.Errorf("%s: failure %d is %q, want one for the %s plan", control.name, number+1, failures[number], plan)
			}
		}
	}
}
