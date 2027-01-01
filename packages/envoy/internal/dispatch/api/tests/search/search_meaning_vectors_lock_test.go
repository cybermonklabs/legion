//go:build testhooks

package search_test

import (
	"context"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func ownConnection(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}

type heldSearch struct {
	release func()
	answer  <-chan *httptest.ResponseRecorder
}

func holdSearchBeforeItsWalk(t *testing.T, w *vectorArmWorld, target string) heldSearch {
	t.Helper()
	reached, proceed := make(chan struct{}), make(chan struct{})
	var first, released sync.Once
	w.served.BeforeMeaningItem = func(context.Context, core.MeaningItemSeenForTest) []string {
		first.Do(func() { close(reached) })
		<-proceed
		return nil
	}
	release := func() { released.Do(func() { close(proceed) }) }
	testcleanup.Add(t, release)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- apitest.ServeSearch(w.handler, apitest.SearchAs(target, "alice", "")) }()
	testwait.Receive(t, "the search to read its reach and take its first item", reached)
	return heldSearch{release: release, answer: answer}
}

type rebuild struct {
	pid   uint32
	ended <-chan struct{}
	err   *error
}

func startRebuild(t *testing.T, database *store.Store, statement string) rebuild {
	t.Helper()
	conn := ownConnection(t, database)
	var pid uint32
	if err := conn.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended, failed := make(chan struct{}), new(error)
	go func() {
		defer close(ended)
		_, *failed = conn.Exec(ctx, statement)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-ended
	})
	return rebuild{pid: pid, ended: ended, err: failed}
}

func (r rebuild) finished() (bool, error) {
	select {
	case <-r.ended:
		return true, *r.err
	default:
		return false, nil
	}
}

func (r rebuild) wait(t *testing.T, what string) error {
	t.Helper()
	testwait.Receive(t, what, r.ended)
	return *r.err
}

func (w *vectorArmWorld) searchAnswerOf(t *testing.T, target string, held heldSearch) (comments, documents []string, shape, degraded string) {
	t.Helper()
	held.release()
	return w.markedAnswer(t, target, unindexedKindsAnswerOf(t, target, testwait.Receive(t, "the held search's answer", held.answer)))
}

func TestARebuildInPlaceWaitsForASearchThatReadItsGraph(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, project, statement string }{
		{"REINDEX", "VRIX", `reindex index public.` + store.MeaningGraphName("meaning_vectors_p_vrix", "comment")},
		{"VACUUM FULL", "VVFL", `vacuum full public.meaning_vectors_p_vvfl`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.project)
			graphs(t, w.database)
			w.prewarm(t, row.project)
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			held := holdSearchBeforeItsWalk(t, w, target)
			r := startRebuild(t, w.database, row.statement)
			if finished := testwait.Until(t, row.name+" to wait for the search or to finish", func() (bool, bool) {
				if finished, err := r.finished(); finished {
					if err != nil {
						t.Fatalf("%s: %v", row.statement, err)
					}
					return true, true
				}
				var waits bool
				if err := w.database.Pool.QueryRow(context.Background(), `select coalesce((select wait_event_type = 'Lock'
					from pg_stat_activity where pid = $1), false)`, r.pid).Scan(&waits); err != nil {
					t.Fatalf("read whether %s waits for a lock: %v", row.name, err)
				}
				return false, waits
			}); finished {
				t.Errorf("%s finished while the search had read its graph and not yet walked it", row.name)
			}
			comments, documents, shape, degraded := w.searchAnswerOf(t, target, held)
			if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) || shape != searchkit.SearchShapeMeaningScopedForTest+searchkit.SearchShapeVectorsForTest || degraded != "" {
				t.Errorf("the search answered the comments %v and documents %v with shape %q marked %q, want %s and %s by meaning with %q, unmarked",
					comments, documents, shape, degraded, w.comment, w.document, searchkit.SearchShapeMeaningScopedForTest+searchkit.SearchShapeVectorsForTest)
			}
			if err := r.wait(t, row.name+" to finish once the search ended"); err != nil {
				t.Fatalf("%s: %v", row.statement, err)
			}
		})
	}
}

