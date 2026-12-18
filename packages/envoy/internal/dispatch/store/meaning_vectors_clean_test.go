package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/lockwaittest"
)

// labelGraph gives LABL's issue a vector, makes LABL's partition and builds its graph, runs hold
// (where it is not nil), then deletes the issue's copy and marks the partition dirty, in one
// transaction, as a hiding write and its repair do together, so the graph holds the copy's dead
// entry and a dirty row whose xid is the delete's covers it. The row counts
// MeaningVectorHiddenCopiesCap copies, so the partition is out of search: the one deleted copy
// stands in for a hide of the cap's copies (hiddenAtTheCap). It answers the partition as a search
// reads it.
func labelGraph(t *testing.T, db *Store, hold func()) MeaningVectorIndex {
	t.Helper()
	ctx := context.Background()
	execFixture(t, ctx, db, "embed the issue", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'text', 'h', 'h', `+firstAxisVector("1")+`, 'model', now())`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget the dirty rows the migration and the fixture wrote", `delete from meaning_vectors_dirty`)
	if hold != nil {
		hold()
	}
	execFixture(t, ctx, db, "delete the issue's copy and mark its partition, counting the cap's copies", `with gone as (
		  delete from meaning_vectors where project_key = 'LABL' returning project_key
		)
		insert into meaning_vectors_dirty (project_key, copies) select distinct project_key, $1::integer from gone`, MeaningVectorHiddenCopiesCap)
	return labelIndex(t, db)
}

// hiddenAtTheCap makes each of LABL's dirty rows that counts hidden copies count
// MeaningVectorHiddenCopiesCap of them, keeping its xid and its mark: the few windows a test hides
// stand in for a hide of the cap's copies, so LABL is out of search and the clean's held, wanted
// and cleaned path runs. A hide of 2,000 real windows would cost each such test a graph of 2,000
// rows; TestAPartitionIsOutOfSearchOnceItsHiddenCopiesReachTheCap holds the real count, and
// TestAWriteThatHidesAnOwnerMarksItsPartitionDirty each hiding write's. A repair's rows, which count
// 0, keep their 0.
func hiddenAtTheCap(t *testing.T, db *Store) {
	t.Helper()
	execFixture(t, context.Background(), db, "count the cap's copies on LABL's hiding rows",
		`update meaning_vectors_dirty set copies = $1 where project_key = 'LABL' and copies > 0`, MeaningVectorHiddenCopiesCap)
}

// labelIndex is LABL's partition as a search reads it.
func labelIndex(t *testing.T, db *Store) MeaningVectorIndex {
	t.Helper()
	read, err := ReadMeaningVectorIndexes(context.Background(), db.Pool, []string{"LABL"})
	if err != nil || len(read) != 1 {
		t.Fatalf("read LABL's graph: %v, %v", read, err)
	}
	return read[0]
}

// snapshotOf opens a repeatable-read transaction on conn and takes its snapshot, which then still
// sees every row deleted after it, so a test can hold a copy readable while the clean runs. It
// takes no transaction ID, and so holds neither pg_snapshot_xmin nor what a rebuild builds
// (inFlightOf).
func snapshotOf(t *testing.T, conn *pgx.Conn) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("take the snapshot: %v", err)
	}
	return tx
}

// inFlightOf opens a repeatable-read transaction on conn, takes its snapshot and its transaction ID,
// as a write still in flight holds one. Only such a transaction holds a partition's clean: a rebuild
// (REINDEX INDEX CONCURRENTLY) or a first build builds from its own MVCC snapshot, so a copy whose
// delete committed before that snapshot is in no graph it makes, whatever read-only snapshots are
// still open elsewhere; but a transaction with an ID below the mark may still delete a copy and
// commit after a build's snapshot, and it keeps pg_snapshot_xmin, the clean's reading and a build's
// horizon, below the mark until it ends. A read-only snapshot takes no ID and holds neither.
func inFlightOf(t *testing.T, conn *pgx.Conn) pgx.Tx {
	t.Helper()
	tx := snapshotOf(t, conn)
	if _, err := tx.Exec(context.Background(), `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the transaction's ID: %v", err)
	}
	return tx
}

// ownByUpkeep records project's partition in the index upkeep's record of the tables it holds
// (index_upkeep_tables), as the upkeep's pass after the partition's first graph does, so a want of
// it is recorded (WantIndexUpkeep).
func ownByUpkeep(t *testing.T, db *Store, project string) {
	t.Helper()
	execFixture(t, context.Background(), db, "record "+project+"'s partition as the index upkeep's",
		`insert into index_upkeep_tables (table_name, first_seen_option_off)
		 values ('public.' || public.meaning_vectors_partition_name($1), false) on conflict (table_name) do nothing`, project)
}

// meaningVectorClusterWait bounds every wait of this file on the oldest transaction running in the
// cluster (xminPast, cleanPast). pg_snapshot_xmin is the cluster's, not this test's database's, so
// a test of this package that holds a write open, as the in-flight tests do, holds every other
// test's wait with it: a minute is not enough when the file runs in parallel. A wrong clean fails
// these tests at once rather than late, so the bound only costs time where the code is right.
const meaningVectorClusterWait = 4 * time.Minute

