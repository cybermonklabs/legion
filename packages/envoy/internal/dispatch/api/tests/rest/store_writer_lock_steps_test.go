//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestEveryApiStoreWriterTakesTheStoreLockOrder is this package's half of the check
// c-lock-order. graphstoretest.StoreWriteCallSites is the register of the call sites of the node
// and tuple store's writers, beside the test that drives each site's lock steps. Twenty-three of
// them live here, and this test drives them all:
//
//   - the comment path (createCommentFor, through queueCommentRow, which queues the node through
//     graphstore.QueueNodes before the row, and queueCommentCreated, which queues the tuples
//     through graphstore.QueueCaused, then graphstore.QueueAuthored), run on an issue and on a
//     project document;
//   - a session's reply to a mention (replyComment, through the same three, and then
//     queueAnsweredDelivery, which records the session the answered attempt reached: that session
//     is the reply's author, whose node row the reply already holds, and its delivered_to tuple is
//     appended under the reply's own event, so it takes no lock the reply's earlier steps do not);
//   - the relay's settle of a comment mention's delivery and of a targeted
//     message's (settleRelayIntent), each of which records the session it reached under
//     its receipt, in the batch that appends the receipt (graphstore.QueueReached);
//   - the follower route (asks.Follow), which follows the ask
//     for a session before the event it appends and moves the node that follow made onto that
//     event (graphstore.QueueCaused), and an ask's create (asks.Open), whose node write states
//     the asker's node beside the ask's (graphstore.AskFacts) and which moves both onto the event
//     it appends;
//   - an approval request renewed (asks.RenewApproval), once on a retry by a session that did not
//     follow it, which follows it before the ask.follower_added it appends and moves the node
//     onto that event, as the follower route does, once on a retry by a session that follows it
//     already, which appends no event and states nothing of its follow, and once handing the
//     request back, which follows after its event and states the node under it in the follow's
//     own statement;
//   - a run of the command bar, its record (recordGoingRequest) and one frame of it
//     (appendGoingEvent), which takes no owner lock, and a frame of a run a pod of the release
//     before recorded with no node, which writes that node from the run's row first
//     (lockGoingRun, through graphstore.WriteRun), each in a transaction of its own that writes
//     through graphstore.Write; and the sweep's end of a run an hour after it was asked
//     (goRunGone), which takes the frame's order and states the run's node gone through
//     graphstore.WriteState before it deletes the run's rows;
//   - an issue's own field write made for a run (writeIssue, the write core the PATCH and
//     each step of a status change run), an edit of an ask's words and of a comment's
//     words made for a run (asks.Reword, editComment), and an edit and a delete of an
//     issue message and a delete of a comment made for a run (editMessage, deleteMessage,
//     deleteComment), each of which plans the node of what it changed in its read phase
//     (graphstore.PlanChangedForRun) and queues that node's write after its own row and
//     document writes (graphstore.QueueNodes) and what the node states, with its
//     changed_by_run, right after its event (graphstore.QueueCaused);
//   - a person's unsettle of a requirement through the node-operations route
//     (conversationnodes.Apply), which takes the issue's node row (graphstore.TakeIssueNodes)
//     before the row of the requirement it reads, so every writer of an issue's requirements and
//     checks takes the issue's node first; the register does not list it, since graphcensus's
//     sizing holds no term for the two kinds;
//   - three writes of a document version, each of which runs the block index (refs'
//     BlockIndexing.Queue) under the revision fence and appends what it stated under the event
//     that recorded the version: an upload creating an issue's document (storeArtifact), an edit
//     of a project document (editArtifact, through commitArtifactVersionEvent), and an issue's
//     create with its spec (createIssue). The upload and the create also write the node of what
//     they create - the document's, and the issue's and its spec's - before the row that names
//     it, and so before the version whose insert writes the fence row, which names that row.
//
// The order is written on api/inbox_read.go's markInboxReadThreads: the owner's lock comes first; a
// node's graph_nodes row is written before any projection row whose foreign key names it; the
// event is appended before the tuples whose cause it is; a write of several nodes takes them in
// ascending (kind, id); and a writer under the revision fence takes the document's
// document_block_versions row before it writes any of the document's block statement. Each path
// lists the steps it takes in the order it takes them, and that list is checked against the order
// (requireTheWrittenOrderAdmits). A path that takes fewer steps than the order lists declares only
// the steps it takes. Then each step is held, with one run of the path per step: another
// transaction holds what the step takes, and once the path's own backend has queued behind it the
// test reads the statement that backend waits at (pg_stat_activity), which has to be the statement
// that takes the step, the table locks its transaction holds (pg_locks), which have to include
// every earlier step's, and the rows it has locked, none of which may be a later step's
// (requireEachStepIsWaitedAtInTurn). Every run is then held to leaving no node or tuple row with a
// negative cause (storetest.RequireNoMarkedCause).
//
// Every event these paths append is an issue's or a project document's, so its owner's row is the
// one its owner lock stands for (events.Broker's lockEventOwner), and its project_key is null.
// None of them locks the event's project row, and every run is held to locking no projects row,
// with two exceptions. The issue's create writes an issue that does not exist before it, so its
// owner is its project, whose row it numbers the issue with (projectOwner). A new document's row
// names its project, and an issue's row a PATCH writes a second time has its foreign key into
// projects checked again; each takes the project row `for key share`, and that conflicts with no
// lock an event's project is taken with (projectKeyShare). A run of the command bar appends no
// event.
// If this test fails because it is brittle, delete it.
func TestEveryApiStoreWriterTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewStoreWriterRig(t)
	for _, writer := range []apitest.StoreWriter{
		rig.CommentCreate("createCommentFor on an issue", "/api/v1/issues/"+rig.Issue+"/comments",
			apitest.OwnerLockStep(store.IssueOwner(rig.Issue))),
		rig.CommentCreate("createCommentFor on a project document", "/api/v1/artifacts/"+rig.Document+"/comments",
			apitest.OwnerLockStep(store.ArtifactOwner(rig.Document))),
		rig.MentionReply(), rig.RelayIntentSettle(),
		rig.GoingRecord(), rig.GoingFrame(), rig.GoingFrameOfARunWithNoNode(), rig.GoingRunGone(),
		rig.IssuePatchForRun(), rig.NodeOperationUnsettle(), rig.AskEditForRun(), rig.CommentEditForRun(),
		rig.MessageEditForRun(), rig.CommentDeleteForRun(), rig.MessageDeleteForRun(),
		rig.AskFollow(), rig.AskCreate(), rig.ApprovalRetry(), rig.ApprovalFollowerRetry(), rig.ApprovalHandBack(),
		rig.DocumentUpload(), rig.DocumentEdit(), rig.IssueCreate(),
	} {
		t.Run(writer.Name, func(t *testing.T) {
			apitest.RequireTheWrittenOrderAdmits(t, writer)
			testserver.RequireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}

// The lock-step rig settles its seed deliveries before measuring a writer. No relay may run beside
// it afterwards: the test drives the relay's settle itself while holding each of its locks.
func TestTheStoreWriterRigLeavesNoOutboxRunning(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStoreWriterRig(t)
	name := rig.Database.Pool.Config().ConnConfig.Database
	servers := testserver.QuietServersOn(name)
	if len(servers) == 0 {
		t.Fatal("the rig's server was not registered")
	}
	for _, server := range servers {
		if server.Relaying.Load() {
			t.Fatal("an outbox runs beside the rig after it settled its seed deliveries")
		}
	}
}
