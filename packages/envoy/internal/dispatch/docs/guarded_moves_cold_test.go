package docs

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// guardPageCharge is what production's storage takes to read one page: a transaction's time there
// is its elapsed time with every page it read from storage charged at this on top, the rule the
// branch's cold bounds are set by (store.SearchItemsBatchBytes).
const guardPageCharge = 687 * time.Microsecond

// coldLandingFrames is the run of guarded rows the cold landing lands: past the 2,500 to 3,500 rows
// a landing that rewrote them in its own transaction was estimated to pass 5 s at.
const coldLandingFrames = 10000

// chargedTransaction is one transaction a cold run measured: what it was, its elapsed time, and
// the pages its backend read from storage.
type chargedTransaction struct {
	what    string
	elapsed time.Duration
	pages   int64
}

// charged is c's time on production's storage (guardPageCharge).
func (c chargedTransaction) charged() time.Duration {
	return c.elapsed + time.Duration(c.pages)*guardPageCharge
}

// chargeCold runs run, which sends every statement through worker's one connection, once db's
// shared buffers are emptied (pg_buffercache_evict_all), so every page it needs is read again; it
// answers run's elapsed time and the pages worker's backend read over it, from that backend's I/O
// statistics, which a forced flush makes current before each read of them. The page cache of the
// machine is not emptied, so each read is charged rather than timed.
func chargeCold(t *testing.T, db, worker *store.Store, what string, run func()) chargedTransaction {
	t.Helper()
	ctx := context.Background()
	backendReads := func() (int32, int64) {
		t.Helper()
		if _, err := worker.Pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush the worker backend's statistics: %v", err)
		}
		var pid int32
		var pages int64
		if err := worker.Pool.QueryRow(ctx, `select pg_backend_pid(), coalesce(sum(read_bytes), 0)::bigint / current_setting('block_size')::bigint
			from pg_stat_get_backend_io(pg_backend_pid()) where object = 'relation'`).Scan(&pid, &pages); err != nil {
			t.Fatalf("read the worker backend's pages read: %v", err)
		}
		return pid, pages
	}
	if _, err := db.Pool.Exec(ctx, `create extension if not exists pg_buffercache`); err != nil {
		t.Fatal(err)
	}
	before, readBefore := backendReads()
	if _, err := db.Pool.Exec(ctx, `select pg_buffercache_evict_all()`); err != nil {
		t.Fatalf("empty the shared buffers: %v", err)
	}
	started := time.Now()
	run()
	elapsed := time.Since(started)
	after, readAfter := backendReads()
	if after != before {
		t.Fatalf("the worker's backend changed from %d to %d, so its pages read are not counted", before, after)
	}
	return chargedTransaction{what: what, elapsed: elapsed, pages: readAfter - readBefore}
}

