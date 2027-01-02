package refs

import (
	"context"
	"slices"
	"testing"
	"time"
)

// TestTheOneSourceSeedOwesAMovedPostAsItsComment: the message kind of the one source seed reads
// the moved posts' comments and owes each as its comment. A moved post on an issue that holds a key
// written bare in code is owed as ('comment', id) by the message kind's batch from the kind's start
// and from a key below the post, and the batch after the kind's end reads the artifacts.
// Production change that fails it: a message kind that reads no comment, so the batch owes nothing.
func TestTheOneSourceSeedOwesAMovedPostAsItsComment(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	ctx := context.Background()
	var post string
	if err := tx.QueryRow(ctx, "insert into comments (issue_key, author, body, moved)"+
		` values ('CORE-1', '{"kind":"session","id":"s1"}', $1, true) returning id::text`, "See `CORE-1`.").Scan(&post); err != nil {
		t.Fatalf("write the moved post: %v", err)
	}

	below := "00000000-0000-0000-0000-000000000000"
	for _, cursor := range []struct {
		what  string
		after *string
	}{{"from the kind's start", nil}, {"past a key below the post", &below}} {
		execAll(t, tx, nil, `delete from refs_one_source_seed_owed`)
		execAll(t, tx, []any{cursor.after}, `
			update refs_one_source_seed_cursor
			   set after_id = case when kind = 'message' then $1::uuid end,
			       done_at = case when kind in ('ask', 'comment') then now() end`)
		batch, err := SeedOneSourceBatch(ctx, tx.Begin, 1000, testOrigins, steppingClock(time.Millisecond))
		if err != nil {
			t.Fatalf("%s: seed the message kind's batch: %v", cursor.what, err)
		}
		if batch.Kind != "message" || batch.Owed != 1 || !batch.NewKind {
			t.Errorf("%s: the batch is %+v, want the message kind's last, owing one source", cursor.what, batch)
		}
		if owed := queuedRows(t, tx, RefsOneSourceSeedOwed); !slices.Contains(owed, "comment "+post) {
			t.Errorf("%s: the seed owes %v, want the moved post's comment, comment %s", cursor.what, owed, post)
		}
		next, err := SeedOneSourceBatch(ctx, tx.Begin, 1000, testOrigins, steppingClock(time.Millisecond))
		if err != nil || next.Kind != "artifact" {
			t.Errorf("%s: the batch after the message kind's end is %+v (%v), want the artifact kind's", cursor.what, next, err)
		}
	}
}
