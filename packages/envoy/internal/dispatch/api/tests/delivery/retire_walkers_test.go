//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAnIssueWhoseDecisionsDocumentTheStepRetiredClosesAndReopensWithItsOpenAskAndASweepThatLogsNoError(t *testing.T) {
	t.Parallel()
	logs, logger := apitest.ServerLog()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Logger: logger, DocumentLogger: logger})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	type converted struct {
		what, key, ask, decisions string
		version                   int
	}
	var issues []*converted
	for _, spec := range []struct{ what, markdown string }{
		{"with an open ask", "A spec.\n\n:::ask{#q1 urgency=\"low\" multiple=\"false\"}\nShould the census print the corpus size?\n:::\n"},
		{"with no ask", "A spec with no ask.\n"},
	} {
		issue := apitest.CreateSpecIssue(t, handler, "CORE", spec.markdown)
		apitest.SettleIssue(t, documents, issue.Key)
		held := &converted{what: spec.what, key: issue.Key}
		if strings.Contains(spec.markdown, ":::ask") {
			held.ask = apitest.BlockAskID(t, handler, issue.Key, "q1")
		}
		held.decisions = apitest.SeedDecisionsDocument(t, database, documents, issue.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
		issues = append(issues, held)
	}
	step := docs.NewDecisionStep(database, "", nil)
	step.UseDocuments(documents)
	pass, err := step.RestoreAndConvert(context.Background(), "CORE", true, false)
	done, failed := pass.Done, pass.Failed
	if err != nil || len(failed) > 0 || len(done) != len(issues) {
		t.Fatalf("the decisions step answered %+v, %+v, %v, want each of the %d issues converted", done, failed, err, len(issues))
	}
	for _, result := range done {
		if !result.Retired {
			t.Fatalf("the decisions step did %+v, want the issue's decisions document retired", result)
		}
	}
	for _, issue := range issues {
		issue.version = apitest.LatestVersion(t, database, issue.decisions).Number
	}
	mark := logs.Len()

	for _, issue := range issues {
		for _, move := range []struct{ status, askState string }{{"done", "resolved"}, {"todo", "open"}} {
			response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.key, map[string]any{"status": move.status}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH /api/v1/issues/%s (%s) to %s, the decisions step having retired its decisions document %s: status=%d body=%s, want 200",
					issue.key, issue.what, move.status, issue.decisions, response.Code, response.Body.String())
			}
			if issue.ask == "" {
				continue
			}
			if state := testserver.ReadBlockAsk(t, handler, issue.ask).State; state != move.askState {
				t.Errorf("after the move of %s to %s the ask of block q1 reads %q, want %s", issue.key, move.status, state, move.askState)
			}
		}
		if after := apitest.LatestVersion(t, database, issue.decisions).Number; after != issue.version {
			t.Errorf("the close and reopen of %s (%s) wrote version %d of its retired decisions document %s, past its version %d",
				issue.key, issue.what, after, issue.decisions, issue.version)
		}
	}
	const line = "dispatch: refuse a write into a retired document"
	if logged := apitest.LoggedSince(logs, mark, line); logged != "" {
		t.Errorf("the closes and reopens logged %q:\n%s\nwant no such line: no writer of an issue's documents writes into its retired decisions document", line, logged)
	}
}

func TestAnAnswerToAnAskWhoseRowNamesARetiredDecisionsDocumentIsTakenAndWritesItNothing(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	decisions := apitest.SeedDecisionsDocument(t, database, documents, issue.Key, "# Decisions\n\n"+
		":::ask{#d1 urgency=\"low\" multiple=\"false\"}\nShould the census print the corpus size?\n\n- Yes: Print it.\n- No: Leave it out.\n:::\n\n"+
		":::ask{#d2 urgency=\"low\" multiple=\"false\"}\nShould the census print the run's date?\n\n- Yes: Print it.\n- No: Leave it out.\n:::\n")
	apitest.SettleIssue(t, documents, issue.Key)
	answers := []struct {
		block, method, route, askID string
		body                        map[string]any
	}{
		{block: "d1", method: http.MethodPost, route: "/api/v1/asks/{id}/answer",
			body: map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}},
		{block: "d2", method: http.MethodPut, route: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}},
	}
	for index := range answers {
		answer := &answers[index]
		answer.askID = apitest.BlockAskID(t, handler, issue.Key, answer.block)
		var named string
		if err := database.Pool.QueryRow(context.Background(), `select coalesce(block_artifact_id::text, '') from asks where id = $1`, answer.askID).Scan(&named); err != nil || named != decisions {
			t.Fatalf("the ask of block %s names block document %q (%v), want the decisions document %s", answer.block, named, err, decisions)
		}
	}
	apitest.RetireTestDocument(t, database, decisions)
	before := apitest.ReadDocumentWrites(t, database, decisions)

	for _, answer := range answers {
		path := strings.Replace(answer.route, "{id}", answer.askID, 1)
		response := apitest.DispatchRequest(t, handler, answer.method, path, answer.body, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("%s %s, the ask's block %s in the retired decisions document %s: status=%d body=%s, want 200: KeepAskBlockInStep writes nothing into a retired document",
				answer.method, path, answer.block, decisions, response.Code, response.Body.String())
			continue
		}
		if ask := testserver.ReadBlockAsk(t, handler, answer.askID); ask.State != "answered" {
			t.Errorf("after %s %s the ask reads %s, want answered", answer.method, path, ask.State)
		}
		apitest.Unwritten(t, database, decisions, answer.method+" "+path, before)
	}
	apitest.SettleIssue(t, documents, issue.Key)
	apitest.Unwritten(t, database, decisions, "the settlement after the answer", before)
}