// xminPast waits, within meaningVectorClusterWait, until the oldest transaction running in the
// cluster is at or past past, and answers it: the snapshot xmin a rebuild or a first build
// beginning then reads.
func xminPast(t *testing.T, db *Store, past uint64) uint64 {
	t.Helper()
	for deadline := time.Now().Add(meaningVectorClusterWait); ; time.Sleep(50 * time.Millisecond) {
		var text string
		if err := db.Pool.QueryRow(context.Background(), `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		xmin, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if xmin >= past {
			return xmin
		}
		if time.Now().After(deadline) {
			t.Fatalf("the oldest running transaction stayed at %d, below %d", xmin, past)
		}
	}
}

// recordUpkeepRebuild stands in for the index upkeep's rebuild of project's graph, which the
// store's tests cannot run (indexupkeep imports this package): it owns the partition for the upkeep
// (ownByUpkeep) and, once the oldest running transaction is at or past past (0 waits for nothing),
// writes the record such a rebuild leaves in index_upkeep, its horizon the snapshot xmin read then,
// on the graph's OID and file node as they stand. It answers the horizon.
func recordUpkeepRebuild(t *testing.T, db *Store, project string, past uint64) uint64 {
	t.Helper()
	return recordUpkeepRebuildAt(t, db, project, xminPast(t, db, past))
}

// recordUpkeepRebuildAt writes, as recordUpkeepRebuild does, the record of a rebuild of project's
// graph whose horizon is horizon: the snapshot xmin a rebuild reads while the transaction of that ID
// is the oldest one running. The held tests record it at their in-flight transaction's ID, the
// highest horizon a rebuild can read while it runs, so another test's transaction in the cluster,
// which can hold the cluster's xmin lower, cannot make a wrong mark pass.
func recordUpkeepRebuildAt(t *testing.T, db *Store, project string, horizon uint64) uint64 {
	t.Helper()
	ownByUpkeep(t, db, project)
	execFixture(t, context.Background(), db, "record the index upkeep's rebuild of "+project+"'s graph",
		`insert into index_upkeep (index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del, baseline_at,
		   rebuild_horizon, rebuild_filenode)
		 select 'public.' || c.relname, 'public.' || public.meaning_vectors_partition_name($1), c.oid, 0, 0, 0, 0, now(), $2::text::xid8, c.relfilenode
		   from pg_class c where c.oid = ('public.' || public.meaning_vectors_partition_name($1) || '`+MeaningVectorGraphSuffix+`')::regclass
		 on conflict (index_name) do update set index_oid = excluded.index_oid, rebuild_horizon = excluded.rebuild_horizon,
		   rebuild_filenode = excluded.rebuild_filenode`, project, strconv.FormatUint(horizon, 10))
	return horizon
}

// transactionIDOf is the ID tx took (inFlightOf).
func transactionIDOf(t *testing.T, tx pgx.Tx) uint64 {
	t.Helper()
	var text string
	if err := tx.QueryRow(context.Background(), `select pg_current_xact_id()::text`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// wantsOf is the wants of a rebuild of project's partition recorded in index_upkeep_wants, each its
// transaction ID.
func wantsOf(t *testing.T, db *Store, project string) []uint64 {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select wanted_xid::text from index_upkeep_wants
		where table_name = 'public.' || public.meaning_vectors_partition_name($1) order by wanted_xid`, project)
	if err != nil {
		t.Fatal(err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	wants := make([]uint64, len(texts))
	for i, text := range texts {
		if wants[i], err = strconv.ParseUint(text, 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	return wants
}

// cleanPast runs the clean of LABL, read afresh each time, until it answers other than
// MeaningVectorCleanHeld, within meaningVectorClusterWait: the oldest running transaction is the
// cluster's, so another test's transaction can hold it below the mark for a while. It answers the
// read and the clean.
func cleanPast(t *testing.T, db *Store) (MeaningVectorIndex, MeaningVectorClean) {
	t.Helper()
	for deadline := time.Now().Add(meaningVectorClusterWait); ; time.Sleep(50 * time.Millisecond) {
		index := labelIndex(t, db)
		clean, err := db.CleanMeaningVectorPartition(context.Background(), index)
		if err != nil {
			t.Fatalf("clean LABL: %v", err)
		}
		if clean.Outcome != MeaningVectorCleanHeld {
			return index, clean
		}
		if time.Now().After(deadline) {
			t.Fatalf("the clean of LABL stayed held: %+v", clean)
		}
	}
}

// cleanedPast holds LABL, out of search with no repair pending and no transaction older than its
// mark left running, to asking the index upkeep for a rebuild (MeaningVectorCleanWanted), and,
// once a rebuild is recorded past the mark, to MeaningVectorCleaned with no dirty row left and its
// graph back in search.
func cleanedPast(t *testing.T, db *Store) {
	t.Helper()
	ownByUpkeep(t, db, "LABL")
	index, clean := cleanPast(t, db)
	if !index.OutOfSearch || index.RepairsPending || clean.Outcome != MeaningVectorCleanWanted {
		t.Fatalf("LABL reads %+v and cleans to %+v; want it out of search, no repair pending, and the clean wanting a rebuild", index, clean)
	}
	recordUpkeepRebuild(t, db, "LABL", clean.Mark)
	clean, err := db.CleanMeaningVectorPartition(context.Background(), labelIndex(t, db))
	if err != nil || clean.Outcome != MeaningVectorCleaned {
		t.Fatalf("control: after a rebuild past the mark %d the clean answered %+v, %v; want MeaningVectorCleaned", clean.Mark, clean, err)
	}
	if after := labelIndex(t, db); len(after.Dirty) != 0 || after.OutOfSearch {
		t.Fatalf("control: after the clean LABL reads dirty rows %v, out of search %t; want none and in search", after.Dirty, after.OutOfSearch)
	}
	if wants := wantsOf(t, db, "LABL"); len(wants) != 0 {
		t.Fatalf("control: after the clean LABL keeps the wants %v; want none, since a want the upkeep has not served costs a rebuild of a clean graph", wants)
	}
}

// TestAPassAsksForOneRebuildWhileItsRebuildRuns holds the pass to one want for each mark, so a
// rebuild serving a want is not followed by a second rebuild of the same graph. LABL is out of
// search and no transaction older than its mark runs, so the first clean records a want. The
// upkeep's rebuild of the graph begins (nothing records it yet), and three more cleans run, as the
// pass's minute cleans would: each finds the standing want at or past its mark and records none.
// The rebuild then records its horizon past the mark, and the clean answers MeaningVectorCleaned
// and deletes the want, so the upkeep has nothing left to serve. Against the code that asked on
// every clean, the partition carries four wants, and the three recorded after the rebuild began
// stand after it, each costing another rebuild of a graph that holds no hidden copy.
func TestAPassAsksForOneRebuildWhileItsRebuildRuns(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	labelGraph(t, db, nil)
	ownByUpkeep(t, db, "LABL")
	_, clean := cleanPast(t, db)
	if clean.Outcome != MeaningVectorCleanWanted || len(wantsOf(t, db, "LABL")) != 1 {
		t.Fatalf("the first clean answered %+v with the wants %v; want MeaningVectorCleanWanted and one", clean, wantsOf(t, db, "LABL"))
	}
	if clean.WantedSince.IsZero() {
		t.Errorf("the clean that recorded the want answered no time for it, so a pass cannot say how long it has waited")
	}
	// The rebuild is running: it reads its horizon now and records it when it ends.
	horizon := xminPast(t, db, clean.Mark)
	for range 3 {
		_, again := cleanPast(t, db)
		if again.Outcome != MeaningVectorCleanWanted || !again.WantedSince.Equal(clean.WantedSince) {
			t.Fatalf("a clean while the rebuild runs answered %+v; want MeaningVectorCleanWanted waiting on the first want, recorded at %s", again, clean.WantedSince)
		}
	}
	if wants := wantsOf(t, db, "LABL"); len(wants) != 1 {
		t.Fatalf("the cleans while the rebuild ran recorded the wants %v; want the first one alone", wants)
	}
	recordUpkeepRebuildAt(t, db, "LABL", horizon)
	if cleaned, err := db.CleanMeaningVectorPartition(ctx, labelIndex(t, db)); err != nil || cleaned.Outcome != MeaningVectorCleaned {
		t.Fatalf("after the rebuild at horizon %d the clean answered %+v, %v; want MeaningVectorCleaned", horizon, cleaned, err)
	}
	if wants := wantsOf(t, db, "LABL"); len(wants) != 0 {
		t.Errorf("after the clean LABL keeps the wants %v; want none: each would cost another rebuild of a graph that holds no hidden copy", wants)
	}
}

// TestAnOutOfSearchPartitionIsHeldThenWantedThenCleanedAtItsHorizon holds the clean of a partition
// its dirty rows took out of search to the index upkeep's horizon. With a transaction that took its
// ID before the copy was deleted still open (inFlightOf: a write in flight), of the dispatch login
// or of another login, pg_snapshot_xmin stays below the mark, so a rebuild begun now records a
// horizon below it and could miss a delete that transaction still commits: the clean answers
// MeaningVectorCleanHeld and records no want, and a rebuild recorded while it is open, its horizon
// that transaction's ID at most, cleans nothing. Once it ends, the clean records a want of a rebuild
// in a transaction at or past the mark (MeaningVectorCleanWanted), and once a rebuild is recorded
// past the mark it answers MeaningVectorCleaned, deletes the dirty row, and LABL is in search again:
// the control that the clean can pass. A second control holds a read-only snapshot of another login
// open from before the delete (production's read-only login, a standby's hot_standby_feedback): it
// takes no transaction ID, a rebuild builds from its own snapshot whatever older snapshots stay
// open, and the clean wants a rebuild while it is open.
func TestAnOutOfSearchPartitionIsHeldThenWantedThenCleanedAtItsHorizon(t *testing.T) {
	t.Parallel()
	for _, login := range []string{"the dispatch login", "another login", "control: a read-only snapshot of another login"} {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			var conn *pgx.Conn
			if login != "the dispatch login" {
				conn = testdb.OtherLogin(t, db.Pool.Config().ConnConfig)
			} else {
				pooled, err := db.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pooled.Release)
				conn = pooled.Conn()
			}
			readOnly := login == "control: a read-only snapshot of another login"
			var old pgx.Tx
			index := labelGraph(t, db, func() {
				if readOnly {
					old = snapshotOf(t, conn)
				} else {
					old = inFlightOf(t, conn)
				}
			})
			defer func() { _ = old.Rollback(ctx) }()
			if !index.OutOfSearch || index.Resident || len(index.Dirty) != 1 || index.HiddenCopies != MeaningVectorHiddenCopiesCap {
				t.Fatalf("after the delete LABL reads %+v; want one dirty row counting the cap's copies, out of search", index)
			}
			ownByUpkeep(t, db, "LABL")
			if readOnly {
				if _, wanted := cleanPast(t, db); wanted.Outcome != MeaningVectorCleanWanted || len(wantsOf(t, db, "LABL")) == 0 {
					t.Errorf("with only a read-only snapshot open the clean answered %+v with the wants %v; want MeaningVectorCleanWanted", wanted, wantsOf(t, db, "LABL"))
				}
				if err := old.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				cleanedPast(t, db)
				return
			}
			clean, err := db.CleanMeaningVectorPartition(ctx, index)
			if err != nil || clean.Outcome != MeaningVectorCleanHeld || clean.Mark <= index.DirtyThrough {
				t.Fatalf("with %s's transaction in flight the clean answered %+v, %v; want MeaningVectorCleanHeld with a mark past xid %d", login, clean, err, index.DirtyThrough)
			}
			if wants := wantsOf(t, db, "LABL"); len(wants) != 0 {
				t.Errorf("the held clean recorded the wants %v, want none", wants)
			}
			horizon := recordUpkeepRebuildAt(t, db, "LABL", transactionIDOf(t, old))
			if held, err := db.CleanMeaningVectorPartition(ctx, labelIndex(t, db)); err != nil || held.Outcome != MeaningVectorCleanHeld || held.Horizon != horizon {
				t.Errorf("with %s's transaction in flight a rebuild at horizon %d left the clean answering %+v, %v; want MeaningVectorCleanHeld below the mark %d", login, horizon, held, err, clean.Mark)
			}
			if err := old.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			_, wanted := cleanPast(t, db)
			wants := wantsOf(t, db, "LABL")
			if wanted.Outcome != MeaningVectorCleanWanted || len(wants) == 0 || wants[0] < wanted.Mark {
				t.Fatalf("once the transaction ended the clean answered %+v with the wants %v; want MeaningVectorCleanWanted in a transaction at or past the mark", wanted, wants)
			}
			cleanedPast(t, db)
		})
	}
}

// TestACleanOfAPartitionNoUpkeepOwnsAsksForNoRebuild holds the clean of a partition out of search
// that no index upkeep holds (no row of index_upkeep_tables) to MeaningVectorCleanNoUpkeep, with no
// want recorded: nothing would rebuild its graph. The control owns it for the upkeep, after which
// the same clean wants a rebuild and records the want.
func TestACleanOfAPartitionNoUpkeepOwnsAsksForNoRebuild(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	if index := labelGraph(t, db, nil); !index.OutOfSearch {
		t.Fatalf("LABL reads %+v; want it out of search", index)
	}
	if _, clean := cleanPast(t, db); clean.Outcome != MeaningVectorCleanNoUpkeep || len(wantsOf(t, db, "LABL")) != 0 {
		t.Errorf("with no upkeep holding LABL the clean answered %+v and recorded the wants %v; want MeaningVectorCleanNoUpkeep and none", clean, wantsOf(t, db, "LABL"))
	}
	ownByUpkeep(t, db, "LABL")
	if _, clean := cleanPast(t, db); clean.Outcome != MeaningVectorCleanWanted || len(wantsOf(t, db, "LABL")) != 1 {
		t.Errorf("control: with the upkeep holding LABL the clean answered %+v and recorded the wants %v; want MeaningVectorCleanWanted and one", clean, wantsOf(t, db, "LABL"))
	}
}

// capReadable is how many readable windows the partition of the tests of the cap holds beside its
// hidden ones: few, so a share of the windows would take the partition out of search long before
// the cap, and the cap's tests can tell an absolute count from a share.
const capReadable = 10

// capWorld gives LABL-1 a readable comment of capReadable windows and a comment of each of hidden's
// window counts, each window its own vector; makes LABL's partition, builds its graph and turns
// autovacuum off on it, so no VACUUM removes a deleted copy's graph entry; forgets the fixture's
// dirty rows and repairs; and answers the hidden comments' ids.
func capWorld(t *testing.T, db *Store, hidden ...int) []string {
	t.Helper()
	ctx := context.Background()
	var ids []string
	offset := 0
	for i, n := range append([]int{capReadable}, hidden...) {
		var id string
		if err := db.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('LABL-1', '{"kind":"user","id":"alice"}', 'A remark.') returning id::text`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		execFixture(t, ctx, db, "take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, id)
		execFixture(t, ctx, db, "embed the comment's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			select 'comment_block', 'comment/' || $1 || '#b' || g, 'window', 'h' || g, 'h' || g,
			       (select array_agg(case when d = 1 then 1 when d = 2 + (g + $3::int) % 1500 then 0.01 when d = 1502 + (g + $3::int) / 1500 then 0.01 else 0 end order by d) from generate_series(1, 1536) d)::vector,
			       'model', now()
			  from generate_series(1, $2::int) g`, id, n, offset)
		offset += n
		if i > 0 {
			ids = append(ids, id)
		}
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "keep autovacuum off LABL's partition", `alter table meaning_vectors_p_labl set (autovacuum_enabled = false)`)
	execFixture(t, ctx, db, "forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
	return ids
}

// hideComment soft-deletes the comment id, a write that hides its owner.
func hideComment(t *testing.T, db *Store, id string) {
	t.Helper()
	execFixture(t, context.Background(), db, "soft-delete the comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, id)
}

// recordLabelResidency records LABL's partition as a prewarm pass that read it does.
func recordLabelResidency(t *testing.T, db *Store) {
	t.Helper()
	ctx := context.Background()
	epoch, err := db.MeaningVectorResidencyEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if recorded, err := db.RecordMeaningVectorResidency(ctx, labelIndex(t, db), epoch); err != nil || !recorded {
		t.Fatalf("record LABL's partition as read: %t, %v", recorded, err)
	}
}

// TestAPartitionIsOutOfSearchOnceItsHiddenCopiesReachTheCap holds both reads of a partition to
// MeaningVectorHiddenCopiesCap, an absolute count, and to each other: the pass's
// (ReadMeaningVectorIndexes) and the search's (ReadWalkableMeaningVectorProjects), which share one
// SQL rule (meaningVectorInSearchSQL). LABL holds capReadable readable windows, and a pass has
// recorded it, so both readers walk it. A comment of the cap's windows is soft-deleted: its dirty
// row counts that many copies, the pass's read finds LABL out of search and not resident, and the
// search's read leaves LABL out. The control is a comment of one window fewer: the pass's read finds
// the same partition, dirty, walked and resident, and the search's read keeps LABL. Under a rule of a
// share of the windows (25% of them) the control's 1,999 hidden copies of 2,009 windows would take
// LABL out of search, and under the rule of every hide taking the graph out of search any would.
func TestAPartitionIsOutOfSearchOnceItsHiddenCopiesReachTheCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		hidden int
		out    bool
	}{{"at the cap", MeaningVectorHiddenCopiesCap, true}, {"control: one copy below the cap", MeaningVectorHiddenCopiesCap - 1, false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			hidden := capWorld(t, db, row.hidden)
			recordLabelResidency(t, db)
			// walkable reads whether the search's read keeps LABL, and fails t unless the pass's read,
			// index, says the same of it.
			walkable := func(phase string, index MeaningVectorIndex) bool {
				t.Helper()
				projects, err := ReadWalkableMeaningVectorProjects(context.Background(), db.Pool, []string{"LABL"})
				if err != nil {
					t.Fatal(err)
				}
				walks := slices.Contains(projects, "LABL")
				if walks != index.Resident {
					t.Errorf("%s the search's read keeps LABL: %t, and the pass's read finds it resident: %t; want the two readers to agree", phase, walks, index.Resident)
				}
				return walks
			}
			if before := labelIndex(t, db); !before.Resident || len(before.Dirty) != 0 || !walkable("before the hide", before) {
				t.Fatalf("before the hide LABL reads resident %t with dirty rows %v; want it resident, clean and walked", before.Resident, before.Dirty)
			}
			hideComment(t, db, hidden[0])
			index := labelIndex(t, db)
			if len(index.Dirty) != 1 || index.HiddenCopies != int64(row.hidden) || index.HiddenUncounted {
				t.Fatalf("after the hide LABL reads %d dirty rows counting %d copies (one uncounted: %t); want one row counting %d",
					len(index.Dirty), index.HiddenCopies, index.HiddenUncounted, row.hidden)
			}
			if index.OutOfSearch != row.out || index.Resident == row.out {
				t.Errorf("with %d copies hidden beside %d readable windows, the cap %d, LABL reads out of search %t and resident %t; want out of search %t",
					row.hidden, capReadable, MeaningVectorHiddenCopiesCap, index.OutOfSearch, index.Resident, row.out)
			}
			if walks := walkable("after the hide", index); walks == row.out {
				t.Errorf("with %d copies hidden the search's read keeps LABL: %t; want %t", row.hidden, walks, !row.out)
			}
		})
	}
}

