package testwait

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestTheMarginIsAQuarterOfTheBinarysBudgetAndAtMost30Seconds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		budget  time.Duration
		bounded bool
		want    time.Duration
	}{
		{"a 10m budget", 10 * time.Minute, true, 30 * time.Second},
		{"a 120s budget", 120 * time.Second, true, 30 * time.Second},
		{"a 60s budget", 60 * time.Second, true, 15 * time.Second},
		{"a 40s budget", 40 * time.Second, true, 10 * time.Second},
		{"a 20s budget", 20 * time.Second, true, 5 * time.Second},
		{"an exhausted budget", 0, true, 0},
		{"a deadline before the binary started", -20 * time.Second, true, 0},
		{"no deadline", 0, false, 30 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var deadline time.Time
			if row.bounded {
				deadline = started.Add(row.budget)
			}
			if got := marginBefore(deadline, row.bounded); got != row.want {
				t.Errorf("the margin of a binary with %s = %s, want %s", row.name, got, row.want)
			}
		})
	}
}

const marginChildEnv = "TESTWAIT_MARGIN_CHILD"

const marginChildReport = "testwait margin child: "

// marginChildLaunched names when the parent launched the child, in Unix nanoseconds: the child's
// budget runs from its start, after that and before its test runs, to its deadline.
const marginChildLaunched = "TESTWAIT_MARGIN_LAUNCHED"

func TestAWaitOfABinaryUnderA60SecondTimeoutGivesUp15SecondsBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	if os.Getenv(marginChildEnv) != "" {
		t.Skip("this is the child's binary")
	}
	child := exec.CommandContext(Context(t), os.Args[0], "-test.run=^TestMarginChild$", "-test.timeout=60s", "-test.v")
	child.Env = append(withoutOuterDeadline(os.Environ()), marginChildEnv+"=1")
	child.WaitDelay = childWaitDelay
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("the child under -test.timeout=60s exited %v:\n%s", err, output)
	}
	_, report, found := strings.Cut(string(output), marginChildReport)
	if !found {
		t.Fatalf("the child under -test.timeout=60s reported no margin:\n%s", output)
	}
	var giveUp, reported time.Duration
	if _, err := fmt.Sscanf(report, "%d %d", &giveUp, &reported); err != nil {
		t.Fatalf("read the child's report %q: %v", report, err)
	}
	// Margin() counts the budget from the process's start, and the alarm that Run sets counts from
	// m.Run's, so in a binary whose TestMain calls Run the budget is longer by the time before m.Run.
	const want, tolerance = 15 * time.Second, time.Second
	for _, got := range []struct {
		what string
		span time.Duration
	}{{"its deadline less GiveUpAt", giveUp}, {"Margin()", reported}} {
		if got.span < want-tolerance || got.span > want+tolerance {
			t.Errorf("in a binary under -test.timeout=60s with no outer deadline, %s = %s, want %s within %s", got.what, got.span, want, tolerance)
		}
	}
}

// withoutOuterDeadline is environ less bazel/sh/deadline.sh's outer deadline, so the child's
// deadline is the -test.timeout it is given.
func withoutOuterDeadline(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "LEGION_DEADLINE_END=") {
			kept = append(kept, entry)
		}
	}
	return kept
}

func TestMarginChild(t *testing.T) {
	t.Parallel()
	if os.Getenv(marginChildEnv) == "" {
		t.Skip(marginChildEnv + " is not set: this test is the child of TestAWaitOfABinaryUnderA60SecondTimeoutGivesUp15SecondsBeforeItsDeadline")
	}
	deadline, bounded := t.Deadline()
	if !bounded {
		t.Fatal("the child has no deadline")
	}
	giveUp, _ := GiveUpAt(t)
	fmt.Printf("%s%d %d\n", marginChildReport, deadline.Sub(giveUp), Margin())
	if raw := os.Getenv("LEGION_DEADLINE_END"); raw != "" {
		var seconds, launched int64
		if _, err := fmt.Sscan(raw, &seconds); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Sscan(os.Getenv(marginChildLaunched), &launched); err != nil {
			t.Fatalf("%s: %v", marginChildLaunched, err)
		}
		outer := time.Unix(seconds, 0)
		margin := outer.Sub(giveUp)
		low, high := min(30*time.Second, time.Until(outer)/4), min(30*time.Second, outer.Sub(time.Unix(0, launched))/4)
		mainGiveUp, mainBounded := MainGiveUpAt()
		if margin < low || margin > high || !mainBounded || !mainGiveUp.Equal(giveUp) {
			t.Fatalf("outer deadline %s: GiveUpAt=%s (margin %s), MainGiveUpAt=%s (%t), want a margin from %s to %s, a quarter of the budget from the child's start", outer, giveUp, margin, mainGiveUp, mainBounded, low, high)
		}
	}
}

