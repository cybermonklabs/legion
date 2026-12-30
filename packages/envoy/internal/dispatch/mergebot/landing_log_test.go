package mergebot_test

import (
	"bufio"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotLandingLogsEachFailureWithItsReason(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.pending = 1 << 20
	r.landSteps(t, g, 1)
	g.mu.Lock()
	for _, req := range g.requests {
		req.status, req.reason = mergebot.StackMergeFailed, "Merge conflict"
	}
	g.mu.Unlock()
	r.landSteps(t, g, 1)
	staging := r.first(t).ID.String()
	var lines []string
	scanner := bufio.NewScanner(strings.NewReader(r.logs.String()))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "staging="+staging) && strings.Contains(line, "Merge conflict") && strings.Contains(line, "repo="+stagingRepo) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("landing failure logged %d warnings naming the staging and its reason, want 1:\n%s", len(lines), r.logs.String())
	}
}
