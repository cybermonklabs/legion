package session

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const nativePhaseMarker = "ENVOY_TEST_SESSION_NATIVE_PHASE"

// nativeChildGuard follows clocktest's margin-plus-30s child guard: NATIVE-CAP in this gVisor
// pod reported a 0.01s native child and a 2s open on its bubble clock. One minute leaves 30s
// beyond testwait's margin for native work; it never replaces the open's duration assertion.
const nativeChildGuard = time.Minute

// runNativePhase keeps native NATS timers out of the process that runs the package's other tests:
// nats.go's process-global timer pool must end with the child that made its bubble timers.
// The anchored -test.run copy whose named test reads this marker is the exempt kind in
// docs/testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md; the marker branch starts no copy.
func runNativePhase(t *testing.T, tcp func(*testing.T), native func(testing.TB)) {
	t.Helper()
	if os.Getenv(nativePhaseMarker) == "1" {
		testwait.Bubble(t, native)
		return
	}

	tcp(t)
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], nativeChildGuard, "^"+t.Name()+"$", nativePhaseMarker+"=1")
	t.Logf("native child stdout:\n%s", stdout)
	t.Logf("native child stderr:\n%s", stderr)

	passLine := "--- PASS: " + t.Name() + " ("
	failLine := "--- FAIL: " + t.Name() + " ("
	passes, failures := 0, 0
	for _, output := range []string{stdout, stderr} {
		for line := range strings.SplitSeq(output, "\n") {
			if strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ") {
				t.Fatalf("native child crashed: %s", line)
			}
			if strings.HasPrefix(line, passLine) {
				passes++
			}
			if strings.HasPrefix(line, failLine) {
				failures++
			}
		}
	}
	// RunChild itself reports its kill path ("so it was killed"), with both complete streams.
	if err == nil && passes == 1 && failures == 0 {
		return
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && failures == 1 && passes == 0 {
		t.Fatalf("native child failed: %s", t.Name())
	}
	t.Fatalf("native child ended unknown: %v", err)
}
