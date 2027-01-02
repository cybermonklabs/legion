//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func newCommandDocument(t *testing.T) testserver.CommandDocumentFixture {
	t.Helper()
	return testserver.SeedCommandDocument(t, newHeaderCommandWitness(t))
}

func TestACommandBarSuggestionLeavesTheDocumentUntilAccept(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.Document(t)
	f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	f.RequireDocument(t, "after the approved row, before Accept", before)
	f.RequireSuggestions(t, 1, 1)
	f.Accept(t, f.RequireOpenRevision(t))
	f.RequireDocument(t, "after Accept (map, gate, then untouched tide notice)", testserver.CommandDocumentState{Markdown: testserver.CommandDocumentAfter, Version: 2, VersionCount: 2})
	f.RequireSuggestions(t, 1, 0)
}

func TestACommandBarSuggestionsUndoRejectsItsSuggestionAlone(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.Document(t)
	unrelated := f.PostSuggestion(t, "Keep the tide notice here.", "Keep the tide notice at the end.")
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 1)
	f.RequireDocument(t, "after the approved suggestion, before Undo", before)
	f.RequireSuggestions(t, 2, 2)
	id := f.RequireOpenRevision(t)
	if made := f.ReadSuggestion(t, id); made.Author.ID != apitest.CommandWitnessAlice ||
		made.Author.Act == nil || made.Author.Act.Agent != model.ActAgentCommandBar || made.Author.Act.Run != plan.Run {
		t.Fatalf("the suggestion did not record person %q and command run %q: author=%q act=%+v",
			apitest.CommandWitnessAlice, plan.Run, made.Author.ID, made.Author.Act)
	}
	changed := apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."}},
	}, "")
	apitest.RequireCommandStatus(t, "write a later version through the ordinary edit route", changed, http.StatusOK)
	later := testserver.CommandDocumentState{Markdown: strings.Replace(testserver.CommandDocumentBefore, "Harbour access.", "Harbour access notice.", 1), Version: 2, VersionCount: 2}
	f.RequireDocument(t, "after a later edit, before Undo", later)
	f.RequireRunOffersUndo(t, apitest.CommandBarRuns+"/"+plan.Run)
	res := apitest.ReverseCommand(f.Alice, apitest.CommandBarRuns+"/"+plan.Run)
	apitest.RequireCommandStatus(t, "Undo the run with an open suggestion", res, http.StatusOK)
	undo := apitest.DecodeBody[goingplan.Undo](t, res)
	if undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 || len(undo.Lines[0].Fields) == 0 {
		t.Fatalf("Undo did not account for the run's suggestion row: %s", res.Body)
	}
	fields := undo.Lines[0].Fields
	own := slices.IndexFunc(fields, func(field goingplan.UndoField) bool { return !field.OK })
	if own == -1 {
		own = len(fields)
	}
	if own == 0 || !goingplan.BesideReceipt(fields, own) {
		t.Fatalf("Undo did not take back the run's suggestion: %s", res.Body)
	}
	f.RequireDocument(t, "after Undo (later text and version survive)", later)
	f.RequireSuggestions(t, 2, 1)
	if made := f.ReadSuggestion(t, id); made.DeletedAt != nil || made.Suggestion == nil || made.Suggestion.Accepted == nil ||
		*made.Suggestion.Accepted || !made.Resolved || made.ResolvedBy == nil || made.ResolvedBy.ID != apitest.CommandWitnessAlice {
		t.Fatalf("Undo left the run's suggestion %+v, want it on record, rejected by %s", made, apitest.CommandWitnessAlice)
	}
	if other := f.ReadSuggestion(t, unrelated); other.Suggestion == nil || other.Suggestion.Accepted != nil || other.Resolved || other.DeletedAt != nil {
		t.Fatalf("Undo changed a suggestion the run did not make: %+v", other)
	}
}

