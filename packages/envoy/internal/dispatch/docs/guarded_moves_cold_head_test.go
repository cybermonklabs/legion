package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// coldLandingUpdate is the update a landing's transaction stores of update: its row, with the
// markers of the guarded rows it restates left as they stand.
func coldLandingUpdate(update []byte, _ []guardedRange) BrowserUpdate {
	return BrowserUpdate{Update: update, ContentChanged: true}
}

// coldMoves runs the move of the landing stored at version, of ranges, through p, whose store is
// worker's one connection, a batch at a time (moveLandedBatch), each charged cold (chargeCold), to
// its last, which finds nothing left.
func coldMoves(t *testing.T, db, worker *store.Store, p *PgVersioned, room string, version int64, ranges []guardedRange) []chargedTransaction {
	t.Helper()
	ctx := context.Background()
	move := &guardMove{landing: guardLanding{holder: version, ranges: ranges}}
	var batches []chargedTransaction
	for more := true; more; {
		batches = append(batches, chargeCold(t, db, worker, fmt.Sprint("batch ", len(batches)+1, " of the move"), func() {
			if err := p.withRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
				var err error
				more, err = p.moveLandedBatch(ctx, conn, room, move)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}))
	}
	return batches
}

// One batch of a landing's move stays under 1.5 s cold, charged as the branch's batch bounds are
// (chargeCold), whatever the rows it moves out of: frames of one character on heap pages of their
// own, frames of 6 KB, which guardMoveBytes ends a batch at, and a compaction's fold of
// guardMoveRows frames of 4 KB, one row of over a megabyte that every frame's marker names. Each
// shape runs to its end, and no marker of it stands.
func TestALandingsMoveBatchStaysUnderItsBoundCold(t *testing.T) {
	// Not parallel: it times each batch and empties the server's shared buffers before each.
	for _, shape := range []struct {
		name        string
		frames      int
		size        int
		folded      bool
		wantBatches int
	}{
		{name: "frames of one character", frames: 3 * guardMoveRows, size: 1, wantBatches: 3},
		{name: "frames of 6 KB", frames: 3 * (guardMoveBytes / (6 << 10)), size: 6 << 10, wantBatches: 3},
		{name: "a fold of frames of 4 KB", frames: guardMoveRows, size: 4 << 10, folded: true, wantBatches: 1},
	} {
		t.Run(shape.name, func(t *testing.T) {
			db := storetest.Open(t)
			room := createDocument(t, db, "Earlier.")
			filler := createIssueDocument(t, db, 2, "Filler.")
			f := makeGuardedRunOf(t, shape.frames, shape.size)
			if shape.folded {
				storeFoldedGuardedRun(t, db, room, f)
			} else {
				storeScatteredGuardedRun(t, db, room, filler, f)
			}
			worker := storetest.SingleConnection(t, db)
			p := NewPgVersioned(worker)
			landing := storeLanding(t, p, room, f.landing)
			batches := coldMoves(t, db, worker, p, room, landing.holder, landing.ranges)
			for _, batch := range batches {
				t.Logf("%s: %v elapsed, %d pages read, %v charged", batch.what, batch.elapsed, batch.pages, batch.charged())
				if batch.charged() >= 1500*time.Millisecond {
					t.Errorf("%s took %v and read %d pages, %v charged, want under 1.5 s", batch.what, batch.elapsed, batch.pages, batch.charged())
				}
			}
			// The last batch finds nothing left to move.
			if moved := len(batches) - 1; moved < shape.wantBatches {
				t.Errorf("the move ran %d batches, want %d at least", moved, shape.wantBatches)
			}
			if markers := guardedMarkerCount(t, db, room); markers != 0 {
				t.Errorf("%d markers stand once the move has run", markers)
			}
		})
	}
}

// storeFoldedGuardedRun stores, in room, f's base, then every frame folded into one row, as a
// compaction of either build folds the rows at or below its point raw, with each frame's marker at
// a version of its own at or below that row's, so each names it, and then P.
func storeFoldedGuardedRun(t *testing.T, db *store.Store, room string, f guardedRun) {
	t.Helper()
	ctx := context.Background()
	folded, err := mergeUpdates(append([][]byte{f.base}, f.frames...))
	if err != nil {
		t.Fatal(err)
	}
	point := int64(len(f.frames) + 1)
	if _, err := db.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed)
		values ($1, $2, $3, false), ($1, $4, $5, false)
	`, room, point, folded, point+1, f.predecessor); err != nil {
		t.Fatal(err)
	}
	var versions, clients, clocks, lengths []int64
	for index, frame := range f.frames {
		ranges, err := insertedRanges(frame)
		if err != nil {
			t.Fatal(err)
		}
		for _, span := range ranges {
			versions = append(versions, int64(index+2))
			clients, clocks, lengths = append(clients, int64(uint64(span.client))), append(clocks, int64(span.clock)), append(lengths, int64(span.length))
		}
	}
	if _, err := db.Pool.Exec(ctx, `
		insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
		select $1::uuid, version, client, clock, length
		from unnest($2::bigint[], $3::bigint[], $4::bigint[], $5::bigint[]) as markers(version, client, clock, length)
	`, room, versions, clients, clocks, lengths); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `analyze doc_updates, doc_guarded_ranges`); err != nil {
		t.Fatal(err)
	}
}
