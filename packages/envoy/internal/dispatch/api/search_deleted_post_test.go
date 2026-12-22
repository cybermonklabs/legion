package api

import (
	"net/http"
	"testing"
)

// A search of the present leaves out a comment or a message its delete has marked, at the read
// of search_items (searchBM25OwnerFilter), so no keyword search answers or counts the post once
// the delete commits, though the search items worker has not rewritten the post's row from the
// cleared body: the server is one whose process runs that worker (searchItemsWorkerRuns), as
// production's is, so a search drains nothing before it reads, and nothing here runs the worker
// between the deletes and the searches, where search_items_queue still holds each delete's own
// row. Each search, of the posts' word and of conditions alone (whose list is each kind's newest
// items), by keywords alone and by keywords and meaning, finds and counts both posts before the
// deletes, so their absence after is the deletes'. The worker's rewrite of the rows from the
// cleared bodies then leaves the word unmatched, and the empty vector it writes still meets the
// conditions alone, which the read leaves out the posts of as well.
func TestADeletedPostLeavesTheKeywordSearchBeforeTheSearchItemsWorkerRuns(t *testing.T) {
	t.Parallel()
	const word = "zarquondel"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder, searchItemsWorkerRuns: true})
	ctx := t.Context()
	issue := createInteractionIssue(t, handler, "RDELS", "Instrument survey", "")
	// Both posts are comments: the message route writes the comment with the message's id.
	posts := map[string]string{
		"comment": searchComment(t, handler, issue.Key, "alice", "A remark about the "+word+", to withdraw."),
		"message": searchIssueMessage(t, handler, issue.Key, "alice", "A message about the "+word+", to withdraw."),
	}
	// What the worker would have written by the time a person deletes a post they wrote.
	drainSearchItems(t, ctx, database)
	queries := []string{
		"q=" + word + "&keywords_only=true", "q=" + word,
		"q=the+-ferryboat&keywords_only=true", "q=the+-ferryboat",
	}
	before := map[string]int{}
	for _, query := range queries {
		page := searchResponse(t, handler, query)
		for what, id := range posts {
			if searchResultOf(page, "comment", id) == nil {
				t.Fatalf("before the deletes %s answered %+v; want the %s %s, so the searches after them decide something",
					query, page.Results, what, id)
			}
		}
		if page.Total < len(posts) {
			t.Fatalf("before the deletes %s counted %d; want both posts among them", query, page.Total)
		}
		before[query] = page.Total
	}

	deleteThreadComment(t, handler, posts["comment"], "alice")
	deleteIssueMessage(t, handler, posts["message"], "alice")
	for what, id := range posts {
		var queued int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue where kind = 'comment' and item_id = $1`,
			id).Scan(&queued); err != nil {
			t.Fatalf("count the queue rows of the %s %s: %v", what, id, err)
		}
		if queued == 0 {
			t.Fatalf("search_items_queue holds no row of the deleted %s %s; want its delete's own, so that no worker ran before the searches", what, id)
		}
	}
	requireNoDeletedPost(t, handler, "before the search items worker ran", queries, posts, before)

	drainSearchItems(t, ctx, database)
	requireNoDeletedPost(t, handler, "after the search items worker rewrote their rows", queries, posts, before)
}

// requireNoDeletedPost fails t where a search of queries answers one of posts, kind to id, all of
// them deleted, or counts other than the total it counted before the deletes less the posts.
func requireNoDeletedPost(t *testing.T, handler http.Handler, when string, queries []string, posts map[string]string, before map[string]int) {
	t.Helper()
	for _, query := range queries {
		page := searchResponse(t, handler, query)
		for what, id := range posts {
			if hit := searchResultOf(page, "comment", id); hit != nil {
				t.Errorf("%s, %s answered the deleted %s %s (deleted_at %v); want no hit of it", when, query, what, id, hit.DeletedAt)
			}
		}
		if want := before[query] - len(posts); page.Total != want {
			t.Errorf("%s, %s counted %d; want %d, the %d it counted before the deletes less the deleted posts",
				when, query, page.Total, want, before[query])
		}
	}
}
