package mergebot_test

import (
	"bufio"
	"strings"
	"testing"
)

// A discarded tested group is otherwise visible only in database columns no route serves.
func TestMergeBotLandingLogsEachFailureWithItsReason(t *testing.T) {
	r, g := newLandingRig(t)
	g.refuse[2] = "GitHub refused the merge"
	r.landSteps(t, g, 2)
	staging := r.first(t).ID.String()
	var lines []string
	scanner := bufio.NewScanner(strings.NewReader(r.logs.String()))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "staging="+staging) && strings.Contains(line, "GitHub refused the merge") && strings.Contains(line, "repo="+stagingRepo) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("landing failure logged %d warnings naming the staging and its reason, want 1:\n%s", len(lines), r.logs.String())
	}
}
