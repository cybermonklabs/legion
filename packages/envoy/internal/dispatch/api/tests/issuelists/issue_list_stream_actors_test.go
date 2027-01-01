//go:build testhooks

package issuelists_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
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
	ctx, read, err := issues.ServerTakeIssueListReadForTest(&issues.Server{Server: served.Server}, t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer issues.IssueListReadReleaseForTest(read, ctx)
	if err := issues.IssueListReadBeginForTest(read, ctx, func(batch *pgx.Batch) {
		batch.Queue("declare "+issues.IssueStreamCursorForTest+" no scroll cursor for "+statement.Sql, statement.Arguments...)
	}); err != nil {
		t.Fatal(err)
	}
	setIssueStreamBlocks(served, 2, 2)
	setIssueStreamRun(served, 4)
	stream := *api.NewIssueStreamForTest(api.IssueStreamFieldsForTest{S: served, Reader: issues.NewIssueBlockForTest(false)})
	for block := range 3 {
		items, last, err := issues.IssueStreamNextForTest(&stream, t.Context(), read)
		if err != nil {
			t.Fatal(err)
		}
		if last || len(items) != 2 {
			t.Fatalf("block %d: last=%t items=%d, want 2 of a stream that goes on", block, last, len(items))
		}
		if len(issues.IssueBlockActorsForTest(issues.IssueStreamReaderForTest(&stream))) != 2 {
			t.Errorf("block %d retains %d actors, want only this block's 2", block, len(issues.IssueBlockActorsForTest(issues.IssueStreamReaderForTest(&stream))))
		}
		for _, item := range items {
			if item.CreatedBy == nil || item.CreatedBy.ID != item.Key {
				t.Errorf("%s: created_by=%+v, want its own key", item.Key, item.CreatedBy)
			}
		}
	}
	if items, last, err := issues.IssueStreamNextForTest(&stream, t.Context(), read); err != nil || !last || len(items) != 0 {
		t.Fatalf("empty block: last=%t items=%d err=%v", last, len(items), err)
	}
}

func TestAStreamRetainsNoValuesOfTheBlocksItHasRead(t *testing.T) {
	t.Parallel()
	trace := &testserver.SpeedTrace{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: trace})
	seedLongStreamIssues(t, database, "VALUES", issues.DefaultIssueStreamBlockSizeForTest+3*issues.IssueRunPartForTest)
	_, statement := listingRequest(t, handler, trace, "/api/v1/issues?project=VALUES")
	ctx, read, err := issues.ServerTakeIssueListReadForTest(&issues.Server{Server: served.Server}, t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer issues.IssueListReadReleaseForTest(read, ctx)
	if err := issues.IssueListReadBeginForTest(read, ctx, func(batch *pgx.Batch) {
		batch.Queue("declare "+issues.IssueStreamCursorForTest+" no scroll cursor for "+statement.Sql, statement.Arguments...)
	}); err != nil {
		t.Fatal(err)
	}
	stream := *api.NewIssueStreamForTest(api.IssueStreamFieldsForTest{S: served, Reader: issues.NewIssueBlockForTest(false)})
	ended, waiting := 0, 0
	for last := false; !last; {
		if _, last, err = issues.IssueStreamNextForTest(&stream, t.Context(), read); err != nil {
			t.Fatal(err)
		}
		for part := range issues.IssueRunPartsForTest(issues.IssueStreamKeyedForTest(&stream)) {
			held := len(issues.IssueFactRowsRowsForTest(&issues.IssueRunPartsForTest(issues.IssueStreamKeyedForTest(&stream))[part][issues.IssueFactResolvedForTest]))
			switch {
			case part < (issues.IssueStreamReadForTest(&stream)+1)/issues.IssueRunPartForTest:
				ended++
				if held > 0 {
					t.Errorf("after %d issues of a run, the stream holds the values of %d issues of part %d, all of them read", issues.IssueStreamReadForTest(&stream), held, part)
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
