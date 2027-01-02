package graphcensus_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() { graphcensus.ImportedDrives = importedDrives }

// importedDrives are the drives of every site the register of the store's writers lists in api,
// docs and asks, each the real site reached as its own lock-step driver reaches it: the API's
// through its HTTP routes, the settle of a delivery through the send the stand-in listener
// answers, and the settlement and the block-index tick through the document service. They run in
// this order over one database, each needing what the ones before it wrote: an issue with its
// spec, an upload and an edit of a document, a comment on the issue and one anchored to the
// document mentioning a session whose send is held, that send's settle, a reply to a mention whose
// send was refused, a targeted message's delivery, an ask a session opens, a follow of it, the
// spec's approval request renewed on a retry and handed back, a settlement opening an ask a
// session wrote as a block, and the tick indexing a version a build without the block index
// wrote. The comment path's drives name the sites the path runs in turn (comment): the path
// itself, which writes the comment's node before its row (queueCommentRow) and its tuples under its
// event (queueCommentCreated), and who wrote it.
//
// The drives of a run's writes and of the reasoning kinds run right after the tick's, in this
// order: a run of the command bar alice asks, a run an older pod recorded that a pass of the
// maintenance sweep ends, a run an hour old the maintenance sweep states gone, the issue's title,
// the question of an ask alice opens and a comment of alice's each written for a run she asked,
// a message of alice's edited, a comment of hers deleted and a message of hers deleted, each for
// a run she asked, a lens with a finding, a finding, a risk and a constraint, a pointer appended
// and one retargeted, and the lens's state.
func importedDrives(t *testing.T) []graphcensus.StoreDrive {
	t.Helper()
	r := newWritersRig(t)
	ctx := context.Background()
	comment := func(name string, sites ...string) []string {
		return append([]string{name, "graphstore/people.go#QueueAuthored"}, sites...)
	}
	var swept, run, reworded, edited, correctedMessage, deletedComment, deletedMessage, lens, premortem, requiring, constraint string
	nodeRoute := func(issue, address, route string) string {
		return "/api/v1/issues/" + issue + "/nodes/" + url.PathEscape(address) + "/" + route
	}
	type addressed struct {
		Address string `json:"address"`
	}
	return append([]graphcensus.StoreDrive{{
		Name: "api/issue_create.go#createIssueFrom", Database: r.database,
		Sites: []string{"api/issue_create.go#createIssueFrom", "refs/blocks.go#Queue"},
		Drive: func(t *testing.T) {
			created := decoded[struct {
				Key     string `json:"key"`
				Primary string `json:"primary_artifact_id"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "SIZE", "title": "What the writers write", "spec": "# Spec\n\nWhat the writers write.\n",
			}, "alice", http.StatusCreated))
			r.issue, r.spec = created.Key, created.Primary
		},
		Counts: merged(newBlockCounted, objectNodeCounted(graphstore.KindIssue), objectNodeCounted(graphstore.KindArtifact)),
	}, {
		Name: "api/artifacts.go#storeArtifact", Database: r.database,
		Sites: []string{"api/artifacts.go#storeArtifact", "docs/new_document.go#QueueNewArtifact", "refs/blocks.go#Queue"},
		Drive: func(t *testing.T) {
			notes := decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "notes.md", "content": "# Notes\n\nA paragraph the upload indexes.\n",
			}, "alice", http.StatusCreated)).Artifact
			r.notes, r.notesSlug = notes.ID, notes.Slug
		},
		Counts: merged(newBlockCounted, objectNodeCounted(graphstore.KindArtifact)),
	}, {
		Name: "api/artifacts.go#commitArtifactVersionEvent", Database: r.database,
		Sites: []string{"api/artifacts.go#commitArtifactVersionEvent", "refs/blocks.go#Queue"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+r.notes+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A paragraph the edit adds."}},
			}, "alice", http.StatusOK)
		},
		Counts: newBlockCounted,
	}, {
		Name: "api/comment_create.go#queueCommentRow, on an issue", Database: r.database,
		Sites: comment("api/comment_create.go#queueCommentRow", "api/comment_create.go#queueCommentCreated"),
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments",
				map[string]any{"body": "A remark on the issue."}, "alice", http.StatusCreated)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindComment, graphstore.AttributeVisibility}: {"comment"},
			{graphstore.KindComment, graphstore.AttributeState}:      {"comment"},
			{graphstore.KindComment, graphstore.AttributeProject}:    {"comment"},
			{graphstore.KindComment, graphstore.TupleAuthoredBy}:     {graphstore.TupleAuthoredBy},
			{graphstore.KindPerson, graphstore.AttributeVisibility}:  {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:       {graphstore.KindPerson},
		},
	}, {
		Name: "api/comment_create.go#queueCommentRow, anchored to a document, mentioning a session", Database: r.database,
		Sites: comment("api/comment_create.go#queueCommentRow", "api/comment_create.go#queueCommentCreated"),
		Drive: func(t *testing.T) {
			r.mentioned = decoded[model.Comment](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments", map[string]any{
				"body": "Does this ship, @" + heldSession + "?", "mentions": []map[string]any{{"target": "session:" + heldSession}},
				"anchor": map[string]any{"artifact": r.notesSlug, "quote": "the upload indexes"},
			}, "alice", http.StatusCreated)).ID
			testwait.Receive(t, "the mention of "+heldSession+" to reach the listener", r.arrived)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindComment, graphstore.AttributeVisibility}: {"comment"},
			{graphstore.KindComment, graphstore.AttributeState}:      {"comment"},
			{graphstore.KindComment, graphstore.AttributeProject}:    {"comment"},
			{graphstore.KindComment, graphstore.TupleAuthoredBy}:     {graphstore.TupleAuthoredBy},
			{graphstore.KindComment, graphstore.TupleAnchoredTo}:     {graphstore.TupleAnchoredTo},
		},
	}, {
		Name: "api/relay_intent.go#settleRelayIntent, over the held mention", Database: r.database,
		Sites: []string{"api/relay_intent.go#settleRelayIntent", "graphstore/people.go#QueueReached",
			"graphstore/people.go#QueueSessionRecorded"},
		Drive: func(t *testing.T) {
			r.release()
			r.settledAttempts(t, "comment", r.mentioned, model.DeliveryStateSent)
		},
		Counts: sessionNodeCounted,
	}, {
		Name: "api/comment_delivery.go#answerCommentDelivery", Database: r.database,
		Sites: comment("api/comment_delivery.go#answerCommentDelivery",
			"api/comment_delivery.go#queueAnsweredDelivery", "graphstore/people.go#QueueSessionRecorded"),
		Ready: func(t *testing.T) {
			refused := decoded[model.Comment](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments", map[string]any{
				"body": "Can you take this, @" + refusedSession + "?", "mentions": []map[string]any{{"target": "session:" + refusedSession}},
			}, "alice", http.StatusCreated)).ID
			r.settledAttempts(t, "comment", refused, model.DeliveryStateFailed)
			r.mentioned = refused
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/comments/"+r.mentioned+"/reply", map[string]any{
				"actor": sessionActor(refusedSession), "attempt": 1, "body": "Yes, I take it.",
			}, "", http.StatusCreated)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindComment, graphstore.AttributeVisibility}: {"comment"},
			{graphstore.KindComment, graphstore.AttributeState}:      {"comment"},
			{graphstore.KindComment, graphstore.AttributeProject}:    {"comment"},
			{graphstore.KindComment, graphstore.TupleAuthoredBy}:     {graphstore.TupleAuthoredBy},
			{graphstore.KindComment, graphstore.TupleDeliveredTo}:    {"delivery"},
			{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
			{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
		},
	}, {
		Name: "api/relay_intent.go#settleRelayIntent, over a targeted message", Database: r.database,
		Sites: []string{"api/relay_intent.go#settleRelayIntent", "api/messages.go#prepareStoredMessage",
			"graphstore/people.go#QueueReached", "graphstore/people.go#QueueSessionRecorded"},
		Drive: func(t *testing.T) {
			r.message = decoded[model.Message](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/messages", map[string]any{
				"body": "Over to you.", "target": "session:" + messageSession, "delivery": "steer",
			}, "alice", http.StatusCreated)).ID
			r.settledAttempts(t, "message", r.message, model.DeliveryStateSent)
		},
		Counts: merged(sessionNodeCounted, objectNodeCounted(graphstore.KindMessage)),
	}, {
		Name: "api/message_delivery.go#insertSessionReply", Database: r.database,
		Sites: []string{"api/message_delivery.go#insertSessionReply", "api/server.go#appendCausingEvent"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/messages/"+r.message+"/reply", map[string]any{
				"actor": sessionActor(messageSession), "attempt": 1, "body": "On it.",
			}, "", http.StatusCreated)
		},
		Counts: objectNodeCounted(graphstore.KindMessage),
	}, {
		Name: "api/broadcasts.go#writeBroadcast", Database: r.database,
		Sites: []string{"api/broadcasts.go#writeBroadcast", "api/server.go#appendCausingEvent"},
		Drive: func(t *testing.T) {
			broadcast := decoded[struct {
				Recipients []struct {
					SessionID string        `json:"session_id"`
					Message   model.Message `json:"message"`
				} `json:"recipients"`
			}](t, r.request(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
				"body": "To everyone.", "delivery": "btw", "session_ids": []string{messageSession},
			}, "alice", http.StatusCreated))
			if len(broadcast.Recipients) != 1 || broadcast.Recipients[0].SessionID != messageSession {
				t.Fatalf("broadcast answered recipients %+v, want one copy for %s", broadcast.Recipients, messageSession)
			}
			r.settledAttempts(t, "message", broadcast.Recipients[0].Message.ID, model.DeliveryStateSent)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindMessage, graphstore.AttributeVisibility}: {graphstore.KindMessage},
			{graphstore.KindMessage, graphstore.AttributeState}:      {graphstore.KindMessage},
			{graphstore.KindMessage, graphstore.AttributeParties}:    {graphstore.KindMessage},
		},
	}, {
		Name:  "api/task_dependent_notices.go#appendTaskNoticeMessages",
		Sites: []string{"api/task_dependent_notices.go#appendTaskNoticeMessages"}, Database: r.database,
		Ready: func(t *testing.T) {
			plan, attempt := uuid.NewString(), uuid.NewString()
			r.putTaskPlan(t, plan, map[string]any{
				"source": "default", "generation": 1, "tasks": []map[string]string{
					{"id": "keep", "role": "implementer"}, {"id": "drop", "role": "implementer"},
				},
			})
			// The plan has a live launch that has yet to report.
			tx, err := r.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), `
				with attempt as (
					insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
					select issue_key, $2, task_key, task_id, gen_random_uuid(), 'SIZE', $3, 0,
					       jsonb_build_object('id', task_id, 'role', 'implementer')
					from workflow_task_slots where issue_key = $1 and task_id = 'drop'
					returning issue_key, id, task_key, task_id
				), held as (
					update workflow_task_slots s set attempt = a.id from attempt a
					where s.issue_key = a.issue_key and s.task_key = a.task_key
				)
				insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
				select issue_key, id, 1, task_id, 'task', 0, 1, $4, gen_random_uuid() from attempt`,
				r.issue, attempt, plan, refusedSession); err != nil {
				t.Fatalf("seed the running task: %v", err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit the running task: %v", err)
			}
		},
		Drive: func(t *testing.T) {
			const reason = "The selected plan no longer needs this work."
			r.putTaskPlan(t, uuid.NewString(), map[string]any{
				"source": "default", "generation": 2,
				"tasks":         []map[string]string{{"id": "keep", "role": "implementer"}},
				"cancellations": []map[string]string{{"task": "drop", "reason": reason}},
			})
			var message string
			if err := r.database.Pool.QueryRow(t.Context(), `
				select id::text from messages where issue_key is null and target = $1 and body = $2`,
				"session:"+refusedSession, "Task `drop` was cancelled. Reason: "+reason).Scan(&message); err != nil {
				t.Fatalf("read the cancellation notice: %v", err)
			}
			r.settledAttempts(t, "message", message, model.DeliveryStateFailed)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindMessage, graphstore.AttributeVisibility}: {graphstore.KindMessage},
			{graphstore.KindMessage, graphstore.AttributeState}:      {graphstore.KindMessage},
			{graphstore.KindMessage, graphstore.AttributeParties}:    {graphstore.KindMessage},
		},
	}, {
		// A session's ask on the issue: the ask's node, in the issue's project, who asked it, and
		// the asker's follow, planned in the create's read phase (asks.Open).
		Name: "a new ask", Database: r.database,
		Sites: []string{"asks/open.go#Open", "asks/event.go#Append", "asks/followers.go#queue"},
		Drive: func(t *testing.T) {
			r.ask = decoded[model.Ask](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/asks", map[string]any{
				"question": "Which store do the writers take?", "actor": sessionActor("ses_asker"),
			}, "", http.StatusCreated)).ID
		},
		Counts: merged(sessionNodeCounted, objectNodeCounted(graphstore.KindAsk), askAuthorCounted, followCounted),
	}, {
		Name: "api/artifact_removal.go#removeArtifact", Database: r.database,
		Sites: []string{"api/artifact_removal.go#removeArtifact", "api/server.go#appendCausingEvent"},
		Ready: func(t *testing.T) {
			removable := decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts",
				map[string]any{"name": "scratch.md"}, "alice", http.StatusCreated)).Artifact
			r.removable = removable.ID
			r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/lenses", map[string]any{
				"on": "dispatch://" + r.issue + "/artifact/" + removable.Slug, "kind": "trade-off",
			}, "alice", http.StatusCreated)
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodDelete, "/api/v1/artifacts/"+r.removable, nil, "alice", http.StatusNoContent)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindArtifact, graphstore.AttributeState}: {"artifact_removed"},
			{graphstore.KindLens, graphstore.AttributeState}:     {graphstore.KindLens},
		},
	}, {
		Name: "a follow of an ask", Database: r.database,
		Sites: []string{"asks/event.go#Append", "asks/followers.go#queue"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPut, "/api/v1/asks/"+r.ask+"/followers/ses_follower",
				map[string]any{"actor": sessionActor("ses_follower")}, "", http.StatusNoContent)
		},
		Counts: merged(sessionNodeCounted, followCounted),
	}, {
		Name: "a new approval request", Database: r.database,
		Sites: []string{"asks/open.go#Open", "asks/event.go#Append", "asks/followers.go#queue"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
				map[string]any{"actor": sessionActor("ses_requester")}, "", http.StatusCreated)
		},
		Counts: merged(sessionNodeCounted, objectNodeCounted(graphstore.KindAsk), askAuthorCounted, followCounted),
	}, {
		Name: "an approval request again, on a retry", Database: r.database,
		Sites: []string{"asks/followers.go#queue", "asks/followers.go#QueueCaused"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
				map[string]any{"actor": sessionActor("ses_retry")}, "", http.StatusOK)
		},
		Counts: merged(sessionNodeCounted, followCounted),
	}, {
		Name: "an approval request again, handing it back", Database: r.database,
		Sites: []string{"asks/event.go#Append", "asks/followers.go#queue"},
		Ready: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "spec.md", "content": "# Spec\n\nWhat the writers write, read once more.\n",
				"precondition": r.uploadBase(t, r.spec),
			}, "alice", http.StatusCreated)
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+r.spec+"/approval-requests",
				map[string]any{"actor": sessionActor("ses_handback")}, "", http.StatusCreated)
		},
		Counts: merged(sessionNodeCounted, followCounted),
	}, {
		Name: "docs/settlement.go#appendEvents", Database: r.database,
		Sites: []string{"docs/settlement.go#appendEvents", "asks/open.go#Open", "asks/event.go#Append", "asks/followers.go#queue"},
		Ready: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+r.notes+"/edits", map[string]any{
				"actor": sessionActor("ses_editor"),
				"ops":   []map[string]any{{"op": "insert", "after": "end", "markdown": ":::ask{#sizing-ask}\nWhich store do the writers take?\n:::"}},
			}, "", http.StatusOK)
		},
		Drive: func(t *testing.T) {
			r.documents.SettleNow(r.notes)
			r.awaitTrue(t, "the settlement opening the notes' ask block", `
				select exists (select 1 from asks where block_artifact_id = $1::uuid and block_id = 'sizing-ask')
			`, r.notes)
		},
		Counts: merged(sessionNodeCounted, objectNodeCounted(graphstore.KindAsk), askAuthorCounted, followCounted,
			map[graphcensus.StoredKind][]string{
				{graphstore.KindAsk, graphstore.TupleAnchoredTo}: {"ask_opened"},
				{graphstore.KindAsk, graphstore.TuplePartOf}:     {"ask_opened"},
			}),
	}, {
		Name: "docs/block_index.go#indexOwedDocument", Database: r.database,
		Sites: []string{"docs/block_index.go#indexStoredVersion", "refs/blocks.go#Queue"},
		Ready: func(t *testing.T) {
			if _, err := r.documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
				t.Fatalf("run the block-index tick over what the drives before left owed: %v", err)
			}
			tx, err := r.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the live edit: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := r.documents.Join(ctx, tx)
			defer ledger.Discard()
			if edit, err := r.documents.ApplyOps(joined, r.notes, []model.EditOp{{
				Op: "insert", After: "end", Markdown: "A paragraph a live edit adds.",
			}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil || !edit.Changed {
				t.Fatalf("edit the notes live (changed %v): %v", edit.Changed, err)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit the live edit: %v", err)
			}
			live, _, err := r.documents.TextWithBlocks(ctx, r.notes)
			if err != nil {
				t.Fatalf("read the notes' live text: %v", err)
			}
			if _, err := r.database.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				select $1::uuid, max(number) + 1, $2, '[{"kind":"user","id":"alice"}]' from artifact_versions where artifact_id = $1::uuid
			`, r.notes, live); err != nil {
				t.Fatalf("write the live edit as a version a build without the block index writes: %v", err)
			}
		},
		Drive: func(t *testing.T) {
			tick, err := r.documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
			if err != nil {
				t.Fatalf("run the block-index tick: %v", err)
			}
			if tick.Documents != 1 {
				t.Fatalf("the tick indexed %d document(s) (%d live ahead), want the notes alone", tick.Documents, tick.LiveAhead)
			}
		},
		Counts: newBlockCounted,
	}, {
		Name: "api/going.go#recordGoingRequest", Database: r.database,
		Sites:  []string{"api/going.go#recordGoingRequest", "api/going.go#appendGoingEvent"},
		Drive:  func(t *testing.T) { r.askRun(t, "What do the writers write?") },
		Counts: runNodeCounted,
	}, {
		Name: "api/going.go#lockGoingRun, a run an older pod recorded", Database: r.database,
		Sites: []string{"api/going.go#lockGoingRun", "graphstore/interaction.go#WriteRun", "api/going.go#appendGoingEvent"},
		Ready: func(t *testing.T) {
			if _, err := r.database.Pool.Exec(ctx, `
				insert into going_requests (author, project, words, created_at, ends_at)
				values ('{"kind":"user","id":"alice"}', 'SIZE', 'Who answered this?', now() - interval '1 minute', now() - interval '30 seconds')
			`); err != nil {
				t.Fatalf("record a run as an older pod does, with no node: %v", err)
			}
		},
		Drive: func(t *testing.T) {
			r.sweepUntil(t, "the maintenance sweep ending the older pod's run", `
				select exists (select 1 from going_events e join going_requests q on q.id = e.request_id
				               where q.words = 'Who answered this?')
			`)
		},
		Counts: runNodeCounted,
	}, {
		Name: "api/going.go#goRunGone, a run an hour old", Database: r.database,
		Sites: []string{"api/going.go#goRunGone", "api/going.go#lockGoingRun"},
		Ready: func(t *testing.T) {
			swept = r.askRun(t, "Which run goes after an hour?")
			if _, err := r.database.Pool.Exec(ctx, `
				update going_requests set created_at = now() - interval '61 minutes', ends_at = now() - interval '60 minutes'
				where id = $1::uuid
			`, swept); err != nil {
				t.Fatalf("date run %s an hour and a minute back: %v", swept, err)
			}
		},
		Drive: func(t *testing.T) {
			r.sweepUntil(t, "the maintenance sweep stating run "+swept+" gone and removing its rows", `
				select exists (select 1 from graph_nodes where kind = $1 and id = $2 and state = $3)
				   and not exists (select 1 from going_requests where id = $2::uuid)
			`, graphstore.KindInteraction, swept, graphstore.StateGone)
		},
		Counts: map[graphcensus.StoredKind][]string{{graphstore.KindInteraction, graphstore.AttributeState}: {graphstore.KindInteraction}},
	}, {
		Name: "api/issue_patch.go#patchIssue, made for a run", Database: r.database,
		Sites: []string{"api/issue_patch.go#prepareIssueWrite"},
		Ready: func(t *testing.T) { run = r.askRun(t, "Retitle the issue.") },
		Drive: func(t *testing.T) {
			r.requestForRun(t, run, http.MethodPatch, "/api/v1/issues/"+r.issue,
				map[string]any{"title": "What the writers write, run by run"}, "alice", http.StatusOK)
		},
		Counts: changedByRunCounted(graphstore.KindIssue),
	}, {
		Name: "an ask's new words, made for a run", Database: r.database,
		Sites: []string{"asks/reword.go#planWordsForRun", "asks/event.go#Append"},
		Ready: func(t *testing.T) {
			reworded = decoded[model.Ask](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/asks",
				map[string]any{"question": "Which store does a run reword?"}, "alice", http.StatusCreated)).ID
			run = r.askRun(t, "Reword the ask.")
		},
		Drive: func(t *testing.T) {
			r.requestForRun(t, run, http.MethodPatch, "/api/v1/asks/"+reworded,
				map[string]any{"question": "Which store does a run reword, run by run?"}, "alice", http.StatusOK)
		},
		Counts: changedByRunCounted(graphstore.KindAsk),
	}, {
		Name: "api/comment_actions.go#editCommentAs, made for a run", Database: r.database,
		Sites: []string{"api/comment_actions.go#editCommentAs"},
		Ready: func(t *testing.T) {
			edited = decoded[model.Comment](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments",
				map[string]any{"body": "A remark a run rewords."}, "alice", http.StatusCreated)).ID
			run = r.askRun(t, "Reword the remark.")
		},
		Drive: func(t *testing.T) {
			r.requestForRun(t, run, http.MethodPatch, "/api/v1/comments/"+edited,
				map[string]any{"body": "A remark a run reworded."}, "alice", http.StatusOK)
		},
		Counts: changedByRunCounted(graphstore.KindComment),
	}, {
		Name: "api/message_corrections.go#editMessageAs, made for a run", Database: r.database,
		Sites: []string{"api/message_corrections.go#editMessageAs"},
		Ready: func(t *testing.T) {
			correctedMessage = decoded[model.Message](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/messages",
				map[string]any{"body": "A message a run edits."}, "alice", http.StatusCreated)).ID
			run = r.askRun(t, "Edit the message.")
		},
		Drive: func(t *testing.T) {
			r.requestForRun(t, run, http.MethodPatch, "/api/v1/messages/"+correctedMessage,
				map[string]any{"body": "A message a run edited."}, "alice", http.StatusOK)
		},
		Counts: changedByRunCounted(graphstore.KindMessage),
	}, {
		Name: "api/comment_delete.go#deleteCommentAs, made for a run", Database: r.database,
		Sites: []string{"api/comment_delete.go#deleteCommentAs"},
		Ready: func(t *testing.T) {
			deletedComment = decoded[model.Comment](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments",
				map[string]any{"body": "A remark a run deletes."}, "alice", http.StatusCreated)).ID
			run = r.askRun(t, "Delete the remark.")
		},
		Drive: func(t *testing.T) {
			r.requestForRun(t, run, http.MethodDelete, "/api/v1/comments/"+deletedComment, nil, "alice", http.StatusOK)
		},
		Counts: changedByRunCounted(graphstore.KindComment),
	}, {
		Name: "api/message_corrections.go#deleteMessageAttempt, made for a run", Database: r.database,
		Sites: []string{"api/message_corrections.go#deleteMessageAttempt"},
		Ready: func(t *testing.T) {
			deletedMessage = decoded[model.Message](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/messages",
				map[string]any{"body": "A message a run deletes."}, "alice", http.StatusCreated)).ID
			run = r.askRun(t, "Delete the message.")
		},
		Drive: func(t *testing.T) {
			r.requestForRun(t, run, http.MethodDelete, "/api/v1/messages/"+deletedMessage, nil, "alice", http.StatusOK)
		},
		Counts: changedByRunCounted(graphstore.KindMessage),
	}, {
		Name: "api/reasoning_write.go#writeReasoningNodes, a lens and its finding", Database: r.database,
		Sites: []string{"api/reasoning_write.go#writeReasoningNodes"},
		Drive: func(t *testing.T) {
			lens = decoded[addressed](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/lenses", map[string]any{
				"on": "dispatch://" + r.issue + "/spec", "kind": "trade-off", "verdict": "Keep one store.",
				"findings": []string{"One store halves the writes."},
			}, "alice", http.StatusCreated)).Address
		},
		Counts: merged(lensCounted, findingCounted),
	}, {
		Name: "api/reasoning_write.go#writeReasoningNodes, a finding", Database: r.database,
		Sites: []string{"api/reasoning_write.go#writeReasoningNodes"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, nodeRoute(r.issue, lens, "findings"),
				map[string]any{"text": "Two stores double the reads."}, "alice", http.StatusCreated)
		},
		Counts: findingCounted,
	}, {
		Name: "api/reasoning_write.go#writeReasoningNodes, a risk", Database: r.database,
		Sites: []string{"api/reasoning_write.go#writeReasoningNodes"},
		Ready: func(t *testing.T) {
			premortem = decoded[addressed](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/lenses", map[string]any{
				"on": "dispatch://" + r.issue + "/spec", "kind": graphstore.LensKindPreMortem,
			}, "alice", http.StatusCreated)).Address
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/risks", map[string]any{
				"lens": premortem, "heading": "The store outgrows its disk.", "early_warning": "The disk alarm fires.",
				"prevention": "Size the store before it ships.",
			}, "alice", http.StatusCreated)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindRisk, graphstore.AttributeVisibility}:   {graphstore.KindRisk},
			{graphstore.KindRisk, graphstore.AttributeState}:        {graphstore.KindRisk},
			{graphstore.KindRisk, graphstore.AttributeProject}:      {graphstore.KindRisk},
			{graphstore.KindRisk, graphstore.TuplePartOf}:           {graphstore.KindRisk},
			{graphstore.KindRisk, graphstore.AttributeHeading}:      {graphstore.KindRisk},
			{graphstore.KindRisk, graphstore.AttributeEarlyWarning}: {graphstore.KindRisk},
			{graphstore.KindRisk, graphstore.AttributePrevention}:   {graphstore.KindRisk},
			{graphstore.KindRisk, graphstore.TupleAuthoredBy}:       {graphstore.KindRisk},
		},
	}, {
		Name: "api/reasoning_write.go#writeReasoningNodes, a constraint", Database: r.database,
		Sites: []string{"api/reasoning_write.go#writeReasoningNodes"},
		Ready: func(t *testing.T) {
			requiring = decoded[struct {
				Key string `json:"key"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "SIZE", "title": "What forces the writers",
				"spec": "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n",
			}, "alice", http.StatusCreated)).Key
		},
		Drive: func(t *testing.T) {
			constraint = decoded[addressed](t, r.request(t, http.MethodPost, "/api/v1/issues/"+requiring+"/constraints",
				map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice", http.StatusCreated)).Address
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindConstraint, graphstore.AttributeVisibility}: {graphstore.KindConstraint},
			{graphstore.KindConstraint, graphstore.AttributeState}:      {graphstore.KindConstraint},
			{graphstore.KindConstraint, graphstore.AttributeProject}:    {graphstore.KindConstraint},
			{graphstore.KindConstraint, graphstore.TuplePartOf}:         {graphstore.KindConstraint},
			{graphstore.KindConstraint, graphstore.AttributeStandard}:   {graphstore.KindConstraint},
			{graphstore.KindConstraint, graphstore.AttributeReference}:  {graphstore.KindConstraint},
			{graphstore.KindConstraint, graphstore.TupleAuthoredBy}:     {graphstore.KindConstraint},
		},
	}, {
		Name: "api/reasoning_write.go#writeReasoningPointer, an append", Database: r.database,
		Sites: []string{"api/reasoning_write.go#writeReasoningPointer"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, nodeRoute(requiring, refs.BlockRef("dispatch://"+requiring+"/spec", "r1"), "pointers"), map[string]any{
				"kind": graphstore.TupleConstrainedBy, "action": "append", "to": constraint,
			}, "alice", http.StatusOK)
		},
		Counts: map[graphcensus.StoredKind][]string{{refs.BlockNodeKind, graphstore.TupleConstrainedBy}: {graphstore.KindConstraint}},
	}, {
		Name: "api/reasoning_write.go#writeReasoningPointer, a retarget", Database: r.database,
		Sites: []string{"api/reasoning_write.go#writeReasoningPointer", "graphstore/reasoning.go#Retarget"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, nodeRoute(r.issue, lens, "pointers"), map[string]any{
				"kind": graphstore.TupleHasKind, "action": "retarget", "from": "trade-off", "to": "botec",
			}, "alice", http.StatusOK)
		},
		Counts: map[graphcensus.StoredKind][]string{{graphstore.KindLens, graphstore.TupleHasKind}: {graphstore.KindLens}},
	}, {
		Name: "api/reasoning_write.go#writeNodeState", Database: r.database,
		Sites: []string{"api/reasoning_write.go#writeNodeState"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, nodeRoute(r.issue, lens, "state"),
				map[string]any{"state": graphstore.StateOvertaken}, "alice", http.StatusOK)
		},
		Counts: map[graphcensus.StoredKind][]string{{graphstore.KindLens, graphstore.AttributeState}: {graphstore.KindLens}},
	}}, append(askDrives(t, r), evalSeedDrive(t))...)
}

func evalSeedDrive(t *testing.T) graphcensus.StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	return graphcensus.StoreDrive{
		Name: "command bar evaluation seed", Database: database,
		Sites: []string{"going/eval/write.go#writeDocumentVersion", "going/eval/write.go#writeComment"},
		Drive: func(t *testing.T) {
			at := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
			seed := &eval.Seed{
				Now: at, People: []eval.Person{{Login: "alice"}}, Projects: []eval.Project{{Key: "EVAL", Name: "Evaluation"}},
				Issues:   []eval.Issue{{Key: "EVAL-1", Title: "Example issue", Status: "todo", CreatedAt: at, Spec: "A paragraph.\n"}},
				Comments: []eval.Comment{{ID: "note", Owner: "EVAL-1", Author: "alice", Body: "A comment.", CreatedAt: at}},
			}
			if wrote, err := eval.WriteSeed(t.Context(), database, seed); err != nil || !wrote {
				t.Fatalf("write evaluation seed: wrote=%t, err=%v", wrote, err)
			}
		},
		Counts: merged(newBlockCounted, map[graphcensus.StoredKind][]string{
			{refs.BlockNodeKind, graphstore.AttributeVisibility}:     {"block"},
			{refs.BlockNodeKind, graphstore.AttributeProject}:        {"block"},
			{graphstore.KindComment, graphstore.AttributeVisibility}: {graphstore.KindComment},
			{graphstore.KindComment, graphstore.AttributeState}:      {graphstore.KindComment},
			{graphstore.KindComment, graphstore.AttributeProject}:    {graphstore.KindComment},
			{graphstore.KindComment, graphstore.TupleAuthoredBy}:     {graphstore.TupleAuthoredBy},
			{graphstore.KindPerson, graphstore.AttributeVisibility}:  {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:       {graphstore.KindPerson},
		}),
	}
}

// The terms that count what several drives here append: a block a version states afresh, with its
// state, its in_document and its part_of, which the term block counts; a session's
// node with its two base attributes, made by the first write that records the session, which the
// term session counts; a run's interaction node, with its base attributes, its words, ends_at and
// source values and its authored_by, which the term interaction counts, and the one frame value of
// the run's terminal frame, which the term frame counts; a lens of alice's with its verdict and a
// finding under it, which the terms lens and lens_finding count; who asked an ask, which the term
// ask_opened counts beside the ask's other facts its create states; and a session's follow of an
// ask, which the term ask_follower counts.
var (
	newBlockCounted = map[graphcensus.StoredKind][]string{
		{refs.BlockNodeKind, graphstore.AttributeState}: {"block"},
		{refs.BlockNodeKind, refs.TupleInDocument}:      {"block"},
		{refs.BlockNodeKind, graphstore.TuplePartOf}:    {"block"},
	}
	sessionNodeCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
		{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
	}
	runNodeCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindInteraction, graphstore.AttributeVisibility}: {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeState}:      {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeProject}:    {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeWords}:      {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeEndsAt}:     {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeSource}:     {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.TupleAuthoredBy}:     {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeFrame}:      {graphstore.AttributeFrame},
	}
	lensCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindLens, graphstore.AttributeVisibility}: {graphstore.KindLens},
		{graphstore.KindLens, graphstore.AttributeState}:      {graphstore.KindLens},
		{graphstore.KindLens, graphstore.AttributeProject}:    {graphstore.KindLens},
		{graphstore.KindLens, graphstore.TuplePartOf}:         {graphstore.KindLens},
		{graphstore.KindLens, graphstore.TupleHasKind}:        {graphstore.KindLens},
		{graphstore.KindLens, graphstore.AttributeVerdict}:    {graphstore.KindLens},
		{graphstore.KindLens, graphstore.AttributeArtifactID}: {graphstore.KindLens},
		{graphstore.KindLens, graphstore.TupleAuthoredBy}:     {graphstore.KindLens},
	}
	findingCounted = map[graphcensus.StoredKind][]string{
		{refs.BlockNodeKind, graphstore.AttributeVisibility}: {"lens_finding"},
		{refs.BlockNodeKind, graphstore.AttributeState}:      {"lens_finding"},
		{refs.BlockNodeKind, graphstore.AttributeProject}:    {"lens_finding"},
		{refs.BlockNodeKind, graphstore.TuplePartOf}:         {"lens_finding"},
		{refs.BlockNodeKind, graphstore.AttributeText}:       {"lens_finding"},
		{refs.BlockNodeKind, graphstore.TupleAuthoredBy}:     {"lens_finding"},
	}
	askAuthorCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindAsk, graphstore.TupleAuthoredBy}: {"ask_opened"},
	}
	followCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindAsk, graphstore.TupleFollowedBy}: {"ask_follower"},
	}
	answerCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindAsk, graphstore.TupleAnswerState}: {"answer"},
		{graphstore.KindAsk, graphstore.TupleAnswer}:      {"answer"},
		{graphstore.KindAsk, graphstore.TupleSelected}:    {"answer"},
		{graphstore.KindAsk, graphstore.TupleAnsweredAt}:  {"answer"},
		{graphstore.KindAsk, graphstore.TupleAnsweredBy}:  {"answer"},
		{graphstore.KindAsk, graphstore.TupleDecidedBy}:   {"answer"},
	}
	resolutionCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindAsk, graphstore.TupleAnswerState}: {"ask_resolved"},
		{graphstore.KindAsk, graphstore.TupleResolution}:  {"ask_resolved"},
	}
)

func changedByRunCounted(kind string) map[graphcensus.StoredKind][]string {
	return map[graphcensus.StoredKind][]string{{kind, graphstore.TupleChangedByRun}: {graphstore.KindInteraction}}
}

func objectNodeCounted(kind string) map[graphcensus.StoredKind][]string {
	return map[graphcensus.StoredKind][]string{
		{kind, graphstore.AttributeVisibility}: {kind},
		{kind, graphstore.AttributeState}:      {kind},
		{kind, graphstore.AttributeProject}:    {kind},
	}
}

func merged(counts ...map[graphcensus.StoredKind][]string) map[graphcensus.StoredKind][]string {
	joined := map[graphcensus.StoredKind][]string{}
	for _, count := range counts {
		for kind, terms := range count {
			for _, term := range terms {
				if !slices.Contains(joined[kind], term) {
					joined[kind] = append(joined[kind], term)
				}
			}
		}
	}
	return joined
}
