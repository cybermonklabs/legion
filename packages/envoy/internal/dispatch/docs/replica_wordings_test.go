package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestACommitComparesAskWordingsOnlyWhenItReadsThemAgain(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	owner := "bob"
	writer := model.Actor{Kind: "session", ID: "typed-writer", Owner: &owner}
	seedServiceText(t, service, artifactID, "A paragraph beside the ask.\n")
	applyAskOriginWrite(t, service, artifactID, writer, true, model.EditOp{
		Op: "insert", After: "end",
		Markdown: ":::ask{#wording-ask urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n\n- East: Start here.\n- West: Start later.\n:::\n",
	})
	browser := model.Actor{Kind: "user", ID: owner}
	for _, tc := range []struct {
		name        string
		before      string
		after       string
		comparisons uint64
		marked      bool
	}{
		{"paragraph only", "A paragraph beside the ask.", "The paragraph changed.", 0, true},
		{"ask question", "Which region goes first?", "Which region goes second?", 1, false},
		{"paragraph after an ask edit", "The paragraph changed.", "The paragraph changed again.", 0, false},
		{"ask option", "Start here.", "Start tomorrow.", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := service.renderPaths.noteAskWordingsCompared.Load()
			editAsBrowserPeer(t, service, artifactID, 1, browser, func(tree *pmdoc.Node) *pmdoc.Node {
				replaceText(tree, tc.before, tc.after)
				return tree
			})
			waitForLandedAppends(t, service, artifactID)
			if comparisons := service.renderPaths.noteAskWordingsCompared.Load() - before; comparisons != tc.comparisons {
				t.Errorf("the commit compared ask wordings %d times, want %d", comparisons, tc.comparisons)
			}
			if markdown := roomMarkdown(t, service, artifactID); !strings.Contains(markdown, tc.after) {
				t.Errorf("the room's markdown lacks the committed text %q: %s", tc.after, markdown)
			}
			_, marks, err := readRecordedAskAuthors(context.Background(), service.store.Pool, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if marks["wording-ask"] != tc.marked {
				t.Errorf("the ask's recorded person-typed mark is %t, want %t", marks["wording-ask"], tc.marked)
			}
		})
	}
}
