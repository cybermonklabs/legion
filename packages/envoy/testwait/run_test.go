package testwait

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAlarmSpanShortensTheTimeoutToWhatIsLeftOfTheOuterDeadline(t *testing.T) {
	for _, tc := range []struct {
		name          string
		current, left time.Duration
		want          time.Duration
		wantShorter   bool
	}{
		{name: "a longer flag", current: 480 * time.Second, left: 445*time.Second + 123456789, want: 445123 * time.Millisecond, wantShorter: true},
		{name: "no alarm", current: 0, left: 30 * time.Second, want: 30 * time.Second, wantShorter: true},
		{name: "a shorter flag", current: 10 * time.Second, left: 30 * time.Second, want: 10 * time.Second},
		{name: "an equal flag", current: 30 * time.Second, left: 30 * time.Second, want: 30 * time.Second},
		{name: "a passed deadline", current: 480 * time.Second, left: -3 * time.Second, want: time.Millisecond, wantShorter: true},
		{name: "under a millisecond left", current: 480 * time.Second, left: 400 * time.Microsecond, want: time.Millisecond, wantShorter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			span, shorter := alarmSpan(tc.current, tc.left)
			if span != tc.want || shorter != tc.wantShorter {
				t.Fatalf("alarmSpan(%s, %s) = %s, %t; want %s, %t", tc.current, tc.left, span, shorter, tc.want, tc.wantShorter)
			}
		})
	}
}

func TestOuterDeadlineIsTheEndOfTheBudget(t *testing.T) {
	t.Setenv(deadlineEndVariable, "1766246400")
	end, set := OuterDeadline()
	if want := time.Unix(1766246400, 0); !set || !end.Equal(want) {
		t.Fatalf("OuterDeadline() = %s, %t; want %s, true", end, set, want)
	}
}

func TestOuterDeadlineIsNoneWithoutTheVariable(t *testing.T) {
	t.Setenv(deadlineEndVariable, "")
	if err := os.Unsetenv(deadlineEndVariable); err != nil {
		t.Fatal(err)
	}
	if end, set := OuterDeadline(); set {
		t.Fatalf("OuterDeadline() = %s, true with %s unset; want none", end, deadlineEndVariable)
	}
}

func TestOuterDeadlinePanicsOnAValueThatIsNotEpochSeconds(t *testing.T) {
	t.Setenv(deadlineEndVariable, "soon")
	defer func() {
		if recovered := recover(); recovered == nil {
			t.Fatal("OuterDeadline() returned for LEGION_DEADLINE_END=soon; want a panic")
		}
	}()
	OuterDeadline()
}

func TestOuterBudgetIsTheWholeTimeOfWhateverBoundsTheRun(t *testing.T) {
	t.Setenv(deadlineEndVariable, "1766246400")
	t.Setenv(deadlineBudgetVariable, "265")
	t.Setenv("TEST_TIMEOUT", "40")
	if budget, set := OuterBudget(); !set || budget != 265*time.Second {
		t.Fatalf("OuterBudget() = %s, %t under deadline.sh; want its 265 s, true", budget, set)
	}
	if err := os.Unsetenv(deadlineEndVariable); err != nil {
		t.Fatal(err)
	}
	if budget, set := OuterBudget(); !set || budget != 40*time.Second {
		t.Fatalf("OuterBudget() = %s, %t with no deadline.sh; want TEST_TIMEOUT's 40 s, true", budget, set)
	}
	if err := os.Unsetenv("TEST_TIMEOUT"); err != nil {
		t.Fatal(err)
	}
	if budget, set := OuterBudget(); set {
		t.Fatalf("OuterBudget() = %s, true in a plain go test; want none", budget)
	}
}

func TestByOuterDeadlineTakesTheSoonerOfTheTwo(t *testing.T) {
	outer := time.Unix(1766246400, 0)
	term := outer.Add(5 * time.Second)
	t.Setenv(deadlineEndVariable, strconv.FormatInt(outer.Unix(), 10))
	for _, tc := range []struct {
		name     string
		deadline time.Time
		bounded  bool
		want     time.Time
	}{
		{name: "a later flag deadline", deadline: term.Add(30 * time.Second), bounded: true, want: outer},
		{name: "an earlier flag deadline", deadline: outer.Add(-time.Minute), bounded: true, want: outer.Add(-time.Minute)},
		{name: "no flag deadline", want: outer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, bounded := ByOuterDeadline(tc.deadline, tc.bounded)
			if !bounded || !got.Equal(tc.want) {
				t.Fatalf("ByOuterDeadline(%s, %t) = %s, %t; want %s, true", tc.deadline, tc.bounded, got, bounded, tc.want)
			}
		})
	}
	if err := os.Unsetenv(deadlineEndVariable); err != nil {
		t.Fatal(err)
	}
	if got, bounded := ByOuterDeadline(term, true); !bounded || !got.Equal(term) {
		t.Fatalf("ByOuterDeadline(%s, true) with no outer deadline = %s, %t; want it unchanged", term, got, bounded)
	}
	if _, bounded := ByOuterDeadline(time.Time{}, false); bounded {
		t.Fatal("ByOuterDeadline with no flag deadline and no outer deadline is bounded; want none")
	}
}

