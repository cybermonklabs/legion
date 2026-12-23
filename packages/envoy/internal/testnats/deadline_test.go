//go:build unix

package testnats

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type deadlineTB struct {
	testing.TB
	end time.Time
}

func (t deadlineTB) Deadline() (time.Time, bool) { return t.end, true }

const deadlineChildEnv = "TESTNATS_DEADLINE_CHILD"

func TestReadinessAndRequestsUseTheAdaptiveMargin(t *testing.T) {
	for _, timeout := range []string{"60s", "0"} {
		t.Run(timeout, func(t *testing.T) {
			child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestNATSDeadlineChild$", "-test.timeout="+timeout, "-test.v")
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "LEGION_DEADLINE_END=") {
					child.Env = append(child.Env, entry)
				}
			}
			child.Env = append(child.Env, deadlineChildEnv+"=1")
			if timeout == "0" {
				child.Env = append(child.Env, fmt.Sprintf("LEGION_DEADLINE_END=%d", time.Now().Add(60*time.Second).Unix()))
			}
			child.WaitDelay = time.Second
			if output, err := child.CombinedOutput(); err != nil {
				t.Fatalf("NATS waits under -test.timeout=%s: %v\n%s", timeout, err, output)
			}
		})
	}
}

func TestNATSDeadlineChild(t *testing.T) {
	if os.Getenv(deadlineChildEnv) == "" {
		t.Skip(deadlineChildEnv + " is not set")
	}
	deadline, bounded := testwait.Deadline(t)
	if !bounded {
		t.Fatal("the child has no effective deadline")
	}
	if margin := testwait.Margin(); margin < 14*time.Second || margin > 16*time.Second {
		t.Fatalf("the 60-second binary's margin = %s, want approximately 15s", margin)
	}
	want := deadline.Add(-testwait.Margin())
	if got, bounded := testDeadline(t); !bounded || !got.Equal(want) {
		t.Fatalf("fresh readiness deadline = %s (%t), want %s", got, bounded, want)
	}
	before := time.Now()
	left := left(t)
	after := time.Now()
	if left < want.Sub(after) || left > want.Sub(before) {
		t.Fatalf("request MaxWait = %s, want the time until %s", left, want)
	}
	late := deadlineTB{TB: t, end: time.Now().Add(2 * time.Second)}
	before = time.Now()
	got, bounded := testDeadline(late)
	after = time.Now()
	if !bounded || got.Before(before.Add(late.end.Sub(before)/2)) || got.After(after.Add(late.end.Sub(after)/2)) {
		t.Fatalf("late readiness deadline = %s (%t), want halfway between now and %s", got, bounded, late.end)
	}
}

func TestSharedCleanupKeepsTheRealDeadlineAfterTests(t *testing.T) {
	if testwait.Margin() <= 0 {
		t.Fatal("the test binary has no cleanup margin")
	}
	// The outer deadline must come before the binary's own (go test's alarm, which Bazel sets at a
	// small target's 60 s), or that is the real deadline; LEGION_DEADLINE_END is whole seconds.
	outer := time.Now().Add(time.Minute)
	if own, bounded := testwait.Deadline(t); bounded && own.Add(-2*time.Second).Before(outer) {
		outer = own.Add(-2 * time.Second)
	}
	t.Setenv("LEGION_DEADLINE_END", fmt.Sprint(outer.Unix()))
	actual := time.Unix(outer.Unix(), 0)
	held := &sharedTB{TB: deadlineTB{TB: t, end: actual.Add(time.Minute)}}
	if deadline, bounded := held.Deadline(); !bounded || !deadline.Equal(actual) {
		t.Fatalf("setup deadline = %s (%t), want outer deadline %s", deadline, bounded, actual)
	}
	if giveUp, bounded := testwait.GiveUpAt(held); !bounded || !giveUp.Equal(actual.Add(-testwait.Margin())) {
		t.Fatalf("ordinary wait deadline = %s (%t), want real deadline less margin", giveUp, bounded)
	}
	held.Cleanup(func() {
		if deadline, bounded := held.Deadline(); !bounded || !deadline.Equal(actual) {
			t.Errorf("teardown deadline = %s (%t), want actual deadline %s", deadline, bounded, actual)
		}
	})
	held.runAfterTests()
}
