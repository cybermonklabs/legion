package graphcensus_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	choiceBlock  = "sized-choice"
	longBlock    = "sized-long-choice"
	invalidBlock = "sized-invalid"
	removedBlock = "sized-removed"
)

func askDrives(t *testing.T, r *writersRig) []graphcensus.StoreDrive {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	var closing, choices, choiceSum, copied, invalid, invalidAsk, carried, request, removal, removedAsk, unchanged string
	var docIssue, deletedDoc string
	var unchangedBase map[string]string
	const decided = "DECIDE"
	const removalText = "# Removal\n\nContext.\n\n:::ask{#" + removedBlock + "}\nWhich block does a person remove?\n:::\n"
	return []graphcensus.StoreDrive{{
		Name: "api/ask_transitions.go#closeAskTx, answering", Database: r.database,
		Sites: []string{"api/ask_transitions.go#closeAskTx", "asks/settle.go#Queue"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/asks/"+r.ask+"/answer",
				map[string]any{"text": "The node store.", "expected_edited_at": nil}, "alice", http.StatusOK)
		},
		Counts: answerCounted,
	}, {
		Name: "api/issue_ask_lifecycle.go#recordWithdrawnAsksTx", Database: r.database,
		Sites: []string{"api/issue_ask_lifecycle.go#recordWithdrawnAsksTx", "asks/settle.go#Queue"},
		Ready: func(t *testing.T) {
			closing = decoded[model.Issue](t, r.request(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "SIZE", "title": "What a close withdraws", "force": true,
			}, "alice", http.StatusCreated)).Key
			r.request(t, http.MethodPost, "/api/v1/issues/"+closing+"/asks",
				map[string]any{"question": "Does the close withdraw this?"}, "alice", http.StatusCreated)
			if err := r.documents.SettleIssueDocuments(ctx, closing); err != nil {
				t.Fatalf("settle the documents of %s: %v", closing, err)
			}
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPatch, "/api/v1/issues/"+closing, map[string]any{"status": "done"}, "alice", http.StatusOK)
		},
		Counts: resolutionCounted,
	}, {
		Name: "api/issue_ask_lifecycle.go#queueRestoredAskEvents", Database: r.database,
		Sites: []string{"api/issue_ask_lifecycle.go#queueRestoredAskEvents", "asks/settle.go#Queue"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPatch, "/api/v1/issues/"+closing, map[string]any{"status": "todo"}, "alice", http.StatusOK)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindAsk, graphstore.TupleAnswerState}: {"ask_opened"},
			{graphstore.KindAsk, graphstore.TupleResolution}:  {"ask_resolved"},
		},
	}, {
		Name: "api/issue_ask_lifecycle.go#withdrawDocumentAsks", Database: r.database,
		Sites: []string{"api/issue_ask_lifecycle.go#withdrawDocumentAsks", "asks/settle.go#Queue"},
		Ready: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/projects",
				map[string]any{"key": writersDeleteProject, "name": "Sizing document deletes"}, "alice", http.StatusCreated)
			docIssue = decoded[model.Issue](t, r.request(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": writersDeleteProject, "title": "What a document delete withdraws", "force": true,
			}, "alice", http.StatusCreated)).Key
			deletedDoc = decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+docIssue+"/artifacts", map[string]any{
				"name":    "withdrawn.md",
				"content": ":::ask{#doc-withdraw-ask}\nDoes the delete withdraw this?\n:::\n",
			}, "alice", http.StatusCreated)).Artifact.ID
			r.settledAsk(t, deletedDoc, "doc-withdraw-ask")
			if err := r.documents.SettleIssueDocuments(ctx, docIssue); err != nil {
				t.Fatalf("settle the documents of %s: %v", docIssue, err)
			}
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodDelete, "/api/v1/artifacts/"+deletedDoc, nil, "alice", http.StatusNoContent)
		},
		Counts: resolutionCounted,
	}, {
		Name: "api/issue_ask_lifecycle.go#restoreDocumentAsks", Database: r.database,
		Sites: []string{"api/issue_ask_lifecycle.go#restoreDocumentAsks", "asks/settle.go#Queue"},
		Ready: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+deletedDoc+"/restores", nil, "alice", http.StatusOK)
			r.request(t, http.MethodPatch, "/api/v1/issues/"+docIssue, map[string]any{"status": "done"}, "alice", http.StatusOK)
			r.request(t, http.MethodDelete, "/api/v1/artifacts/"+deletedDoc, nil, "alice", http.StatusNoContent)
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+deletedDoc+"/restores", nil, "alice", http.StatusOK)
		},
		Counts: resolutionCounted,
	}, {
		Name: "api/decisions.go#keepDecisionNode", Database: r.database,
		Sites: []string{"api/decisions.go#keepDecisionNode"},
		Ready: func(t *testing.T) {
			choices = decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "choices.md", "content": "::::decision{#" + choiceBlock + "}\nThe writers take the node store.\n::::\n",
				"actor": sessionActor("ses_decider"),
			}, "", http.StatusCreated)).Artifact.ID
			read := decoded[struct {
				Entries []struct {
					TextSHA256 string `json:"text_sha256"`
					Document   *struct {
						ArtifactID string `json:"artifact_id"`
						BlockID    string `json:"block_id"`
					} `json:"document"`
				} `json:"entries"`
			}](t, r.request(t, http.MethodGet, "/api/v1/issues/"+r.issue+"/decisions", nil, "alice", http.StatusOK))
			for _, entry := range read.Entries {
				if entry.Document != nil && entry.Document.ArtifactID == choices && entry.Document.BlockID == choiceBlock {
					choiceSum = entry.TextSHA256
				}
			}
			if choiceSum == "" {
				t.Fatalf("the decisions of %s list no decision %s of choices.md", r.issue, choiceBlock)
			}
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+choices+"/blocks/"+choiceBlock+"/keep",
				map[string]any{"text_sha256": choiceSum}, "alice", http.StatusOK)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{refs.BlockNodeKind, refs.TupleKeptBy}:      {"keep"},
			{refs.BlockNodeKind, refs.ValueKeptTextSum}: {"keep"},
		},
	}, {
		Name: "refs/decision_nodes.go#Queue, above the deferral bound", Database: r.database,
		Sites: []string{"refs/decision_nodes.go#Queue", "api/artifacts.go#storeArtifact", "docs/new_document.go#QueueNewArtifact"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "long.md", "actor": sessionActor("ses_long"),
				"content": strings.Repeat("A paragraph past the bound.\n\n", 2001) +
					"::::decision{#" + longBlock + "}\nThe long document takes the node store.\n::::\n",
			}, "", http.StatusCreated)
		},
		Counts: merged(objectNodeCounted(graphstore.KindArtifact), sessionNodeCounted, map[graphcensus.StoredKind][]string{
			{refs.BlockNodeKind, graphstore.AttributeVisibility}: {"block"},
			{refs.BlockNodeKind, graphstore.AttributeState}:      {"block"},
			{refs.BlockNodeKind, graphstore.AttributeProject}:    {"block"},
			{refs.BlockNodeKind, graphstore.TuplePartOf}:         {"block"},
			{refs.BlockNodeKind, graphstore.TupleDecidedBy}:      {"decision"},
		}),
	}, {
		Name: "docs/ask_blocks.go#claimCopies", Database: r.database,
		Sites: []string{"docs/ask_blocks.go#claimCopies"},
		Ready: func(t *testing.T) {
			copied = decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "copy.md", "content": ":::ask{#sizing-ask}\nWhich store do the writers take?\n:::\n",
			}, "alice", http.StatusCreated)).Artifact.ID
		},
		Drive: func(t *testing.T) {
			r.documents.SettleNow(copied)
			r.awaitTrue(t, "the settlement claiming the copy's copied_from", `
				select exists (select 1 from document_blocks d
					join graph_tuples t on t.from_kind = d.node_kind and t.from_id = d.node_address
					where d.artifact_id = $1::uuid and d.block_id = 'sizing-ask' and t.kind = $2)
			`, copied, graphstore.TupleCopiedFrom)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{refs.BlockNodeKind, graphstore.TupleCopiedFrom}: {"ask_copy"},
			{refs.BlockNodeKind, "mentions"}:                 {"block_ref"},
		},
	}, {
		Name: "asks/invalid.go#PlanInvalidReasons", Database: r.database,
		Sites: []string{"asks/invalid.go#PlanInvalidReasons"},
		Ready: func(t *testing.T) {
			invalid = decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "invalid.md", "actor": sessionActor("ses_invalid"),
				"content": ":::ask{#" + invalidBlock + "}\nWhich way does the sizing go?\n:::\n",
			}, "", http.StatusCreated)).Artifact.ID
			invalidAsk = r.settledAsk(t, invalid, invalidBlock)
			r.emptyAskQuestion(t, invalid, invalidBlock)
		},
		Drive: func(t *testing.T) {
			r.documents.SettleNow(invalid)
			r.awaitTrue(t, "the settlement stating the emptied ask block's reason", `
				select exists (select 1 from graph_tuples where from_kind = $1 and from_id = $2 and kind = 'invalid' and asserted)
			`, graphstore.KindAsk, invalidAsk)
		},
		Counts: map[graphcensus.StoredKind][]string{{graphstore.KindAsk, "invalid"}: {"ask_invalid"}},
	}, {
		Name: "docs/approval_carry.go#answerApprovalAsk", Database: r.database,
		Sites: []string{"docs/approval_carry.go#answerApprovalAsk", "asks/settle.go#Queue", "docs/settlement.go#appendEvents", "refs/blocks.go#Queue"},
		Ready: func(t *testing.T) {
			carried = decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "carry.md", "content": "# Carry\n\nContext.\n",
			}, "alice", http.StatusCreated)).Artifact.ID
			if _, err := r.database.Pool.Exec(ctx, `
				insert into artifact_reviews (artifact_id, version, state, actor)
				values ($1, 1, 'approved', '{"kind":"user","id":"pat"}')
			`, carried); err != nil {
				t.Fatalf("approve version 1 of carry.md as pat: %v", err)
			}
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+carried+"/edits", map[string]any{
				"actor": sessionActor("ses_carrier"),
				"ops":   []map[string]any{{"op": "replace", "find": "Context.", "with": "Context, edited."}},
			}, "", http.StatusOK)
			request = decoded[struct {
				Ask struct {
					ID string `json:"id"`
				} `json:"ask"`
			}](t, r.request(t, http.MethodPost, "/api/v1/artifacts/"+carried+"/approval-requests",
				map[string]any{"actor": sessionActor("ses_carrier")}, "", http.StatusCreated)).Ask.ID
			tx, err := r.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin alice's live edit: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := r.documents.Join(ctx, tx)
			defer ledger.Discard()
			if edit, err := r.documents.ApplyOps(joined, carried, []model.EditOp{{
				Op: "replace", Find: "Context, edited.", With: "Context.",
			}}, alice, nil); err != nil || !edit.Changed {
				t.Fatalf("undo the session's edit of carry.md live (changed %v): %v", edit.Changed, err)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit alice's live edit: %v", err)
			}
		},
		Drive: func(t *testing.T) {
			r.documents.SettleNow(carried)
			r.awaitTrue(t, "the settlement carrying the approval onto the request", `
				select exists (select 1 from asks where id = $1::uuid and state = 'answered')
			`, request)
		},
		Counts: merged(answerCounted, map[graphcensus.StoredKind][]string{
			{graphstore.KindPerson, graphstore.AttributeVisibility}: {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:      {graphstore.KindPerson},
		}),
	}, {
		Name: "refs/blocks.go#Queue, a person's removal of an answered ask", Database: r.database,
		Sites: []string{"refs/blocks.go#Queue", "api/artifacts.go#commitArtifactVersionEvent"},
		Ready: func(t *testing.T) {
			removal = decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "removal.md", "actor": sessionActor("ses_removed"), "content": removalText,
			}, "", http.StatusCreated)).Artifact.ID
			removedAsk = r.settledAsk(t, removal, removedBlock)
			r.request(t, http.MethodPost, "/api/v1/asks/"+removedAsk+"/answer",
				map[string]any{"text": "This one.", "expected_edited_at": nil}, "alice", http.StatusOK)
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/artifacts/"+removal+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "delete", "block": removedBlock}},
			}, "alice", http.StatusOK)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{refs.BlockNodeKind, graphstore.AttributeState}: {"block_gone"},
			{graphstore.KindAsk, graphstore.TupleRemovedBy}: {"ask_removal"},
		},
	}, {
		Name: "docs/removed_by.go#queueRemovals", Database: r.database,
		Sites: []string{"docs/removed_by.go#queueRemovals", "api/artifacts.go#storeArtifact"},
		Ready: func(t *testing.T) {
			unchanged = decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "same.md", "content": "# Same\n\nA text the upload writes again.\n",
			}, "alice", http.StatusCreated)).Artifact.ID
			unchangedBase = r.uploadBase(t, unchanged)
		},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "same.md", "content": "# Same\n\nA text the upload writes again.\n", "precondition": unchangedBase,
			}, "alice", http.StatusCreated)
			r.awaitTrue(t, "the upload writing version 2 of same.md", `
				select exists (select 1 from artifact_versions where artifact_id = $1::uuid and number = 2)
			`, unchanged)
		},
		Counts: map[graphcensus.StoredKind][]string{},
	}, {
		Name: "docs/ask_blocks.go#planRemovalRetractions", Database: r.database,
		Sites: []string{"docs/ask_blocks.go#planRemovalRetractions"},
		Ready: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "removal.md", "content": removalText, "precondition": r.uploadBase(t, removal),
			}, "alice", http.StatusCreated)
		},
		Drive: func(t *testing.T) {
			r.documents.SettleNow(removal)
			r.awaitTrue(t, "the settlement retracting alice's removal of the answered ask", `
				select not t.asserted from graph_tuples t
				where t.from_kind = $1 and t.from_id = $2 and t.kind = $3
				order by t.seq desc limit 1
			`, graphstore.KindAsk, removedAsk, graphstore.TupleRemovedBy)
		},
		Counts: map[graphcensus.StoredKind][]string{{graphstore.KindAsk, graphstore.TupleRemovedBy}: {"ask_removal"}},
	}, {
		Name: "asks/followers.go#CatchUpFollower, an unfollow", Database: r.database,
		Sites: []string{"asks/followers.go#CatchUpFollower"},
		Ready: func(t *testing.T) {
			tx, err := r.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the unfollow of the build before: %v", err)
			}
			defer tx.Rollback(ctx)
			if err := store.LockOwner(ctx, tx, store.IssueOwner(r.issue)); err != nil {
				t.Fatalf("take %s's owner lock: %v", r.issue, err)
			}
			if _, err := tx.Exec(ctx, `delete from ask_followers where ask_id = $1::uuid and session_id = 'ses_follower'`, r.ask); err != nil {
				t.Fatalf("delete the follower row as the build before: %v", err)
			}
			by := model.Actor{Kind: "session", ID: "ses_follower"}
			if _, err := events.NewBroker().Append(ctx, tx, model.Event{
				IssueKey: &r.issue, Type: "ask.follower_removed", Actor: by,
				Payload: model.AskFollowerEventPayload{AskID: r.ask, SessionID: "ses_follower", By: by},
			}); err != nil {
				t.Fatalf("append the unfollow's ask.follower_removed: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the unfollow of the build before: %v", err)
			}
		},
		Drive: func(t *testing.T) {
			if err := docs.NewDecisionStep(r.database, "", nil).Tick(ctx); err != nil {
				t.Fatalf("tick the decisions step: %v", err)
			}
			r.awaitTrue(t, "the catch-up retracting ses_follower's followed_by", `
				select not t.asserted from graph_tuples t
				where t.from_kind = $1 and t.from_id = $2 and t.kind = $3 and t.to_id = 'ses_follower'
				order by t.seq desc limit 1
			`, graphstore.KindAsk, r.ask, graphstore.TupleFollowedBy)
		},
		Counts: followCounted,
	}, {
		Name: "docs/decision_restore.go#writeFacts, converting a decisions document", Database: r.database,
		Sites: []string{"docs/decision_restore.go#writeFacts", "docs/decision_restore.go#writeVersion",
			"docs/retire.go#retireDocument", "docs/retire.go#writeRetiredNode", "refs/blocks.go#Queue"},
		Ready: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": decided, "name": "Decided"}, "alice", http.StatusCreated)
			issue := decoded[model.Issue](t, r.request(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": decided, "title": "What the decisions step converts",
				"spec": "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n",
			}, "alice", http.StatusCreated)).Key
			decisions := r.earlierDecisionsDocument(t, issue, decided,
				"# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database.\n",
				model.Actor{Kind: "session", ID: "ses_decider"})
			if err := r.documents.SettleIssueDocuments(ctx, issue); err != nil {
				t.Fatalf("settle the documents of %s: %v", issue, err)
			}
			rows, err := r.database.Pool.Query(ctx, `select block_id from document_blocks where artifact_id = $1::uuid and type = 'heading'`, decisions)
			if err != nil {
				t.Fatalf("read the headings of decisions.md: %v", err)
			}
			headings, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the headings of decisions.md: %v", err)
			}
			kept := false
			for _, heading := range headings {
				section, found, err := r.documents.DecisionHeading(ctx, r.database.Pool, decisions, heading)
				if err != nil {
					t.Fatalf("read the section heading %s opens: %v", heading, err)
				}
				if !found {
					continue
				}
				if _, err := r.database.Pool.Exec(ctx, `
					insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
					values ($1::uuid, $2, $3, 1, 'lee')
				`, decisions, heading, section.TextSHA256); err != nil {
					t.Fatalf("write lee's Keep of %s: %v", heading, err)
				}
				kept = true
			}
			if !kept {
				t.Fatalf("decisions.md of %s holds no section among its headings %v", issue, headings)
			}
		},
		Drive: func(t *testing.T) {
			step := docs.NewDecisionStep(r.database, "", nil)
			step.UseDocuments(r.documents)
			pass, err := step.RestoreAndConvert(ctx, decided, true, false)
			done, failed := pass.Done, pass.Failed
			if err != nil || len(failed) > 0 {
				t.Fatalf("the decisions step's conversion answered %v with failures %+v", err, failed)
			}
			if len(done) != 1 || done[0].Decisions != 1 || !done[0].Retired {
				t.Fatalf("the decisions step did %+v, want one section a decision and its decisions document retired", done)
			}
		},
		Counts: merged(newBlockCounted, map[graphcensus.StoredKind][]string{
			{refs.BlockNodeKind, graphstore.AttributeState}:         {"block", "block_gone"},
			{refs.BlockNodeKind, graphstore.TupleDecidedBy}:         {"decision"},
			{refs.BlockNodeKind, graphstore.TupleMovedTo}:           {"block_move"},
			{refs.BlockNodeKind, refs.TupleKeptBy}:                  {"keep"},
			{refs.BlockNodeKind, refs.ValueKeptTextSum}:             {"keep"},
			{graphstore.KindPerson, graphstore.AttributeVisibility}: {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:      {graphstore.KindPerson},
			{graphstore.KindArtifact, graphstore.AttributeState}:    {"artifact_removed"},
		}),
	}}
}