// TestHiddenCopiesAccumulateUntilARebuildPassesThem holds the cap to counting every hide since a
// build of the graph last passed it, not one write's: two comments of half the cap each are
// soft-deleted one after the other. After the first, LABL stays walked, and its clean marks the row
// and asks for no rebuild; after the second, the two rows reach the cap and LABL is out of search,
// which a rule counting one write's copies would not take it. A rebuild recorded between the two
// hides, past the first row's mark, then covers the first row alone: the clean deletes it and
// answers MeaningVectorCleanCovered, recording no want, and the next read finds the second row
// alone, below the cap, and LABL walked again.
func TestHiddenCopiesAccumulateUntilARebuildPassesThem(t *testing.T) {
	t.Parallel()
	half := MeaningVectorHiddenCopiesCap / 2
	db := openLabelTestStore(t)
	ctx := context.Background()
	hidden := capWorld(t, db, half, MeaningVectorHiddenCopiesCap-half)
	ownByUpkeep(t, db, "LABL")
	hideComment(t, db, hidden[0])
	repairAll(t, db)
	first := labelIndex(t, db)
	if first.OutOfSearch || first.HiddenCopies != int64(half) || len(first.Dirty) == 0 {
		t.Fatalf("after the first hide LABL reads %d hidden copies in %d rows, out of search %t; want %d and walked, below the cap %d",
			first.HiddenCopies, len(first.Dirty), first.OutOfSearch, half, MeaningVectorHiddenCopiesCap)
	}
	clean, err := db.CleanMeaningVectorPartition(ctx, first)
	if err != nil || clean.Outcome != MeaningVectorCleanBelowCap || clean.Mark == 0 {
		t.Fatalf("the clean after the first hide answered %+v, %v; want MeaningVectorCleanBelowCap with a mark", clean, err)
	}
	horizon := recordUpkeepRebuild(t, db, "LABL", clean.Mark)
	hideComment(t, db, hidden[1])
	repairAll(t, db)
	both := labelIndex(t, db)
	if !both.OutOfSearch || both.HiddenCopies != int64(MeaningVectorHiddenCopiesCap) {
		t.Fatalf("after the second hide LABL reads %d hidden copies in %d rows, out of search %t; want %d and out of search, at the cap",
			both.HiddenCopies, len(both.Dirty), both.OutOfSearch, MeaningVectorHiddenCopiesCap)
	}
	covered, err := db.CleanMeaningVectorPartition(ctx, both)
	if err != nil || covered.Outcome != MeaningVectorCleanCovered || covered.Forgotten != int64(len(first.Dirty)) || covered.Mark <= horizon {
		t.Fatalf("with a rebuild at horizon %d past the first hide's rows the clean answered %+v, %v; want MeaningVectorCleanCovered forgetting their %d rows",
			horizon, covered, err, len(first.Dirty))
	}
	if wants := wantsOf(t, db, "LABL"); len(wants) != 0 {
		t.Errorf("the covered clean recorded the wants %v, want none", wants)
	}
	if after := labelIndex(t, db); after.OutOfSearch || after.HiddenCopies != int64(MeaningVectorHiddenCopiesCap-half) {
		t.Errorf("after the covered clean LABL reads %d hidden copies, out of search %t; want the second hide's %d alone and LABL walked",
			after.HiddenCopies, after.OutOfSearch, MeaningVectorHiddenCopiesCap-half)
	}
}

