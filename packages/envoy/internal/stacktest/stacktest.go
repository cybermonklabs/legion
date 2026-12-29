package stacktest

import (
	"os"
	"os/exec"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
)

const maxStackEnv = "ENVOY_TEST_MAX_STACK_BYTES"

func Under(t *testing.T, maxStackBytes int, body func(t *testing.T)) {
	t.Helper()
	if value := os.Getenv(maxStackEnv); value != "" {
		capped, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("%s=%q is not a byte count: %v", maxStackEnv, value, err)
		}
		debug.SetMaxStack(capped)
		body(t)
		return
	}
	child := exec.Command(os.Args[0], "-test.run", runPattern(t.Name()), "-test.v", "-test.count=1")
	child.Env = append(os.Environ(), maxStackEnv+"="+strconv.Itoa(maxStackBytes))
	output, err := child.CombinedOutput()
	if err == nil && hasVerdict(string(output), "SKIP", t.Name()) {
		t.Skipf("under a %d-byte stack cap, %s skipped:\n%s", maxStackBytes, t.Name(), output)
	}
	if ran := hasVerdict(string(output), "PASS", t.Name()); err != nil || !ran {
		t.Fatalf("under a %d-byte stack cap, %s: %v\n%s", maxStackBytes, t.Name(), err, output)
	}
}

func hasVerdict(output, verdict, name string) bool {
	return strings.Contains(output, "--- "+verdict+": "+name+" (")
}

func runPattern(name string) string {
	parts := strings.Split(name, "/")
	for index, part := range parts {
		parts[index] = "^" + regexp.QuoteMeta(part) + "$"
	}
	return strings.Join(parts, "/")
}
