package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type specHead struct {
	revision int64
	digest   string
}

func readSpecHead(t *testing.T, database *store.Store, issue string) specHead {
	t.Helper()
	var head specHead
	if err := database.Pool.QueryRow(context.Background(), `
		select revision, digest from spec_query_heads where issue_key = $1
	`, issue).Scan(&head.revision, &head.digest); err != nil {
		t.Fatalf("read the spec query head of %s: %v", issue, err)
	}
	return head
}

func requireSpecHeadAdvanced(t *testing.T, database *store.Store, issue, step string, before specHead) specHead {
	t.Helper()
	after := readSpecHead(t, database, issue)
	if after.revision != before.revision+1 || after.digest != before.digest {
		t.Fatalf("%s: the head is at revision %d with digest %s, want revision %d with the digest kept, %s",
			step, after.revision, after.digest, before.revision+1, before.digest)
	}
	return after
}

func requireSucceeded(t *testing.T, step string, status int, body string) {
	t.Helper()
	if status/100 != 2 {
		t.Fatalf("%s: status=%d body=%s, want a success", step, status, body)
	}
}

func lastSegment(address string) string { return address[strings.LastIndex(address, "/")+1:] }

func writeRequirementUnder(t *testing.T, database *store.Store, issue, parentKind, parentID string) string {
	t.Helper()
	ctx := context.Background()
	who := model.Actor{Kind: "user", ID: "alice"}
	at := time.Now()
	id := uuid.NewString()
	tuple := func(kind, toKind, toID string) graphstore.Tuple {
		return graphstore.Tuple{
			FromKind: graphstore.KindRequirement, FromID: id, Kind: kind, ToKind: toKind, ToID: toID,
			At: at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true,
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{{
			Kind: graphstore.KindRequirement, ID: id, Supertag: graphstore.KindRequirement,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateProposed, Project: issue[:strings.LastIndex(issue, "-")],
			Attributes: graphstore.NoAttributes{}, MadeAt: at, MadeBy: who, SourceEvent: graphstore.NoEvent, Changed: true,
		}}, []graphstore.Tuple{
			tuple(graphstore.TupleOfIssue, graphstore.KindIssue, issue),
			tuple(graphstore.TuplePartOf, parentKind, parentID),
			tuple(graphstore.AttributeText, graphstore.KindValue, "Writes keep their order."),
		})
	}); err != nil {
		t.Fatalf("write a requirement under the %s %s: %v", parentKind, parentID, err)
	}
	return id
}

