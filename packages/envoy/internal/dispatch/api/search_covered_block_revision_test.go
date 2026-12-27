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

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCoveredBlockPickJudgesEachBlockByItsRevision holds the pick of a comment hit's covered
// block (searchPageAndTailReading, and its Go fallback pickCoveredCommentBlocks) to each block's
// text as the post holds it now, for a moved post the moved posts' arm finds, at the present and
// at a cut. The base writes the post's three blocks (R0, whose texts the moved posts' tick records),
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
	rig := newMovedMeaningRig(t, testServerOptions{}, "PICK")
	post := baseIssueMessage(t, rig.database, rig.issue, "alice", "Alpha lynx notes.\n\nBravo notes.\n\nCharlie notes.")
	windowOwedOwners(t, rig.deps)
	documents, ok := documentServiceOf(rig.deps.Docs)
	if !ok {
		t.Fatal("the test server holds no document service to run the moved posts' tick with")
	}
	if _, err := documents.ReconcileMovedPosts(ctx); err != nil {
		t.Fatalf("the moved posts' tick: %v", err)
	}
	embedMovedPostAs(t, rig.database, post, embed.BedrockModel, rig.project, relatedWordsVector("lynx"))
	first, second, third := "", "", ""
	readBlocks := func(when string) (recorded map[string]bool) {
		t.Helper()
		rows, err := rig.database.Pool.Query(ctx, `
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

	edit, err := rig.database.Pool.Begin(ctx)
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
	asOfWrite(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+post,
		map[string]any{"body": "Alpha notes.\n\nBravo lynx notes.\n\nCharlie notes again."}, "alice")

	recorded := readBlocks("after R1, queued, and R2")
	if recorded[first] || recorded[second] || !recorded[third] {
		t.Fatalf("after R1 and R2 the blocks of %s record their texts at their own revisions %v, want only the third's", post, recorded)
	}
	var covers []string
	if err := rig.database.Pool.QueryRow(ctx, `select covers from moved_comment_vectors where comment_id = $1::uuid`, post).Scan(&covers); err != nil {
		t.Fatalf("read the covers of %s's copy: %v", post, err)
	}
	if len(covers) != 3 || covers[0] != first || covers[1] != second {
		t.Fatalf("the copy of %s's window covers %v, want its three blocks with %s after %s", post, covers, second, first)
	}

	cut := rig.cutAfter(t)
	for _, at := range []*asof.Cut{nil, &cut} {
		when := "at the present"
		if at != nil {
			when = "at " + at.String()
		}
		answer := movedArmSearch(t, rig.handler, "lynx", "alice", rig.project, at)
		requireFoundByMeaning(t, when, answer, post)
		if hit := found(answer, post); hit != nil && hit.BlockID != nil && *hit.BlockID != second {
			t.Errorf("%s: the hit of %s names block %s, want %s, whose text at R2 holds the query's word", when, post, *hit.BlockID, second)
		}
	}
}

func TestABlockPastTheVectorBoundFailsNoSearch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newMovedMeaningRig(t, testServerOptions{}, "BOUND")
	words := make([]string, 110_000)
	for at := range words {
		words[at] = fmt.Sprintf("w%06d", at)
	}
	long := strings.Join(words, " ")
	var refused *pgconn.PgError
	if _, err := rig.database.Pool.Exec(ctx, `select to_tsvector('english', $1::text)`, long); !errors.As(err, &refused) || refused.Code != "54000" {
		t.Fatalf("the vector of the long block is taken (%v), want PostgreSQL to refuse it as too long", err)
	}
	post := baseIssueMessage(t, rig.database, rig.issue, "alice", "Alpha lynx notes.\n\n"+long)
	windowOwedOwners(t, rig.deps)
	embedMovedPostAs(t, rig.database, post, embed.BedrockModel, rig.project, relatedWordsVector("lynx"))
	var blocks []string
	if err := rig.database.Pool.QueryRow(ctx, `
		select array_agg(b.block_id order by b.position) from comment_blocks b
		 where b.comment_id = $1::uuid and b.position is not null
		   and not exists (select from comment_block_texts x where x.comment_id = b.comment_id and x.block_id = b.block_id)
	`, post).Scan(&blocks); err != nil || len(blocks) != 2 {
		t.Fatalf("the blocks of %s with no recorded text are %v (%v), want both", post, blocks, err)
	}
	seedExec(t, rig.database, "windows that cover both blocks", `
		update moved_comment_vectors set covers = $2::text[] where comment_id = $1::uuid
	`, post, blocks)

	answer := movedArmSearch(t, rig.handler, "lynx", "alice", rig.project, nil)
	requireFoundByMeaning(t, "one covered block past the bound", answer, post)
	if hit := found(answer, post); hit != nil && hit.BlockID != nil && *hit.BlockID != blocks[0] {
		t.Errorf("the hit names block %s, want %s, which holds the query's word", *hit.BlockID, blocks[0])
	}
}
