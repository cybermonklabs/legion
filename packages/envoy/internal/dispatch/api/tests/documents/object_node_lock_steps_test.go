//go:build testhooks

package documents_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// TestEveryObjectNodeWriterTakesTheStoreLockOrder holds the create sites that write an ask's
// and a message's node, in its project or between its parties, and the removal that states a
// document's node gone, to the store's lock order, as TestEveryApiStoreWriterTakesTheStoreLockOrder
// holds the comment paths, with the same machinery: each path lists its steps in the order it
// takes them, the list is checked against the written order (requireTheWrittenOrderAdmits), and
// each step is held in turn while the path's own backend is read at the statement it waits at and
// the table locks it holds (requireEachStepIsWaitedAtInTurn). The paths are a question and a
// message on an issue, an approval request, the ask a settled document's new
// ask block opens (asks.Open writes all three), a broadcast's copy (writeBroadcast), a session's reply to a
// message (insertSessionReply) and the removal of an untouched document (removeArtifact), once of
// a document no lens stands on and once of one a lens with a finding stands on, whose lens cascade
// that removal is held at between the row's delete and the event (lensedDocumentRemoval). The
// issue create and a document's upload, which write their object's node before the block index
// runs, are paths of TestEveryApiStoreWriterTakesTheStoreLockOrder, which holds that node step
// with the block index's.
//
// What each create is held to is the store's lock order for its object's node: its owner lock
// first, then the object's node, written before the row that holds the object, the event,
// appended after that row, and the facts the node write stated, appended after the event that
// causes them. The id of each object is drawn inside its own transaction, so no other transaction
// can hold its node or its row before they exist: those steps are held at their tables' writes
// (holdTableWrites).
//
// Its controls are the ask create's node write skipped (asks/open.go): held at the ask's node, the
// path then waits at the author follow's node write rather than its own, or at none; the session
// reply's node write moved after its row (api/conversations/message_delivery.go insertSessionReply): held at the
// reply's node, the path then already holds the lock its row takes, and held at its row, it holds
// no lock of its node; the removal's gone statement moved after the row's delete
// (api/documents/artifact_removal.go), which fails the same two ways; the removal's lens cascade moved
// before the row's delete, where it reads no stale lens and writes nothing, so held at the
// finding's node row the path never waits there; and the cascade run in a transaction of its own
// after the removal commits, which held at either node row of the cascade holds no lock of the
// document's row, held at the cascade's state tuples waits at the gone statement's append
// instead, and held at the event holds no lock of graph_tuples.
// If this test fails because it is brittle, delete it.
func TestEveryObjectNodeWriterTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewStoreWriterRig(t)
	for _, writer := range []apitest.StoreWriter{
		rig.ObjectCreate("the ask create on an issue", "the ask", "asks", "insert into asks (",
			[]apitest.StoreStep{apitest.OwnerLockStep(store.IssueOwner(rig.Issue))},
			"/api/v1/issues/"+rig.Issue+"/asks", map[string]any{"question": "Does the lock order hold?"}),
		rig.ObjectCreate("createStoredMessage on an issue", "the message", "messages", "insert into messages (",
			[]apitest.StoreStep{apitest.OwnerLockStep(store.IssueOwner(rig.Issue))},
			"/api/v1/issues/"+rig.Issue+"/messages", map[string]any{"body": "A message the lock steps hold."}),
		rig.ApprovalRequest(),
		rig.AskBlockSettle(t),
		rig.BroadcastCopy(),
		rig.SessionReply(),
		rig.DocumentRemoval(),
		rig.LensedDocumentRemoval(),
	} {
		t.Run(writer.Name, func(t *testing.T) {
			apitest.RequireTheWrittenOrderAdmits(t, writer)
			testserver.RequireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}
