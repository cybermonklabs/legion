package stacktest

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const statusEnv = "ENVOY_STACKTEST_STATUS"

// timeoutTooShort is why a test here skips when its waits give up too soon for it to start a
// child (skipWithoutRoomForAChild). TestUnderReportsChildStatus finds it in its child's output to
// tell that skip from the one its "skip" case expects.
const timeoutTooShort = "the -timeout this test binary runs under is too short for a stack-capped child"

// TestUnderReportsChildStatus makes each child outcome observable from the test binary that owns
// it. A stack overflow ends that binary, so the cases must run out of process. Each verdict is
// matched on the child's own unindented line, so a copy quoted inside a message cannot stand in
// for it. The children run side by side, each on one P (GOMAXPROCS=1): a copy of this binary left
// to size GOMAXPROCS to the host starts a thread for each P its collector's idle mark workers
// take, about 80 on a 288-CPU host.
func TestUnderReportsChildStatus(t *testing.T) {
	for _, test := range []struct {
		name   string
		fails  bool
		output string
		// needsGiveUp marks a case that holds only where this test's waits have a moment to give
		// up at, which -timeout 0 takes away, and with it the deadline Under gives its child.
		needsGiveUp bool
	}{
		{name: "skip", output: "\n--- SKIP: TestUnderChildStatus ("},
		{name: "pass", output: "\n--- PASS: TestUnderChildStatus ("},
		{name: "pass with a skipped subtest", output: "\n--- PASS: TestUnderChildStatus ("},
		{name: "fail", fails: true, output: "under a 1048576-byte stack cap"},
		{name: "stack exhaustion", fails: true, output: "fatal error: stack overflow"},
		{name: "stack exhaustion after long output", fails: true, output: "fatal error: stack overflow"},
		{name: "pass under a deadline", needsGiveUp: true, output: "\n--- PASS: TestUnderChildStatus ("},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			// Read from GiveUpAt, not from childGuard, so a childGuard that gave no guard fails the
			// case rather than skips it.
			if _, bounded := testwait.GiveUpAt(t); !bounded && test.needsGiveUp {
				t.Skip("under -timeout 0 this test's waits have no moment to give up at, so its child, and Under's child under that, run with no deadline by design")
			}
			skipWithoutRoomForAChild(t)
			// The child's guard is Under's own, so Under in the child reads a bounded give-up, as it
			// does under go test, and gives its child a deadline.
			stdout, stderr, err := testwait.RunChild(t, os.Args[0], childGuard(t), "^TestUnderChildStatus$",
				"GOMAXPROCS=1", statusEnv+"="+test.name, childRaceOptions())
			if err == nil && hasVerdict(stdout, "SKIP", "TestUnderChildStatus") && strings.Contains(stdout, timeoutTooShort) {
				t.Skipf("its child skipped: %s", timeoutTooShort)
			}
			if (err != nil) != test.fails {
				t.Fatalf("child error = %v, want failure %t\n%s\nstderr:\n%s", err, test.fails, stdout, stderr)
			}
			if !strings.Contains(stdout+stderr, test.output) {
				t.Fatalf("child output does not contain %q:\n%s\nstderr:\n%s", test.output, stdout, stderr)
			}
		})
	}
}

// skipWithoutRoomForAChild skips t when its waits give up no more than childAlarmLead from now: a
// child t starts could then have no alarm that long before t's give-up, only childGuard's floor,
// and testwait.RunChild kills it where that give-up passes, which may be before it begins. A case
// would then report the -timeout it ran under, not what Under did. Each child's give-up comes
// sooner than its parent's, by childAlarmLead and testwait's margin, so a short -timeout reaches
// the children first.
func skipWithoutRoomForAChild(t *testing.T) {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if left := time.Until(end); bounded && left <= childAlarmLead {
		t.Skipf("%s: %s left to this test's give-up, no more than childAlarmLead (%s)", timeoutTooShort, left.Round(time.Millisecond), childAlarmLead)
	}
}

func TestUnderChildStatus(t *testing.T) {
	if os.Getenv(statusEnv) != "" && os.Getenv(maxStackEnv) == "" {
		// Under is about to start a child; in that child, where the cap is set, it starts none.
		skipWithoutRoomForAChild(t)
	}
	switch os.Getenv(statusEnv) {
	case "":
		t.Skip("child-status helper")
	case "skip":
		Under(t, 1<<20, func(t *testing.T) { t.Skip("database unavailable") })
	case "pass":
		Under(t, 1<<20, func(*testing.T) {})
	case "pass with a skipped subtest":
		Under(t, 1<<20, func(t *testing.T) {
			t.Run("skips", func(t *testing.T) { t.Skip("database unavailable") })
			t.Run("passes", func(*testing.T) {})
		})
	case "fail":
		Under(t, 1<<20, func(t *testing.T) { t.Error("expected child failure") })
	case "stack exhaustion":
		Under(t, 1<<20, func(*testing.T) { exhaustStack() })
	case "stack exhaustion after long output":
		// A child that logs before it dies, as a room logging every update it cannot read does,
		// still shows how it died.
		Under(t, 1<<20, func(*testing.T) {
			fmt.Fprint(os.Stderr, strings.Repeat("ERROR a log line written before the overflow\n", 400))
			exhaustStack()
		})
	case "pass under a deadline":
		// The child Under runs this body in has a deadline only when Under gave it a -test.timeout
		// above zero.
		Under(t, 1<<20, func(t *testing.T) {
			if _, bounded := t.Deadline(); !bounded {
				t.Error("Under ran its child with no deadline, though the test that called Under has a moment to give up at")
			}
		})
	default:
		t.Fatalf("unknown child status %q", os.Getenv(statusEnv))
	}
}

//go:noinline
func exhaustStack() {
	var frame [4096]byte
	runtime.KeepAlive(frame)
	exhaustStack()
}
