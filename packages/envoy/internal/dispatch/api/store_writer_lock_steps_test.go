package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const storeStepWait = 20 * time.Second

// TestEveryApiStoreWriterTakesTheStoreLockOrder is this package's half of the check
// c-lock-order. The storewriters analyzer holds the register that lists every call site of the node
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
//   - the follower route (changeAskFollower, through appendCausingEvent), which follows the ask
//     for a session before the event it appends and moves the node that follow made onto that
//     event (graphstore.QueueCaused), and an ask's create (createAskFor), whose node write states
//     the asker's node beside the ask's (graphstore.AskFacts) and which moves both onto the event
//     it appends;
//   - an approval request renewed (renewApprovalAsk), once on a retry by a session that did not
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
//     words made for a run (editAsk, editComment), and an edit and a delete of an
//     issue message and a delete of a comment made for a run (editMessage, deleteMessage,
//     deleteComment), each of which plans the node of what it changed in its read phase
//     (graphstore.PlanChangedForRun) and queues that node's write after its own row and
//     document writes (graphstore.QueueNodes) and what the node states, with its
//     changed_by_run, right after its event (graphstore.QueueCaused);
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
	rig := newStoreWriterRig(t)
	for _, writer := range []storeWriter{
		rig.commentCreate("createCommentFor on an issue", "/api/v1/issues/"+rig.issue+"/comments",
			ownerLockStep(store.IssueOwner(rig.issue))),
		rig.commentCreate("createCommentFor on a project document", "/api/v1/artifacts/"+rig.document+"/comments",
			ownerLockStep(store.ArtifactOwner(rig.document))),
		rig.mentionReply(), rig.relayIntentSettle(),
		rig.goingRecord(), rig.goingFrame(), rig.goingFrameOfARunWithNoNode(), rig.goingRunGone(),
		rig.issuePatchForRun(), rig.askEditForRun(), rig.commentEditForRun(),
		rig.messageEditForRun(), rig.commentDeleteForRun(), rig.messageDeleteForRun(),
		rig.askFollow(), rig.askCreate(), rig.approvalRetry(), rig.approvalFollowerRetry(), rig.approvalHandBack(),
		rig.documentUpload(), rig.documentEdit(), rig.issueCreate(),
	} {
		t.Run(writer.name, func(t *testing.T) {
			requireTheWrittenOrderAdmits(t, writer)
			requireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
	t.Run("reasoning-transaction-plans", testReasoningTransactionPlans)
}

// The lock-step rig settles its seed deliveries before measuring a writer. No relay may run beside
// it afterwards: the test drives the relay's settle itself while holding each of its locks.
func TestTheStoreWriterRigLeavesNoOutboxRunning(t *testing.T) {
	t.Parallel()
	rig := newStoreWriterRig(t)
	name := rig.database.Pool.Config().ConnConfig.Database
	servers := quietServersOn(name)
	if len(servers) == 0 {
		t.Fatal("the rig's server was not registered")
	}
	for _, server := range servers {
		if server.relaying.Load() {
			t.Fatal("an outbox runs beside the rig after it settled its seed deliveries")
		}
	}
}

type orderStep int

const (
	ownerStep orderStep = iota
	fenceStep
	nodeStep
	projectionStep
	eventStep
	tupleStep
)

const (
	rowShareMode     = "RowShareLock"
	rowExclusiveMode = "RowExclusiveLock"
)

func parseTimeMode(mode string) bool {
	return mode == rowShareMode || mode == rowExclusiveMode
}

type tableLock struct {
	table, mode string
}

func (l tableLock) String() string { return l.mode + " on " + l.table }

type storeStep struct {
	name   string
	order  orderStep
	names  string
	caused bool
	fenced bool
	// beforeGraphOpen is a preparation-time table hold, not an executed row lock.
	beforeGraphOpen bool
	hold            func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun)
	at              string
	takes           []tableLock
}

type storeWriter struct {
	name  string
	steps []storeStep
	// planSite names the real writer whose initial graph plan this driver checks.
	planSite string
	// priorLock requires the complete graph plan before the first row lock.
	priorLock       bool
	ready           func(t *testing.T, ctx context.Context) storeWriterRun
	projectKeyShare bool
	projectOwner    bool
}

type storeWriterRun struct {
	made graphstore.Node
	// planExtra is what a planSite writer's first plan declares beside its own node
	// (lockstep.RequireTransactionPlan); planNodes are the heads a priorLock writer must hold
	// before its first row lock (storetest.CheckGraphRowWait).
	planExtra []store.GraphNode
	planNodes []store.GraphNode
	answered  string
	write     func() error
}

const (
	nodeWriteStatement          = "insert into graph_nodes ("
	armsStatement               = "with graph_nodes_written as ("
	commentInsertStatement      = "insert into comments ("
	eventAppendStatement        = "with appended as ( insert into events ("
	tupleAppendStatement        = "with written as ("
	plainTupleAppendStatement   = "insert into graph_tuples ("
	followStatement             = "with followed as ("
	versionStatement            = "with head as (select "
	blockRowStatement           = "insert into document_blocks ("
	frameValueStatement         = "insert into graph_tuples ("
	goingRequestInsertStatement = "insert into going_requests ("
	goingEventInsertStatement   = "insert into going_events ("
	runRowReadStatement         = "select id::text, author, project, words, created_at, ends_at from going_requests"
	goingRunDeleteStatement     = "delete from going_requests where id = "
	patchRowStatement           = "update issues set "
	askWordsStatement           = "update asks set question = $2"
	commentWordsStatement       = "update comments set body = $2"
	messageWordsStatement       = "update messages set body = $2, edited_at = $3"
	commentClearStatement       = "update comments set body = '', suggestion = null, deleted_at = $3"
	messageClearStatement       = "update messages set body = '', deleted_at = $3"
)

func (r *storeWriterRig) commentCreate(name, route string, owner storeStep) storeWriter {
	return storeWriter{
		name: name,
		steps: []storeStep{
			owner,
			{
				name: "the comment's node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the comment's row", order: projectionStep, names: "the comment's node",
				hold: holdTableWrites("comments"), at: commentInsertStatement,
				takes: []tableLock{{"comments", rowExclusiveMode}},
			},
			eventAppendStep(),
			tupleAppendStep(),
			authorNodeStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login := r.fresh("lockwriter")
			author := model.Actor{Kind: "user", ID: login}
			return storeWriterRun{
				made: graphstore.PersonNode(login, author, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					return statusOrError(dispatchRequest(t, r.call, http.MethodPost, route,
						map[string]any{"body": "A remark the lock steps hold."}, login), http.StatusCreated)
				},
			}
		},
	}
}

func (r *storeWriterRig) mentionReply() storeWriter {
	return storeWriter{
		name: "replyComment",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the reply's node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the reply's row", order: projectionStep, names: "the reply's node",
				hold: holdTableWrites("comments"), at: commentInsertStatement,
				takes: []tableLock{{"comments", rowExclusiveMode}},
			},
			eventAppendStep(),
			tupleAppendStep(),
			authorNodeStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			answered := decodeMentionedComment(t, postMentionedComment(t, r.handler, r.issue, map[string]any{
				"body": "Does this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
			}))
			r.settleIntents(t, answered.ID)
			settledCommentDeliveries(t, r.database, answered.ID)
			session := r.fresh("lock-steps-session")
			if _, err := r.database.Pool.Exec(ctx, `
				update comment_deliveries
				set state = 'failed', error = 'the send did not land', envelope_id = null, session_id = $2
				where comment_id = $1 and target = 'session:s1' and attempt = 1
			`, answered.ID, session); err != nil {
				t.Fatalf("leave the mention's attempt failed at session %s: %v", session, err)
			}
			author := model.Actor{Kind: "session", ID: session}
			return storeWriterRun{
				made:     graphstore.SessionNode(session, author, time.Now().UTC(), graphstore.NoEvent),
				answered: answered.ID,
				write: func() error {
					return statusOrError(bearerRequest(t, r.call, http.MethodPost, "/api/v1/comments/"+answered.ID+"/reply", map[string]any{
						"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "Yes, it ships.",
					}), http.StatusCreated)
				},
			}
		},
	}
}

