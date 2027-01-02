//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestASearchHitReadsOneRevisionOfItsCoveredBlock holds the text of a hit's covered block to one row of its comment's
// or its ask's block texts, however many revisions the block has. The page computes the item's key before the read that
// takes the newest revision, so the read finds that revision by the index and stops; a key joined inside the ordered
// read makes PostgreSQL read and sort every revision of the block.
func TestASearchHitReadsOneRevisionOfItsCoveredBlock(t *testing.T) {
	t.Parallel()
	const word, revisions = "zqrevisions", 40
	ctx := context.Background()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{word: apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	issue := apitest.CreateInteractionIssue(t, handler, "RVSN", "A revised subject", "Body text.")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A remark about the " + word + "."}, "alice")
	ask := apitest.CreateSearchAsk(t, handler, issue.Key, "A question about the "+word+"?")
	testserver.WindowOwedOwners(t, deps)
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment.ID, apitest.AngledVector(0.9, 3))
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.9, 5))
	apitest.ProcessAllPending(t, database, embedder)

	tables := map[string]string{"comment_block_texts": comment.ID, "ask_block_texts": ask}
	keys := map[string]string{"comment_block_texts": "comment_id", "ask_block_texts": "ask_id"}
	for table, id := range tables {
		key := keys[table]
		tag, err := database.Pool.Exec(ctx, `insert into `+table+` (`+key+`, block_id, revision, text, project_key)
			select `+key+`, block_id, revision + $2 * g, text, project_key
			  from `+table+`, generate_series(1, $2 - 1) g
			 where `+key+` = $1::uuid`, id, revisions)
		if err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("give each block of %s %s %d revisions: %v, %d rows", table, id, revisions, err, tag.RowsAffected())
		}
	}

	sent := &storetest.SentStatements{}
	counted, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: storetest.SentStore(t, database, sent), Identity: apitest.HeaderIdentity(database),
		SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder},
	})
	page := apitest.SearchResponse(t, counted, "q="+word)
	found := map[string]bool{}
	for _, hit := range page.Results {
		found[hit.Kind] = true
	}
	if !found["comment"] || !found["ask"] {
		t.Fatalf("the page holds kinds %v, want the comment and the ask", found)
	}

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()
	pg := conn.Conn().PgConn()
	read := map[string]float64{}
	for _, statement := range sent.Statements() {
		if statement.Failed || !strings.Contains(statement.SQL, "covered.block_id") || !strings.Contains(statement.SQL, "comment_block_texts") {
			continue
		}
		if _, err := pg.Exec(ctx, `begin; set local enable_seqscan = off; set local enable_sort = off; set local enable_bitmapscan = off`).ReadAll(); err != nil {
			t.Fatalf("begin the plan: %v", err)
		}
		plan, err := statement.Analyze(ctx, pg)
		if _, rollback := pg.Exec(ctx, `rollback`).ReadAll(); rollback != nil {
			t.Fatalf("roll back the plan: %v", rollback)
		}
		if err != nil {
			t.Fatalf("analyze the page: %v\n%s", err, statement.SQL)
		}
		for _, node := range explaintest.Nodes(t, json.RawMessage(plan)) {
			if _, watched := tables[node.Relation]; !watched || node.Loops == 0 {
				continue
			}
			read[node.Relation] += node.Loops
			if node.Rows > 1 {
				t.Errorf("the page reads %v rows of %s in each of %v loops, want the newest revision alone:\n%s",
					node.Rows, node.Relation, node.Loops, explaintest.Outline(t, json.RawMessage(plan)))
			}
		}
	}
	for table := range tables {
		if read[table] == 0 {
			t.Errorf("no statement of the page read %s, so the test proves nothing about it", table)
		}
	}
}
