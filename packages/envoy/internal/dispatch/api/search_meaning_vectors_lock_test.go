package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A rebuild of a project's graph between a search's read of which graphs it walks
// (meaningVectorReachIn) and the statement that walks them: the search must not walk a graph no
// prewarm pass recorded. The fixture is search_meaning_vectors_test.go's.

// ownConnection is a connection of the test's own to database, outside the pool the server
// searches on, closed at the test's end.
func ownConnection(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}

// heldSearch is a search the test holds after its read of which graphs it walks and before the
// statement that walks them (holdSearchBeforeItsWalk): its backend, the function that lets it go
// on, and the channel its answer arrives on.
type heldSearch struct {
	pid     uint32
	release func()
	answer  <-chan *httptest.ResponseRecorder
}

// holdSearchBeforeItsWalk starts the search of target on w as alice and holds it once it has read
// which graphs it walks, before it walks them: a transaction of the test's own holds embeddings
// under ACCESS EXCLUSIVE, which the statement that walks reads and nothing the search runs before
// it does (the search_items drain a test server runs before each search writes search_items, so
// that table would hold the search before its read). It answers once the search's backend waits
// there and holds the lock the read took on meaning_vectors_residency, so the read has answered.
func holdSearchBeforeItsWalk(t *testing.T, w *vectorArmWorld, target string) heldSearch {
	t.Helper()
	ctx := context.Background()
	hold, err := ownConnection(t, w.database).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(ctx, `lock table embeddings in access exclusive mode`); err != nil {
		t.Fatalf("hold embeddings: %v", err)
	}
	release := func() { _ = hold.Commit(context.Background()) }
	testcleanup.Add(t, release)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- serveSearch(w.handler, searchAs(target, "alice", "")) }()
	pid := testwait.Until(t, "the search to read its graphs and wait for embeddings", func() (uint32, bool) {
		var pid uint32
		if err := w.database.Pool.QueryRow(ctx, `
			select coalesce((select l.pid from pg_locks l
			  where l.locktype = 'relation' and l.relation = 'embeddings'::regclass and not l.granted
			    and l.database = (select oid from pg_database where datname = current_database())
			    and exists (select from pg_locks r
			                 where r.pid = l.pid and r.locktype = 'relation' and r.granted and r.database = l.database
			                   and r.relation = 'meaning_vectors_residency'::regclass)
			  limit 1), 0)`).Scan(&pid); err != nil {
			t.Fatalf("read the search's backend: %v", err)
		}
		return pid, pid != 0
	})
	return heldSearch{pid: pid, release: release, answer: answer}
}

// rebuild is a rebuild statement running on a connection of the test's own: its backend, a
// channel closed once it has ended, and its error, which is set before that close.
type rebuild struct {
	pid   uint32
	ended <-chan struct{}
	err   *error
}

// startRebuild runs statement on a connection of its own and answers at once. The test's end
// cancels it where it is still running, and waits for it.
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

// finished reports whether r has ended, and its error where it has.
func (r rebuild) finished() (bool, error) {
	select {
	case <-r.ended:
		return true, *r.err
	default:
		return false, nil
	}
}

// wait waits for r to end and answers its error.
func (r rebuild) wait(t *testing.T, what string) error {
	t.Helper()
	testwait.Receive(t, what, r.ended)
	return *r.err
}

// searchAnswerOf reads the held search's answer once it is let go: its comments and documents,
// the shape its record names and its degraded mark, "" or meaning_partial; any other mark fails t.
func (w *vectorArmWorld) searchAnswerOf(t *testing.T, target string, held heldSearch) (comments, documents []string, shape, degraded string) {
	t.Helper()
	held.release()
	answer := unindexedKindsAnswerOf(t, target, testwait.Receive(t, "the held search's answer", held.answer))
	if answer.degraded != "" && answer.degraded != contracts.SearchDegradedMeaningPartial {
		t.Fatalf("%s answered degraded %q: its meaning statement did not answer", target, answer.degraded)
	}
	w.served.detached.Wait()
	return answer.hits["comment"], answer.hits["document"], oneSearchRecord(t, w.database, "id = $1::uuid", answer.record).Shape, answer.degraded
}