func (r *storeWriterRig) relayIntentSettle() storeWriter {
	return storeWriter{
		name:  "settleRelayIntent",
		steps: r.settleSteps(),
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			session := r.fresh("lock-steps-session")
			var claimed time.Time
			var mode string
			if err := r.database.Pool.QueryRow(ctx, `
				update comment_deliveries
				set state = 'pending', envelope_id = null, error = null, session_id = $2, claimed_at = now()
				where comment_id = $1 and target = 'session:s1' and attempt = 1
				returning claimed_at, delivery
			`, r.mentioned, session).Scan(&claimed, &mode); err != nil {
				t.Fatalf("leave the mention's attempt pending at session %s: %v", session, err)
			}
			var intentID string
			if err := r.database.Pool.QueryRow(ctx, `
				insert into delivery_intents (
					post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id, claimed_at
				)
				values ('comment', $1, 'session:s1', 1, $2, 's1', 'mention', $3, $4, $5)
				on conflict (post_kind, post_id, target, attempt)
				do update set state = 'pending', settled_at = null, last_error = null, claimed_at = excluded.claimed_at
				returning id::text
			`, r.mentioned, "issue:"+r.issue, mode, model.CommentMentionIdempotencyKey(r.mentioned, "session:s1", mode), claimed).Scan(&intentID); err != nil {
				t.Fatalf("leave the mention's delivery intent pending: %v", err)
			}
			comment, err := r.direct.loadComment(ctx, r.database.Pool, r.mentioned)
			if err != nil {
				t.Fatalf("load the mentioned comment: %v", err)
			}
			actor := model.Actor{Kind: "user", ID: "alice"}
			envelope := "lock-steps-envelope"
			return storeWriterRun{
				made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					intent := model.DeliveryIntent{
						ID: intentID, PostKind: model.IntentPostComment, PostID: comment.ID,
						Target: "session:s1", Attempt: 1,
					}
					outcome, err := r.direct.settleRelayIntent(ctx, intent,
						&commentRelay{s: r.direct, intent: intent, comment: comment, actor: actor},
						relaySettle{
							claim:         attemptClaim{attempt: 1, claimedAt: claimed},
							intentState:   model.IntentSent,
							attemptState:  model.DeliveryStateSent,
							envelopeID:    &envelope,
							updateAttempt: true,
						}, model.Fence{})
					if err != nil {
						return err
					}
					if !outcome.Settled || outcome.State != model.IntentSent {
						return fmt.Errorf("the intent settled %+v, want settled sent", outcome)
					}
					return nil
				},
			}
		},
	}
}