// TestANullCountKeepsAPartitionOutOfSearchBelowTheCap holds an uncounted dirty row (copies null),
// as migration 20261216122529's and a path that cannot count write, to taking its partition out of
// search however few copies the rows count: LABL, recorded by a pass, gets such a row, which adds
// nothing to the sum, and the read finds LABL out of search and not resident; once a rebuild is
// recorded past the row's mark, the clean deletes it and LABL is walked again. The control is the
// same row counting 0 copies, as a repair's: LABL stays walked and resident.
func TestANullCountKeepsAPartitionOutOfSearchBelowTheCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, copies string
		out          bool
	}{{"no count", "null", true}, {"control: a count of 0", "0", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			capWorld(t, db)
			recordLabelResidency(t, db)
			execFixture(t, context.Background(), db, "mark LABL dirty", `insert into meaning_vectors_dirty (project_key, copies) values ('LABL', `+row.copies+`)`)
			index := labelIndex(t, db)
			if index.HiddenUncounted != row.out || index.OutOfSearch != row.out || index.Resident == row.out {
				t.Fatalf("with a dirty row counting %s copies LABL reads uncounted %t, out of search %t, resident %t; want out of search %t",
					row.copies, index.HiddenUncounted, index.OutOfSearch, index.Resident, row.out)
			}
			if row.out {
				cleanedPast(t, db)
			}
		})
	}
}

// TestAPartitionBelowTheCapAsksForNoRebuild holds the clean of a partition below the cap to leaving
// its graph to the index upkeep's own cycle: LABL, held by the upkeep, has a comment of a few
// windows soft-deleted and repaired, and no older transaction runs; the clean marks the row and
// answers MeaningVectorCleanBelowCap, recording no want, and the row stays until a rebuild is
// recorded past its mark, after which the clean deletes it and answers MeaningVectorCleaned. The
// control is the same partition with a comment of the cap's windows: its clean records a want
// (MeaningVectorCleanWanted), as the clean of every dirty partition did before the cap.
func TestAPartitionBelowTheCapAsksForNoRebuild(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		hidden int
		want   MeaningVectorCleanOutcome
	}{{"below the cap", 3, MeaningVectorCleanBelowCap}, {"control: at the cap", MeaningVectorHiddenCopiesCap, MeaningVectorCleanWanted}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			hidden := capWorld(t, db, row.hidden)
			ownByUpkeep(t, db, "LABL")
			hideComment(t, db, hidden[0])
			repairAll(t, db)
			index, clean := cleanPast(t, db)
			xminPast(t, db, clean.Mark)
			if clean.Outcome != row.want {
				t.Fatalf("with %d copies hidden the clean answered %+v; want outcome %d", row.hidden, clean, row.want)
			}
			if wants := wantsOf(t, db, "LABL"); (len(wants) != 0) != (row.want == MeaningVectorCleanWanted) {
				t.Fatalf("with %d copies hidden the clean recorded the wants %v", row.hidden, wants)
			}
			if row.want == MeaningVectorCleanWanted {
				return
			}
			if again, err := db.CleanMeaningVectorPartition(ctx, index); err != nil || again.Outcome != MeaningVectorCleanBelowCap || len(wantsOf(t, db, "LABL")) != 0 {
				t.Errorf("with no transaction older than the mark running the clean answered %+v, %v and recorded the wants %v; want MeaningVectorCleanBelowCap and none",
					again, err, wantsOf(t, db, "LABL"))
			}
			if kept := labelIndex(t, db); len(kept.Dirty) != len(index.Dirty) || kept.OutOfSearch {
				t.Fatalf("after the clean below the cap LABL reads dirty rows %v, out of search %t; want its rows kept and LABL walked", kept.Dirty, kept.OutOfSearch)
			}
			recordUpkeepRebuild(t, db, "LABL", clean.Mark)
			if cleaned, err := db.CleanMeaningVectorPartition(ctx, labelIndex(t, db)); err != nil || cleaned.Outcome != MeaningVectorCleaned || len(labelIndex(t, db).Dirty) != 0 {
				t.Errorf("after a rebuild past the mark the clean answered %+v, %v with dirty rows %v; want MeaningVectorCleaned and none", cleaned, err, labelIndex(t, db).Dirty)
			}
		})
	}
}

