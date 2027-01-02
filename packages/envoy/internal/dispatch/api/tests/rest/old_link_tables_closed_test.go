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

// oldLinkPlaces counts what stands in each old place of a link: the seven tables, and the facts that repeat a link.
const oldLinkPlaces = `
	select concat_ws(', ',
		'refs ' || nullif((select count(*) from refs), 0),
		'block_refs ' || nullif((select count(*) from block_refs), 0),
		'comment_block_refs ' || nullif((select count(*) from comment_block_refs), 0),
		'ask_block_refs ' || nullif((select count(*) from ask_block_refs), 0),
		'reference_excerpt_owed ' || nullif((select count(*) from reference_excerpt_owed), 0),
		'reference_excerpt_backoff ' || nullif((select count(*) from reference_excerpt_backoff), 0),
		'reference_excerpt_freshness ' || nullif((select count(*) from reference_excerpt_freshness), 0),
		'facts ' || nullif((select count(*) from graph_tuples where to_kind <> 'value'
			and ((from_kind = 'block' and from_id not like 'lens/%'
					and kind in ('mentions', 'attests', 'needs', 'parent', 'serves', 'shaped', 'from_ask'))
				or (from_kind = 'ask' and kind = 'shaped'))), 0))`

func TestNoSaveOfATextWritesAnOldPlaceOfALink(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "OLD", "Old places", apitest.TwoRequirements)
	requirement := "dispatch://" + issue.Key + "/spec#b-r1"
	link := "dispatch://" + issue.Key + "/spec"
	nothing := func(after string) {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(t.Context(), oldLinkPlaces).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != "" {
			t.Errorf("%s, the old places of a link hold: %s", after, held)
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

func TestAnOldPlaceOfALinkRefusesANewValue(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for place, insert := range map[string]string{
		"refs":                        `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', gen_random_uuid()::text, 'issue', 'OLD-1')`,
		"block_refs":                  `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values (gen_random_uuid(), 'b1', 'OLD/a-md#b1', 'issue', 'OLD-1', 1)`,
		"comment_block_refs":          `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values (gen_random_uuid(), 'b1', 'comment/1#b1', 'issue', 'OLD-1')`,
		"ask_block_refs":              `insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id) values (gen_random_uuid(), 'b1', 'ask/1#b1', 'issue', 'OLD-1')`,
		"reference_excerpt_owed":      `insert into reference_excerpt_owed (artifact_id, version) values (gen_random_uuid(), 1)`,
		"reference_excerpt_backoff":   `insert into reference_excerpt_backoff (artifact_id, version, attempts, next_attempt_at) values (gen_random_uuid(), 1, 1, now())`,
		"reference_excerpt_freshness": `insert into reference_excerpt_freshness (artifact_id, version) values (gen_random_uuid(), 1)`,
		"graph_tuples": `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('block', 'OLD/a-md#b1', 'mentions', 'issue', 'OLD-1', now(), '{"kind":"user","id":"alice"}', 0)`,
	} {
		_, err := database.Pool.Exec(t.Context(), insert)
		if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), place) {
			t.Errorf("a new link in %s: %v, want a refusal that names it", place, err)
		}
	}
}
