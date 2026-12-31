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

func countBlockReadBacks(t *testing.T) *atomic.Int64 {
	t.Helper()
	count := &atomic.Int64{}
	if !blockReadBacksCounted.CompareAndSwap(nil, count) {
		t.Fatal("another test is counting block read-backs")
	}
	testcleanup.Add(t, func() { blockReadBacksCounted.Store(nil) })
	return count
}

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
			if len(rendered) != 0 {
				t.Errorf("the edit rendered %d whole documents, want none beside the open document's rendering:\n%s", len(rendered), renderedList(rendered))
			}
			whole, err := documentMarkdown(persistedProofTree(t, service.store, artifactID))
			if err != nil {
				t.Fatalf("render the stored document: %v", err)
			}
			if stored := documentText(t, service, artifactID); stored != whole {
				t.Errorf("the document's text is %q, want the whole render %q", stored, whole)
			} else if strings.Count(stored, " v") != replaces {
				t.Errorf("the stored text holds %d of the %d replacements", strings.Count(stored, " v"), replaces)
			}
		})
	}
}
