//go:build !race

// The check of the fixture of BenchmarkAgentEdit's marked rows, which names
// pmdoc.VerbatimTextCause, the writer rule the head adds. job.sh lists this file in copySkipped,
// so the base tree compiles without it. Its !race tag is agent_edit_bench_test.go's, whose
// markedProseMarkdown it reads.

package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The block the marked rows add is one the writer rule marks, and the beside row puts it right
// after the paragraph the benchmark edits: otherwise those rows would measure the plain edit.
func TestTheMarkedBenchmarkBlockStandsBesideTheEditAndIsMarked(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse(agentEditMarkedBlock)
	if err != nil || len(tree.Children) != 1 {
		t.Fatalf("parse the marked block: %v, %d blocks", err, len(tree.Children))
	}
	if cause := pmdoc.VerbatimTextCause(tree.Children[0], false); cause == "" {
		t.Fatalf("the writer rule marks no part of %q", agentEditMarkedBlock)
	}
	markdown := markedProseMarkdown(t, 100<<10, true)
	edited := fmt.Sprintf("Paragraph %d holds", strings.Count(markdown, "## Section ")/2)
	at := strings.Index(markdown, edited)
	if at < 0 {
		t.Fatalf("the prose holds no paragraph %q", edited)
	}
	if next := strings.Index(markdown[at:], "\n\n"); next < 0 || !strings.HasPrefix(markdown[at+next+2:], agentEditMarkedBlock) {
		t.Fatalf("the marked block does not follow the edited paragraph %q", edited)
	}
}