func (r *writersRig) settledAsk(t *testing.T, document, block string) string {
	t.Helper()
	r.documents.SettleNow(document)
	r.awaitTrue(t, "the settlement opening ask block "+block, `
		select exists (select 1 from asks where block_artifact_id = $1::uuid and block_id = $2)
	`, document, block)
	var ask string
	if err := r.database.Pool.QueryRow(context.Background(),
		`select id::text from asks where block_artifact_id = $1::uuid and block_id = $2`, document, block).Scan(&ask); err != nil {
		t.Fatalf("read the ask of block %s: %v", block, err)
	}
	return ask
}

func (r *writersRig) earlierDecisionsDocument(t *testing.T, issue, project, markdown string, writer model.Actor) string {
	t.Helper()
	ctx := context.Background()
	var document string
	if err := r.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, role, created_by)
		values ($1, $2, 'decisions-md', 'decisions.md', 'doc', false, 'decisions', '{"kind":"user","id":"alice"}')
		returning id::text
	`, issue, project).Scan(&document); err != nil {
		t.Fatalf("write the decisions document of %s: %v", issue, err)
	}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the decisions document's first version: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := r.documents.Join(ctx, tx)
	defer ledger.Discard()
	written, err := r.documents.SeedText(joined, document, markdown, writer)
	if err != nil {
		t.Fatalf("write the decisions document's first text: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, jsonb_build_array(jsonb_build_object('kind', $3::text, 'id', $4::text)))
	`, document, written.Markdown, writer.Kind, writer.ID); err != nil {
		t.Fatalf("write the decisions document's version 1: %v", err)
	}
	_, indexed, err := r.documents.IndexDocumentReferences(joined, document, 1, written.Markdown)
	if err != nil {
		t.Fatalf("index the decisions document's version 1: %v", err)
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, indexed, graphstore.NoEvent)
		return nil
	}); err != nil {
		t.Fatalf("queue the cause of the decisions document's index: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the decisions document's first version: %v", err)
	}
	if _, err := graphcensus.BackfillAsks(ctx, r.database); err != nil {
		t.Fatalf("write the node of the decisions document as the first phase does: %v", err)
	}
	return document
}

