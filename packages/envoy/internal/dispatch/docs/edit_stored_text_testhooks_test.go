//go:build testhooks

package docs

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// countBlockReadBacks counts every read-back of a document-level block the package makes from here
// to the end of the test (blockReadBacksCounted), as countRenders records its renders. One test
// counts at a time, and the count is taken away in a cleanup (testcleanup.Add).
func countBlockReadBacks(t *testing.T) *atomic.Int64 {
	t.Helper()
	count := &atomic.Int64{}
	if !blockReadBacksCounted.CompareAndSwap(nil, count) {
		t.Fatal("another test is counting block read-backs")
	}
	testcleanup.Add(t, func() { blockReadBacksCounted.Store(nil) })
	return count
}

// A batch of replaces in one large block reads that block back once for each replace and once for
// the block it started from, since each replace starts from the very block the one before it left
// and the batch shares one read-back of each, and it renders the document once: the read-back it
// answers with is cut from the rendering it stores. A conditional batch runs its operations a
// second time to resolve the blocks its precondition must name, and judges nothing in that run, so
// it costs the same.
//
//nolint:paralleltest // it installs process-wide render and block read-back counters.
func TestReplacesInOneBlockReadItBackOnceEachAndRenderTheDocumentOnce(t *testing.T) {
	const replaces = 4
	words := make([]string, 2000)
	for index := range words {
		words[index] = fmt.Sprintf("w%04d", index)
	}
	large := strings.Join(words, " ") + "."
	ops := make([]model.EditOp, replaces)
	for index := range ops {
		word := words[100*(index+1)]
		ops[index] = model.EditOp{Op: "replace", Find: word, With: "v" + word[1:]}
	}
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%v", conditional), func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Intro.\n\n"+large+"\n")
			settleCurrentGeneration(t, service, artifactID)
			// The edit before the measured one leaves the room's rendering state holding the state
			// it wrote, so the measured edit meets a warm room, as an edit of a document someone
			// reads does.
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Intro.", With: "Intro, warmed."}}, editingSession, nil); err != nil {
				t.Fatal(err)
			}
			var precondition *model.EditPrecondition
			if conditional {
				block := liveTree(t, service, artifactID).Children[1]
				token, err := nodeToken(block)
				if err != nil {
					t.Fatal(err)
				}
				precondition = &model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: block.ID(), Token: token}}}
			}
			readBacks := countBlockReadBacks(t)
			renders := countRenders(t)
			outcome, err := joinedApplyOps(service, artifactID, ops, editingSession, precondition)
			rendered := renders()
			if err != nil || !outcome.Changed {
				t.Fatalf("apply replaces: outcome=%+v error=%v", outcome, err)
			}
			if got := readBacks.Load(); got > replaces+1 {
				t.Errorf("%d replaces read the block back %d times, want at most %d", replaces, got, replaces+1)
			}
			stored := documentText(t, service, artifactID)
			if len(rendered) != 1 || rendersOf(rendered, stored) != 1 {
				t.Errorf("rendered %d documents, %d the stored text, want only that one", len(rendered), rendersOf(rendered, stored))
			}
		})
	}
}
