package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A rebuild of a project's graph between a search's reach read, which reads which graphs it walks,
// and the items that walk them: the search must not walk a graph no prewarm pass recorded. The
// fixture is search_meaning_vectors_test.go's.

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

// heldSearch is a search the test holds after its reach read and before its first item
// (holdSearchBeforeItsWalk): the backend that took its locks, the function that lets it go on, and
// the channel its answer arrives on.
type heldSearch struct {
	pid     uint32
	release func()
	answer  <-chan *httptest.ResponseRecorder
}

// holdSearchBeforeItsWalk starts the search of target on w as alice and holds every item of its
// meaning queue before it runs (server.beforeMeaningItem), so the search has read its reach and
// walked nothing. It answers once the first item is held, with the backend that holds ACCESS SHARE
// on graph, the connection that took the lock and the reach read.
func holdSearchBeforeItsWalk(t *testing.T, w *vectorArmWorld, target, graph string) heldSearch {
	t.Helper()
	ctx := context.Background()
	reached, proceed := make(chan struct{}), make(chan struct{})
	var first, released sync.Once
	w.served.beforeMeaningItem = func(context.Context, meaningItemSeen) []string {
		first.Do(func() { close(reached) })
		<-proceed
		return nil
	}
	release := func() { released.Do(func() { close(proceed) }) }
	testcleanup.Add(t, release)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- serveSearch(w.handler, searchAs(target, "alice", "")) }()
	testwait.Receive(t, "the search to read its reach and take its first item", reached)
	var pid uint32
	if err := w.database.Pool.QueryRow(ctx, `select coalesce((select l.pid from pg_locks l
		  where l.locktype = 'relation' and l.relation = to_regclass($1) and l.granted and l.mode = 'AccessShareLock'
		    and l.database = (select oid from pg_database where datname = current_database()) and l.pid <> pg_backend_pid()
		  limit 1), 0)`, graph).Scan(&pid); err != nil || pid == 0 {
		t.Fatalf("read the backend that holds %s for the search (%d): %v", graph, pid, err)
	}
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

// searchAnswerOf reads the held search's answer once it is let go, as markedAnswer reads one.
func (w *vectorArmWorld) searchAnswerOf(t *testing.T, target string, held heldSearch) (comments, documents []string, shape, degraded string) {
	t.Helper()
	held.release()
	return w.markedAnswer(t, target, unindexedKindsAnswerOf(t, target, testwait.Receive(t, "the held search's answer", held.answer)))
}

// TestARebuildInPlaceWaitsForASearchThatReadItsGraph holds a search that has read its reach to
// keeping a REINDEX of its comment graph and a VACUUM FULL of the partition, each of which writes a
// new file under the same OID, from landing before its walks: once the reach read has answered, the
// connection that read it holds ACCESS SHARE on the partition and each of its graphs (and on no
// other partition, the default one among them), the rebuild started then waits for that backend,
// and the search walks the graphs its read found recorded, finding the comment and the document by
// meaning with +vectors. The rebuild finishes after the search ends. The control is a build whose
// reach read rolls back to a savepoint around its lock batch and its read once they answer
// (meaningQueue.readReach), which releases every lock they took: planning either of them locks the
// partition and each of its indexes to the transaction's end, so leaving out the lock batch alone
// keeps the reach read's locks, and the test must find no backend holding the graph.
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
			partition := "meaning_vectors_p_" + strings.ToLower(row.project)
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			held := holdSearchBeforeItsWalk(t, w, target, store.MeaningGraphName(partition, "comment"))
			var locks []string
			if err := w.database.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(c.relname || ' ' || l.mode order by c.relname, l.mode), '{}')
				  from pg_locks l join pg_class c on c.oid = l.relation
				 where l.pid = $1 and l.locktype = 'relation' and l.granted
				   and l.database = (select oid from pg_database where datname = current_database())
				   and c.relname like 'meaning_vectors_%' and c.relname not like 'meaning_vectors_residency%'`, held.pid).Scan(&locks); err != nil {
				t.Fatalf("read the search's locks: %v", err)
			}
			wants := []string{partition + " AccessShareLock"}
			for _, kind := range store.MeaningGraphKinds {
				wants = append(wants, store.MeaningGraphName(partition, kind.Key)+" AccessShareLock")
			}
			for _, want := range wants {
				if !slices.Contains(locks, want) {
					t.Errorf("between its reach read and its walks the search holds %v, want %s among them", locks, want)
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
// that REINDEX CONCURRENTLY swaps in after the search read its reach. No lock a search can take
// keeps that swap out: it waits for transactions whose snapshot predates the rebuild's validation,
// so the search here begins after it (an older snapshot of the test's own holds the rebuild at
// "waiting for old snapshots" meanwhile), and the swap of the comment graph lands between the
// search's reach read and its walks. The rebuild then waits for the search before it marks the old
// graph dead, and the comment walk's gate and its graph check find the graph moved
// (meaningGraphCurrentSQL): the comment slice is left out, marked graph_held, and the search finds
// the document, whose graph did not move, and not the comment, which shares no word with the query.
// The control is the prewarm pass after the rebuild, after which the same search finds both.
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
	held := holdSearchBeforeItsWalk(t, w, target, graph)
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
		shape != searchShapeMeaningScoped+searchShapeVectors {
		t.Fatalf("control: after the pass that read the new graph the search answered the comments %v and documents %v with shape %q", comments, documents, shape)
	}
}