func (r *storeWriterRig) goingRecord() storeWriter {
	return storeWriter{
		name:     "recordGoingRequest",
		planSite: "api/going.go#recordGoingRequest",
		steps: []storeStep{
			{
				name: "the run's interaction node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the run's tuples", order: tupleStep,
				hold: holdTableWrites("graph_tuples"), at: tupleAppendStatement,
				takes: []tableLock{{"graph_tuples", rowExclusiveMode}},
			},
			{
				name: "the run's row", order: projectionStep, names: "the run's interaction node",
				hold: holdTableWrites("going_requests"), at: goingRequestInsertStatement,
				takes: []tableLock{{"going_requests", rowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login := r.fresh("lockasker")
			asker := model.Actor{Kind: "user", ID: login}
			return storeWriterRun{
				made: graphstore.PersonNode(login, asker, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					_, err := r.direct.recordGoingRequest(ctx, asker, "LOCK", "What do the lock steps hold?")
					return err
				},
			}
		},
	}
}

func (r *storeWriterRig) goingFrame() storeWriter {
	return storeWriter{
		name:      "appendGoingEvent",
		priorLock: true,
		steps: []storeStep{
			{
				name: "the run's interaction node", order: nodeStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
					holdRow(t, ctx, holder, `select 1 from graph_nodes where kind = 'interaction' and id = $1 for no key update`, run.made.ID)
				},
				at:    graphstore.NodeRowLockSQL,
				takes: []tableLock{{"graph_nodes", rowShareMode}},
			},
			{
				name: "the run's row", order: projectionStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
					holdRow(t, ctx, holder, `select 1 from going_requests where id = $1::uuid for update`, run.made.ID)
				},
				at:    goingNextFrame,
				takes: []tableLock{{"going_requests", rowShareMode}},
			},
			{
				name: "the frame's value", order: tupleStep,
				hold: holdTableWrites("graph_tuples"), at: frameValueStatement,
				takes: []tableLock{{"graph_tuples", rowExclusiveMode}},
			},
			{
				name: "the frame's row", order: projectionStep, names: "the run's interaction node",
				hold: holdTableWrites("going_events"), at: goingEventInsertStatement,
				takes: []tableLock{{"going_events", rowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			run, err := r.direct.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "alice"}, "LOCK", "Which frame do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the frame is written of: %v", err)
			}
			return storeWriterRun{
				made:      graphstore.Node{Kind: graphstore.KindInteraction, ID: run.ID},
				planNodes: []store.GraphNode{{Kind: graphstore.KindInteraction, ID: run.ID}},
				write: func() error {
					_, err := appendGoingEvent(ctx, r.callStore.Pool, run.ID, going.Text("A frame the lock steps hold."))
					return err
				},
			}
		},
	}
}

func (r *storeWriterRig) goingFrameOfARunWithNoNode() storeWriter {
	return storeWriter{
		name:      "appendGoingEvent of a run with no node",
		priorLock: true,
		steps: []storeStep{
			{
				name: "the run's interaction node, which it finds missing", order: nodeStep,
				beforeGraphOpen: true,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
					if _, err := holder.Exec(ctx, "lock table graph_nodes in exclusive mode"); err != nil {
						t.Fatalf("hold graph_nodes in exclusive mode: %v", err)
					}
				},
				at:    graphstore.NodeRowLockSQL,
				takes: []tableLock{{"graph_nodes", rowShareMode}},
			},
			{
				name: "the run's row", order: projectionStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
					holdRow(t, ctx, holder, `select 1 from going_requests where id = $1::uuid for update`, run.made.ID)
				},
				at:    runRowReadStatement,
				takes: []tableLock{{"going_requests", rowShareMode}},
			},
			{
				name: "the run's interaction node and its author's", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the run's tuples", order: tupleStep,
				hold: holdTableWrites("graph_tuples"), at: tupleAppendStatement,
				takes: []tableLock{{"graph_tuples", rowExclusiveMode}},
			},
			{
				name: "the frame's row", order: projectionStep, names: "the run's interaction node and its author's",
				hold: holdTableWrites("going_events"), at: goingEventInsertStatement,
				takes: []tableLock{{"going_events", rowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			var id string
			author := r.fresh("lock-steps-older-pod-asker")
			if err := r.database.Pool.QueryRow(ctx, `
				insert into going_requests (author, project, words, ends_at)
				values (jsonb_build_object('kind', 'user', 'id', $1::text), 'LOCK', 'Which node does the older pod''s run hold?',
				        now() + interval '1 hour')
				returning id::text
			`, author).Scan(&id); err != nil {
				t.Fatalf("record a run as a pod of the release before: %v", err)
			}
			if _, err := r.database.Pool.Exec(ctx, `
				insert into going_events (request_id, sequence, name, data) values ($1::uuid, 1, 'text', '{"text":"First "}'::jsonb)
			`, id); err != nil {
				t.Fatalf("store the older pod's frame of run %s: %v", id, err)
			}
			return storeWriterRun{
				made: graphstore.Node{Kind: graphstore.KindInteraction, ID: id},
				planNodes: []store.GraphNode{
					{Kind: graphstore.KindInteraction, ID: id}, {Kind: graphstore.KindPerson, ID: author},
				},
				write: func() error {
					sequence, err := appendGoingEvent(ctx, r.callStore.Pool, id, going.Text("A frame of the older pod's run."))
					if err == nil && sequence != 2 {
						return fmt.Errorf("the frame took sequence %d, want 2, after the older pod's", sequence)
					}
					return err
				},
			}
		},
	}
}

func (r *storeWriterRig) goingRunGone() storeWriter {
	return storeWriter{
		name:      "goRunGone",
		priorLock: true,
		steps: []storeStep{
			{
				name: "the run's interaction node", order: nodeStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
					holdRow(t, ctx, holder, `select 1 from graph_nodes where kind = 'interaction' and id = $1 for no key update`, run.made.ID)
				},
				at:    graphstore.NodeRowLockSQL,
				takes: []tableLock{{"graph_nodes", rowShareMode}},
			},
			{
				name: "the run's interaction node, written gone", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the node's state tuple", order: tupleStep,
				hold: holdTableWrites("graph_tuples"), at: keptCauseMoveStatement,
				takes: []tableLock{{"graph_tuples", rowExclusiveMode}},
			},
			{
				name: "the run's row", order: projectionStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
					holdRow(t, ctx, holder, `select 1 from going_requests where id = $1::uuid for update`, run.made.ID)
				},
				at:    goingRunDeleteStatement,
				takes: []tableLock{{"going_requests", rowExclusiveMode}},
			},
			{
				name: "the run's frame's row", order: projectionStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
					holdRow(t, ctx, holder, `select 1 from going_events where request_id = $1::uuid and sequence = 1 for update`, run.made.ID)
				},
				at:    goingRunDeleteStatement,
				takes: []tableLock{{"going_events", rowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			run, err := r.direct.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: r.fresh("lock-steps-swept-asker")}, "LOCK",
				"Which run do the lock steps state gone?")
			if err != nil {
				t.Fatalf("record the run the sweep states gone: %v", err)
			}
			if _, err := appendGoingEvent(ctx, r.database.Pool, run.ID, going.Text("A frame the sweep's cascade takes.")); err != nil {
				t.Fatalf("append the frame of run %s: %v", run.ID, err)
			}
			if _, err := r.database.Pool.Exec(ctx, `
				update going_requests set created_at = now() - interval '61 minutes', ends_at = now() - interval '60 minutes'
				where id = $1::uuid
			`, run.ID); err != nil {
				t.Fatalf("date run %s an hour and a minute back: %v", run.ID, err)
			}
			return storeWriterRun{
				made:      graphstore.Node{Kind: graphstore.KindInteraction, ID: run.ID},
				planNodes: []store.GraphNode{{Kind: graphstore.KindInteraction, ID: run.ID}},
				write: func() error {
					done, err := goRunGone(ctx, r.callStore.Pool, run.ID)
					if err == nil && (!done.stated || !done.removed) {
						return fmt.Errorf("the sweep stated run %s gone %t and removed its rows %t, want both", run.ID, done.stated, done.removed)
					}
					return err
				},
			}
		},
	}
}

