//go:build testhooks

package docs

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStampThatWritesNothingNamesTheEditorOfAnEditMadeAfterTheSettlementsFirstRead(t *testing.T) {
	t.Parallel()
	service, artifactID, ask, bob := stampFixture(t)
	head := storedHead(t, service.store, artifactID)
	paused, proceed := make(chan struct{}), make(chan struct{})
	letDelivery := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, letDelivery)
	var pausing atomic.Bool
	delivered := func(room string, _ *roomCursor, seq uint64, _ crdt.LoggedUpdate, _ *commitNote) {
		if room == artifactID && seq != 0 && pausing.CompareAndSwap(true, false) {
			close(paused)
			<-proceed
		}
	}
	service.commitHooks.afterClassDelivered.Store(&delivered)
	letPaused := func(room string) {
		select {
		case <-paused:
			if room == artifactID {
				letDelivery()
			}
		default:
		}
	}
	service.OnReadPointDrainForTest(letPaused)
	service.afterSettleReconcile = letPaused
	var stamped atomic.Value
	version, release := settleWithAnEditAfterTheFirstRead(t, service, artifactID, ask, bob, func() func() {
		observed, credited := make(chan struct{}), make(chan error, 1)
		letObserver := sync.OnceFunc(func() { close(observed) })
		testcleanup.Add(t, letObserver)
		service.afterCreditUpdate = func(room string) {
			if room == artifactID {
				<-observed
			}
		}
		room := service.srv.GetDoc(artifactID)
		_, update := peerEdit(t, room, func(tree *pmdoc.Node) *pmdoc.Node {
			tree = replaceRun("Should we ship?", "Should we ship on Monday?")(tree)
			pmdoc.EnsureBlockIDs(tree)
			stamped.Store(tree.Children[len(tree.Children)-1].ID())
			return tree
		})
		pausing.Store(true)
		go func() { credited <- crdt.ApplyUpdateV1(room, update, "peer") }()
		testwait.Receive(t, "bob's update observer to pause inside its drain", paused)
		return func() {
			t.Helper()
			letObserver()
			if err := testwait.Receive(t, "bob's update to finish applying", credited); err != nil {
				t.Fatalf("bob's update: %v", err)
			}
		}
	})
	service.commitHooks.afterClassDelivered.Store(nil)
	service.OnReadPointDrainForTest(nil)
	tree := liveTree(t, service, artifactID)
	if id, _ := stamped.Load().(string); id == "" || tree.Children[len(tree.Children)-1].ID() != id {
		t.Fatalf("alice's paragraph carries id %q, want %q, bob's: this test is for a settlement whose stamp mints nothing", tree.Children[len(tree.Children)-1].ID(), id)
	}
	if cursor := settlementCursor(t, service.store, artifactID); cursor <= head {
		t.Errorf("version %d records the stored head %d, want one past %d: the version holds bob's update, which the settlement did not store", version, cursor, head)
	}
	release()
}