// storeScatteredGuardedRun stores, in room, f's base, each frame as a guarded row with its marker,
// and P, as storeGuardedRun does, in a few statements rather than an append each. Each frame's row
// is followed by rows of another document, filler, that fill the rest of its heap page, as a
// page's frames stand among every other document's appends, so a landing's read of the rows reads
// a page for each. It answers the version of each frame's row.
func storeScatteredGuardedRun(t *testing.T, db *store.Store, room, filler string, f guardedRun) []int64 {
	t.Helper()
	ctx := context.Background()
	const fillers, fillerBytes, chunk = 4, 1900, 500
	insert := func(artifacts []string, versions []int64, updates [][]byte) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `
			insert into doc_updates (artifact_id, version, update, content_changed)
			select artifact::uuid, version, update, false
			from unnest($1::text[], $2::bigint[], $3::bytea[]) with ordinality as rows(artifact, version, update, position)
			order by position
		`, artifacts, versions, updates); err != nil {
			t.Fatalf("store the scattered rows: %v", err)
		}
	}
	insert([]string{room}, []int64{1}, [][]byte{f.base})
	versions := make([]int64, len(f.frames))
	fillerVersion := int64(0)
	var markers []int64
	var clients, clocks, lengths []int64
	for start := 0; start < len(f.frames); start += chunk {
		var artifacts []string
		var rowVersions []int64
		var updates [][]byte
		for index := start; index < min(start+chunk, len(f.frames)); index++ {
			versions[index] = int64(index + 2)
			artifacts, rowVersions, updates = append(artifacts, room), append(rowVersions, versions[index]), append(updates, f.frames[index])
			for range fillers {
				fillerVersion++
				noise := make([]byte, fillerBytes)
				if _, err := rand.Read(noise); err != nil {
					t.Fatal(err)
				}
				artifacts, rowVersions, updates = append(artifacts, filler), append(rowVersions, fillerVersion), append(updates, noise)
			}
			ranges, err := insertedRanges(f.frames[index])
			if err != nil {
				t.Fatal(err)
			}
			for _, span := range ranges {
				markers = append(markers, versions[index])
				clients, clocks, lengths = append(clients, int64(uint64(span.client))), append(clocks, int64(span.clock)), append(lengths, int64(span.length))
			}
		}
		insert(artifacts, rowVersions, updates)
	}
	insert([]string{room}, []int64{int64(len(f.frames) + 2)}, [][]byte{f.predecessor})
	if _, err := db.Pool.Exec(ctx, `
		insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
		select $1::uuid, version, client, clock, length
		from unnest($2::bigint[], $3::bigint[], $4::bigint[], $5::bigint[]) as markers(version, client, clock, length)
	`, room, markers, clients, clocks, lengths); err != nil {
		t.Fatalf("store the run's markers: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `analyze doc_updates, doc_guarded_ranges`); err != nil {
		t.Fatal(err)
	}
	return versions
}

// A landing of coldLandingFrames guarded rows, each on a heap page of its own, keeps each of its
// transactions under 5 s cold: the landing's own transaction, joined to a caller's as a settlement
// stores a room's updates (AppendRoomUpdatesTx), and each batch of its move (coldMoves). Once they
// have run, no marker stands and a load reads every character the run typed.
// Cold is the branch's method: shared buffers emptied before each, wall time plus each block read at 0.687 ms.
func TestALandingPastTheOldSizeKeepsEachTransactionUnderFiveSecondsCold(t *testing.T) {
	// Not parallel: it times each transaction and empties the server's shared buffers before each,
	// and the package's tests beside it would move both.
	db := storetest.Open(t)
	room := createDocument(t, db, "Earlier.")
	filler := createIssueDocument(t, db, 2, "Filler.")
	f := makeGuardedRun(t, coldLandingFrames)
	storeScatteredGuardedRun(t, db, room, filler, f)
	worker := storetest.SingleConnection(t, db)
	p := NewPgVersioned(worker)
	ranges, err := insertedRanges(f.landing)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var version int64
	landing := chargeCold(t, db, worker, "the landing's transaction", func() {
		tx, err := worker.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			t.Fatal(err)
		}
		first, _, err := p.AppendRoomUpdatesTx(ctx, tx, room, nil, []BrowserUpdate{coldLandingUpdate(f.landing, ranges)})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		version = int64(first)
	})
	transactions := append([]chargedTransaction{landing}, coldMoves(t, db, worker, p, room, version, ranges)...)
	var longest chargedTransaction
	for _, transaction := range transactions {
		t.Logf("%s: %v elapsed, %d pages read, %v charged", transaction.what, transaction.elapsed, transaction.pages, transaction.charged())
		if transaction.charged() > longest.charged() {
			longest = transaction
		}
	}
	t.Logf("a landing of %d guarded rows: %d transactions, the longest %s at %v charged (%v elapsed, %d pages read)",
		coldLandingFrames, len(transactions), longest.what, longest.charged(), longest.elapsed, longest.pages)
	for _, transaction := range transactions {
		if transaction.charged() >= 5*time.Second {
			t.Errorf("%s of a landing of %d guarded rows took %v and read %d pages, %v charged, want under 5 s",
				transaction.what, coldLandingFrames, transaction.elapsed, transaction.pages, transaction.charged())
		}
	}
	if markers := guardedMarkerCount(t, db, room); markers != 0 {
		t.Errorf("%d markers stand once the landing has been stored", markers)
	}
	loaded, err := p.Load(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	if !pageHolds(t, copyPageDocument(t, loaded.Update, 900), f.landing) {
		t.Error("the stored history does not hold the run")
	}
}