func (r *storeWriterRig) issuePatchForRun() storeWriter {
	event := eventAppendStep()
	event.takes = append(event.takes, tableLock{"projects", rowShareMode})
	return storeWriter{
		name:     "patchIssue under a run",
		planSite: "api/issue_patch.go#writeIssue",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the issue's row", order: projectionStep,
				hold: holdTableWrites("issues"), at: patchRowStatement,
				takes: []tableLock{{"issues", rowExclusiveMode}},
			},
			{
				name: "the issue's node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			event,
			tupleAppendStep(),
		},
		projectKeyShare: true,
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login := r.fresh("lockpatcher")
			run, err := r.direct.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which labels do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the PATCH is made for: %v", err)
			}
			runWindowAhead(t, r.database, run.ID)
			labels := []string{r.fresh("lock-label")}
			return storeWriterRun{
				made:      graphstore.Node{Kind: graphstore.KindIssue, ID: r.issue},
				planExtra: []store.GraphNode{{Kind: graphstore.KindInteraction, ID: run.ID}},
				write: func() error {
					return statusOrError(requestForRun(t, r.call, http.MethodPatch, "/api/v1/issues/"+r.issue,
						map[string]any{"labels": labels}, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *storeWriterRig) askEditForRun() storeWriter {
	return storeWriter{
		name:     "editAsk under a run",
		planSite: "api/asks.go#writeAskEdit",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the ask's words", order: projectionStep,
				hold: holdTableWrites("asks"), at: askWordsStatement,
				takes: []tableLock{{"asks", rowExclusiveMode}},
			},
			{
				name: "the ask's node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			eventAppendStep(),
			tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			ask := createIssueAsk(t, r.handler, r.issue, r.fresh("Which words do the lock steps hold"))
			login := r.fresh("lockasker")
			run, err := r.direct.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which words of the ask do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the ask's edit is made for: %v", err)
			}
			runWindowAhead(t, r.database, run.ID)
			question := r.fresh("Which words does the edit hold")
			return storeWriterRun{
				made:      graphstore.Node{Kind: graphstore.KindAsk, ID: ask},
				planExtra: []store.GraphNode{{Kind: graphstore.KindInteraction, ID: run.ID}},
				write: func() error {
					return statusOrError(requestForRun(t, r.call, http.MethodPatch, "/api/v1/asks/"+ask,
						map[string]any{"question": question}, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *storeWriterRig) commentEditForRun() storeWriter {
	return storeWriter{
		name:     "editComment under a run",
		planSite: "api/comment_actions.go#editCommentAs",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the comment's words", order: projectionStep,
				hold: holdTableWrites("comments"), at: commentWordsStatement,
				takes: []tableLock{{"comments", rowExclusiveMode}},
			},
			{
				name: "the comment's node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			eventAppendStep(),
			tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login := r.fresh("lockcommenter")
			written := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments",
				map[string]any{"body": "A remark whose words the lock steps edit."}, login)
			if written.Code != http.StatusCreated {
				t.Fatalf("write the comment the edit is made of: status=%d body=%s", written.Code, written.Body.String())
			}
			comment := decodeBody[writtenRecord](t, written).ID
			run, err := r.direct.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which words of the comment do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the comment's edit is made for: %v", err)
			}
			runWindowAhead(t, r.database, run.ID)
			body := r.fresh("The words the edit holds")
			return storeWriterRun{
				made:      graphstore.Node{Kind: graphstore.KindComment, ID: comment},
				planExtra: []store.GraphNode{{Kind: graphstore.KindInteraction, ID: run.ID}},
				write: func() error {
					return statusOrError(requestForRun(t, r.call, http.MethodPatch, "/api/v1/comments/"+comment,
						map[string]any{"body": body}, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *storeWriterRig) messageEditForRun() storeWriter {
	return storeWriter{
		name:     "editMessage under a run",
		planSite: "api/message_corrections.go#editMessageAs",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the message's words", order: projectionStep,
				hold: holdTableWrites("messages"), at: messageWordsStatement,
				takes: []tableLock{{"messages", rowExclusiveMode}},
			},
			{
				name: "the message's node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			eventAppendStep(),
			tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login := r.fresh("lockmessager")
			message := createIssueMessage(t, r.handler, r.issue, map[string]any{"body": "A message whose words the lock steps edit."}, login)
			run, err := r.direct.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which words of the message do the lock steps hold?")
			if err != nil {
				t.Fatalf("record the run the message's edit is made for: %v", err)
			}
			runWindowAhead(t, r.database, run.ID)
			body := r.fresh("The words the message's edit holds")
			return storeWriterRun{
				made:      graphstore.Node{Kind: graphstore.KindMessage, ID: message.ID},
				planExtra: []store.GraphNode{{Kind: graphstore.KindInteraction, ID: run.ID}},
				write: func() error {
					return statusOrError(requestForRun(t, r.call, http.MethodPatch, "/api/v1/messages/"+message.ID,
						map[string]any{"body": body}, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *storeWriterRig) commentDeleteForRun() storeWriter {
	return storeWriter{
		name:     "deleteComment under a run",
		planSite: "api/comment_delete.go#deleteCommentAs",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the comment's clear", order: projectionStep,
				hold: holdTableWrites("comments"), at: commentClearStatement,
				takes: []tableLock{{"comments", rowExclusiveMode}},
			},
			{
				name: "the comment's node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			eventAppendStep(),
			tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login := r.fresh("lockdeleter")
			written := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments",
				map[string]any{"body": "A remark the lock steps delete."}, login)
			if written.Code != http.StatusCreated {
				t.Fatalf("write the comment the delete is made of: status=%d body=%s", written.Code, written.Body.String())
			}
			comment := decodeBody[writtenRecord](t, written).ID
			run, err := r.direct.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which comment do the lock steps delete?")
			if err != nil {
				t.Fatalf("record the run the comment's delete is made for: %v", err)
			}
			runWindowAhead(t, r.database, run.ID)
			return storeWriterRun{
				made:      graphstore.Node{Kind: graphstore.KindComment, ID: comment},
				planExtra: []store.GraphNode{{Kind: graphstore.KindInteraction, ID: run.ID}},
				write: func() error {
					return statusOrError(requestForRun(t, r.call, http.MethodDelete, "/api/v1/comments/"+comment, nil, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *storeWriterRig) messageDeleteForRun() storeWriter {
	return storeWriter{
		name:     "deleteMessage under a run",
		planSite: "api/message_corrections.go#deleteMessageAs",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the message's clear", order: projectionStep,
				hold: holdTableWrites("messages"), at: messageClearStatement,
				takes: []tableLock{{"messages", rowExclusiveMode}},
			},
			{
				name: "the message's node", order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			eventAppendStep(),
			tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			login := r.fresh("lockunsender")
			message := createIssueMessage(t, r.handler, r.issue, map[string]any{"body": "A message the lock steps delete."}, login)
			run, err := r.direct.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: login}, "LOCK", "Which message do the lock steps delete?")
			if err != nil {
				t.Fatalf("record the run the message's delete is made for: %v", err)
			}
			runWindowAhead(t, r.database, run.ID)
			return storeWriterRun{
				made:      graphstore.Node{Kind: graphstore.KindMessage, ID: message.ID},
				planExtra: []store.GraphNode{{Kind: graphstore.KindInteraction, ID: run.ID}},
				write: func() error {
					return statusOrError(requestForRun(t, r.call, http.MethodDelete, "/api/v1/messages/"+message.ID, nil, login, run.ID), http.StatusOK)
				},
			}
		},
	}
}

func (r *storeWriterRig) askFollow() storeWriter {
	return storeWriter{
		name: "changeAskFollower",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			followNodeStep("the follower's node"),
			eventAppendStep(),
			tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			session := r.fresh("lock-steps-follower")
			actor := model.Actor{Kind: "session", ID: session}
			return storeWriterRun{
				made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					return statusOrError(sessionRequest(t, r.call, http.MethodPut, "/api/v1/asks/"+r.ask+"/followers/"+session,
						map[string]any{"actor": map[string]any{"kind": "session", "id": session}}), http.StatusNoContent)
				},
			}
		},
	}
}

func (r *storeWriterRig) askCreate() storeWriter {
	return storeWriter{
		name: "createAskFor",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the asker's node", order: nodeStep,
				hold: holdNewNode, at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			eventAppendStep(),
			tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			session := r.fresh("lock-steps-asker")
			actor := model.Actor{Kind: "session", ID: session}
			return storeWriterRun{
				made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					return statusOrError(sessionRequest(t, r.call, http.MethodPost, "/api/v1/issues/"+r.issue+"/asks",
						map[string]any{"question": "Which way do the lock steps run?", "actor": map[string]any{"kind": "session", "id": session}}),
						http.StatusCreated)
				},
			}
		},
	}
}

func (r *storeWriterRig) approvalRetry() storeWriter {
	return storeWriter{
		name: "renewApprovalAsk on a retry",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			followNodeStep("the requester's node"),
			eventAppendStep(),
			tupleAppendStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			session := r.fresh("lock-steps-requester")
			actor := model.Actor{Kind: "session", ID: session}
			return storeWriterRun{
				made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					return statusOrError(sessionRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
						map[string]any{"actor": map[string]any{"kind": "session", "id": session}}), http.StatusOK)
				},
			}
		},
	}
}

func (r *storeWriterRig) approvalFollowerRetry() storeWriter {
	return storeWriter{
		name: "renewApprovalAsk on a retry by a follower",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			{
				name: "the tuple append", order: tupleStep,
				hold: holdTableWrites("graph_tuples"), at: tupleAppendStatement,
				takes: []tableLock{{"graph_tuples", rowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			session := r.fresh("lock-steps-follower-requester")
			actor := model.Actor{Kind: "session", ID: session}
			renew := func(handler http.Handler) error {
				return statusOrError(sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
					map[string]any{"actor": map[string]any{"kind": "session", "id": session}}), http.StatusOK)
			}
			if err := renew(r.handler); err != nil {
				t.Fatalf("make %s a follower of the approval request: %v", session, err)
			}
			return storeWriterRun{
				made:  graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				write: func() error { return renew(r.call) },
			}
		},
	}
}

func (r *storeWriterRig) approvalHandBack() storeWriter {
	return storeWriter{
		name: "renewApprovalAsk handing the request back",
		steps: []storeStep{
			ownerLockStep(store.IssueOwner(r.issue)),
			eventAppendStep(),
			{
				name: "the requester's node", order: nodeStep, caused: true,
				hold: holdNewNode, at: followStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}, {"graph_tuples", rowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			session := r.fresh("lock-steps-requester")
			created(t, "write the version that moves the approval request to its agent", dispatchRequest(t, r.handler, http.MethodPost,
				"/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
					"name": "spec.md", "content": "# Spec\n\nWhat the writers write, as " + session + " reads it.\n",
					"precondition": uploadBase(t, r.handler, r.spec),
				}, "alice"))
			actor := model.Actor{Kind: "session", ID: session}
			return storeWriterRun{
				made: graphstore.SessionNode(session, actor, time.Now().UTC(), graphstore.NoEvent),
				write: func() error {
					return statusOrError(sessionRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
						map[string]any{"actor": map[string]any{"kind": "session", "id": session}}), http.StatusCreated)
				},
			}
		},
	}
}

func (r *storeWriterRig) documentUpload() storeWriter {
	return storeWriter{
		name: "storeArtifact creating a document", projectKeyShare: true,
		steps: append(append([]storeStep{ownerLockStep(store.IssueOwner(r.issue))},
			objectNodeSteps("the document", "artifacts", "insert into artifacts (")[:2]...),
			newFenceStep(),
			heldBlockNodesStep(),
			blockRowsStep(),
			eventAppendStep(),
			blockTuplesStep(),
		),
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			name := r.fresh("Lock steps upload")
			return storeWriterRun{
				made: r.heldBlockNode(graphstore.ArtifactRefKey(r.issue, "", "", model.ArtifactSlug(name))),
				write: func() error {
					return statusOrError(dispatchRequest(t, r.call, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
						"name": name, "content": "# " + name + "\n\n" + heldBlockMarkdown("What the upload indexes."),
					}, "alice"), http.StatusCreated)
				},
			}
		},
	}
}

func (r *storeWriterRig) documentEdit() storeWriter {
	return storeWriter{
		name: "commitArtifactVersionEvent after an edit",
		steps: []storeStep{
			ownerLockStep(store.ArtifactOwner(r.document)),
			{
				name: "the revision fence", order: fenceStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
					holdRow(t, ctx, holder, `select 1 from document_block_versions where artifact_id = $1::uuid for no key update`, r.document)
				},
				at:    versionStatement,
				takes: []tableLock{{"document_block_versions", rowExclusiveMode}},
			},
			blockNodesStep(),
			blockRowsStep(),
			eventAppendStep(),
			blockTuplesStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			paragraph := r.fresh("A paragraph the lock steps edit adds, number")
			return storeWriterRun{write: func() error {
				return statusOrError(dispatchRequest(t, r.call, http.MethodPost, "/api/v1/artifacts/"+r.document+"/edits", map[string]any{
					"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": paragraph + "."}},
				}, "alice"), http.StatusOK)
			}}
		},
	}
}

func (r *storeWriterRig) issueCreate() storeWriter {
	const nodes = "the issue's and its spec's nodes"
	return storeWriter{
		name: "createIssue", projectOwner: true,
		steps: []storeStep{
			ownerLockStep(store.ProjectOwner(r.project)),
			{
				name: nodes, order: nodeStep,
				hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
				takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
			},
			{
				name: "the issue's row", order: projectionStep, names: nodes,
				hold: holdTableWrites("issues"), at: "insert into issues (",
				takes: []tableLock{{"issues", rowExclusiveMode}},
			},
			{
				name: "the spec's row", order: projectionStep, names: nodes,
				hold: holdTableWrites("artifacts"), at: "insert into artifacts (",
				takes: []tableLock{{"artifacts", rowExclusiveMode}},
			},
			newFenceStep(),
			heldBlockNodesStep(),
			blockRowsStep(),
			eventAppendStep(),
			blockTuplesStep(),
		},
		ready: func(t *testing.T, ctx context.Context) storeWriterRun {
			title := r.fresh("The lock steps of a created issue")
			var next int
			if err := r.database.Pool.QueryRow(ctx, `select next_number from projects where key = $1`, r.project).Scan(&next); err != nil {
				t.Fatalf("read the number project %s gives its next issue: %v", r.project, err)
			}
			key := fmt.Sprintf("%s-%d", r.project, next)
			return storeWriterRun{
				made: r.heldBlockNode(graphstore.ArtifactRefKey(key, r.project, "", "spec")),
				write: func() error {
					return statusOrError(dispatchRequest(t, r.call, http.MethodPost, "/api/v1/issues", map[string]any{
						"project": r.project, "title": title, "spec": "# Spec\n\n" + heldBlockMarkdown("What "+title+" holds."), "force": true,
					}, "alice"), http.StatusCreated)
				},
			}
		},
	}
}

func (r *storeWriterRig) settleSteps() []storeStep {
	return []storeStep{
		ownerLockStep(store.IssueOwner(r.issue)),
		eventAppendStep(),
		{
			name: "the session's node", order: nodeStep, caused: true,
			hold: holdNewNode, at: armsStatement,
			takes: []tableLock{{"graph_nodes", rowExclusiveMode}, {"graph_tuples", rowExclusiveMode}},
		},
	}
}

func ownerLockStep(owner store.Owner) storeStep {
	return storeStep{
		name: "the owner lock", order: ownerStep,
		hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
			t.Helper()
			if err := store.LockOwner(ctx, holder, owner); err != nil {
				t.Fatalf("hold %s's owner lock: %v", owner.LockKey(), err)
			}
		},
		at: store.OwnerLockStatement,
	}
}

func eventAppendStep() storeStep {
	return storeStep{
		name: "the event", order: eventStep,
		hold: holdTableWrites("events"), at: eventAppendStatement,
		takes: []tableLock{{"events", rowExclusiveMode}},
	}
}

func tupleAppendStep() storeStep {
	return storeStep{
		name: "the tuple append", order: tupleStep, caused: true,
		hold: holdTableWrites("graph_tuples"), at: tupleAppendStatement,
		takes: []tableLock{{"graph_tuples", rowExclusiveMode}},
	}
}

func authorNodeStep() storeStep {
	return storeStep{
		name: "the author's node", order: nodeStep, caused: true,
		hold: holdNewNode, at: armsStatement,
		takes: []tableLock{{"graph_nodes", rowExclusiveMode}, {"graph_tuples", rowExclusiveMode}},
	}
}

func followNodeStep(name string) storeStep {
	return storeStep{
		name: name, order: nodeStep,
		hold: holdNewNode, at: followStatement,
		takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
	}
}

func newFenceStep() storeStep {
	return storeStep{
		name: "the revision fence", order: fenceStep,
		hold: holdTableWrites("document_block_versions"), at: versionStatement,
		takes: []tableLock{{"document_block_versions", rowExclusiveMode}},
	}
}

func blockNodesStep() storeStep {
	return storeStep{
		name: "the block nodes", order: nodeStep, fenced: true,
		hold: holdTableWrites("graph_nodes"), at: nodeWriteStatement,
		takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
	}
}

func heldBlockNodesStep() storeStep {
	step := blockNodesStep()
	step.hold = holdNewNode
	return step
}

const heldBlockID = "held-by-the-lock-steps"

func heldBlockMarkdown(text string) string {
	return ":::callout{#" + heldBlockID + ` kind="note" title=""}` + "\n" + text + "\n:::\n"
}

func (r *storeWriterRig) heldBlockNode(refKey string) graphstore.Node {
	return graphstore.Node{
		Kind: refs.BlockNodeKind, ID: refKey + "#" + heldBlockID, Supertag: refs.BlockSupertag,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: r.project,
		MadeAt: time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}
}

func blockRowsStep() storeStep {
	return storeStep{
		name: "the block rows", order: projectionStep, names: "the block nodes", fenced: true,
		hold: holdTableWrites("document_blocks"), at: blockRowStatement,
		takes: []tableLock{{"document_blocks", rowExclusiveMode}},
	}
}

func blockTuplesStep() storeStep {
	step := tupleAppendStep()
	step.name = "the block index's tuple append"
	step.fenced = true
	return step
}

func holdRow(t *testing.T, ctx context.Context, holder pgx.Tx, statement string, key string) {
	t.Helper()
	tag, err := holder.Exec(ctx, statement, key)
	if err != nil {
		t.Fatalf("hold the row %s with %q: %v", key, statement, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("hold the row %s with %q: it locked %d rows, want one", key, statement, tag.RowsAffected())
	}
}

func holdTableWrites(table string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ storeWriterRun) {
		t.Helper()
		if _, err := holder.Exec(ctx, "lock table "+table+" in share mode"); err != nil {
			t.Fatalf("hold the writes of %s: %v", table, err)
		}
	}
}

func holdNewNode(t *testing.T, ctx context.Context, holder pgx.Tx, run storeWriterRun) {
	t.Helper()
	if err := graphstore.Write(ctx, holder, []graphstore.Node{run.made}, nil); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", run.made.Kind, run.made.ID, err)
	}
}

func requireTheWrittenOrderAdmits(t *testing.T, writer storeWriter) {
	t.Helper()
	position := make(map[string]int, len(writer.steps))
	event, fence := -1, -1
	for index, step := range writer.steps {
		position[step.name] = index
		switch step.order {
		case eventStep:
			event = index
		case fenceStep:
			fence = index
		}
	}
	for index, step := range writer.steps {
		if step.order == ownerStep && index != 0 {
			t.Errorf("%s takes the owner lock as its step %d: the owner lock comes first", writer.name, index+1)
		}
		if step.order == projectionStep && step.names != "" {
			node, listed := position[step.names]
			switch {
			case !listed || writer.steps[node].order != nodeStep:
				t.Errorf("%s's %s names %q, which is no node step of it", writer.name, step.name, step.names)
			case node > index:
				t.Errorf("%s takes %s before %s, the node its foreign key names", writer.name, step.name, step.names)
			}
		}
		if step.caused && (event < 0 || event > index) {
			t.Errorf("%s takes %s, whose tuples carry its event, before it appends that event", writer.name, step.name)
		}
		if step.fenced && (fence < 0 || fence > index) {
			t.Errorf("%s takes %s, which the revision fence guards, before it takes the fence's document_block_versions row", writer.name, step.name)
		}
	}
}

func requireEachStepIsWaitedAtInTurn(t *testing.T, ctx context.Context, rig *storeWriterRig, writer storeWriter) {
	t.Helper()
	if writer.priorLock && !rig.graphProbeInstalled {
		storetest.InstallGraphTransactionProbe(t, rig.database)
		rig.graphProbeInstalled = true
	}
	first := firstTakers(writer.steps)
	for index, step := range writer.steps {
		run := writer.ready(t, ctx)
		if writer.priorLock {
			storetest.SeedGraphHeads(t, rig.database, run.planNodes)
		}
		holder, release := rig.beginHolder(t, ctx)
		step.hold(t, ctx, holder, run)
		backend := rig.callBackend(t, ctx)
		rig.planTrace.Begin()
		done := make(chan error, 1)
		go func() { done <- run.write() }()
		rig.waitQueued(t, ctx, holder, backend, done, writer.name+" held at "+step.name)
		var graphWait *storetest.GraphRowWait
		if writer.priorLock && !step.beforeGraphOpen {
			seen, err := storetest.ReadGraphRowWait(ctx, holder, backend)
			if err != nil {
				t.Fatal(err)
			}
			if err := storetest.CheckGraphRowWait(seen, run.planNodes); err != nil {
				t.Error(err)
			}
			graphWait = &seen
		}

		running := rig.runningStatement(t, ctx, backend)
		held := rig.locksHeld(t, ctx, backend)
		t.Logf("held at %s, %s waits at: %s", step.name, writer.name, running)
		t.Logf("held at %s, %s holds: %v", step.name, writer.name, held)
		if !strings.HasPrefix(running, normalizedStatement(step.at)) {
			t.Errorf("%s held at %s waits at %q, which is not the statement that takes %s (%q)",
				writer.name, step.name, running, step.name, step.at)
		}
		// A write stopped at a node row or a tuple append writes the node and tuple store, which it
		// does in one graph transaction (INFRA-8072 R1), whose open took its heads before either:
		// its transaction holds the lock the open's insert into graph_transactions took.
		if (step.order == nodeStep || step.order == tupleStep) && !step.beforeGraphOpen &&
			!slices.ContainsFunc(held, func(lock tableLock) bool { return lock.table == "graph_transactions" }) {
			t.Errorf("%s held at %s writes the store outside a graph transaction: it holds no lock on graph_transactions, so no graph transaction's open took its heads before it (it holds %v)",
				writer.name, step.name, held)
		}
		for position, other := range writer.steps {
			for _, lock := range other.takes {
				if first[lock] != position || position == index {
					continue
				}
				switch {
				case position < index && !slices.Contains(held, lock):
					t.Errorf("%s held at %s holds no %s, which %s takes, an earlier step: it reached %s before it took %s (it holds %v)",
						writer.name, step.name, lock, other.name, step.name, other.name, held)
				case position > index:
					if !parseTimeMode(lock.mode) && slices.Contains(held, lock) {
						t.Errorf("%s held at %s already holds %s, which %s takes, a later step: it took %s before %s (it holds %v)",
							writer.name, step.name, lock, other.name, other.name, step.name, held)
					}
					if locked := rig.rowsLocked(t, ctx, backend, lock.table); len(locked) > 0 {
						t.Errorf("%s held at %s has locked rows %v of %s, which %s takes, a later step: it took %s before %s",
							writer.name, step.name, locked, lock.table, other.name, other.name, step.name)
					}
				}
			}
		}
		if !writer.projectOwner && !writer.projectKeyShare {
			if locked := rig.rowsLocked(t, ctx, backend, "projects"); len(locked) > 0 {
				t.Errorf("%s held at %s has locked projects rows %v: it took the project of its event, which an issue's or a document's event does not name",
					writer.name, step.name, locked)
			}
		}
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s, once let go at %s: %v", writer.name, step.name, err)
			}
		case <-time.After(storeStepWait):
			t.Fatalf("%s did not commit within %s of being let go at %s", writer.name, storeStepWait, step.name)
		}
		if graphWait != nil {
			storetest.RequireGraphIdentity(t, rig.database, *graphWait)
		}
		storetest.RequireNoMarkedCause(t, rig.database, writer.name+" let go at "+step.name)
		if writer.planSite != "" {
			lockstep.RequireTransactionPlan(t, rig.database, rig.planTrace, writer.planSite, run.planExtra...)
		}
	}
}