func TestACommentsMarkOnARetiredDecisionsDocumentIsRefusedAsDecisionsAreNodes(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	decisions := apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
	apitest.RetireTestDocument(t, database, decisions)

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Use gRPC.", "anchor": map[string]string{"artifact": "decisions-md", "quote": "HTTP it is"},
	}, "alice")
	body := response.Body.String()
	if response.Code != http.StatusConflict || apitest.ResponseCode(t, response) != apicode.DecisionsAreNodes.V1Name() {
		t.Fatalf("a comment's mark on the retired decisions document %s: status=%d body=%s, want 409 %s",
			decisions, response.Code, body, apicode.DecisionsAreNodes.V1Name())
	}
	if versions := apitest.LatestVersion(t, database, decisions); versions.Number != 1 {
		t.Fatalf("the retired decisions document reads version %d after the refused mark, want 1", versions.Number)
	}
}

func TestAnAskStateWriteSkipsADocumentRetiredAfterItsListWasRead(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	apitest.SettleIssue(t, documents, issue.Key)
	apitest.RequireTaken(t, "write into notes.md", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Not settled yet.\n"}},
	}), http.StatusOK)
	before := apitest.LatestVersion(t, database, notes.ID).Number
	alice := model.Actor{Kind: "user", ID: "alice"}

	ctx := context.Background()
	retirement, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer retirement.Rollback(ctx)
	if _, err := docs.RetireDocument(ctx, retirement, notes.ID, alice, "The test retires it."); err != nil {
		t.Fatalf("retire %s: %v", notes.ID, err)
	}
	written := make(chan error, 1)
	go func() {
		written <- func() error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := documents.Join(ctx, tx)
			defer ledger.Discard()
			if err := documents.WriteIssueAskStates(joined, issue.Key, nil, alice, &docs.LateStates{}, docs.CopiesNow); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}()
	}()
	apitest.WaitForDatabaseLocks(t, retirement, 1)
	if err := retirement.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	if err := testwait.Receive(t, "the ask-state write to answer once the retirement committed", written); err != nil {
		t.Fatalf("the ask-state write whose list read notes.md before its retirement committed answered %v, want no error: WriteIssueAskStates reads the retirement under the owner's lock and skips the retired document", err)
	}
	if after := apitest.LatestVersion(t, database, notes.ID).Number; after != before {
		t.Fatalf("the ask-state write gave the retired notes.md version %d, past its version %d", after, before)
	}
}

func TestSettlingAnIssuesDocumentsSettlesARetiredOneWithNoErrorAndNoVersion(t *testing.T) {
	t.Parallel()
	handler, database, documentService := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A retired document owing a settlement", "Context\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Context\n")
	apitest.SettleIssue(t, documentService, issue.Key)
	before := apitest.LatestVersion(t, database, notes.ID).Number

	peer := apitest.ConnectBrowserPeer(t, documentService, notes.ID)
	stored := apitest.StoredUpdateCount(t, database, notes.ID)
	peer.Edit(t, apitest.ReplaceFirstParagraph("Context", "Context, typed before the retirement"))
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, database, notes.ID, stored+1)
	apitest.RetireTestDocument(t, database, notes.ID)

	if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the documents of %s, notes.md retired and owing a settlement: %v, want no error", issue.Key, err)
	}
	testserver.AwaitSettled(t, database, notes.ID)
	if after := apitest.LatestVersion(t, database, notes.ID).Number; after != before {
		t.Fatalf("the settlement of the retired notes.md wrote version %d, past its version %d", after, before)
	}
}