// labelWindowWithoutGraph gives LABL's issue a vector and makes LABL's partition, with no graph,
// then forgets the dirty rows and repairs the fixture wrote.
func labelWindowWithoutGraph(t *testing.T, db *Store) {
	t.Helper()
	ctx := context.Background()
	execFixture(t, ctx, db, "embed the issue", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'text', 'h', 'h', `+firstAxisVector("1")+`, 'model', now())`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
}

// buildLabelGraph builds LABL's graph, the store's first build of it.
func buildLabelGraph(t *testing.T, db *Store) {
	t.Helper()
	built, err := db.BuildMeaningVectorIndexes(context.Background())
	if err != nil || !slices.Contains(built, "meaning_vectors_p_labl"+MeaningVectorGraphSuffix) {
		t.Fatalf("build LABL's graph: built %v, %v", built, err)
	}
}

// TestAFirstBuildBegunAfterTheMarkCleansThePartition holds the clean to the store's first build of
// a partition's graph (meaning_vectors_graph_builds): LABL's partition holds a window and no graph,
// and an uncounted dirty row (copies null), as migration 20261216122529 writes. The pass marks the row
// while LABL has no graph (MarkGraphlessMeaningVectorDirtyRows); the first build, begun once no
// transaction older than the mark runs, records a horizon at or past it; and the clean, with no
// index upkeep holding LABL and so none of its horizons, answers MeaningVectorCleaned and deletes
// the row, and LABL is in search. Two controls: a first build begun before the row is marked records
// a horizon below the mark the clean then sets, and a graph rewritten in place since its first build
// (a plain REINDEX, another file node) no longer matches the build's record; after either the clean
// leaves the row and LABL out of search.
func TestAFirstBuildBegunAfterTheMarkCleansThePartition(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"built after the mark", "control: built before the mark", "control: rewritten in place since the build"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			labelWindowWithoutGraph(t, db)
			execFixture(t, ctx, db, "mark LABL dirty with no count, as the stale-copy migration does", `insert into meaning_vectors_dirty (project_key) values ('LABL')`)
			if row == "control: built before the mark" {
				buildLabelGraph(t, db)
			}
			marked, err := db.MarkGraphlessMeaningVectorDirtyRows(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if row == "control: built before the mark" {
				if marked != 0 {
					t.Fatalf("with LABL's graph built the graphless mark marked %d rows, want none", marked)
				}
			} else {
				if marked != 1 {
					t.Fatalf("with LABL graphless the graphless mark marked %d rows, want 1", marked)
				}
				var mark string
				if err := db.Pool.QueryRow(ctx, `select clean_after::text from meaning_vectors_dirty where project_key = 'LABL'`).Scan(&mark); err != nil {
					t.Fatal(err)
				}
				past, err := strconv.ParseUint(mark, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				xminPast(t, db, past)
				buildLabelGraph(t, db)
			}
			if row == "control: rewritten in place since the build" {
				execFixture(t, ctx, db, "rewrite LABL's graph in place", `reindex index meaning_vectors_p_labl`+MeaningVectorGraphSuffix)
			}
			index := labelIndex(t, db)
			if !index.OutOfSearch || !index.HiddenUncounted {
				t.Fatalf("LABL reads %+v; want it out of search by its uncounted row", index)
			}
			clean, err := db.CleanMeaningVectorPartition(ctx, index)
			if err != nil {
				t.Fatal(err)
			}
			after := labelIndex(t, db)
			if row == "built after the mark" {
				if clean.Outcome != MeaningVectorCleaned || clean.Horizon < clean.Mark || len(after.Dirty) != 0 || after.OutOfSearch {
					t.Errorf("after a first build begun past the mark the clean answered %+v, and LABL reads dirty rows %v, out of search %t; want MeaningVectorCleaned and LABL in search",
						clean, after.Dirty, after.OutOfSearch)
				}
				return
			}
			if clean.Outcome == MeaningVectorCleaned || len(after.Dirty) != 1 || !after.OutOfSearch {
				t.Errorf("%s the clean answered %+v, and LABL reads dirty rows %v, out of search %t; want the row kept and LABL out of search",
					row, clean, after.Dirty, after.OutOfSearch)
			}
		})
	}
}

// TestAFirstBuildTriedAgainAfterADeadlockRecordsItsLastTrysHorizon holds the first build's horizon
// to the try of CREATE INDEX CONCURRENTLY that built the graph: the first try of LABL's first build
// ends in a deadlock with a maintenance rebuild (a pgmigrate.DeadlockWithMaintenanceError the
// store's fault seam answers, meaningVectorBuildTry), which RetryMaintenanceDeadlocks tries again;
// between the two tries a transaction takes its ID and commits, and the oldest running transaction
// moves past the first try's horizon. The build reads its horizon in each try, so the second try's
// is later, and meaning_vectors_graph_builds records the second try's. The control is the build
// with its horizon read once, before the retries: both tries see the first try's horizon, and the
// record is the first try's, older than the statement that built the graph.
func TestAFirstBuildTriedAgainAfterADeadlockRecordsItsLastTrysHorizon(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	labelWindowWithoutGraph(t, db)
	var horizons []uint64
	db.meaningVectorBuildTry = func(try int, horizon string) error {
		read, err := strconv.ParseUint(horizon, 10, 64)
		if err != nil {
			return err
		}
		horizons = append(horizons, read)
		if try > 1 {
			return nil
		}
		if _, err := db.Pool.Exec(ctx, `select pg_current_xact_id()`); err != nil {
			return err
		}
		for deadline := time.Now().Add(meaningVectorClusterWait); ; time.Sleep(50 * time.Millisecond) {
			var past bool
			if err := db.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot()) > $1::text::xid8`, horizon).Scan(&past); err != nil {
				return err
			}
			if past {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("the oldest running transaction stayed at the first try's horizon %s", horizon)
			}
		}
		return &pgmigrate.DeadlockWithMaintenanceError{Migration: "meaning vector index meaning_vectors_p_labl" + MeaningVectorGraphSuffix,
			Err: errors.New("deadlock detected: the test's fault on the first try")}
	}
	buildLabelGraph(t, db)
	if len(horizons) != 2 {
		t.Fatalf("the build ran %d tries with the horizons %v, want 2: the first ended in the deadlock and the second built the graph", len(horizons), horizons)
	}
	var recorded string
	if err := db.Pool.QueryRow(ctx, `select b.horizon::text from meaning_vectors_graph_builds b
		 where b.partition_oid = 'meaning_vectors_p_labl'::regclass`).Scan(&recorded); err != nil {
		t.Fatalf("read LABL's first-build record: %v", err)
	}
	if recorded != strconv.FormatUint(horizons[1], 10) || horizons[1] <= horizons[0] {
		t.Errorf("the build recorded the horizon %s, its tries read %v; want the second try's, past the first's", recorded, horizons)
	}
}

