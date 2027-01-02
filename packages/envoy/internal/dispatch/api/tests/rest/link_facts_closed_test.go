//go:build testhooks

package rest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// factsThatRepeatALink counts the facts of graph_tuples that repeat a link of a text.
const factsThatRepeatALink = `
	select count(*) from graph_tuples where to_kind <> 'value'
		and ((from_kind = 'block' and from_id not like 'lens/%'
				and kind in ('mentions', 'attests', 'needs', 'parent', 'serves', 'shaped', 'from_ask'))
			or (from_kind = 'ask' and kind = 'shaped'))`

func TestNoSaveOfATextStatesAFactThatRepeatsALink(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "OLD", "Old places", apitest.TwoRequirements)
	requirement := "dispatch://" + issue.Key + "/spec#b-r1"
	link := "dispatch://" + issue.Key + "/spec"
	nothing := func(after string) {
		t.Helper()
		var held int
		if err := database.Pool.QueryRow(t.Context(), factsThatRepeatALink).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != 0 {
			t.Errorf("%s, %d facts repeat a link of a text", after, held)
		}
	}

	typed := apitest.PlanTaskServing("t1", requirement) + "\n" + apitest.CheckServing("k1", requirement) +
		"\n:::decision{#d1 shaped=\"" + requirement + "\"}\nOne region.\n:::\n"
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "See "+link+" first.\n\nThen nothing.\n\n"+typed)
	nothing("after the first version of a document")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "See nothing.\n\nThen "+link+" last.\n\n"+typed)
	nothing("after a version that moves a link")

	apitest.CreateReferenceAPIAsk(t, handler, issue.Key, "Is "+link+" right?")
	nothing("after a question")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+link+".")
	nothing("after a comment")
	current := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+comment.ID+"/body", nil, "alice")
	edited := apitest.PutCommentBody(t, handler, comment.ID, []string{current.Header().Get("ETag")}, map[string]any{"body": "See " + requirement + "."})
	apitest.WantStatus(t, "edit the comment", edited, http.StatusOK)
	nothing("after an edit of the comment")

	var links int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from text_links`).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if links == 0 {
		t.Error("text_links holds no link, so the saves above show nothing")
	}
	removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.Artifact.ID, nil, "alice")
	if removed.Code >= http.StatusBadRequest {
		t.Fatalf("remove the document: %d %s", removed.Code, removed.Body)
	}
	nothing("after the removal of the document")
}

func TestAFactThatRepeatsALinkIsRefused(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	_, err := database.Pool.Exec(t.Context(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('block', 'OLD/a-md#b1', 'mentions', 'issue', 'OLD-1', now(), '{"kind":"user","id":"alice"}', 0)`)
	if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "graph_tuples") {
		t.Errorf("a new fact that repeats a link: %v, want a refusal that names its table", err)
	}
}
