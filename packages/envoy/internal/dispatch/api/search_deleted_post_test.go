package api

import (
	"net/http"
	"testing"
)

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