// TestTheGraphlessMarkWaitsForItsRowsRepairsAndLeavesGraphedPartitions holds
// MarkGraphlessMeaningVectorDirtyRows to marking a row of a partition with no graph only once the
// repairs its transaction queued have swept, as the clean marks a partition's rows, and never a row
// of a partition with a graph, whose rows the clean marks: a comment of graphless LABL is
// soft-deleted, and its row is unmarked while its repair is queued; once the repair has swept, the
// hide's row and the repair's are marked. With LABL's graph built, a new row is left unmarked; the
// control is the clean, which marks it.
func TestTheGraphlessMarkWaitsForItsRowsRepairsAndLeavesGraphedPartitions(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, window := commentWithoutGraph(t, db)
	hideComment(t, db, comment)
	unmarked := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_dirty where project_key = 'LABL' and clean_after is null`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if marked, err := db.MarkGraphlessMeaningVectorDirtyRows(ctx); err != nil || marked != 0 || unmarked() == 0 {
		t.Fatalf("with the hide's repair of %s queued the graphless mark marked %d rows (%v), leaving %d unmarked; want none marked", window, marked, err, unmarked())
	}
	repairAll(t, db)
	if marked, err := db.MarkGraphlessMeaningVectorDirtyRows(ctx); err != nil || marked == 0 || unmarked() != 0 {
		t.Fatalf("once the repair swept the graphless mark marked %d rows (%v), leaving %d unmarked; want every row marked", marked, err, unmarked())
	}
	buildLabelGraph(t, db)
	execFixture(t, ctx, db, "mark LABL dirty again", `insert into meaning_vectors_dirty (project_key, copies) values ('LABL', 0)`)
	if marked, err := db.MarkGraphlessMeaningVectorDirtyRows(ctx); err != nil || marked != 0 || unmarked() != 1 {
		t.Fatalf("with LABL's graph built the graphless mark marked %d rows (%v), leaving %d unmarked; want the new row left unmarked", marked, err, unmarked())
	}
	if _, err := db.CleanMeaningVectorPartition(ctx, labelIndex(t, db)); err != nil || unmarked() != 0 {
		t.Errorf("control: the clean of LABL left %d rows unmarked (%v), want none", unmarked(), err)
	}
}

// commentWithoutGraph seeds a comment on LABL-1 with one window and makes LABL's partition, with no
// graph, then forgets the dirty rows and repairs the fixture wrote. It answers the comment's id and
// its window's id.
func commentWithoutGraph(t *testing.T, db *Store) (comment, window string) {
	t.Helper()
	ctx := context.Background()
	if err := db.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('LABL-1', '{"kind":"user","id":"alice"}', 'A remark.') returning id::text`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	window = "comment/" + comment + "#b1"
	execFixture(t, ctx, db, "take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
	execFixture(t, ctx, db, "embed the comment's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('comment_block', $1, 'text', 'h', 'h', `+firstAxisVector("1")+`, 'model', now())`, window)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
	return comment, window
}

// heldByOtherLogin connects as another login, lets it read LABL's partition, and answers its
// repeatable-read transaction, its snapshot and its transaction ID taken (inFlightOf).
func heldByOtherLogin(t *testing.T, db *Store) pgx.Tx {
	t.Helper()
	other := testdb.OtherLogin(t, db.Pool.Config().ConnConfig)
	execFixture(t, context.Background(), db, "let the other login read LABL's partition", `grant select on meaning_vectors_p_labl to `+other.Config().User)
	return inFlightOf(t, other)
}

// repairAll runs the owner repairs until none is queued.
func repairAll(t *testing.T, db *Store) {
	t.Helper()
	ctx := context.Background()
	queued := func() int { return repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`) }
	for deadline := time.Now().Add(2 * time.Minute); queued() != 0; time.Sleep(100 * time.Millisecond) {
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the repairs never finished: %d queued", queued())
		}
	}
}

// cleanHeldThenCleaned holds the clean of LABL, while held, a transaction that took its ID before
// the copy's delete (inFlightOf) and whose snapshot can still see the copy, is open, to
// MeaningVectorCleanHeld, and a rebuild recorded while held is open to cleaning nothing: its
// horizon is held's ID at most, below the mark, which is past the write that deleted the copy.
// Marked by the dirty row's own ID, the clean would take that horizon as past the mark. Once held
// ends, the clean wants a rebuild, and one recorded past the mark cleans LABL, the control that the
// clean can pass (cleanedPast).
func cleanHeldThenCleaned(t *testing.T, db *Store, held pgx.Tx, seen func() int) {
	t.Helper()
	ctx := context.Background()
	if n := seen(); n != 1 {
		t.Fatalf("the other login's snapshot sees %d copies in LABL, want 1, so this reads nothing", n)
	}
	hiddenAtTheCap(t, db)
	ownByUpkeep(t, db, "LABL")
	index := labelIndex(t, db)
	if index.RepairsPending || !index.OutOfSearch {
		t.Fatalf("LABL reads %+v; want it out of search and waiting on no repair", index)
	}
	clean, err := db.CleanMeaningVectorPartition(ctx, index)
	if err != nil || clean.Outcome != MeaningVectorCleanHeld {
		t.Errorf("with the other login's transaction in flight, LABL (dirty rows %v through xid %d) cleaned to %+v, %v; want MeaningVectorCleanHeld",
			index.Dirty, index.DirtyThrough, clean, err)
	}
	horizon := recordUpkeepRebuildAt(t, db, "LABL", transactionIDOf(t, held))
	if again, err := db.CleanMeaningVectorPartition(ctx, labelIndex(t, db)); err != nil || again.Outcome == MeaningVectorCleaned {
		t.Errorf("with the other login's transaction in flight, a rebuild at horizon %d cleaned LABL: %+v, %v; want it held below the mark",
			horizon, again, err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	cleanedPast(t, db)
}

// TestAReEmbedAfterADeletedMarkKeepsItsPartitionDirtyWhileASnapshotSeesTheCopy holds a pass to
// leaving LABL out of search while a transaction that can still see a copy the embed worker's write
// deleted, for a document marked deleted, is in flight: a document is edited, then marked deleted,
// which marks LABL dirty with its one copy and queues the repair; another login takes a snapshot
// and a transaction ID (inFlightOf); the embed worker writes the edit's new vector, and
// meaning_vectors_sync, finding no readable owner, deletes the copy LABL's label names; the repair
// then deletes nothing. The write committed before the clean marked the row, so the mark is past it,
// and the clean must leave LABL held, a rebuild recorded meanwhile cleaning nothing, while that
// transaction is open, and clean it once it ends and a rebuild passes the mark. Marked by the row's
// own xid, LABL would clean with the copy left.
func TestAReEmbedAfterADeletedMarkKeepsItsPartitionDirtyWhileASnapshotSeesTheCopy(t *testing.T) {
	t.Parallel()
	const document = "60606060-6060-4606-8606-606060606060"
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	exec("embed the document's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', $1 || '#b1', 'text', 'h', 'h', `+firstAxisVector("1")+`, 'model', now())`, document)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	exec("forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
	if label, _ := projectKeyOf(t, db, "document_block", document+"#b1"); label != "LABL" {
		t.Fatalf("the document's window is labelled %q, want LABL", label)
	}
	exec("edit the document's window", `update embeddings set text_snapshot = 'text, edited', content_hash = 'h2' where kind = 'document_block' and id = $1 || '#b1'`, document)
	exec("mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, document)
	held := heldByOtherLogin(t, db)
	defer func() { _ = held.Rollback(ctx) }()
	exec("write the edit's new vector, as the embed worker does", `update embeddings
		set embedding = ('[0,1,' || array_to_string(array_fill(0::real, array[1534]), ',') || ']')::vector, embedded_hash = 'h2', embedded_at = now()
		where kind = 'document_block' and id = $1 || '#b1'`, document)
	var left int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind = 'document_block'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after the new vector LABL holds %d copies of the document (error %v), want 0", left, err)
	}
	repairAll(t, db)
	cleanHeldThenCleaned(t, db, held, func() int {
		var n int
		if err := held.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind = 'document_block'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	})
}

// TestAStaleCopyDeletedByAnotherWriteKeepsItsPartitionDirty holds a pass to leaving LABL out of
// search while a transaction that can still see a hidden owner's copy the windows' delete trigger
// deleted is in flight: LABL-1 moves to OTHR, which marks LABL dirty with its comment's copy and
// queues the repairs; another login takes a snapshot and a transaction ID (inFlightOf); the issue's
// comment is then soft-deleted with its windows, and the delete trigger deletes the comment's copy
// from LABL, the partition its windows' label names, while the soft delete marks only OTHR. The
// clean must leave LABL held while that transaction is open: the delete committed before the clean
// marked the row, so the mark is past it.
func TestAStaleCopyDeletedByAnotherWriteKeepsItsPartitionDirty(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	exec("seed the other project", `insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice@d.example')`)
	var comment string
	if err := db.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('LABL-1', '{"kind":"user","id":"alice"}', 'A remark.') returning id::text`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	exec("take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
	exec("embed the comment's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('comment_block', 'comment/' || $1 || '#b1', 'text', 'h', 'h', `+firstAxisVector("1")+`, 'model', now())`, comment)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	exec("forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
	if label, _ := projectKeyOf(t, db, "comment_block", "comment/"+comment+"#b1"); label != "LABL" {
		t.Fatalf("the comment's window is labelled %q, want LABL", label)
	}
	exec("move the issue to OTHR", `update issues set project_key = 'OTHR' where key = 'LABL-1'`)
	held := heldByOtherLogin(t, db)
	defer func() { _ = held.Rollback(ctx) }()
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, comment)
		return err
	}); err != nil {
		t.Fatalf("soft-delete the comment with its windows: %v", err)
	}
	repairAll(t, db)
	cleanHeldThenCleaned(t, db, held, func() int {
		var n int
		if err := held.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind = 'comment_block'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	})
}

// commentWithAWindow seeds a comment on LABL-1 with one window embedded at a vector whose first
// axis is first, makes LABL's partition and builds its graph, then forgets the dirty rows and repairs
// the fixture wrote. It answers the comment's id and its window's id.
func commentWithAWindow(t *testing.T, db *Store, first string) (comment, window string) {
	t.Helper()
	ctx := context.Background()
	if err := db.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('LABL-1', '{"kind":"user","id":"alice"}', 'A remark.') returning id::text`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	window = "comment/" + comment + "#b1"
	execFixture(t, ctx, db, "take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
	execFixture(t, ctx, db, "embed the comment's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('comment_block', $1, 'text', 'h', 'h', `+firstAxisVector(first)+`, 'model', now())`, window)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
	return comment, window
}

// firstAxisVector is a 1,536-axis vector literal whose first axis is first and every other axis 0.
func firstAxisVector(first string) string {
	return `('[` + first + `,' || array_to_string(array_fill(0::real, array[1535]), ',') || ']')::vector`
}