func (r *storeWriterRig) rowsLocked(t *testing.T, ctx context.Context, backend uint32, table string) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(ctx, `select locked.ctid::text from `+pgx.Identifier{table}.Sanitize()+` locked
		where locked.xmax::text = (select backend_xid::text from pg_stat_activity where pid = $1)
		order by 1`, backend)
	if err != nil {
		t.Fatalf("read the rows of %s backend %d has locked: %v", table, backend, err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows of %s backend %d has locked: %v", table, backend, err)
	}
	return locked
}

func firstTakers(steps []storeStep) map[tableLock]int {
	first := map[tableLock]int{}
	for position, step := range steps {
		for _, lock := range step.takes {
			if _, taken := first[lock]; !taken {
				first[lock] = position
			}
		}
	}
	return first
}

type storeWriterRig struct {
	handler             http.Handler
	database            *store.Store
	served              *server
	broker              *ciphertokentest.StubBroker
	call                http.Handler
	direct              *server
	callStore           *store.Store
	planTrace           *lockstep.PlanTrace
	project             string
	issue               string
	spec                string
	document            string
	mentioned           string
	message             model.Message
	ask                 string
	named               int
	graphProbeInstalled bool
}

func newStoreWriterRig(t *testing.T) *storeWriterRig {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"lock-steps-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	broker := ciphertokentest.NewStubBroker(t)
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, settle: time.Hour, brokerTokens: stubBrokerTokens(t, broker),
	})
	issue := createInteractionIssue(t, handler, "LOCK", "The store writers' lock steps", "# Spec\n\nWhat the writers write.\n")
	document := createProjectDocument(t, handler, "LOCK", "Lock steps", "# Lock steps\n\nWhat the writers write.\n")
	rig := &storeWriterRig{
		handler: handler, database: database, served: served, broker: broker,
		project: "LOCK", issue: issue.Key, spec: issue.PrimaryArtifactID, document: document.ID,
	}

	rig.planTrace = new(lockstep.PlanTrace)
	rig.callStore = storetest.TracedStore(t, storetest.SingleConnection(t, database), rig.planTrace)
	callDeps := deps
	callDeps.Store = rig.callStore
	call := http.NewServeMux()
	testcleanup.Add(t, Register(call, t.Context(), callDeps).Wait)
	rig.call = call
	rig.direct = directServer(callDeps)

	mentioned := decodeMentionedComment(t, postMentionedComment(t, handler, rig.issue, map[string]any{
		"body": "Can this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	rig.mentioned = mentioned.ID
	rig.message = createIssueMessage(t, handler, rig.issue, map[string]any{
		"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
	}, "alice")
	rig.settleIntents(t, mentioned.ID, rig.message.ID)
	settledCommentDeliveries(t, database, mentioned.ID)
	rig.ask = decodeBody[model.Ask](t, created(t, "open the ask the follows follow", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+rig.issue+"/asks", map[string]any{"question": "Who follows the lock steps?"}, "alice"))).ID
	created(t, "request the approval of the spec the renewals renew", sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+rig.spec+"/approval-requests", map[string]any{"actor": sessionActor()}))
	return rig
}

