package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnAskStateWriteWhoseVersionWriteCannotLoadLeavesTheWriteWholeAtCommit: an issue's ask-state
// write changes a document's ask block, appends its update and then meets ErrDocumentUnloadable
// from its version write, which WriteIssueAskStates leaves the document as it is for and does not
// return. The write then holds no update without the version and the rendering it publishes with,
// so the transaction commits and publishes without an index past either list.
func TestAnAskStateWriteWhoseVersionWriteCannotLoadLeavesTheWriteWholeAtCommit(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
	settleCurrentGeneration(t, service, artifactID)
	region := blockAskOn(t, service, artifactID, "region")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	closer := model.Actor{Kind: "user", ID: "carol"}
	var fired atomic.Bool
	unloadable := func(room string) error {
		if room != artifactID || !fired.CompareAndSwap(false, true) {
			return nil
		}
		return fmt.Errorf("%w: the stored history fails to load under the ask-state write's version write", ErrDocumentUnloadable)
	}
	service.commitHooks.beforeVersionWrite.Store(&unloadable)
	defer service.commitHooks.beforeVersionWrite.Store(nil)

	err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
			return fmt.Errorf("lock the issue: %w", err)
		}
		if _, err := service.WriteIssueAskStates(ctx, "DOC-1", []model.Ask{withdrawnAsk(region, closer)}, closer, true); err != nil {
			return fmt.Errorf("write the issue's ask states: %w", err)
		}
		if !fired.Load() {
			return errors.New("the ask-state write made no version write, so it never met ErrDocumentUnloadable")
		}
		write := joinedLiveWrite(ctx, artifactID)
		if write == nil {
			return nil
		}
		if len(write.updates) != len(write.versions) || len(write.updates) != len(write.renderings) {
			return fmt.Errorf("the write holds %d updates, %d versions and %d renderings, want one version and one rendering for each update it publishes",
				len(write.updates), len(write.versions), len(write.renderings))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("the ask-state write's transaction: %v", err)
	}
	if text := documentText(t, service, artifactID); !strings.Contains(text, "Which region?") {
		t.Errorf("the document renders\n%s\nwant its ask block still in it once the write committed", text)
	}
}
