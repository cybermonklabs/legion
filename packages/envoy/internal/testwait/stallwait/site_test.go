package stallwait_test

import (
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/testwait/stallwait"
)

const siteChildEnv = "STALLWAIT_SITE_CHILD"

func TestABoundTakenThroughStallwaitNamesTheTestLine(t *testing.T) {
	t.Parallel()
	if os.Getenv(siteChildEnv) != "" {
		_, _, line, _ := runtime.Caller(0)
		if !stallwait.HeldBeforeGiveUp(t, func() bool { return false }) {
			t.Fatalf("the bound HeldBeforeGiveUp took at site_test.go:%d was spent", line+1)
		}
		return
	}
	// The guard is the child's -test.timeout, and Margin of it puts the moment its waits give up at
	// its own start: the bound is spent when taken, so the child fails at once and its cleanup prints
	// the dump long before its own alarm could cut that cleanup off. A guard of 0 would give the
	// child no deadline, and so no bound to spend.
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], testwait.Margin, "^TestABoundTakenThroughStallwaitNamesTheTestLine$", siteChildEnv+"=1")
	output := stdout + stderr
	if err == nil {
		t.Fatalf("the child passed, so it printed no dump:\n%s", output)
	}
	taken := regexp.MustCompile(`took at (site_test\.go:\d+) was spent`).FindStringSubmatch(output)
	if taken == nil {
		t.Fatalf("the child named no line it took its bound at:\n%s", output)
	}
	site := taken[1]
	named := false
	for header := range strings.Lines(output) {
		if !strings.Contains(header, " gave at ") && !strings.Contains(header, " gave an already-spent bound at ") {
			continue
		}
		if strings.Contains(header, "stall.go") {
			t.Errorf("a dump header names stall.go, not the test's line %s: %s", site, header)
		}
		if strings.Contains(header, " gave at "+site+" at ") || strings.Contains(header, " gave an already-spent bound at "+site+",") {
			named = true
		}
	}
	if !named {
		t.Errorf("no dump header names %s, the line the child took its bound at:\n%s", site, output)
	}
}