func (r *storeWriterRig) settleIntents(t *testing.T, posts ...string) {
	t.Helper()
	relaySeededIntents(t, r.served, r.database, posts...)
}

func (r *storeWriterRig) fresh(prefix string) string {
	r.named++
	return fmt.Sprintf("%s-%d", prefix, r.named)
}

func (r *storeWriterRig) callBackend(t *testing.T, ctx context.Context) uint32 {
	t.Helper()
	conn, err := r.callStore.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the write's connection: %v", err)
	}
	defer conn.Release()
	return conn.Conn().PgConn().PID()
}

func (r *storeWriterRig) beginHolder(t *testing.T, ctx context.Context) (pgx.Tx, func()) {
	t.Helper()
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a holder: %v", err)
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = holder.Rollback(context.Background())
	}
	testcleanup.Add(t, release)
	return holder, release
}

func (r *storeWriterRig) waitQueued(t *testing.T, ctx context.Context, holder pgx.Tx, backend uint32, done <-chan error, what string) {
	t.Helper()
	deadline := time.Now().Add(storeStepWait)
	for {
		select {
		case err := <-done:
			t.Fatalf("%s finished without waiting there: %v", what, err)
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, holder, backend)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if queued {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never queued there within %s; it runs %q", what, storeStepWait, r.runningStatement(t, ctx, backend))
		}
		time.Sleep(2 * time.Millisecond)
	}
}

