//go:build testhooks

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

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	var closing, choices, choiceSum, copied, invalid, invalidAsk, carried, request, removal, removedAsk, unchanged, retired string
	var docIssue, deletedDoc string
	var unchangedBase map[string]string
	const removalText = "# Removal\n\nContext.\n\n:::ask{#" + removedBlock + "}\nWhich block does a person remove?\n:::\n"
	return []graphcensus.StoreDrive{{
		Name: "an answer to an ask", Database: r.database,
		Sites: []string{"asks/event.go#Append", "asks/settle.go#Queue"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPost, "/api/v1/asks/"+r.ask+"/answer",
				map[string]any{"text": "The node store.", "expected_edited_at": nil}, "alice", http.StatusOK)
		},
		Counts: answerCounted,
	}, {
		Name: "the close of an issue", Database: r.database,
		Sites: []string{"asks/event.go#Append", "asks/settle.go#Queue"},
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
		Name: "the reopen of an issue", Database: r.database,
		Sites: []string{"asks/event.go#Append", "asks/settle.go#Queue"},
		Drive: func(t *testing.T) {
			r.request(t, http.MethodPatch, "/api/v1/issues/"+closing, map[string]any{"status": "todo"}, "alice", http.StatusOK)
		},
		Counts: map[graphcensus.StoredKind][]string{
			{graphstore.KindAsk, graphstore.TupleAnswerState}: {"ask_opened"},
			{graphstore.KindAsk, graphstore.TupleResolution}:  {"ask_resolved"},
		},
	}, {
		Name: "the delete of a document", Database: r.database,
		Sites: []string{"asks/event.go#Append", "asks/settle.go#Queue"},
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
		Name: "the restore of a document", Database: r.database,
		Sites: []string{"asks/event.go#Append", "asks/settle.go#Queue"},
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
			{refs.BlockNodeKind, graphstore.AttributeState}: {"block"},
			{refs.BlockNodeKind, graphstore.TuplePartOf}:    {"block"},
			{refs.BlockNodeKind, graphstore.TupleDecidedBy}: {"decision"},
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
		Name: "a carried approval", Database: r.database,
		Sites: []string{"asks/event.go#Append", "asks/settle.go#Queue", "docs/settlement.go#appendEvents", "refs/blocks.go#Queue"},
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
		Name: "docs/retire.go#retireDocument", Database: r.database,
		Sites: []string{"docs/retire.go#retireDocument", "docs/retire.go#writeRetiredNode"},
		Ready: func(t *testing.T) {
			retired = decoded[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, r.request(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{
				"name": "retired.md", "content": "# Retired\n\nA document the drive retires.\n",
			}, "alice", http.StatusCreated)).Artifact.ID
		},
		Drive: func(t *testing.T) {
			tx, err := r.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the retirement of retired.md: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := docs.RetireDocument(ctx, tx, events.NewBroker(), retired, alice, "The drive retires it."); err != nil {
				t.Fatalf("retire retired.md: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the retirement of retired.md: %v", err)
			}
		},
		Counts: map[graphcensus.StoredKind][]string{{graphstore.KindArtifact, graphstore.AttributeState}: {"artifact_removed"}},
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

func (r *writersRig) emptyAskQuestion(t *testing.T, document, block string) {
	t.Helper()
	server := httptest.NewServer(r.documents)
	t.Cleanup(server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + document + "?" + schemapage.Query()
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