// xidOf is the top-level transaction id tx holds, taking one where it holds none.
func xidOf(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var xid string
	if err := tx.QueryRow(context.Background(), `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	return xid
}

// heldWhileThenCleaned holds the clean of LABL, read while inFlight (another login's write
// transaction, xid taken between the hide's and the copy delete's) is open, to
// MeaningVectorCleanHeld, and a rebuild recorded meanwhile, its horizon inFlight's xid at most,
// below the copy delete's, to cleaning nothing; then, once inFlight ends, to wanting a rebuild and
// to MeaningVectorCleaned once one is recorded past the mark, the control that a partition still
// cleans once the transaction in flight ends (cleanedPast).
func heldWhileThenCleaned(t *testing.T, db *Store, inFlight pgx.Tx, xids string) {
	t.Helper()
	ctx := context.Background()
	repairAll(t, db)
	hiddenAtTheCap(t, db)
	ownByUpkeep(t, db, "LABL")
	index := labelIndex(t, db)
	if index.RepairsPending || !index.OutOfSearch {
		t.Fatalf("LABL reads %+v; want it out of search and no repair pending", index)
	}
	clean, err := db.CleanMeaningVectorPartition(ctx, index)
	if err != nil || clean.Outcome != MeaningVectorCleanHeld {
		t.Errorf("with a transaction in flight that took its xid between the hide's and the copy delete's (%s), LABL (dirty rows %v through xid %d) cleaned to %+v, %v; want MeaningVectorCleanHeld",
			xids, index.Dirty, index.DirtyThrough, clean, err)
	}
	horizon := recordUpkeepRebuildAt(t, db, "LABL", transactionIDOf(t, inFlight))
	if again, err := db.CleanMeaningVectorPartition(ctx, labelIndex(t, db)); err != nil || again.Outcome == MeaningVectorCleaned {
		t.Errorf("with the transaction in flight (%s) a rebuild at horizon %d cleaned LABL: %+v, %v; want it held below the mark %d", xids, horizon, again, err, clean.Mark)
	}
	if err := inFlight.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	cleanedPast(t, db)
}

// TestAnOlderHideCommittedAfterANewerReEmbedKeepsItsPartitionHeld holds the clean where xids are
// not taken in commit order. A soft delete H takes its xid first; another login's
// write transaction T takes the next one and stays open; the embed worker's write W replaces the
// comment's copy while H is uncommitted, so the comment is still readable to it and its replacement
// delete writes no dirty row, and commits; H then deletes the windows, marks LABL dirty under its
// own, older xid, and commits. A rebuild beginning while T runs has a horizon past H, the newest
// dirty xid, but not past W, so W's dead copy could stay in its graph. The clean must answer held,
// and such a rebuild clean nothing, by the mark, the xmax of the snapshot the row was marked in,
// which is past W. The control: once T ends and a rebuild passes the mark, LABL cleans.
func TestAnOlderHideCommittedAfterANewerReEmbedKeepsItsPartitionHeld(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, window := commentWithAWindow(t, db, "1")
	execFixture(t, ctx, db, "edit the comment: its window owes a new vector", `update embeddings set text_snapshot = 'new text', content_hash = 'h2' where kind = 'comment_block' and id = $1`, window)
	hide, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hide.Rollback(ctx) }()
	hideXID := xidOf(t, hide)
	if _, err := hide.Exec(ctx, `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment); err != nil {
		t.Fatal(err)
	}
	inFlight, err := testdb.OtherLogin(t, db.Pool.Config().ConnConfig).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inFlight.Rollback(ctx) }()
	inFlightXID := xidOf(t, inFlight)
	var embedXID string
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		embedXID = xidOf(t, tx)
		_, err := tx.Exec(ctx, `update embeddings set embedding = `+firstAxisVector("0.5")+`, embedded_hash = 'h2', embedded_at = now() where kind = 'comment_block' and id = $1`, window)
		return err
	}); err != nil {
		t.Fatalf("the embed worker's write: %v", err)
	}
	if _, err := hide.Exec(ctx, `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, comment); err != nil {
		t.Fatal(err)
	}
	if err := hide.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// The other login's next statement takes a snapshot after the hide's commit, so it holds its
	// xid and no older snapshot.
	if _, err := inFlight.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	heldWhileThenCleaned(t, db, inFlight, fmt.Sprintf("hide %s, in flight %s, embed write %s", hideXID, inFlightXID, embedXID))
}

// TestAHideCommittedBetweenTheSyncsCheckAndItsDeleteKeepsItsPartitionHeld builds a race
// deterministically: meaning_vectors_sync reads the owner's project in one statement and deletes
// the replaced copy in a later one. The embed worker's write W reads the comment as readable (the
// soft delete H, xid older, is uncommitted), then waits for its replacement delete on a row lock a
// third transaction holds on the copy; H commits, marking LABL dirty under its older xid; the lock
// is released and W deletes the copy, its insert of a new copy now finding the comment hidden, and
// commits with no dirty row. Another login's transaction T, xid between H's and W's, stays open.
// The clean must answer held, and a rebuild beginning while T runs clean nothing; marked by H's xid
// alone, such a rebuild would clean LABL with W's dead copy in its graph. The control: once T ends
// and a rebuild passes the mark, LABL cleans.
func TestAHideCommittedBetweenTheSyncsCheckAndItsDeleteKeepsItsPartitionHeld(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, window := commentWithAWindow(t, db, "1")
	hide, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hide.Rollback(ctx) }()
	hideXID := xidOf(t, hide)
	if _, err := hide.Exec(ctx, `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment); err != nil {
		t.Fatal(err)
	}
	locker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback(ctx) }()
	var locked int
	if err := locker.QueryRow(ctx, `select count(*) from (select 1 from meaning_vectors_p_labl where kind = 'comment_block' and id = $1 for update) l`, window).Scan(&locked); err != nil || locked != 1 {
		t.Fatalf("lock the comment's copy: %d rows, %v", locked, err)
	}
	inFlight, err := testdb.OtherLogin(t, db.Pool.Config().ConnConfig).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inFlight.Rollback(ctx) }()
	inFlightXID := xidOf(t, inFlight)
	embed, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer embed.Release()
	var embedPID int32
	if err := embed.QueryRow(ctx, `select pg_backend_pid()`).Scan(&embedPID); err != nil {
		t.Fatal(err)
	}
	type written struct {
		xid string
		err error
	}
	done := make(chan written, 1)
	go func() {
		var w written
		w.err = pgx.BeginFunc(ctx, embed, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&w.xid); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update embeddings set embedding = `+firstAxisVector("0.5")+`, embedded_at = now() where kind = 'comment_block' and id = $1`, window)
			return err
		})
		done <- w
	}()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select coalesce((select (`+lockwaittest.WaitingOn("transactionid")+` or `+lockwaittest.WaitingOn("tuple")+`)
			and query like 'update embeddings%' from pg_stat_activity where pid = $1), false)`, embedPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the embed write never waited on the copy's row lock, so this reads nothing of the sync's delete")
		}
	}
	if err := hide.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	w := <-done
	if w.err != nil {
		t.Fatalf("the embed worker's write: %v", w.err)
	}
	var left, dirtyByEmbed int
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from meaning_vectors_p_labl where kind = 'comment_block'),
		(select count(*) from meaning_vectors_dirty where xid::text = $1)`, w.xid).Scan(&left, &dirtyByEmbed); err != nil {
		t.Fatal(err)
	}
	if left != 0 || dirtyByEmbed != 0 {
		t.Fatalf("after the embed write LABL holds %d copies of the comment and the write marked %d dirty rows; want 0 and 0, the interleaving N2 names", left, dirtyByEmbed)
	}
	if _, err := inFlight.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	heldWhileThenCleaned(t, db, inFlight, fmt.Sprintf("hide %s, in flight %s, embed write %s", hideXID, inFlightXID, w.xid))
}

// TestACopyDeleteInFlightKeepsItsOwnersRepairUnswept holds why the embeddings triggers that delete a
// hidden owner's copy (meaning_vectors_sync, and the statement triggers of a windows delete and of
// a cleared vector) need to write no dirty row: such a delete runs in a write to the owner's
// embeddings rows, which holds their row locks and the deleted copy's until it commits, so the
// repair the hiding write queued cannot sweep while it is in flight, and a pass, which marks the
// partition's rows only after that sweep, marks them only after the write has committed, at an
// xmax past it. For each of the three triggers, written as the dispatch login and as another login
// (whose write the repair's wait for older transactions of the dispatch login does not cover, so
// the row locks alone hold the sweep): a comment is soft-deleted, then the write deletes its copy
// and stays open. A repair pass leaves the repair unswept, and the read finds it pending. Once the
// write commits, the repair sweeps, the clean's mark is past the write's xid, and a rebuild past
// the mark cleans LABL.
func TestACopyDeleteInFlightKeepsItsOwnersRepairUnswept(t *testing.T) {
	t.Parallel()
	for _, path := range []struct{ name, write string }{
		{"sync", `update embeddings set embedding = ` + firstAxisVector("0.5") + `, embedded_at = now() where kind = 'comment_block' and id = $1`},
		{"delete_stmt", `delete from embeddings where kind = 'comment_block' and id = $1`},
		{"clear_stmt", `update embeddings set embedding = null, model = null where kind = 'comment_block' and id = $1`},
	} {
		for _, login := range []string{"the dispatch login", "another login"} {
			t.Run(path.name+", "+login, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := context.Background()
				comment, window := commentWithAWindow(t, db, "1")
				execFixture(t, ctx, db, "hide the comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment)
				var write pgx.Tx
				var err error
				if login == "another login" {
					other := testdb.OtherLogin(t, db.Pool.Config().ConnConfig)
					execFixture(t, ctx, db, "let the other login write", `grant all on all tables in schema public to `+other.Config().User+`; grant all on all sequences in schema public to `+other.Config().User)
					write, err = other.Begin(ctx)
				} else {
					write, err = db.Pool.Begin(ctx)
				}
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = write.Rollback(ctx) }()
				writeXID := xidOf(t, write)
				if _, err := write.Exec(ctx, path.write, window); err != nil {
					t.Fatalf("the write: %v", err)
				}
				var left int
				if err := write.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where owner_id = $1`, comment).Scan(&left); err != nil || left != 0 {
					t.Fatalf("in the write's own view LABL still holds %d copies of the comment (%v), so the write deleted none", left, err)
				}
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
					t.Fatal(err)
				}
				if during := labelIndex(t, db); !during.RepairsPending {
					t.Fatalf("while the write (xid %s) is in flight the read finds no repair pending (dirty rows %v): a pass could clean LABL before the write commits", writeXID, during.Dirty)
				}
				if err := write.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				repairAll(t, db)
				written, err := strconv.ParseUint(writeXID, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				hiddenAtTheCap(t, db)
				ownByUpkeep(t, db, "LABL")
				if _, clean := cleanPast(t, db); clean.Mark <= written {
					t.Errorf("after the write committed the clean's mark is %d, not past the write's xid %d", clean.Mark, written)
				}
				cleanedPast(t, db)
			})
		}
	}
}

