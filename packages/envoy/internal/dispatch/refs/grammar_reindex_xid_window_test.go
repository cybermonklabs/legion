package refs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

//nolint:paralleltest // it measures an xid window (xidwindowtest's XidTracer.Measure), which needs the process to itself: Measure sets the whole process's GOMAXPROCS and collector for the operation, and reads a sleep that another test's work beside it causes as the code's.
func TestTheGrammarReindexTakesItsTransactionIdOnlyAtItsWritePhase(t *testing.T) {
	tracer := xidwindowtest.NewXidTracer()
	database := &store.Store{Pool: storetest.Traced(t, storetest.Open(t).Pool, tracer, nil)}
	ctx := context.Background()
	commentAt := time.Date(2026, 6, 1, 2, 3, 4, 0, time.UTC)
	const body = "First paragraph cites dispatch://CORE-2.\n\nSecond paragraph."

	fixtures, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixtures: %v", err)
	}
	defer fixtures.Rollback(ctx)
	createReferenceProject(t, fixtures, "CORE")
	createReferenceIssue(t, fixtures, "CORE-1", "CORE")
	for _, cited := range []struct {
		key    string
		number int
		rank   string
	}{{"CORE-2", 2, "V"}, {"CORE-3", 3, "W"}} {
		if _, err := fixtures.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CORE', $2, 'Cited', '{"kind":"user","id":"alice"}', $3)
		`, cited.key, cited.number, cited.rank); err != nil {
			t.Fatalf("create %s: %v", cited.key, err)
		}
	}
	var comment string
	if err := fixtures.QueryRow(ctx, `
		insert into comments (issue_key, author, body, created_at)
		values ('CORE-1', '{"kind":"user","id":"alice"}', $1, $2)
		returning id::text
	`, body, commentAt).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if _, err := fixtures.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at)
		values ('comment', $1, 'issue', 'CORE-3', $2)
	`, comment, commentAt); err != nil {
		t.Fatalf("write the reference the older build indexed: %v", err)
	}
	var enqueuedAt time.Time
	if err := fixtures.QueryRow(ctx, `
		insert into block_grammar_owed (kind, id) values ('comment', $1::uuid) returning enqueued_at
	`, comment).Scan(&enqueuedAt); err != nil {
		t.Fatalf("owe the comment an index with the block grammar: %v", err)
	}
	if err := fixtures.Commit(ctx); err != nil {
		t.Fatalf("commit the fixtures: %v", err)
	}

	var reindexed error
	report := tracer.Measure(t, database.Pool, func() {
		_, reindexed = ReindexOwed(xidwindowtest.MarkXid(ctx), database.Pool, Owed{
			Queue: BlockGrammarOwed, Kind: "comment", ID: comment, EnqueuedAt: enqueuedAt,
		}, testOrigins)
	})
	if reindexed != nil {
		t.Fatalf("the re-index failed: %v", reindexed)
	}
	// The write phase's state lock (queueStateLock) follows writes it queued, and store.WriteBatch.Send
	// sends each lock wait's lift in a part of its own, so the write batch takes one round trip more.
	const lockWaitsAfterWrites = 1
	shape := xidwindowtest.XidWindowOf(xidwindowtest.XidBatchedWindow.Statements+lockWaitsAfterWrites,
		"the write phase's batch, in one more round trip for each lock wait after its writes, and its COMMIT")
	xidwindowtest.AssertXidWindows(t, report, shape)
	if len(report.Windows) != 1 {
		t.Fatalf("windows = %d, unsighted = %d, unjudged = %d; want the re-index's one transaction",
			len(report.Windows), len(report.Unsighted), len(report.Unjudged))
	}
	window := report.Windows[0]
	if len(window.Statements) != shape.Statements {
		t.Fatalf("the re-index held its transaction id for %d statements, want %d (%s): it reads or plans with the transaction id held\n%s",
			len(window.Statements), shape.Statements, shape.Want, window.Detail())
	}
	var batch strings.Builder
	for _, statement := range window.Statements[:len(window.Statements)-1] {
		batch.WriteString(statement.SQL)
	}
	for _, queued := range []string{
		"insert into comment_block_state",
		"delete from refs",
		"insert into refs",
		"delete from block_grammar_owed",
	} {
		if !strings.Contains(batch.String(), queued) {
			t.Errorf("the window's write batch holds no %q, want the pass's whole write phase there\n%s",
				queued, window.Detail())
		}
	}
	t.Logf("%s\n%s", window.Summary(), window.Detail())

	var revision int
	var owedAt *time.Time
	if err := database.Pool.QueryRow(ctx, `
		select revision, owed_at from comment_block_state where comment_id = $1::uuid
	`, comment).Scan(&revision, &owedAt); err != nil {
		t.Fatalf("read the comment's block state: %v", err)
	}
	if revision != 1 || owedAt != nil {
		t.Errorf("the comment's block state = revision %d, owed at %v; want revision 1 and not owed", revision, owedAt)
	}
	links := commentRows(t, database, "comment's block mentions", `
		select block_id || ' ' || to_kind || ' ' || to_id
		from comment_block_refs where comment_id = $1::uuid order by block_id, to_id
	`, comment)
	if want := []string{"b1 issue CORE-2"}; !slices.Equal(links, want) {
		t.Errorf("the comment's block mentions = %v, want %v", links, want)
	}
	held := commentRows(t, database, "comment's references", `
		select to_kind || ' ' || to_id from refs where from_kind = 'comment' and from_id = $1 order by to_id
	`, comment)
	if want := []string{"issue CORE-2"}; !slices.Equal(held, want) {
		t.Errorf("the comment's references = %v, want %v: the edge the older build left is gone", held, want)
	}
	var stillOwed int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from block_grammar_owed where kind = 'comment' and id = $1::uuid
	`, comment).Scan(&stillOwed); err != nil {
		t.Fatalf("read what the comment is owed: %v", err)
	}
	if stillOwed != 0 {
		t.Errorf("the comment is owed %d indexes with the block grammar, want none", stillOwed)
	}
}