// TestARebuildInPlaceWaitsForASearchThatReadItsGraph holds a search that has read which graphs it
// walks to keeping a REINDEX of the graph and a VACUUM FULL of the partition, each of which writes
// a new file under the same OID, from landing before its walk: once the read has answered, the
// search holds ACCESS SHARE on the partition and its graph (and on no other partition, the default
// one among them), the rebuild started then waits for the search's backend, and the search walks
// the graph its read found recorded, finding the comment and the document by meaning with +vectors.
// The rebuild finishes after the search ends. The control is the read without the statement that
// takes those locks (meaningVectorLocksSQL): its only locks on the partition and the graph are
// pg_relation_size's, which end with the call, so the rebuild finishes while the search waits and
// the search's walk plans over the new file.
func TestARebuildInPlaceWaitsForASearchThatReadItsGraph(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, project, statement string }{
		{"REINDEX", "VRIX", `reindex index public.meaning_vectors_p_vrix_hnsw`},
		{"VACUUM FULL", "VVFL", `vacuum full public.meaning_vectors_p_vvfl`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.project)
			graphs(t, w.database)
			w.prewarm(t, row.project)
			partition := "meaning_vectors_p_" + strings.ToLower(row.project)
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			held := holdSearchBeforeItsWalk(t, w, target)
			var locks []string
			if err := w.database.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(c.relname || ' ' || l.mode order by c.relname, l.mode), '{}')
				  from pg_locks l join pg_class c on c.oid = l.relation
				 where l.pid = $1 and l.locktype = 'relation' and l.granted
				   and l.database = (select oid from pg_database where datname = current_database())
				   and c.relname like 'meaning_vectors_%' and c.relname not like 'meaning_vectors_residency%'`, held.pid).Scan(&locks); err != nil {
				t.Fatalf("read the search's locks: %v", err)
			}
			for _, want := range []string{partition + " AccessShareLock", partition + "_hnsw AccessShareLock"} {
				if !slices.Contains(locks, want) {
					t.Errorf("between its read and its walk the search holds %v, want %s among them", locks, want)
				}
			}
			if slices.ContainsFunc(locks, func(lock string) bool { return strings.HasPrefix(lock, "meaning_vectors_default ") }) {
				t.Errorf("the search holds %v, a lock on the default partition, which it does not walk", locks)
			}
			r := startRebuild(t, w.database, row.statement)
			if finished := testwait.Until(t, row.name+" to wait for the search or to finish", func() (bool, bool) {
				if finished, err := r.finished(); finished {
					if err != nil {
						t.Fatalf("%s: %v", row.statement, err)
					}
					return true, true
				}
				var waits bool
				if err := w.database.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`,
					held.pid, r.pid).Scan(&waits); err != nil {
					t.Fatalf("read what %s waits for: %v", row.name, err)
				}
				return false, waits
			}); finished {
				t.Errorf("%s finished while the search had read its graph and not yet walked it", row.name)
			}
			comments, documents, shape, degraded := w.searchAnswerOf(t, target, held)
			if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) || shape != searchShapeMeaningScoped+searchShapeVectors || degraded != "" {
				t.Errorf("the search answered the comments %v and documents %v with shape %q marked %q, want %s and %s by meaning with %q, unmarked",
					comments, documents, shape, degraded, w.comment, w.document, searchShapeMeaningScoped+searchShapeVectors)
			}
			if err := r.wait(t, row.name+" to finish once the search ended"); err != nil {
				t.Fatalf("%s: %v", row.statement, err)
			}
		})
	}
}

// TestASearchWalksNoGraphAConcurrentReindexSwapsInAfterItsRead holds a search to walking no graph
// that REINDEX CONCURRENTLY swaps in after the search read which graphs it walks. No lock a search
// can take keeps that swap out: it waits for transactions whose snapshot predates the rebuild's
// validation, so the search here begins after it (an older snapshot of the test's own holds the
// rebuild at "waiting for old snapshots" meanwhile), and the swap lands between the search's read
// and its walk. The rebuild then waits for the search before it marks the old graph dead, and the
// search's walks never start (meaningVectorGraphsGate): it finds neither the comment nor the
// document, which share no word with the query, as the statement of before the arms finds neither.
// The controls are the statement without meaningVectorGraphsGate, whose walk plans over the new
// graph and finds both, and the prewarm pass after the rebuild, after which the same search finds
// both.
func TestASearchWalksNoGraphAConcurrentReindexSwapsInAfterItsRead(t *testing.T) {
	t.Parallel()
	const project, graph = "VRCC", "public.meaning_vectors_p_vrcc_hnsw"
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
	if finished, err := r.finished(); finished || phase() != "waiting for readers before marking dead" {
		t.Errorf("once the swap landed REINDEX CONCURRENTLY had ended (%t, error %v) or was at %q, want it waiting for the search before it marks the old graph dead",
			finished, err, phase())
	}
	comments, documents, shape, degraded := w.searchAnswerOf(t, target, held)
	if len(comments) != 0 || len(documents) != 0 {
		t.Errorf("the search answered the comments %v and documents %v with shape %q: it walked the graph REINDEX CONCURRENTLY swapped in after its read, which no pass recorded",
			comments, documents, shape)
	}
	if degraded != contracts.SearchDegradedMeaningPartial {
		t.Errorf("the search whose walk the swap kept from starting answered marked %q, want meaning_partial", degraded)
	}
	if err := r.wait(t, "REINDEX CONCURRENTLY to finish once the search ended"); err != nil {
		t.Fatalf("REINDEX CONCURRENTLY: %v", err)
	}
	w.prewarm(t, project)
	if comments, documents, shape := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) ||
		shape != searchShapeMeaningScoped+searchShapeVectors {
		t.Fatalf("control: after the pass that read the new graph the search answered the comments %v and documents %v with shape %q", comments, documents, shape)
	}
}
