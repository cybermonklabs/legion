package testwait

import (
	"os"
	"strings"
	"testing"
	"time"
)

const marginChildEnv = "TESTWAIT_MARGIN_CHILD"

// TestAWaitGivesUpAMarginOfTheTimeoutBeforeTheDeadline runs this test again as a child under each
// row's -test.timeout and reads what the child's waits do. The guard RunChild takes is that
// -test.timeout, the row's subject: a child with a deadline waits on its test with the deadline set
// Margin from now, so the wait gives up at its first ask and no row waits for its margin to pass.
func TestAWaitGivesUpAMarginOfTheTimeoutBeforeTheDeadline(t *testing.T) {
	if os.Getenv(marginChildEnv) == "1" {
		readTheMarginAsAChild(t)
		return
	}
	for _, row := range []struct {
		name    string
		timeout time.Duration
		read    string
		gaveUp  string
	}{
		{
			name:    "a 55 s timeout gives a sixth of it",
			timeout: 55 * time.Second,
			read:    "Context ends 9.166666666s before the deadline; Margin 9.166666666s, CleanupShare 3.055555555s",
			gaveUp:  "gave up waiting for a fact that never holds 9.166666666s before the test binary's deadline",
		},
		{
			name:    "a 180 s timeout gives 30 s",
			timeout: 180 * time.Second,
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
			read: "no deadline: Context ends false, GiveUpAt bounded false; Margin 30s, CleanupShare 10s",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, err := RunChild(t, os.Args[0], row.timeout, "^TestAWaitGivesUpAMarginOfTheTimeoutBeforeTheDeadline$", marginChildEnv+"=1")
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
	ctx := Context(t)
	if !bounded {
		_, ends := ctx.Deadline()
		_, givesUp := GiveUpAt(t)
		t.Logf("no deadline: Context ends %t, GiveUpAt bounded %t; Margin %s, CleanupShare %s", ends, givesUp, Margin(), CleanupShare())
		return
	}
	end, _ := ctx.Deadline()
	t.Logf("Context ends %s before the deadline; Margin %s, CleanupShare %s", deadline.Sub(end), Margin(), CleanupShare())
	Until(dueNow{t}, "a fact that never holds", func() (struct{}, bool) { return struct{}{}, false })
}

type dueNow struct{ *testing.T }

func (d dueNow) Deadline() (time.Time, bool) { return time.Now().Add(Margin()), true }