func TestKeyedReversalChecksTheArtifactOfItsHeldSuggestion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	path := apitest.CommandBarRuns + "/" + plan.Run + "/reversal"
	send := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path, nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		res := httptest.NewRecorder()
		f.Alice.ServeHTTP(res, req)
		return res
	}
	const key = "reverse-visible-suggestion"
	first := send(key)
	apitest.RequireCommandStatus(t, "Undo with the document still live", first, http.StatusOK)
	undo := apitest.DecodeBody[goingplan.Undo](t, first)
	if undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 ||
		!slices.ContainsFunc(undo.Lines[0].Fields, func(field goingplan.UndoField) bool { return field.Field == "suggestion" && field.OK }) {
		t.Fatalf("Undo did not return a successful suggestion reversal: %s", first.Body)
	}
	visibleReplay := send(key)
	apitest.RequireCommandStatus(t, "replay while the document is live", visibleReplay, http.StatusOK)
	if !apitest.Replayed(visibleReplay) || visibleReplay.Body.String() != first.Body.String() {
		t.Fatalf("same-key Undo did not replay the visible receipt: %s", visibleReplay.Body)
	}

	apitest.RetireTestDocument(t, f.Db, f.Artifact)
	apitest.RequireCommandStatus(t, "the containing issue is still visible",
		apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v2/issues/"+f.Issue, nil, ""), http.StatusOK)
	hiddenReplay := send(key)
	apitest.RequireCommandStatus(t, "do not replay a receipt for a retired document", hiddenReplay, http.StatusNotFound)
	if apitest.Replayed(hiddenReplay) {
		t.Fatalf("the refusal was marked as a successful replay: %s", hiddenReplay.Body)
	}
	fresh := send("reverse-retired-suggestion")
	apitest.RequireCommandStatus(t, "omit a retired document from a fresh Undo receipt", fresh, http.StatusOK)
	if undo := apitest.DecodeBody[goingplan.Undo](t, fresh); undo.Run != plan.Run || len(undo.Lines) != 0 {
		t.Fatalf("fresh Undo returned an effect for the retired document: %s", fresh.Body)
	}
}

func TestTheUndoOfACommandBarSuggestionSomebodyDecidedKeepsItAndNamesWho(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words string
		decide      func(t *testing.T, f testserver.CommandDocumentFixture, id string)
		by          string
		document    func(before testserver.CommandDocumentState) testserver.CommandDocumentState
	}{
		{"accepted", "kept; the suggestion was accepted since",
			func(t *testing.T, f testserver.CommandDocumentFixture, id string) { f.Accept(t, id) }, apitest.CommandWitnessAlice,
			func(testserver.CommandDocumentState) testserver.CommandDocumentState {
				return testserver.CommandDocumentState{Markdown: testserver.CommandDocumentAfter, Version: 2, VersionCount: 2}
			}},
		{"rejected", "kept; the suggestion was rejected since",
			func(t *testing.T, f testserver.CommandDocumentFixture, id string) {
				res := apitest.DispatchRequest(t, f.Bob, http.MethodPut, "/api/v2/comments/"+id+"/state", map[string]string{"state": "rejected"}, "")
				apitest.RequireCommandStatus(t, "Bob rejects the run's suggestion", res, http.StatusOK)
			}, apitest.CommandWitnessBob,
			func(before testserver.CommandDocumentState) testserver.CommandDocumentState { return before }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCommandDocument(t)
			before := f.Document(t)
			plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
			id := f.RequireOpenRevision(t)
			tc.decide(t, f, id)
			decided := f.ReadSuggestion(t, id)
			res := apitest.ReverseCommand(f.Alice, apitest.CommandBarRuns+"/"+plan.Run)
			apitest.RequireCommandStatus(t, "Undo the run whose suggestion was "+tc.name, res, http.StatusOK)
			undo := apitest.DecodeBody[goingplan.Undo](t, res)
			if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) == 0 {
				t.Fatalf("Undo did not account for the run's suggestion row: %s", res.Body)
			}
			want := goingplan.UndoWriter{Kind: "user", ID: tc.by}
			for _, field := range undo.Lines[0].Fields {
				if field.OK || field.Message != tc.words || field.By == nil || *field.By != want {
					t.Fatalf("the Undo of a suggestion %s since answered %s, want each field kept with %q by %+v", tc.name, res.Body, tc.words, want)
				}
			}
			f.RequireDocument(t, "after the Undo of a suggestion "+tc.name+" since", tc.document(before))
			f.RequireSuggestions(t, 1, 0)
			if after := f.ReadSuggestion(t, id); after.DeletedAt != nil || after.Suggestion == nil || after.Suggestion.Accepted == nil ||
				*after.Suggestion.Accepted != *decided.Suggestion.Accepted || !after.Resolved {
				t.Fatalf("the Undo changed a suggestion %s since: %+v, want %+v", tc.name, after, decided)
			}
		})
	}
}

