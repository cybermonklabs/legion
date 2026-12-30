//go:build testhooks

package issues_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A stream keeps the actors of its current block alone: each block decodes its rows' actors into a
// cache it empties first, so a stream of a whole project holds one block's actors at a time.
func TestAStreamRetainsOnlyItsCurrentBlocksActors(t *testing.T) {
	t.Parallel()
	trace := &testserver.SpeedTrace{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: trace})
	seedSmallStreamIssues(t, database, "ACTR", 6)
	if _, err := database.Pool.Exec(t.Context(), `
		update issues set created_by = jsonb_build_object('kind', 'user', 'id', key)
		where project_key = 'ACTR'`); err != nil {
		t.Fatal(err)
	}
	_, statement := listingRequest(t, handler, trace, "/api/v1/issues?project=ACTR")
	ctx, read, err := api.ServerOpenIssueListReadForTest(served, testserver.AsRequest(served), func(batch *pgx.Batch) {
		store.QueueExec(batch, "declare the cursor", "declare "+api.IssueStreamCursorForTest+" no scroll cursor for "+statement.Sql, statement.Arguments...)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback(ctx)
	setIssueStreamBlocks(served, 2, 2)
	setIssueStreamRun(served, 4)
	stream := *api.NewIssueStreamForTest(api.IssueStreamFieldsForTest{S: served, Reader: api.NewIssueBlockForTest(false)})
	for block := range 3 {
		items, last, err := api.IssueStreamNextForTest(&stream, ctx, read)
		if err != nil {
			t.Fatal(err)
		}
		if last || len(items) != 2 {
			t.Fatalf("block %d: last=%t items=%d, want 2 of a stream that goes on", block, last, len(items))
		}
		if len(api.IssueBlockActorsForTest(api.IssueStreamReaderForTest(&stream))) != 2 {
			t.Errorf("block %d retains %d actors, want only this block's 2", block, len(api.IssueBlockActorsForTest(api.IssueStreamReaderForTest(&stream))))
		}
		for _, item := range items {
			if item.CreatedBy == nil || item.CreatedBy.ID != item.Key {
				t.Errorf("%s: created_by=%+v, want its own key", item.Key, item.CreatedBy)
			}
		}
	}
	if items, last, err := api.IssueStreamNextForTest(&stream, ctx, read); err != nil || !last || len(items) != 0 {
		t.Fatalf("empty block: last=%t items=%d err=%v", last, len(items), err)
	}
}

func TestAStreamRetainsNoValuesOfTheBlocksItHasRead(t *testing.T) {
	t.Parallel()
	trace := &testserver.SpeedTrace{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: trace})
	seedLongStreamIssues(t, database, "VALUES", api.DefaultIssueStreamBlockSizeForTest+3*core.IssueRunPartForTest)
	_, statement := listingRequest(t, handler, trace, "/api/v1/issues?project=VALUES")
	ctx, read, err := api.ServerOpenIssueListReadForTest(served, testserver.AsRequest(served), func(batch *pgx.Batch) {
		store.QueueExec(batch, "declare the cursor", "declare "+api.IssueStreamCursorForTest+" no scroll cursor for "+statement.Sql, statement.Arguments...)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback(ctx)
	stream := *api.NewIssueStreamForTest(api.IssueStreamFieldsForTest{S: served, Reader: api.NewIssueBlockForTest(false)})
	ended, waiting := 0, 0
	for last := false; !last; {
		if _, last, err = api.IssueStreamNextForTest(&stream, ctx, read); err != nil {
			t.Fatal(err)
		}
		for part := range api.IssueRunPartsForTest(api.IssueStreamKeyedForTest(&stream)) {
			held := len(core.IssueFactRowsRowsForTest(&api.IssueRunPartsForTest(api.IssueStreamKeyedForTest(&stream))[part][api.IssueFactResolvedForTest]))
			switch {
			case part < (api.IssueStreamReadForTest(&stream)+1)/core.IssueRunPartForTest:
				ended++
				if held > 0 {
					t.Errorf("after %d issues of a run, the stream holds the values of %d issues of part %d, all of them read", api.IssueStreamReadForTest(&stream), held, part)
				}
			case held > 0:
				waiting++
			}
		}
	}
	if ended == 0 || waiting == 0 {
		t.Fatalf("the stream ended %d parts of its runs and held %d to come, want some of each", ended, waiting)
	}
}