func TestDiagnoseReportsStacksWithoutEndingTheTest(t *testing.T) {
	recorder := &diagnosticOutput{TB: t}
	began := time.Now()
	Diagnose(recorder, Wait{What: "a blocked shutdown", Began: began, End: began.Add(time.Minute)})
	if t.Failed() {
		t.Fatal("reporting the wait's diagnostics failed the test")
	}
	if want := "github.com/sjawhar/envoy/testwait.TestDiagnoseReportsStacksWithoutEndingTheTest("; !strings.Contains(recorder.output.String(), want) {
		t.Errorf("the wait's diagnostics do not contain the caller's frame %q:\n%s", want, &recorder.output)
	}
}

func TestGroupedStacksKeepEveryMonitorIdentity(t *testing.T) {
	trace := []string{"goroutine 1 [running]:\nexample.wait()\n\twait.go:1"}
	for i := range groupIDs + 2 {
		trace = append(trace, fmt.Sprintf("goroutine %d [select] {account: STORE, stream: STREAM_%d, type: stream}:\ngithub.com/nats-io/nats-server/v2/server.(*stream).processSnapshot(0x%x, 0x1, 0x2)\n\tjetstream_cluster.go:14354 +0xd05\ncreated by example.wait in goroutine 1\n\twait.go:2", i+2, i, i+256))
	}
	out := dumpTraces("monitor identities", "as the wait gave up", trace)
	for i := range groupIDs + 2 {
		for _, want := range []string{
			fmt.Sprintf("goroutine %d [select] {account: STORE, stream: STREAM_%d, type: stream}:", i+2, i),
			fmt.Sprintf("processSnapshot(0x%x, 0x1, 0x2)", i+256),
		} {
			if !strings.Contains(out, want) {
				t.Errorf("the grouped dump lost %q:\n%s", want, out)
			}
		}
	}
	if got := strings.Count(out, "jetstream_cluster.go:14354"); got != 1 {
		t.Errorf("the grouped dump printed the shared source frame %d times, want 1:\n%s", got, out)
	}
}

func TestGroupedStacksKeepDifferentCallerReceivers(t *testing.T) {
	out := dumpTraces("monitor callers", "as the wait gave up", []string{
		"goroutine 1 [running]:\nexample.wait()\n\twait.go:1",
		"goroutine 2 [sync.WaitGroup.Wait]:\nsync.(*WaitGroup).Wait(0x1)\n\tsync.go:1\ngithub.com/nats-io/nats-server/v2/server.(*stream).stopMonitoring(0x100)\n\tstream.go:9830",
		"goroutine 3 [sync.WaitGroup.Wait]:\nsync.(*WaitGroup).Wait(0x2)\n\tsync.go:1\ngithub.com/nats-io/nats-server/v2/server.(*stream).stopMonitoring(0x200)\n\tstream.go:9830",
	})
	for _, want := range []string{"stopMonitoring(0x100)", "stopMonitoring(0x200)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the grouped dump lost %q:\n%s", want, out)
		}
	}
	if got := strings.Count(out, "stream.go:9830"); got != 1 {
		t.Errorf("the grouped dump printed the shared source frame %d times, want 1:\n%s", got, out)
	}
}

func TestGroupedStackIdentitiesRespectTheDiagnosticBound(t *testing.T) {
	trace := []string{"goroutine 1 [running]:\nexample.wait()\n\twait.go:1"}
	for i := range 1000 {
		trace = append(trace, fmt.Sprintf("goroutine %d [select] {account: STORE, stream: STREAM_%d, type: stream}:\nexample.block(0x%x)\n\tblock.go:1", i+2, i, i+256))
	}
	out := dumpTraces("bounded identities", "as the wait gave up", trace)
	if !strings.Contains(out, "1 stacks of 1000 goroutines not printed") {
		t.Errorf("the dump did not report the omitted identity group:\n%s", out)
	}
	if len(out) > stackBound {
		t.Errorf("the dump with an omitted group occupies %d bytes, want no more than %d", len(out), stackBound)
	}
}

func TestStackDiagnosticsKeepAnUnrecognizedTrace(t *testing.T) {
	out := dumpTraces("unrecognized trace", "as the wait gave up", []string{
		"goroutine 1 [running]:\nexample.wait()\n\twait.go:1",
		"unrecognized runtime trace",
	})
	if !strings.Contains(out, "unrecognized runtime trace") {
		t.Errorf("the dump lost the unrecognized trace:\n%s", out)
	}
}

type diagnosticOutput struct {
	testing.TB
	output strings.Builder
}

func (d *diagnosticOutput) Output() io.Writer { return &d.output }
