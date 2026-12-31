//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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

func TestACommandBarSuggestionsUndoTakesOutItsSuggestionAlone(t *testing.T) {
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
		t.Fatalf("Undo did not take out the run's suggestion: %s", res.Body)
	}
	f.RequireDocument(t, "after Undo (later text and version survive)", later)
	f.RequireSuggestions(t, 1, 1)
	var deleted bool
	if err := f.Db.Pool.QueryRow(t.Context(), `select deleted_at is not null from comments where id = $1::uuid`, id).Scan(&deleted); err != nil || !deleted {
		t.Fatalf("Undo left the run's suggestion in place (deleted %t, %v)", deleted, err)
	}
	if other := f.ReadSuggestion(t, unrelated); other.Suggestion == nil || other.Suggestion.Accepted != nil || other.Resolved || other.DeletedAt != nil {
		t.Fatalf("Undo changed a suggestion the run did not make: %+v", other)
	}
}

func TestACommandBarBlockEditIsUndoneByTheEditItsRouteDeclares(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.Document(t)
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.EditChange(t), 0)
	if edited := f.Document(t); edited.Markdown == before.Markdown {
		t.Fatalf("the approved block edit left the document as it was: %q", edited.Markdown)
	}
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
