package testwait

import (
	"os"
	"strings"
	"testing"
	"time"
)

const marginChildEnv = "TESTWAIT_MARGIN_CHILD"

// budgetVariables are what a bubble takes its span from (OuterBudget) before -test.timeout: Bazel
// sets TEST_TIMEOUT, and bazel/sh/deadline.sh the other two.
var budgetVariables = []string{"LEGION_DEADLINE_END", "LEGION_DEADLINE_BUDGET", "TEST_TIMEOUT"}

// TestAWaitGivesUpAMarginOfTheTimeoutBeforeTheDeadline runs itself as a child, because a wait that
// gives up fails the test it is in. The child's last wait is on a test whose deadline is Margin from
// now, so it gives up at its first ask and no row lasts as long as its timeout. The bubble row clears
// budgetVariables for its child, so under -timeout 0 its bubble is as unbounded as a plain go test's.
func TestAWaitGivesUpAMarginOfTheTimeoutBeforeTheDeadline(t *testing.T) {
	switch os.Getenv(marginChildEnv) {
	case "1":
		readTheMarginAsAChild(t)
		return
	case "bubble":
		readABubblesGiveUpAsAChild(t)
		return
	}
	for _, row := range []struct {
		name    string
		timeout time.Duration
		bubble  bool
		read    string
		gaveUp  string
	}{
		{
			name:    "a 55 s timeout gives a quarter of it",
			timeout: 55 * time.Second,
			read:    "Context ends 13.75s before the deadline; Margin 13.75s, CleanupShare 4.583333333s",
			gaveUp:  "gave up waiting for a fact that never holds 13.75s before the test binary's deadline",
		},
		{
			name:    "a 120 s timeout gives 30 s",
			timeout: 120 * time.Second,
			read:    "Context ends 30s before the deadline; Margin 30s, CleanupShare 10s",
			gaveUp:  "gave up waiting for a fact that never holds 30s before the test binary's deadline",
		},
		{
			name:    "a 10 min timeout keeps 30 s",
			timeout: 10 * time.Minute,
			read:    "Context ends 30s before the deadline; Margin 30s, CleanupShare 10s",
			gaveUp:  "gave up waiting for a fact that never holds 30s before the test binary's deadline",
		},
		{
			name: "no timeout gives up never",
			read: "no deadline: Context shows a deadline true, GiveUpContext ends false, GiveUpAt bounded false; Margin 30s, CleanupShare 10s",
		},
		{
			name:   "no timeout and no budget gives a bubble's waits no give-up",
			bubble: true,
			read:   "a bubble with no deadline: GiveUpAt bounded false, GiveUpContext ends false, Context shows a deadline true",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			child := marginChildEnv + "=1"
			if row.bubble {
				child = marginChildEnv + "=bubble"
				for _, variable := range budgetVariables {
					setOrUnset(t, variable, "")
				}
			}
			stdout, stderr, err := RunChild(t, os.Args[0], row.timeout, "^TestAWaitGivesUpAMarginOfTheTimeoutBeforeTheDeadline$", child, "LEGION_ACTION_DEADLINE_MS=")
			if !strings.Contains(stdout, row.read) {
				t.Errorf("the child under -test.timeout %s did not log %q:\n%s\nstderr:\n%s", row.timeout, row.read, stdout, stderr)
			}
			if row.gaveUp == "" {
				if err != nil {
					t.Errorf("the child under -test.timeout %s failed (%v):\n%s\nstderr:\n%s", row.timeout, err, stdout, stderr)
				}
				return
			}
			if want := "testwait: TestAWaitGivesUpAMarginOfTheTimeoutBeforeTheDeadline: " + row.gaveUp; err == nil || !strings.Contains(stderr, want) {
				t.Errorf("the child under -test.timeout %s ended (%v) without writing %q:\n%s\nstderr:\n%s", row.timeout, err, want, stdout, stderr)
			}
		})
	}
}

func readTheMarginAsAChild(t *testing.T) {
	deadline, bounded := t.Deadline()
	if !bounded {
		_, shows := Context(t).Deadline()
		_, ends := GiveUpContext(t).Deadline()
		_, givesUp := GiveUpAt(t)
		t.Logf("no deadline: Context shows a deadline %t, GiveUpContext ends %t, GiveUpAt bounded %t; Margin %s, CleanupShare %s", shows, ends, givesUp, Margin(), CleanupShare())
		return
	}
	end, _ := Context(t).Deadline()
	t.Logf("Context ends %s before the deadline; Margin %s, CleanupShare %s", deadline.Sub(end), Margin(), CleanupShare())
	Until(dueNow{t}, "a fact that never holds", func() (struct{}, bool) { return struct{}{}, false })
}

// readABubblesGiveUpAsAChild reads where a wait in a bubble gives up when the child has neither a
// -test.timeout nor a budget: never, so GiveUpContext reports no deadline while Context shows one.
func readABubblesGiveUpAsAChild(t *testing.T) {
	Bubble(t, func(t testing.TB) {
		_, givesUp := GiveUpAt(t)
		_, ends := GiveUpContext(t).Deadline()
		_, shows := Context(t).Deadline()
		t.Logf("a bubble with no deadline: GiveUpAt bounded %t, GiveUpContext ends %t, Context shows a deadline %t", givesUp, ends, shows)
	})
}

type dueNow struct{ *testing.T }

func (d dueNow) Deadline() (time.Time, bool) { return time.Now().Add(Margin()), true }