// meaningVectorWritesSQL answers how many rows the backend that runs it has deleted, updated and
// inserted in the partitions of meaning_vectors, and inserted in meaning_vectors_dirty, by
// pg_stat_get_xact_*. On PostgreSQL 15 and later those read the backend's pending counts, which also
// hold the counts of its earlier transactions until the backend flushes them (at most once a
// second, while idle), so a transaction's own writes are the difference of two reads made in it,
// one before them and one after: nothing flushes inside a transaction.
const meaningVectorWritesSQL = `select coalesce(sum(pg_stat_get_xact_tuples_deleted(h.inhrelid) + pg_stat_get_xact_tuples_updated(h.inhrelid)), 0)::bigint,
	       coalesce(sum(pg_stat_get_xact_tuples_inserted(h.inhrelid)), 0)::bigint,
	       pg_stat_get_xact_tuples_inserted('public.meaning_vectors_dirty'::regclass)
	  from pg_inherits h where h.inhparent = 'public.meaning_vectors'::regclass`

// TestAWriteAfterTheSweepDeletesNoCopyOfAHiddenOwner holds why a copy delete outside the repair needs
// no dirty row once the hiding write's repair has swept, the case the five dirty-row inserts of an
// earlier round covered: H soft-deletes a comment and queues its repair, the repair sweeps the
// comment's copy out of LABL, and a clean past a rebuild deletes LABL's rows, so a search walks it.
// Then, while another login holds a snapshot taken before it, a write W to the comment's window
// runs: a re-embed through meaning_vectors_sync, the windows' delete
// (meaning_vectors_embedding_delete_stmt) or the vector's clear
// (meaning_vectors_embedding_clear_stmt). No partition holds a copy of the comment after the sweep,
// in the other login's snapshot or in W's view; W deletes, replaces and inserts no copy, in any
// partition, and writes no dirty row; and after W commits LABL is still clean. So W leaves no dead
// graph entry for that snapshot to keep, and nothing to mark. The test fails where a copy of the
// hidden owner survives the sweep or W writes one. The control, before H: a re-embed of the
// readable comment through the same sync replaces its copy, and the counters W reads count that
// write.
func TestAWriteAfterTheSweepDeletesNoCopyOfAHiddenOwner(t *testing.T) {
	t.Parallel()
	for _, path := range []struct{ name, write string }{
		{"sync", `update embeddings set embedding = ` + firstAxisVector("0.5") + `, embedded_at = now() where kind = 'comment_block' and id = $1`},
		{"delete_stmt", `delete from embeddings where kind = 'comment_block' and id = $1`},
		{"clear_stmt", `update embeddings set embedding = null, model = null where kind = 'comment_block' and id = $1`},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			comment, window := commentWithAWindow(t, db, "1")
			copies := func(q interface {
				QueryRow(context.Context, string, ...any) pgx.Row
			}) int {
				t.Helper()
				var n int
				if err := q.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'comment_block' and owner_id = $1`, comment).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			// writes runs statement in a transaction and answers what it wrote to the partitions and
			// to meaning_vectors_dirty, read as the difference of the counters before and after it in
			// that transaction (meaningVectorWritesSQL), with the comment's copies in its own view,
			// then commits.
			writes := func(statement string) (changed, inserted, dirty int64, seen int) {
				t.Helper()
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				var changedBefore, insertedBefore, dirtyBefore int64
				if err := tx.QueryRow(ctx, meaningVectorWritesSQL).Scan(&changedBefore, &insertedBefore, &dirtyBefore); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, statement, window); err != nil {
					t.Fatalf("the write: %v", err)
				}
				if err := tx.QueryRow(ctx, meaningVectorWritesSQL).Scan(&changed, &inserted, &dirty); err != nil {
					t.Fatal(err)
				}
				changed, inserted, dirty = changed-changedBefore, inserted-insertedBefore, dirty-dirtyBefore
				seen = copies(tx)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				return changed, inserted, dirty, seen
			}
			if changed, inserted, _, seen := writes(`update embeddings set embedding = ` + firstAxisVector("0.9") + `, embedded_at = now() where kind = 'comment_block' and id = $1`); changed+inserted == 0 || seen != 1 {
				t.Fatalf("control: a re-embed of the readable comment changed %d and inserted %d copies and left %d in its view; want its copy replaced", changed, inserted, seen)
			}
			execFixture(t, ctx, db, "hide the comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment)
			repairAll(t, db)
			if n := copies(db.Pool); n != 0 {
				t.Fatalf("after the hide's repair %d copies of the comment survive the sweep", n)
			}
			hiddenAtTheCap(t, db)
			cleanedPast(t, db)
			other := testdb.OtherLogin(t, db.Pool.Config().ConnConfig)
			execFixture(t, ctx, db, "let the other login read", `grant select on all tables in schema public to `+other.Config().User)
			held := snapshotOf(t, other)
			defer func() { _ = held.Rollback(ctx) }()
			if n := copies(held); n != 0 {
				t.Fatalf("the other login's snapshot from before the write sees %d copies of the comment", n)
			}
			changed, inserted, dirty, seen := writes(path.write)
			if changed != 0 || inserted != 0 || dirty != 0 || seen != 0 {
				t.Errorf("the write after the sweep deleted or replaced %d copies, inserted %d and %d dirty rows, and left %d copies of the hidden comment in its view; want none of each",
					changed, inserted, dirty, seen)
			}
			if n := copies(db.Pool); n != 0 {
				t.Errorf("after the write %d copies of the hidden comment stand", n)
			}
			if after := labelIndex(t, db); len(after.Dirty) != 0 || after.RepairsPending {
				t.Errorf("after the write LABL reads dirty rows %v and a repair pending %t; want it still clean", after.Dirty, after.RepairsPending)
			}
		})
	}
}

// TestThePassesOwnSessionsHoldNoRepair holds the owner repair's wait for older transactions of the
// dispatch login to leaving out the prewarm pass's own sessions (MeaningVectorPassApplicationName):
// a transaction named for the pass, as each transaction of the partition and rows prewarms is
// (SetMeaningVectorPassApplicationName), stays open, and a repair queued and observed while it is
// open is claimed and done. The control, in the same run: an ordinary transaction of the dispatch
// login, older than a second repair's observation, still holds that repair until it ends. The
// partition's VACUUM is the index upkeep's, whose backend the wait leaves out by the command it runs
// (TestVacuumsAndConcurrentIndexBuildsHoldNoRepair).
func TestThePassesOwnSessionsHoldNoRepair(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, _ := commentWithAWindow(t, db, "1")
	pass, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pass.Rollback(ctx) }()
	if err := SetMeaningVectorPassApplicationName(ctx, pass); err != nil {
		t.Fatal(err)
	}
	if _, err := pass.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	queued := func() bool { return repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`) != 0 }
	repair := func(what string) {
		t.Helper()
		execFixture(t, ctx, db, what, `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('comment_block', 'comment/' || $1)`, comment)
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
			t.Fatal(err)
		}
	}
	repair("queue a repair while the pass's transaction is open")
	if queued() {
		t.Error("a repair observed while the pass's own transaction was open is still queued: the pass's session held it")
	}
	older, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = older.Rollback(ctx) }()
	if _, err := older.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	repair("queue a repair after an ordinary transaction began")
	if !queued() {
		t.Error("control: a repair observed after an ordinary transaction of the dispatch login began was claimed while that transaction stayed open")
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
		t.Fatal(err)
	}
	if queued() {
		t.Error("control: once the ordinary transaction ended the repair is still queued")
	}
	if err := pass.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}
