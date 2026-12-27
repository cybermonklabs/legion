package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCoveredBlockPickJudgesEachBlockByItsRevision holds the pick of a comment hit's covered
// block (searchPageAndTailReading, and its Go fallback pickCoveredCommentBlocks) to each block's
// text as the post holds it now, for a moved post its words find and its own window ranks. The base
// writes the post's three blocks (R0, whose texts the moved posts' tick records),
// then edits it by SQL as its message route does, moving the query's word from the first block to
// the second, an edit whose texts the texts arm has not recorded (R1, queued); then release 1's
// comment route edits the third block, recording its text at once (R2). The window covers all
// three, and the hit names the second block, whose text at R2 holds the word.
//
// Production change that fails it: the pick judging a block by the comment's revision, the latest
// text recorded at or before it, rather than by the block's own changed_revision: the first block
// then reads R0's text, which R1 replaced, and the hit names it.
func TestTheCoveredBlockPickJudgesEachBlockByItsRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"lynx": queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "PICK", "Survey notes", "Body text.")
	post := baseIssueMessage(t, database, issue.Key, "alice", "Alpha lynx notes.\n\nBravo notes.\n\nCharlie notes.")
	documents, ok := documentServiceOf(deps.Docs)
	if !ok {
		t.Fatal("the test server holds no document service to run the moved posts' tick with")
	}
	if _, err := documents.ReconcileMovedPosts(ctx); err != nil {
		t.Fatalf("the moved posts' tick: %v", err)
	}
	first, second, third := "", "", ""
	readBlocks := func(when string) (recorded map[string]bool) {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select b.block_id, x.text is not null from comment_blocks b
			  left join comment_block_texts x on x.comment_id = b.comment_id and x.block_id = b.block_id and x.revision = b.changed_revision
			 where b.comment_id = $1::uuid and b.position is not null order by b.position`, post)
		if err != nil {
			t.Fatalf("%s: read the blocks of %s: %v", when, post, err)
		}
		type block struct {
			id       string
			recorded bool
		}
		blocks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (block, error) {
			var b block
			return b, row.Scan(&b.id, &b.recorded)
		})
		if err != nil || len(blocks) != 3 {
			t.Fatalf("%s: %s holds the blocks %+v (%v), want three", when, post, blocks, err)
		}
		first, second, third = blocks[0].id, blocks[1].id, blocks[2].id
		recorded = map[string]bool{}
		for _, b := range blocks {
			recorded[b.id] = b.recorded
		}
		return recorded
	}
	if recorded := readBlocks("as the base wrote it"); !recorded[first] || !recorded[second] || !recorded[third] {
		t.Fatalf("after the moved posts' tick the texts of %s are recorded %v, want each block's text recorded", post, recorded)
	}

	edit, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = edit.Rollback(context.Background()) }()
	if _, err := edit.Exec(ctx, `insert into post_body_history (message_id, body, edited_by)
		select id, body, '{"kind":"user","id":"alice"}' from messages where id = $1::uuid`, post); err != nil {
		t.Fatalf("keep the body the base's edit replaces: %v", err)
	}
	if _, err := edit.Exec(ctx, `update messages set body = $2, edited_at = now() where id = $1::uuid`,
		post, "Alpha notes.\n\nBravo lynx notes.\n\nCharlie notes."); err != nil {
		t.Fatalf("edit the message as the base does: %v", err)
	}
	if err := storetest.IndexBaseMessage(ctx, edit, post, time.Now(), testOrigins); err != nil {
		t.Fatalf("index the base's edit: %v", err)
	}
	if err := edit.Commit(ctx); err != nil {
		t.Fatalf("commit the base's edit: %v", err)
	}
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+post,
		map[string]any{"body": "Alpha notes.\n\nBravo lynx notes.\n\nCharlie notes again."}, "alice")

	recorded := readBlocks("after R1, queued, and R2")
	if recorded[first] || recorded[second] || !recorded[third] {
		t.Fatalf("after R1 and R2 the blocks of %s record their texts at their own revisions %v, want only the third's", post, recorded)
	}
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+post, angledVector(0.9, 2))
	processAllPending(t, database, embedder)
	var covers []string
	if err := database.Pool.QueryRow(ctx, `
		select covers from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, post).Scan(&covers); err != nil {
		t.Fatalf("read the covers of %s's window: %v", post, err)
	}
	if len(covers) != 3 || covers[0] != first || covers[1] != second {
		t.Fatalf("the window of %s covers %v, want its three blocks with %s after %s", post, covers, second, first)
	}

	hit := searchHit(t, searchResponse(t, handler, "q=lynx"), "comment", post)
	if hit.BlockID == nil || *hit.BlockID != second {
		t.Errorf("the hit of %s names the block %v, want %s, whose text at R2 holds the query's word", post, deref(hit.BlockID), second)
	}
}

func TestABlockPastTheVectorBoundFailsNoSearch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"lynx": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "BOUND", "Survey notes", "Body text.")
	words := make([]string, 110_000)
	for at := range words {
		words[at] = fmt.Sprintf("w%06d", at)
	}
	long := strings.Join(words, " ")
	var refused *pgconn.PgError
	if _, err := database.Pool.Exec(ctx, `select to_tsvector('english', $1::text)`, long); !errors.As(err, &refused) || refused.Code != "54000" {
		t.Fatalf("the vector of the long block is taken (%v), want PostgreSQL to refuse it as too long", err)
	}
	post := baseIssueMessage(t, database, issue.Key, "alice", "Alpha lynx notes.\n\n"+long)
	var blocks []string
	if err := database.Pool.QueryRow(ctx, `
		select array_agg(b.block_id order by b.position) from comment_blocks b
		 where b.comment_id = $1::uuid and b.position is not null
		   and not exists (select from comment_block_texts x where x.comment_id = b.comment_id and x.block_id = b.block_id)
	`, post).Scan(&blocks); err != nil || len(blocks) != 2 {
		t.Fatalf("the blocks of %s with no recorded text are %v (%v), want both", post, blocks, err)
	}
	windowOwedItems(t, database)
	seedExec(t, database, "every window but the first away", `
		delete from embeddings where kind in ('comment_block', 'message_block') and split_part(split_part(id, '#', 1), '/', 2) = $1
		   and id <> 'comment/' || $1 || '#b1'
	`, post)
	seedExec(t, database, "a window that covers both blocks", `
		update embeddings set covers = $2::text[] where kind = 'comment_block' and id = 'comment/' || $1 || '#b1'
	`, post, blocks)
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+post, angledVector(0.9, 2))
	processAllPending(t, database, embedder)

	hit := searchHit(t, searchResponse(t, handler, "q=lynx"), "comment", post)
	if hit.BlockID == nil || *hit.BlockID != blocks[0] {
		t.Errorf("the hit names the block %v, want %s, which holds the query's word", deref(hit.BlockID), blocks[0])
	}
}