func TestTheOuterDeadlineBoundsSetupAndWaitsBeforeRun(t *testing.T) {
	t.Parallel()
	outer := time.Now().Add(40 * time.Second).Unix()
	child := exec.CommandContext(Context(t), os.Args[0], "-test.run=^TestMarginChild$", "-test.timeout=60s", "-test.v")
	child.Env = append(withoutOuterDeadline(os.Environ()), marginChildEnv+"=1", fmt.Sprintf("LEGION_DEADLINE_END=%d", outer),
		fmt.Sprintf("%s=%d", marginChildLaunched, time.Now().UnixNano()))
	child.WaitDelay = childWaitDelay
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("the child did not use its outer deadline before Run: %v\n%s", err, output)
	}
}

func TestTheOuterDeadlineBoundsDurationWaitsWithoutAnAlarm(t *testing.T) {
	t.Parallel()
	for _, timeout := range []string{"60s", "0"} {
		t.Run(timeout, func(t *testing.T) {
			t.Parallel()
			outer := time.Now().Add(40 * time.Second).Unix()
			child := exec.CommandContext(Context(t), os.Args[0], "-test.run=^TestDurationMarginChild$", "-test.timeout="+timeout, "-test.v")
			child.Env = append(withoutOuterDeadline(os.Environ()), marginChildEnv+"=1", fmt.Sprintf("LEGION_DEADLINE_END=%d", outer))
			child.WaitDelay = childWaitDelay
			if output, err := child.CombinedOutput(); err != nil {
				t.Fatalf("duration waits under -test.timeout=%s ignored the outer deadline: %v\n%s", timeout, err, output)
			}
		})
	}
}

func TestDurationMarginChild(t *testing.T) {
	t.Parallel()
	if os.Getenv(marginChildEnv) == "" {
		t.Skip(marginChildEnv + " is not set")
	}
	var seconds int64
	if _, err := fmt.Sscan(os.Getenv("LEGION_DEADLINE_END"), &seconds); err != nil {
		t.Fatal(err)
	}
	outer := time.Unix(seconds, 0)
	if deadline, bounded := Deadline(t); !bounded || !deadline.Equal(outer) {
		t.Fatalf("effective deadline = %s (%t), want outer deadline %s", deadline, bounded, outer)
	}
	for _, spare := range []time.Duration{Margin(), time.Second} {
		want := outer.Add(-spare)
		for _, read := range []struct {
			name string
			left func() time.Duration
		}{
			{"Remaining", func() time.Duration { return Remaining(t, spare) }},
			{"Left", func() time.Duration {
				left, err := Left(t, spare)
				if err != nil {
					t.Fatal(err)
				}
				return left
			}},
			{"Bounded", func() time.Duration { return Bounded(t, time.Hour, spare) }},
		} {
			before := time.Now()
			left := read.left()
			after := time.Now()
			if left < want.Sub(after) || left > want.Sub(before) {
				t.Errorf("%s with spare %s = %s, want the time until %s", read.name, spare, left, want)
			}
		}
	}
	before := time.Now()
	left := UntilGiveUp(t)
	after := time.Now()
	want, _ := GiveUpAt(t)
	if left < want.Sub(after) || left > want.Sub(before) {
		t.Errorf("UntilGiveUp = %s, want the time until GiveUpAt %s", left, want)
	}
}