func TestACommandBarBlockEditIsUndoneByTheEditItsRouteDeclares(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	note := f.Suggestion("Harbour access.", "")
	delete(note, "suggestion")
	anchored := []struct{ id, quote, block string }{
		{f.PostComment(t, note), "Harbour access.", f.Blocks[0].ID},
		{f.PostSuggestion(t, "Keep the tide notice here.", "Keep the tide notice by the gate."), "Keep the tide notice here.", f.Blocks[3].ID},
	}
	requireAnchored := func(stage string) {
		t.Helper()
		for _, held := range anchored {
			if got := f.ReadSuggestion(t, held.id).Anchor; got == nil || got.Orphaned || got.Quote != held.quote || got.BlockID == nil || *got.BlockID != held.block {
				t.Fatalf("%s: comment %s stands on %+v, want its words %q in block %s", stage, held.id, got, held.quote, held.block)
			}
		}
	}
	requireAnchored("before the plan")
	before := f.Document(t)
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.EditChange(t), 1)
	f.RequireDocument(t, "after the approved block edit", testserver.CommandDocumentState{Markdown: testserver.CommandDocumentAfter, Version: 2, VersionCount: 2})
	sameBlock := func(a, b apitest.DocumentPreconditionBlock) bool { return a.ID == b.ID }
	if after := apitest.ReadDocumentPreconditionBlocks(t, f.Alice, f.Artifact); !slices.EqualFunc(after, f.Blocks, sameBlock) {
		t.Fatalf("the approved block edit left the blocks %+v, want each block kept with its id %+v", after, f.Blocks)
	}
	requireAnchored("after the approved block edit")
	path := apitest.CommandBarRuns + "/" + plan.Run
	f.RequireRunOffersUndo(t, path)
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Undo the block edit", res, http.StatusOK)
	undo := apitest.DecodeBody[goingplan.Undo](t, res)
	if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) == 0 {
		t.Fatalf("Undo did not account for the block edit's row: %s", res.Body)
	}
	for _, field := range undo.Lines[0].Fields {
		if !field.OK {
			t.Fatalf("Undo kept the block edit: %s", res.Body)
		}
	}
	if after := f.Document(t); after.Markdown != before.Markdown {
		t.Fatalf("after Undo the document reads %q, want the text from before the run %q", after.Markdown, before.Markdown)
	}
}

func TestARefusedRowThatQuotesItsDocumentNotesItsProject(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	path, client := f.Propose(t, testserver.CommandDocumentWords, f.SuggestChange(t))
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the document plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	edited := apitest.DispatchRequest(t, f.Alice, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "North gate opens at eight.", "with": "North gate is closed."}},
	}, "")
	apitest.RequireCommandStatus(t, "change the quoted text before the worker starts", edited, http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	apitest.SeedExec(t, f.Db, "the run has noted nothing yet", `update going_runs set copied_project_keys = '{}' where id = $1`, run.ID)
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err != nil || answer.Status != http.StatusNotFound || !strings.Contains(string(answer.Body), apicode.TargetNotFound.Name()) {
		t.Fatalf("the row whose quote is gone answered %d %s, %v; want the route's 404 %s", answer.Status, answer.Body, err, apicode.TargetNotFound.Name())
	}
	if !strings.Contains(string(answer.Body), "North gate is closed.") || strings.Contains(string(answer.Body), f.Issue) {
		t.Fatalf("the refusal is %s, want it to quote the document and not to name its issue", answer.Body)
	}
	if got := f.ReadPlan(t, path).Rows[0]; got.State != "failed" {
		t.Errorf("the refused row reads %s (%q), want failed", got.State, got.Reason)
	}
	f.RequireSuggestions(t, 0, 0)
	if noted := apitest.CountRows(t, f.Db, `select count(*) from going_runs where id = $1 and $2 = any(copied_project_keys)`, run.ID, apitest.CommandWitnessProject); noted != 1 {
		t.Error("the run does not note the project of the document that the refusal quotes")
	}
}

