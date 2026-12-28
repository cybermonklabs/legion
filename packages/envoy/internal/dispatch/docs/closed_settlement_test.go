//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closedSettlementParagraph  = "Stored before the close."
	closedSettlementText       = closedSettlementParagraph + "\n"
	closedSettlementVersionOne = "Versioned before the document was edited.\n"
	closedSettlementDelay      = 20 * time.Millisecond
	refusedKeystroke           = "Typed after the close margin."
	settlementEndedOnRefusal   = "dispatch: document settlement ended on a room update its closed issue refused"
)

type closedSettlementFixture struct {
	database   *store.Store
	service    *Service
	server     *httptest.Server
	held       *heldStore
	artifactID string
}

func (f closedSettlementFixture) settleSoon() {
	if f.service.settle != closedSettlementDelay {
		f.service.settle = closedSettlementDelay
	}
}

func (f closedSettlementFixture) resume(t *testing.T) {
	t.Helper()
	f.settleSoon()
	if err := f.service.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("resume the owed settlements: %v", err)
	}
}

func (f closedSettlementFixture) storedText() string {
	loaded, err := NewPgVersioned(f.database).Load(context.Background(), f.artifactID)
	if err != nil {
		return fmt.Sprintf("unread: %v", err)
	}
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		return fmt.Sprintf("undecodable: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		return fmt.Sprintf("unreadable: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		return fmt.Sprintf("unrendered: %v", err)
	}
	return fmt.Sprintf("%q", markdown)
}

func (f closedSettlementFixture) waitForNoSettlement(t *testing.T) {
	t.Helper()
	waitFor(t, roomWait(t), "no settlement of the document to be armed or running", func() bool {
		state := f.service.lockExistingState(f.artifactID)
		if state == nil {
			return true
		}
		defer f.service.unlockState(f.artifactID, state)
		return state.settling == 0 && !f.service.isSettleTimerArmed(state.settle)
	})
}

type refusalWatch struct {
	failed    atomic.Bool
	failedNow chan struct{}
	closes    atomic.Int64
	parked    chan struct{}
	release   chan struct{}
	once      sync.Once
}

func (w *refusalWatch) let() { w.once.Do(func() { close(w.release) }) }

func (f closedSettlementFixture) admitBeforeTheClose(t *testing.T) *docstest.Peer {
	t.Helper()
	alice := connectWithScope(t, f.server.URL, f.artifactID, "alice", "read-write", closedSettlementText)
	closeIssueAgo(t, f.database, "CORE-1", 2*time.Minute)
	return alice
}