var statementSpace = regexp.MustCompile(`\s+`)

func normalizedStatement(statement string) string {
	return strings.TrimSpace(statementSpace.ReplaceAllString(strings.ToLower(statement), " "))
}

func (r *storeWriterRig) runningStatement(t *testing.T, ctx context.Context, backend uint32) string {
	t.Helper()
	var query string
	if err := r.database.Pool.QueryRow(ctx,
		`select query from pg_stat_activity where pid = $1`, backend).Scan(&query); err != nil {
		t.Fatalf("read the statement backend %d runs: %v", backend, err)
	}
	return normalizedStatement(query)
}

func (r *storeWriterRig) locksHeld(t *testing.T, ctx context.Context, backend uint32) []tableLock {
	t.Helper()
	rows, err := r.database.Pool.Query(ctx, `
		select distinct c.relname::text, l.mode from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1 and l.granted and l.locktype = 'relation' and c.relkind in ('r', 'p')
			and l.mode <> 'AccessShareLock'
		order by 1, 2`, backend)
	if err != nil {
		t.Fatalf("read the locks backend %d holds: %v", backend, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (tableLock, error) {
		var lock tableLock
		err := row.Scan(&lock.table, &lock.mode)
		return lock, err
	})
	if err != nil {
		t.Fatalf("read the locks backend %d holds: %v", backend, err)
	}
	return held
}

func statusOrError(response *httptest.ResponseRecorder, want int) error {
	if response.Code != want {
		return fmt.Errorf("status=%d, want %d; body=%s", response.Code, want, response.Body.String())
	}
	return nil
}
