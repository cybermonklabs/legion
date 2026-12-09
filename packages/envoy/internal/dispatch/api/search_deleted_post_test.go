package api

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A delete of a comment or a message writes the post's search_items row as its cleared body
// leaves it, in the delete's own transaction (clearDeletedPostBody, store.QueueSearchItemWrite),
// so no keyword search finds the post once the delete commits, though the search items worker
// has not run. The server is one whose process runs that worker (searchItemsWorkerRuns), as
// production's is, so a search drains nothing before it reads, and nothing here runs the worker
// between the deletes and the searches: search_items_queue still holds each delete's own row when
// they run. Both searches, by keywords alone and by keywords and meaning, find both posts before
// the deletes, so their absence after is the deletes'. The worker's batch over the deletes' rows
// then changes neither row: the delete wrote the values that batch writes, which its upsert's
// guard leaves as they stand. A delete that wrote no row left the post's row to the worker a tick
// later, and the keyword half answered the deleted post until then: e2e/post-corrections.e2e.ts's
// open palette printed a deleted comment for its whole 15 s wait on CI.
func TestADeletedPostLeavesTheKeywordSearchBeforeTheSearchItemsWorkerRuns(t *testing.T) {
	t.Parallel()
	const word = "zarquondel"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder, searchItemsWorkerRuns: true})
	ctx := t.Context()
	issue := createInteractionIssue(t, handler, "RDELS", "Instrument survey", "")
	posts := map[string]string{
		"comment": searchComment(t, handler, issue.Key, "alice", "A remark about the "+word+", to withdraw."),
		"message": searchIssueMessage(t, handler, issue.Key, "alice", "A message about the "+word+", to withdraw."),
	}
	// What the worker would have written by the time a person deletes a post they wrote.
	drainSearchItems(t, ctx, database)
	queries := []string{"q=" + word + "&keywords_only=true", "q=" + word}
	for _, query := range queries {
		page := searchResponse(t, handler, query)
		for kind, id := range posts {
			if searchResultOf(page, kind, id) == nil {
				t.Fatalf("before the deletes %s answered %+v; want the %s %s, so the searches after them decide something",
					query, page.Results, kind, id)
			}
		}
	}

	deleteThreadComment(t, handler, posts["comment"], "alice")
	deleteIssueMessage(t, handler, posts["message"], "alice")
	for kind, id := range posts {
		var queued int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue where kind = $1 and item_id = $2`,
			kind, id).Scan(&queued); err != nil {
			t.Fatalf("count the queue rows of the %s %s: %v", kind, id, err)
		}
		if queued == 0 {
			t.Fatalf("search_items_queue holds no row of the deleted %s %s; want its delete's own, so that no worker ran before the searches", kind, id)
		}
	}
	for _, query := range queries {
		page := searchResponse(t, handler, query)
		for kind, id := range posts {
			if hit := searchResultOf(page, kind, id); hit != nil {
				t.Errorf("%s answered the deleted %s %s (deleted_at %v) before the search items worker ran; want no hit of it",
					query, kind, id, hit.DeletedAt)
			}
		}
	}

	written := searchItemRowVersions(t, database, posts)
	drainSearchItems(t, ctx, database)
	if drained := searchItemRowVersions(t, database, posts); !maps.Equal(written, drained) {
		t.Errorf("the worker's batch over the deletes' queue rows rewrote their search_items rows (row versions %v, then %v); "+
			"want them as the deletes wrote them, the values the worker writes", written, drained)
	}
}

// searchItemRowVersions is the row version (xmin) of the search_items row of each of posts, kind
// to id, by kind and id. It fails t unless each post has its row, since a version of no row would
// compare equal to another and say nothing.
func searchItemRowVersions(t *testing.T, database *store.Store, posts map[string]string) map[string]string {
	t.Helper()
	versions := map[string]string{}
	for kind, id := range posts {
		var version string
		if err := database.Pool.QueryRow(t.Context(), `select xmin::text from search_items where kind = $1 and id = $2`,
			kind, id).Scan(&version); err != nil {
			t.Fatalf("read the search_items row of the %s %s: %v", kind, id, err)
		}
		versions[kind+"/"+id] = version
	}
	return versions
}
