package testwait

import (
	"os"
	"strings"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

const receiveChildEnv = "TESTWAIT_RECEIVE_CHILD"

const theReading = "the reading at the give-up"

// TestAReceiveThatGivesUpReportsItsReadingAsItsOwnWait runs itself as a child, because a wait that
// gives up fails the test it is in. The child's ReceiveReading waits on a channel nothing sends on,
// in a test whose give-up comes 200 ms after the call. The give-up names the reading, and testwait
// counts the wait as its own, begun before its end, not as a collateral give-up begun after it.
func TestAReceiveThatGivesUpReportsItsReadingAsItsOwnWait(t *testing.T) {
	t.Parallel()
	if os.Getenv(receiveChildEnv) == "1" {
		receiveUntilTheGiveUpAsAChild(t)
		return
	}
	stdout, stderr, err := RunChild(t, os.Args[0], time.Minute, "^TestAReceiveThatGivesUpReportsItsReadingAsItsOwnWait$", receiveChildEnv+"=1", "LEGION_ACTION_DEADLINE_MS=")
	want := "testwait: TestAReceiveThatGivesUpReportsItsReadingAsItsOwnWait: gave up waiting for a value nothing sends " +
		"15s before the test binary's deadline; last read: " + shared.Describe(theReading)
	if err == nil || !strings.Contains(stderr, want) {
		t.Errorf("the child ended (%v) without writing %q:\n%s\nstderr:\n%s", err, want, stdout, stderr)
	}
	if strings.Contains(stdout, "this give-up is collateral") {
		t.Errorf("the child's give-up was reported as collateral, a wait begun after its own end:\n%s\nstderr:\n%s", stdout, stderr)
	}
}

func receiveUntilTheGiveUpAsAChild(t *testing.T) {
	soon := dueAt{T: t, deadline: time.Now().Add(Margin() + 200*time.Millisecond)}
	ReceiveReading(soon, "a value nothing sends", make(chan struct{}), func() string { return theReading })
}

type dueAt struct {
	*testing.T
	deadline time.Time
}

func (d dueAt) Deadline() (time.Time, bool) { return d.deadline, true }