func (r *writersRig) emptyAskQuestion(t *testing.T, document, block string) {
	t.Helper()
	server := httptest.NewServer(r.documents)
	t.Cleanup(server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + document + "?schema_version=" + version
	peer := docstest.Dial(t, url, http.Header{"X-Dispatch-User": []string{"alice"}}, document, crdt.New())
	if _, err := peer.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate alice's browser: %v", err)
	}
	roomHolds := func(answer [][]byte) bool {
		room, err := docspeer.AnswerDoc(answer)
		if err != nil {
			t.Fatalf("decode the room's answer: %v", err)
		}
		before := crdt.EncodeStateAsUpdateV1(room, nil)
		if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer.Doc, nil), nil); err != nil {
			t.Fatalf("apply the browser's document to the room's state: %v", err)
		}
		return bytes.Equal(before, crdt.EncodeStateAsUpdateV1(room, nil))
	}
	testwait.Receive(t, "the room of "+document+" to send alice's browser its first answer", peer.Answers)
	var emptied error
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	if _, err := peer.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			emptied = err
			return
		}
		for _, child := range tree.Children {
			if child.Type == "ask" && child.ID() == block && len(child.Children) > 0 {
				child.Children[0].Children = nil
				emptied = pmdoc.Update(txn, fragment, tree)
				return
			}
		}
		emptied = fmt.Errorf("the browser's document holds no ask block %s opening with a question", block)
	}); err != nil || emptied != nil {
		t.Fatalf("empty the question of %s in alice's browser: send %v, edit %v", block, err, emptied)
	}
	ctx := testwait.Context(t)
	what := "the room of " + document + " to hold alice's edit"
	for {
		select {
		case answer := <-peer.Answers:
			if roomHolds(answer) {
				return
			}
		case <-peer.Ended:
			t.Fatalf("alice's browser was let go before the room of %s held her edit", document)
		default:
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("waiting for %s: %v", what, err)
		}
		if err := peer.AskForDocument(); err != nil {
			t.Fatalf("ask the room of %s for its document: %v", document, err)
		}
		select {
		case answer := <-peer.Answers:
			if roomHolds(answer) {
				return
			}
		case <-peer.Ended:
			t.Fatalf("alice's browser was let go before the room of %s held her edit", document)
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", what, ctx.Err())
		}
	}
}