func TestACommandBarBlockEditRowShowsTheTextOfEachBlockBeforeIt(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	path, _ := f.Propose(t, testserver.CommandDocumentWords, f.EditChange(t))
	plan := f.ReadPlan(t, path)
	type blockText struct{ Block, Markdown string }
	was := func(row goingplan.Row) []blockText {
		var members map[string]json.RawMessage
		var shown struct{ Edits []blockText }
		if json.Unmarshal(row.Was, &members) != nil || len(members) != 1 || json.Unmarshal(row.Was, &shown) != nil {
			return nil
		}
		return shown.Edits
	}
	want := []blockText{{f.Blocks[1].ID, "North gate opens at eight."}, {f.Blocks[2].ID, "See the old ferry map."}}
	if len(plan.Rows) != 1 || !slices.Equal(was(plan.Rows[0]), want) || string(plan.Rows[0].Before) != "null" {
		t.Fatalf("the block edit's row shows was %s and before %s, want before null and was only the edits, each block's text before the edit in the order of the edits: %+v",
			plan.Rows[0].Was, plan.Rows[0].Before, want)
	}
	apitest.RequireCommandStatus(t, "approve the block edit", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	if approved := f.ReadPlan(t, path); approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].State != "approved" ||
		!slices.Equal(was(approved.Rows[0]), want) {
		t.Fatalf("the approval of an unchanged document left the plan %s with its row %s showing was %s; want it approved, still showing %+v",
			approved.State, approved.Rows[0].State, approved.Rows[0].Was, want)
	}
}

func TestACommandBarBlockEditOfADocumentThatChangedSinceItsPlanChangesNothingAndSaysToAskAgain(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	path, client := f.Propose(t, testserver.CommandDocumentWords, f.EditChange(t))
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the block edit", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	elsewhere := apitest.DispatchRequest(t, f.Alice, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/block-edits", map[string]any{
		"version": 1, "edits": []map[string]string{{"block": f.Blocks[3].ID, "markdown": "Keep the tide notice by the gate."}}}, "")
	apitest.RequireCommandStatus(t, "edit the document outside the bar", elsewhere, http.StatusOK)
	moved := f.Document(t)
	if moved.Version == 1 {
		t.Fatalf("control: the edit outside the bar left the document at version 1: %+v", moved)
	}
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	f.RequireDocument(t, "after the bar sent the edit it planned on version 1", moved)
	if got := f.ReadPlan(t, path).Rows[0]; got.State != "failed" || got.Reason != going.GoingDocumentMovedWordsForTest {
		t.Fatalf("the edit planned before the document changed left its row %s saying %q (the call answered %d %s, %v), want failed saying %q",
			got.State, got.Reason, answer.Status, answer.Body, err, going.GoingDocumentMovedWordsForTest)
	}
}

func TestCommandBarWritesANewDocumentOfAProjectThatUndoKeeps(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	const name, content = "harbour-runbook.md", "# Harbour runbook\n\nCheck the tide before the ferry leaves.\n"
	text := func() (int, string) {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v1/projects/"+apitest.CommandWitnessProject+"/artifacts/"+name+"/text", nil, "")
		return res.Code, res.Body.String()
	}
	path, client := w.Propose(t, "Add the harbour runbook to the project",
		apitest.CommandCall(t, http.MethodPost, "/api/v2/projects/"+apitest.CommandWitnessProject+"/artifacts", map[string]any{
			"name": name, "content": content,
		}))
	plan := w.ReadPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "call" || !strings.HasPrefix(plan.Rows[0].Says, "Upload a document to") {
		t.Fatalf("the plan holds %+v, want one call row that uploads a document", plan.Rows)
	}
	if plan.Rows[0].Undoable {
		t.Fatalf("the new document's row says Undo removes it, and its route declares no Undo: %+v", plan.Rows[0])
	}
	if code, _ := text(); code != http.StatusNotFound {
		t.Fatalf("before the approval the project's %s answers %d, want 404", name, code)
	}
	apitest.RequireCommandStatus(t, "approve the new document", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	if code, body := text(); code != http.StatusOK || !strings.Contains(body, "Check the tide before the ferry leaves.") {
		t.Fatalf("after the approval the project's %s answers %d %q, want 200 with the runbook's text", name, code, body)
	}
	undo := w.Undo(t, path, http.StatusOK)
	if len(undo.Lines) != 1 || undo.Lines[0].Row != 0 || len(undo.Lines[0].Fields) == 0 {
		t.Fatalf("Undo answered %+v, want the new document's row listed", undo)
	}
	for _, field := range undo.Lines[0].Fields {
		if field.OK || field.Message != going.GoingMadeNotUndoneWordsForTest {
			t.Fatalf("Undo lists %+v for the new document, want it kept with the words %q", field, going.GoingMadeNotUndoneWordsForTest)
		}
	}
	if code, body := text(); code != http.StatusOK || !strings.Contains(body, "Check the tide before the ferry leaves.") {
		t.Fatalf("after Undo the project's %s answers %d %q, want the document still there", name, code, body)
	}
}