func reopenAnsweredAsk(t *testing.T, database *store.Store, askID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set state = 'open', answer = null where id = $1::uuid and state = 'answered'
	`, askID); err != nil {
		t.Fatalf("reopen the answered ask %s: %v", askID, err)
	}
}

func TestAnEditOrDeleteOfAPostANodeStandsUnderAdvancesTheRevisionAndLeavesTheDigest(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := lastSegment(rig.comment("alice", map[string]any{"body": "Writes keep their order."}))
	message := lastSegment(rig.message("alice", map[string]any{"body": "Every write keeps its order."}))
	unrelated := lastSegment(rig.comment("alice", map[string]any{"body": "An aside nobody builds on."}))
	rig.requirement("alice", "dispatch://"+rig.issue+"/comment/"+comment)
	rig.requirement("alice", "dispatch://"+rig.issue+"/message/"+message)
	head := readSpecHead(t, rig.database, rig.issue)

	send := func(step, method, path string, body any) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, method, path, body, "alice")
		requireSucceeded(t, step, response.Code, response.Body.String())
	}
	send("edit the aside", http.MethodPatch, "/api/v2/comments/"+unrelated, map[string]any{"body": "An aside, edited."})
	if after := readSpecHead(t, rig.database, rig.issue); after != head {
		t.Fatalf("an edit of a comment no node stands under moved the head from %+v to %+v", head, after)
	}

	send("edit the comment", http.MethodPatch, "/api/v2/comments/"+comment, map[string]any{"body": "Writes keep their order, always."})
	head = requireSpecHeadAdvanced(t, rig.database, rig.issue, "the comment's edit", head)
	send("correct the message", http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "Every write keeps its order, always."})
	head = requireSpecHeadAdvanced(t, rig.database, rig.issue, "the message's correction", head)
	send("delete the comment", http.MethodDelete, "/api/v2/comments/"+comment, nil)
	head = requireSpecHeadAdvanced(t, rig.database, rig.issue, "the comment's delete", head)
	send("delete the message", http.MethodDelete, "/api/v2/messages/"+message, nil)
	requireSpecHeadAdvanced(t, rig.database, rig.issue, "the message's delete", head)
}

func (r nodeOperationsRig) requirementsRead(query string) []byte {
	r.t.Helper()
	response := dispatchRequest(r.t, r.handler, http.MethodGet, "/api/v2/issues/"+r.issue+"/requirements"+query, nil, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("read the requirements%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return response.Body.Bytes()
}

func requireSameJSON(t *testing.T, step string, got, want []byte) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("%s: decode %s: %v", step, got, err)
	}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatalf("%s: decode %s: %v", step, want, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("%s: answered\n%s\nwant\n%s", step, got, want)
	}
}

func TestAStoredRevisionOfTheRequirementsAnswersEveryFieldAfterLaterWrites(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	requirement := rig.requirement("alice", comment)
	check := rig.check("alice", requirement.Address)

	before := rig.requirementsRead("")
	var answer specanswer.Answer
	if err := json.Unmarshal(before, &answer); err != nil {
		t.Fatalf("decode the requirements: %v", err)
	}
	if len(answer.Requirements) != 1 || answer.Requirements[0].Address != requirement.Address ||
		lastSegment(answer.Requirements[0].Parent.Address) != lastSegment(comment) || answer.Requirements[0].Parent.Words != "Writes keep their order." ||
		len(answer.Requirements[0].Checks) != 1 || answer.Requirements[0].Checks[0].Address != check.Address {
		t.Fatalf("the requirements read answered %s, want the requirement under the comment's words with its check", before)
	}

	ctx := context.Background()
	var snapshot specanswer.Snapshot
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		var err error
		snapshot, _, err = specanswer.TakeSnapshot(ctx, tx, rig.issue)
		return err
	}); err != nil {
		t.Fatalf("take the snapshot: %v", err)
	}
	if snapshot.Revision != answer.Revision || snapshot.Digest != answer.Digest {
		t.Fatalf("the snapshot is revision %d digest %s, want the read's revision %d digest %s",
			snapshot.Revision, snapshot.Digest, answer.Revision, answer.Digest)
	}
	stored := fmt.Sprintf("?revision=%d", snapshot.Revision)
	requireSameJSON(t, "the stored revision before any later write", rig.requirementsRead(stored), before)

	edited := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/comments/"+lastSegment(comment), map[string]any{"body": "Writes keep their order, always."}, "alice")
	requireSucceeded(t, "edit the comment", edited.Code, edited.Body.String())
	rig.requirement(nodeOperationsAgent, comment)
	var current specanswer.Answer
	if err := json.Unmarshal(rig.requirementsRead(""), &current); err != nil {
		t.Fatalf("decode the current requirements: %v", err)
	}
	if current.Revision <= snapshot.Revision || len(current.Requirements) != 2 ||
		current.Requirements[0].Parent.Words != "Writes keep their order, always." {
		t.Fatalf("the current read answered %+v, want a later revision with the proposal and the edited words", current)
	}
	requireSameJSON(t, "the stored revision after a parent edit and a proposal", rig.requirementsRead(stored), before)

	rig.refused("a revision nobody stored",
		dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("/api/v2/issues/%s/requirements?revision=%d", rig.issue, current.Revision), nil, "alice"),
		http.StatusNotFound, "SNAPSHOT_NOT_STORED")
	rig.refused("an issue that does not exist",
		dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/TREE-999/requirements", nil, "alice"),
		http.StatusNotFound, "ISSUE_NOT_FOUND")
}

func TestAnEditOfAnAsksQuestionANodeStandsUnderAdvancesTheRevision(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Reworded ask", "A spec")
	ask := createPartAsk(t, handler, issue.Key, "Ship on Monday?",
		map[string]string{"label": "Yes", "description": "Monday."},
		map[string]string{"label": "No", "description": "Later."})
	answerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
	writeRequirementUnder(t, database, issue.Key, graphstore.KindAsk, ask.ID)
	reopenAnsweredAsk(t, database, ask.ID)
	head := readSpecHead(t, database, issue.Key)

	reworded := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{
		"actor": sessionActor(), "question": "Ship on Tuesday?",
	})
	requireSucceeded(t, "reword the ask", reworded.Code, reworded.Body.String())
	requireSpecHeadAdvanced(t, database, issue.Key, "the ask's reword", head)
}

func TestARestoredDecidedWordingAdvancesTheRevisionOfANodeUnderItsAsk(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Origins: testOrigins, Settle: pastTheRun})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "Restored wording", "A spec")
	ask := createPartAsk(t, handler, issue.Key, "Ship on Monday?",
		map[string]string{"label": "Yes", "description": "Monday."},
		map[string]string{"label": "No", "description": "Later."})
	answerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
	writeRequirementUnder(t, database, issue.Key, graphstore.KindAsk, ask.ID)
	rewordAsAnEarlierRelease(t, database, issue.Key, ask, "Ship on Tuesday?",
		[]model.AskOption{{Label: "Tuesday", Description: "Ship it."}, {Label: "No", Description: "Later."}})
	head := readSpecHead(t, database, issue.Key)

	if restored, _, err := documentService.RestoreDecidedWordings(context.Background()); err != nil || restored != 1 {
		t.Fatalf("the restoration restored %d asks (%v), want the one ask", restored, err)
	}
	requireSpecHeadAdvanced(t, database, issue.Key, "the decided wording's restoration", head)
}

func TestADocumentRewordOfABlockAskANodeStandsUnderAdvancesTheRevision(t *testing.T) {
	t.Parallel()
	handler, database := blockAskHandler(t)
	issue, askID := seedBlockAsk(t, handler, "Block ask reword", "decision", transportAsk, "Which transport?")
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"REST"}, "expected_edited_at": readBlockAsk(t, handler, askID).EditedAt,
	}, "alice")
	requireSucceeded(t, "answer the block ask", answered.Code, answered.Body.String())
	writeRequirementUnder(t, database, issue.Key, graphstore.KindAsk, askID)
	reopenAnsweredAsk(t, database, askID)
	head := readSpecHead(t, database, issue.Key)

	reworded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Which transport?", "with": "Which transport, really?"}},
	}, "alice")
	requireSucceeded(t, "reword the ask block", reworded.Code, reworded.Body.String())
	settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-reword")
	if ask := readBlockAsk(t, handler, askID); ask.Question != "Which transport, really?" {
		t.Fatalf("the block ask's question is %q after the settlement, want the reworded one", ask.Question)
	}
	requireSpecHeadAdvanced(t, database, issue.Key, "the block ask's reword", head)
}

func TestANewVersionThatMovesAnApprovalAskANodeStandsUnderAdvancesTheRevision(t *testing.T) {
	t.Parallel()
	handler, database := blockAskHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Moving approval", "A spec")
	requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
		"actor": sessionActor(), "summary": "Caps retries at three attempts.",
	})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	askID := decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	approved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"selected": []string{"Approve"}}, "alice")
	requireSucceeded(t, "approve", approved.Code, approved.Body.String())
	writeRequirementUnder(t, database, issue.Key, graphstore.KindAsk, askID)
	reopenAnsweredAsk(t, database, askID)
	head := readSpecHead(t, database, issue.Key)

	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(), "ops": []map[string]string{{"op": "replace", "find": "A spec", "with": "A revised spec"}},
	})
	requireSucceeded(t, "edit the document", edited.Code, edited.Body.String())
	requireSpecHeadAdvanced(t, database, issue.Key, "the approval ask's move to the new version", head)
}