func TestASearchWalksNoGraphAConcurrentReindexSwapsInAfterItsRead(t *testing.T) {
	t.Parallel()
	const project = "VRCC"
	graph := "public." + store.MeaningGraphName("meaning_vectors_p_vrcc", "comment")
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	w.prewarm(t, project)
	ctx := context.Background()
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
	graphOID := func() uint32 {
		t.Helper()
		var oid *uint32
		if err := w.database.Pool.QueryRow(ctx, `select to_regclass($1)::oid`, graph).Scan(&oid); err != nil || oid == nil {
			t.Fatalf("read the OID of %s: %v", graph, err)
		}
		return *oid
	}
	phase := func() string {
		t.Helper()
		var phase string
		if err := w.database.Pool.QueryRow(ctx, `select coalesce((select phase from pg_stat_progress_create_index
			 where datid = (select oid from pg_database where datname = current_database())
			   and relid = 'public.meaning_vectors_p_vrcc'::regclass), '')`).Scan(&phase); err != nil {
			t.Fatalf("read the rebuild's phase: %v", err)
		}
		return phase
	}
	read := graphOID()
	older, err := ownConnection(t, w.database).BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = older.Rollback(context.Background()) })
	if _, err := older.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("take the older snapshot: %v", err)
	}
	r := startRebuild(t, w.database, `reindex index concurrently `+graph)
	testwait.Until(t, "REINDEX CONCURRENTLY to wait for the older snapshot", func() (string, bool) {
		if finished, err := r.finished(); finished {
			t.Fatalf("REINDEX CONCURRENTLY ended (error %v) while an older snapshot was open", err)
		}
		now := phase()
		return now, now == "waiting for old snapshots"
	})
	held := holdSearchBeforeItsWalk(t, w, target)
	if err := older.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	swapped := testwait.Until(t, "REINDEX CONCURRENTLY to swap the new graph in", func() (uint32, bool) {
		now := graphOID()
		return now, now != read
	})
	t.Logf("REINDEX CONCURRENTLY swapped %s from OID %d to %d while the search held between its read and its walk", graph, read, swapped)
	comments, documents, shape, degraded := w.searchAnswerOf(t, target, held)
	if len(comments) != 0 || !slices.Equal(documents, []string{w.document}) {
		t.Errorf("the search answered the comments %v and documents %v with shape %q, want no comment and %s: it walked the comment graph REINDEX CONCURRENTLY swapped in after its read, which no pass recorded, or left out a slice whose graph stood",
			comments, documents, shape, w.document)
	}
	if degraded != contracts.SearchDegradedMeaningPartial {
		t.Errorf("the search whose comment walk the swap kept out answered marked %q, want meaning_partial", degraded)
	}
	if err := r.wait(t, "REINDEX CONCURRENTLY to finish once the search ended"); err != nil {
		t.Fatalf("REINDEX CONCURRENTLY: %v", err)
	}
	w.prewarm(t, project)
	if comments, documents, shape := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) ||
		shape != searchkit.SearchShapeMeaningScopedForTest+searchkit.SearchShapeVectorsForTest {
		t.Fatalf("control: after the pass that read the new graph the search answered the comments %v and documents %v with shape %q", comments, documents, shape)
	}
}

// TestASearchHoldsUpAMigrationOfTheQueueAndNoWrite holds a search before its walk. A write of
// embedding_queue, as the embedder's and the search upkeep's, must then take its table lock, and a
// migration's exclusive lock must wait for the search on embedding_queue as on embeddings, and no
// longer.
func TestASearchHoldsUpAMigrationOfTheQueueAndNoWrite(t *testing.T) {
	t.Parallel()
	const project = "VQLK"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	w.prewarm(t, project)
	held := holdSearchBeforeItsWalk(t, w, "/api/v1/search/results?"+url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode())
	conn := ownConnection(t, w.database)
	lock := func(table, mode, wait string) error {
		_, err := conn.Exec(t.Context(), "begin; set local lock_timeout = '"+wait+"'; lock table public."+table+" in "+mode+" mode")
		if _, ended := conn.Exec(t.Context(), "rollback"); ended != nil {
			t.Fatalf("end the lock of %s: %v", table, ended)
		}
		return err
	}
	tables := []string{"embeddings", "embedding_queue"}
	for _, table := range tables {
		if err := lock(table, "row exclusive", "200ms"); err != nil {
			t.Errorf("a write's lock of %s beside the held search: %v", table, err)
		}
		if err := lock(table, "access exclusive", "200ms"); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Errorf("a migration's lock of %s beside the held search: %v, want it to wait past its bound (%s)", table, err, pgerrcode.LockNotAvailable)
		}
	}
	held.release()
	testwait.Receive(t, "the held search's answer", held.answer)
	for _, table := range tables {
		if err := lock(table, "access exclusive", "10s"); err != nil {
			t.Errorf("a migration's lock of %s once the search ended: %v", table, err)
		}
	}
}
