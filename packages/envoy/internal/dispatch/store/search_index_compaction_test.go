package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const compactedIndex = "search_items_bm25_message"

func compactionLevels(t *testing.T, s *Store) SearchIndexLevels {
	t.Helper()
	levels, err := s.SearchIndexLevels(testwait.Context(t), compactedIndex)
	if err != nil {
		t.Fatal(err)
	}
	return levels
}

func oweAJoin(t *testing.T, s *Store, from int) SearchIndexLevels {
	t.Helper()
	const segments = 9
	seedSearchItemsExec(t, s, "no join by the writes below", `alter index `+compactedIndex+` set (compaction = 'manual')`)
	for n := from; n < from+segments; n++ {
		seedSearchItemsExec(t, s, "a message", `
			insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('message', $1, now(), 'message', $1, $2, to_tsvector('english', $2))`,
			fmt.Sprintf("joined-%d", n), fmt.Sprintf("message %d alpha beta gamma", n))
		seedSearchItemsExec(t, s, "its segment", `select bm25_spill_index('`+compactedIndex+`')`)
	}
	seedSearchItemsExec(t, s, "the option as the store builds it", `alter index `+compactedIndex+` reset (compaction)`)
	levels := compactionLevels(t, s)
	if owes, err := s.SearchIndexOwesJoin(testwait.Context(t), compactedIndex); err != nil || !owes || levels.Levels[0] < segments {
		t.Fatalf("after %d spills %s reads %+v and owes a join: %v, %v; want them all at level 0 and a join owed", segments, compactedIndex, levels, owes, err)
	}
	return levels
}

func takeStepLease(t *testing.T, tx pgx.Tx) (took bool) {
	t.Helper()
	took, err := duty.TryTransactionLease(testwait.Context(t), tx, searchIndexCompactionLease)
	if err != nil {
		t.Fatal(err)
	}
	return took
}

// An index whose segments cannot be counted hides the counts of no other: its own count answers an
// error that names it, and each other index is counted as before. The list holds the bm25 indexes in
// the order of their names, without one that is not valid. A stand-in for bm25_level_counts, first on
// the store's search_path, fails for one index and counts the others.
//
// Negative controls: a count that reads every index in its statement fails for each; a list of all
// the bm25 indexes holds the one that is not valid.
func TestAnIndexWhoseSegmentsCannotBeCountedHidesNoOther(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
	})
	oweAJoin(t, s, 0)
	const broken = "search_items_bm25_comment"
	names, err := s.SearchIndexNames(ctx)
	if err != nil || len(names) != 9 || !slices.IsSorted(names) || !slices.Contains(names, broken) || !slices.Contains(names, compactedIndex) {
		t.Fatalf("the list is %q, %v; want the nine bm25 indexes in order, %s and %s among them", names, err, broken, compactedIndex)
	}
	whole := map[string][]int32{}
	for _, name := range names {
		read, err := s.SearchIndexLevels(ctx, name)
		if err != nil || read.Index != name || read.Levels == nil {
			t.Fatalf("the count of %s answers %+v, %v; want its levels", name, read, err)
		}
		whole[name] = read.Levels
	}
	seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
	seedSearchItemsExec(t, s, "the stand-in", `create function stand_in.bm25_level_counts(index regclass) returns integer[]
		language plpgsql as $$ begin
			if index = 'public.`+broken+`'::regclass then raise exception 'its first page is broken'; end if;
			return public.bm25_level_counts(index);
		end $$`)

	if read, err := s.SearchIndexLevels(ctx, broken); err == nil || !strings.Contains(err.Error(), "its first page is broken") || !strings.Contains(err.Error(), broken) {
		t.Errorf("the count of the broken index answers %+v, %v; want its name and what PostgreSQL said of it", read, err)
	}
	others := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == broken })
	for _, name := range others {
		if read, err := s.SearchIndexLevels(ctx, name); err != nil || !slices.Equal(read.Levels, whole[name]) {
			t.Errorf("beside the broken index the count of %s answers %+v, %v; want %v", name, read, err, whole[name])
		}
	}

	seedSearchItemsExec(t, s, "the index that is not valid", `update pg_index set indisvalid = false where indexrelid = $1::text::regclass`, broken)
	if read, err := s.SearchIndexNames(ctx); err != nil || !slices.Equal(read, others) {
		t.Errorf("beside an index that is not valid the list is %q, %v; want %q", read, err, others)
	}
	ended, end := context.WithCancel(ctx)
	end()
	if read, err := s.SearchIndexNames(ended); !errors.Is(err, context.Canceled) || read != nil {
		t.Errorf("a list whose context has ended is %q, %v; want its error and no index", read, err)
	}
}

// A step that waits less long than the longest write gives the lock up before a write that holds it
// ends. An index build that comes to wait for a step right after the last cancel waits until the
// step's statement_timeout, and has at least 30 seconds left then for the clean-up. The clean-up of a
// step that wrote much takes longer (SearchIndexStepTimeout), and such a build gives up.
//
// Negative control: with a limit of 20 minutes the build gives up before the statement_timeout.
func TestAStepOutwaitsTheLongestWriteAndABuildOutwaitsAStepNobodyCancels(t *testing.T) {
	t.Parallel()
	if SearchIndexStepLockTimeout <= RoleStatementTimeout {
		t.Errorf("a step waits %s for a lock that a write can hold for %s", SearchIndexStepLockTimeout, RoleStatementTimeout)
	}
	uncancelled := searchIndexStepStatementTimeout(SearchIndexStepTimeout) - searchIndexStepLastCancel(SearchIndexStepTimeout)
	if room := pgmigrate.IndexBuildLockTimeout - uncancelled; room < 30*time.Second {
		t.Errorf("a step runs on for %s after its last cancel, and a concurrent index build that waits for it gives up after %s: %s is no room for the step's clean-up",
			uncancelled, pgmigrate.IndexBuildLockTimeout, room)
	}
}

func awaitStepLeaseFree(t *testing.T, s *Store) {
	t.Helper()
	ctx := testwait.Context(t)
	next := connectForTest(t, ctx, s)
	testwait.Eventually(t, "another process to get the lease of the steps", func() bool {
		tx, err := next.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		return takeStepLease(t, tx)
	})
}

const stepGate = 4711

const sessionsEndAfter = 3 * time.Second

// standInFirst puts the schema of the stand-ins first, and makes the server end each session whose
// client is gone, and each transaction and each wait for a lock after sessionsEndAfter, where the
// session does not say otherwise.
func standInFirst(config *pgxpool.Config) {
	config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
	config.ConnConfig.RuntimeParams["client_connection_check_interval"] = "100ms"
	config.ConnConfig.RuntimeParams["transaction_timeout"] = fmt.Sprintf("%dms", sessionsEndAfter.Milliseconds())
	config.ConnConfig.RuntimeParams["lock_timeout"] = fmt.Sprintf("%dms", sessionsEndAfter.Milliseconds())
}

// processOf is a store of a process of its own on s's database, and kill ends that process for
// PostgreSQL: its sockets close, whatever its sessions are at, and it opens no other, on which pgx
// would send a cancel for a session whose socket broke.
func processOf(t *testing.T, s *Store, configure ...func(*pgxpool.Config)) (process *Store, kill func()) {
	t.Helper()
	config := s.Pool.Config()
	for _, set := range configure {
		set(config)
	}
	dial := config.ConnConfig.DialFunc
	var mu sync.Mutex
	var killed bool
	var sockets []net.Conn
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		if killed {
			return nil, errors.New("the process was killed")
		}
		socket, err := dial(ctx, network, address)
		if err == nil {
			sockets = append(sockets, socket)
		}
		return socket, err
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the process's pool: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the process's pool to close", pool.Close) })
	return withTestDeadline(t, &Store{Pool: NewPool(pool)}), func() {
		mu.Lock()
		defer mu.Unlock()
		killed = true
		for _, socket := range sockets {
			_ = socket.Close()
		}
	}
}

// deafProcess is a process that, once listening ends, hears no answer after it has sent a cancel, until
// it is dead: whatever it would send next, it does not get to.
type deafProcess struct {
	listens, deaf atomic.Bool
	dead          chan struct{}
}

func (p *deafProcess) configure(config *pgxpool.Config) {
	config.MaxConns = 1 // each look finds its statements prepared by the first one, and hears no answer before the cancel
	config.ConnConfig.Tracer = p
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		socket, err := dial(ctx, network, address)
		return deafSocket{socket, p}, err
	}
}

func (p *deafProcess) sends(sql string) {
	if !p.listens.Load() && strings.Contains(sql, "pg_cancel_backend(") {
		p.deaf.Store(true)
	}
}

func (p *deafProcess) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.sends(data.SQL)
	return ctx
}

func (*deafProcess) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *deafProcess) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		p.sends(query.SQL)
	}
	return ctx
}

func (*deafProcess) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*deafProcess) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type deafSocket struct {
	net.Conn
	process *deafProcess
}

func (s deafSocket) Read(answer []byte) (int, error) {
	if s.process.deaf.Load() {
		<-s.process.dead
	}
	return s.Conn.Read(answer)
}

// outwaitTheServer waits until the server has ended each session that lets it (standInFirst).
func outwaitTheServer(t *testing.T, s *Store) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := connectForTest(t, ctx, s).Exec(ctx, `set transaction_timeout = 0; select pg_sleep(`+fmt.Sprint(sessionsEndAfter.Seconds()+1)+`)`); err != nil {
		t.Fatal(err)
	}
}

// openStoreWithALongStep is a store whose steps join nothing and take a minute: a stand-in for
// bm25_compact_step, first on the search_path. A cancel ends its work and begins its clean-up, which
// waits at the lock stepGate. Only a clean-up that gets to its end counts in the sequence.
func openStoreWithALongStep(t *testing.T) *Store {
	t.Helper()
	s := openTestStoreWithPool(t, standInFirst)
	seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
	seedSearchItemsExec(t, s, "the count of the clean-ups", `create sequence stand_in.cleaned_up`)
	seedSearchItemsExec(t, s, "the stand-in", fmt.Sprintf(`create function stand_in.bm25_compact_step(regclass) returns boolean
		language plpgsql as $$ begin
			perform pg_sleep(60);
			return true;
		exception when query_canceled then
			perform pg_advisory_xact_lock(%d);
			perform nextval('stand_in.cleaned_up');
			raise;
		end $$`, stepGate))
	seedSearchItemsExec(t, s, "a table that no step touches", `create table stand_in.elsewhere (v int)`)
	return s
}

func awaitTrue(t *testing.T, s *Store, what, query string, args ...any) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		var holds bool
		if err := s.Pool.QueryRow(testwait.Context(t), query, args...).Scan(&holds); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return holds
	})
}

// holdStepGate keeps each step that comes to the gate there until the test lets go. Its session is in
// no transaction meanwhile, so no build waits for it.
func holdStepGate(t *testing.T, s *Store) (letGo func()) {
	t.Helper()
	ctx := testwait.Context(t)
	gate := connectForTest(t, ctx, s)
	if _, err := gate.Exec(ctx, `select pg_advisory_lock($1)`, stepGate); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := gate.Exec(ctx, `select pg_advisory_unlock($1)`, stepGate); err != nil {
			t.Fatal(err)
		}
	}
}

func awaitAtStepGate(t *testing.T, s *Store, what string) {
	t.Helper()
	awaitTrue(t, s, what, `select exists (select from pg_locks where locktype = 'advisory' and not granted and objid = $1::int::oid
		and database = (select oid from pg_database where datname = current_database()))`, stepGate)
}

func awaitStepAsleep(t *testing.T, s *Store) (pid uint32) {
	t.Helper()
	return testwait.Until(t, "the step to work", func() (uint32, bool) {
		var pid int64
		if err := s.Pool.QueryRow(testwait.Context(t), `select coalesce(max(pid), 0) from pg_stat_activity
			where datname = current_database() and application_name = $1 and wait_event = 'PgSleep'`, SearchIndexStepApplicationName).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return uint32(pid), pid != 0
	})
}

func awaitAsleep(t *testing.T, s *Store, pid uint32) {
	t.Helper()
	awaitTrue(t, s, "the step to work", `select coalesce(bool_or(wait_event = 'PgSleep'), false) from pg_stat_activity where pid = $1`, int64(pid))
}

// olderThan is whether the statement of the session pid is older than age, or is over.
func olderThan(t *testing.T, s *Store, pid uint32, age time.Duration) (older bool) {
	t.Helper()
	if err := s.Pool.QueryRow(testwait.Context(t), `select coalesce(bool_or(query_start < clock_timestamp() - make_interval(secs => $2::float8)), true)
		from pg_stat_activity where pid = $1`, int64(pid), age.Seconds()).Scan(&older); err != nil {
		t.Fatalf("read the age of the step: %v", err)
	}
	return older
}

func awaitOlder(t *testing.T, s *Store, pid uint32, age time.Duration) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the step to be older than %s", age), func() bool { return olderThan(t, s, pid, age) })
}

// buildElsewhere starts a concurrent build of a table that no step touches, and returns once it waits
// for the session pid, or for the one that cancelled it and waits for its end. A build waits for the
// older snapshots one after the other, and that one has a snapshot too. Before that it can wait for
// any other, such as that of a read.
func buildElsewhere(t *testing.T, s *Store, pid uint32) <-chan error {
	t.Helper()
	ctx := testwait.Context(t)
	conn := connectForTest(t, ctx, s)
	built := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, `set transaction_timeout = 0; set lock_timeout = 0`)
		if err == nil {
			_, err = conn.Exec(ctx, `create index concurrently on stand_in.elsewhere (v)`)
		}
		built <- err
	}()
	awaitTrue(t, s, "the concurrent build to wait for the step", `select exists (select from unnest(pg_blocking_pids($1)) blocker
		where blocker = $2::int or $2::int = any(pg_blocking_pids(blocker)))`, int64(conn.PgConn().PID()), int64(pid))
	return built
}

func cleanedUp(t *testing.T, s *Store) (whole bool) {
	t.Helper()
	if err := s.Pool.QueryRow(testwait.Context(t), `select is_called from stand_in.cleaned_up`).Scan(&whole); err != nil {
		t.Fatal(err)
	}
	return whole
}

// startLongStep runs a step as a process that is gone leaves it: nobody looks for who waits for it.
func startLongStep(t *testing.T, s *Store, name, lease bool) (pid uint32, ended <-chan error) {
	t.Helper()
	pid, work := beginLongStep(t, s, name, lease)
	ended = work()
	awaitAsleep(t, s, pid)
	return pid, ended
}

// beginLongStep opens the transaction of such a step, whose statement begins with work. It is
// repeatable read, so a build already waits for its snapshot once it has the lease.
func beginLongStep(t *testing.T, s *Store, name, lease bool) (pid uint32, work func() (ended <-chan error)) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := connectForTest(t, ctx, s)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	if name {
		if _, err := tx.Exec(ctx, `set local application_name = '`+SearchIndexStepApplicationName+`'`); err != nil {
			t.Fatal(err)
		}
	}
	if lease && !takeStepLease(t, tx) {
		t.Fatal("the step did not get the free lease")
	}
	if _, err := tx.Exec(ctx, `set local statement_timeout = 0; set local transaction_timeout = 0; set local lock_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	return conn.PgConn().PID(), func() <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := tx.Exec(ctx, `select bm25_compact_step($1::text::regclass)`, compactedIndex)
			_ = tx.Rollback(ctx)
			done <- err
		}()
		return done
	}
}

// The step of a process that is gone gets one cancel, however many processes find a session waiting
// for it: while it cleans up, a second process leaves it alone, and the clean-up gets to its end.
// The process that cancelled it answers once it has ended. Where that process stops or is killed
// meanwhile, its session still keeps the lease of the cancels until the step has ended, though the
// server looks for clients that are gone and ends long transactions.
//
// The killed process dies before it hears an answer to its cancel, so it sends nothing after it.
//
// Negative controls: where the second process does not try the lease of the cancels, it cancels the
// clean-up, which then does not count; the same comes of a lease that ends with the process, of a
// session that the server may end, and of a wait for the step's end that is sent after the cancel.
func TestAStepThatSeveralProcessesFindWaitedForGetsOneCancel(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"waits", "stops", "is killed"} {
		t.Run("the first process "+first, func(t *testing.T) {
			t.Parallel()
			oneCancelFromSeveralProcesses(t, first)
		})
	}
}

func oneCancelFromSeveralProcesses(t *testing.T, then string) {
	t.Helper()
	ctx := testwait.Context(t)
	s := openStoreWithALongStep(t)
	pid, ended := startLongStep(t, s, true, true)
	ears := &deafProcess{dead: make(chan struct{})}
	ears.listens.Store(true)
	die := sync.OnceFunc(func() { close(ears.dead) })
	process, kill := processOf(t, s, ears.configure)
	t.Cleanup(die)
	if ended, err := process.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
		t.Fatalf("with nobody waiting for the step a process cancelled it: %v, %v", ended, err)
	}
	ears.listens.Store(then != "is killed")
	letGo := holdStepGate(t, s)
	built := buildElsewhere(t, s, pid)

	type answer struct {
		ended bool
		err   error
	}
	living, stop := context.WithCancel(ctx)
	defer stop()
	first := make(chan answer, 1)
	go func() {
		ended, err := process.EndSearchIndexStepWaitedFor(living)
		first <- answer{ended, err}
	}()
	awaitAtStepGate(t, s, "the step to clean up")
	switch then {
	case "stops":
		stop()
		if got := testwait.Receive(t, "the process that cancelled the step to stop", first); !errors.Is(got.err, context.Canceled) {
			t.Errorf("the process that cancelled the step and stopped answers %+v, want %v", got, context.Canceled)
		}
		outwaitTheServer(t, s)
	case "is killed":
		kill()
		die()
		if got := testwait.Receive(t, "the process that cancelled the step to be gone", first); got.err == nil {
			t.Errorf("the process that cancelled the step and was killed answers %+v, want an error", got)
		}
		outwaitTheServer(t, s)
	}
	if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
		t.Errorf("beside the clean-up a second process answers %v, %v, want no second cancel", ended, err)
	}
	if len(first) > 0 {
		t.Error("the process that cancelled the step answered before the step had ended")
	}
	letGo()
	if then == "waits" {
		if got := testwait.Receive(t, "the process that cancelled the step to answer", first); got.err != nil || !got.ended {
			t.Errorf("the process that cancelled the step answers %+v, want that it did", got)
		}
	}
	if err := testwait.Receive(t, "the step to end", ended); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the step ended with %v, want a cancel", err)
	}
	if err := testwait.Receive(t, "the build to end", built); err != nil {
		t.Errorf("the build beside the step: %v", err)
	}
	if !cleanedUp(t, s) {
		t.Error("the clean-up of the step did not get to its end")
	}
}

type operatorAnswer struct {
	held, ended bool
	err         error
}

func startOperator(ctx context.Context, s *Store) <-chan operatorAnswer {
	answered := make(chan operatorAnswer, 1)
	go func() {
		held, ended, err := s.EndSearchIndexStep(ctx)
		answered <- operatorAnswer{held, ended, err}
	}()
	return answered
}

// A look of another process has the lease of the cancels for a moment and cancels nothing. An operator
// who comes then tries again and ends the step. Only where a session keeps the lease through all the
// tries does the operator hear that the step is cancelled already.
//
// Negative control: an operator who tries once hears that beside such a look, and the step works on.
func TestAnOperatorOutwaitsALookThatCancelsNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openStoreWithALongStep(t)
	fake := clocktest.New(time.Unix(0, 0))
	s.locking.Clock = fake
	pid, stepped := startLongStep(t, s, true, true)
	look, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := look.Exec(ctx, `set local transaction_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if held, err := duty.TryTransactionLease(ctx, look, searchIndexStepEndLease); err != nil || !held {
		t.Fatalf("the look's lease of the cancels: %v, %v, want it", held, err)
	}
	nextTry := func(operator <-chan operatorAnswer, after string) time.Time {
		t.Helper()
		return testwait.UntilBeforeAnswer(t, "the operator's wait after "+after, "the operator", operator, func() (time.Time, bool) {
			armed := fake.Armed()
			if len(armed) == 0 {
				return time.Time{}, false
			}
			return armed[0], true
		})
	}

	operator := startOperator(ctx, s)
	for try := range searchIndexStepEndTries - 1 {
		fake.Set(nextTry(operator, fmt.Sprintf("try %d", try+1)))
	}
	if got := testwait.Receive(t, "the operator to give up", operator); got != (operatorAnswer{}) {
		t.Errorf("beside a session that keeps the lease of the cancels the operator hears %+v, want that the step is cancelled already", got)
	}
	awaitAsleep(t, s, pid)

	operator = startOperator(ctx, s)
	second := nextTry(operator, "a try beside the look")
	if err := look.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Set(second)
	if got := testwait.Receive(t, "the operator to end the step", operator); got != (operatorAnswer{held: true, ended: true}) {
		t.Errorf("after the look the operator hears %+v, want that the step has ended", got)
	}
	if err := testwait.Receive(t, "the step to end", stepped); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the step ended with %v, want a cancel", err)
	}
	if !cleanedUp(t, s) {
		t.Error("the clean-up of the step did not get to its end")
	}
}

// An operator ends a step for which nobody waits, and no process cancels it again while it cleans up,
// although a build waits by then. A second operator hears that it is cancelled already.
//
// Negative control: an operator's cancel without the lease of the cancels is followed by a second one,
// of the next process that looks.
func TestAnOperatorEndsAStepWithOneCancel(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openStoreWithALongStep(t)
	if held, ended, err := s.EndSearchIndexStep(ctx); err != nil || !held || ended {
		t.Fatalf("with no step running the operator hears %v, %v, %v, want that there was none to end", held, ended, err)
	}
	pid, stepped := startLongStep(t, s, true, true)
	letGo := holdStepGate(t, s)
	operator := startOperator(ctx, s)
	awaitAtStepGate(t, s, "the step to clean up")
	built := buildElsewhere(t, s, pid)
	if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
		t.Errorf("beside the clean-up after the operator's cancel a process answers %v, %v, want no second cancel", ended, err)
	}
	if held, ended, err := s.EndSearchIndexStep(ctx); err != nil || held || ended {
		t.Errorf("a second operator hears %v, %v, %v, want that the step is cancelled already", held, ended, err)
	}
	letGo()
	if got := testwait.Receive(t, "the operator's command to answer", operator); got != (operatorAnswer{held: true, ended: true}) {
		t.Errorf("the operator hears %+v, want that the step has ended", got)
	}
	if err := testwait.Receive(t, "the step to end", stepped); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the step ended with %v, want a cancel", err)
	}
	if err := testwait.Receive(t, "the build to end", built); err != nil {
		t.Errorf("the build beside the step: %v", err)
	}
	if !cleanedUp(t, s) {
		t.Error("the clean-up of the step did not get to its end")
	}
}

// A repack of search_items queues for the lease of the steps in shared mode and then keeps it. An
// operator who ends the step ahead of it hears that the step has ended while the repack has the lease.
//
// Negative control: an operator whose wait for the step's end is exclusive queues behind the repack,
// and hears nothing while it has the lease.
func TestAnOperatorEndsAStepThatARepackWaitsFor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openStoreWithALongStep(t)
	pid, stepped := startLongStep(t, s, true, true)
	repack := connectForTest(t, ctx, s)
	if _, err := repack.Exec(ctx, `set lock_timeout = 0; set transaction_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	took := make(chan error, 1)
	go func() {
		_, err := repack.Exec(ctx, `select pg_advisory_lock_shared($1, hashtext($2))`, advisorystore.LeaseNamespace, searchIndexCompactionLease)
		took <- err
	}()
	if err, early := awaitBlockedBy(t, s, pid, repack.PgConn().PID(), took); early {
		t.Fatalf("the repack's wait for the lease answered %v beside the step, want it to queue", err)
	}

	operator := startOperator(ctx, s)
	if err := testwait.Receive(t, "the repack to get the lease", took); err != nil {
		t.Fatalf("the repack's wait for the lease: %v", err)
	}
	if got := testwait.Receive(t, "the operator's command to answer beside the repack", operator); got != (operatorAnswer{held: true, ended: true}) {
		t.Errorf("beside the repack the operator hears %+v, want that the step has ended", got)
	}
	if err := testwait.Receive(t, "the step to end", stepped); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the step ended with %v, want a cancel", err)
	}
	if !cleanedUp(t, s) {
		t.Error("the clean-up of the step did not get to its end")
	}
}

// Nothing ends a clean-up that hangs once the statement_timeout of its step has fired. Each process
// that looks tells of such a step once, the step's own process too, whose pass waits for it. Nobody
// tells of a younger step, and the next one that hangs is told of again.
//
// Negative controls: a look that asks for no age tells of the younger step; one that does not keep
// which step it told of tells of it at every look; a process that leaves the telling to its polls
// says nothing of its own step.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines.
func TestAStepThatHangsIsToldOfOnce(t *testing.T) {
	ctx := testwait.Context(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	told := func() (pids []uint32) {
		for _, record := range records.Records() {
			if record.Message != searchIndexStepLongLine {
				continue
			}
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "pid" {
					pids = append(pids, uint32(attr.Value.Int64()))
				}
				return true
			})
		}
		return pids
	}
	requireTold := func(when string, want ...uint32) {
		t.Helper()
		if got := told(); !slices.Equal(got, want) {
			t.Errorf("%s the lines tell of the sessions %v, want %v", when, got, want)
		}
	}
	s := openStoreWithALongStep(t)
	fake := clocktest.New(time.Unix(0, 0))
	s.locking.Clock = fake
	s.searchIndexStepTimeout = 3 * time.Second
	letGo := holdStepGate(t, s)
	done := make(chan error, 1)
	go func() {
		_, err := s.CompactSearchIndex(ctx, compactedIndex)
		done <- err
	}()
	next := fake.AwaitArmed(t, "the step's first look", 1)[0]
	pid := awaitStepAsleep(t, s)
	look := func() {
		t.Helper()
		fake.Set(next)
		next = next.Add(searchIndexStepLookInterval)
		testwait.UntilBeforeAnswer(t, "the look after this one", "the step", done, func() (struct{}, bool) {
			return struct{}{}, slices.Contains(fake.Armed(), next)
		})
	}
	look()
	requireTold("beside a step within its limit")
	awaitAtStepGate(t, s, "the step to clean up after its statement_timeout")
	awaitOlder(t, s, pid, searchIndexStepLong(s.searchIndexStepTimeout))
	look()
	requireTold("after the first look at the step that hangs", pid)
	look()
	requireTold("after its process's next look", pid)

	other := &Store{Pool: s.Pool, storeSettings: storeSettings{searchIndexStepTimeout: time.Hour}}
	lookOfAnother := func() {
		t.Helper()
		if ended, err := other.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
			t.Fatalf("another process that looks answers %v, %v, want no cancel", ended, err)
		}
	}
	lookOfAnother()
	requireTold("after another process's look at a step that is younger than its age for one that hangs", pid)
	other.searchIndexStepTimeout = time.Second
	lookOfAnother()
	lookOfAnother()
	requireTold("after another process's two looks", pid, pid)
	letGo()
	if err := testwait.Receive(t, "the step to end", done); !errors.Is(err, ErrSearchIndexStepCut) {
		t.Errorf("the step answered %v, want %v", err, ErrSearchIndexStepCut)
	}

	second, stepped := startLongStep(t, s, true, true)
	awaitOlder(t, s, second, searchIndexStepLong(other.searchIndexStepTimeout))
	lookOfAnother()
	requireTold("after a look at the next step", pid, pid, second)
	if _, err := s.Pool.Exec(ctx, `select pg_cancel_backend($1)`, int64(second)); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the next step to end", stepped); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the next step ended with %v, want a cancel", err)
	}
}

// A process that looks while a step is between two of its statements cancels nothing, since a cancel
// has no effect there, and keeps nobody from the cancel that the step then needs.
//
// Negative control: a query that asks for no running statement counts that as its cancel, and waits
// for the step's end under the lease of the cancels.
func TestAStepBetweenItsStatementsIsCancelledAtALaterLook(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openStoreWithALongStep(t)
	pid, work := beginLongStep(t, s, true, true)
	built := buildElsewhere(t, s, pid)
	looked := make(chan error, 1)
	go func() {
		ended, err := s.EndSearchIndexStepWaitedFor(ctx)
		if ended {
			err = errors.Join(err, errors.New("it cancelled a step that ran no statement"))
		}
		looked <- err
	}()
	if err := testwait.Receive(t, "the look between two statements to answer", looked); err != nil {
		t.Fatal(err)
	}
	ended := work()
	awaitAsleep(t, s, pid)
	if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || !ended {
		t.Errorf("once the step works a process answers %v, %v, want its cancel", ended, err)
	}
	if err := testwait.Receive(t, "the step to end", ended); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the step ended with %v, want a cancel", err)
	}
	if err := testwait.Receive(t, "the build to end", built); err != nil {
		t.Errorf("the build: %v", err)
	}
}

// A cancel counts as a cut where the step's own process had looked at the limit, or where no process
// sent it. One that another process sent before the limit does not, also where the clean-up after it
// went on past the limit.
//
// Negative control: a step that is judged by its time alone was cut off there.
func TestAStepsCancelIsACutOnlyAtItsLimit(t *testing.T) {
	t.Parallel()
	asked := &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}
	timedOut := &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}
	for _, row := range []struct {
		what    string
		err     error
		atLimit bool
		want    error
	}{
		{"another process's cancel", asked, false, ErrSearchIndexStepGaveWay},
		{"its own process's cancel at the limit", asked, true, ErrSearchIndexStepCut},
		{"its statement_timeout", timedOut, false, ErrSearchIndexStepCut},
	} {
		if got := searchIndexStepEnd(row.err, row.atLimit, SearchIndexStepTimeout+time.Minute, SearchIndexStepLockTimeout); !errors.Is(got, row.want) {
			t.Errorf("%s ends a step with %v, want %v", row.what, got, row.want)
		}
	}
}

// A step that does not end after its cancel keeps the session that waits for it no longer than the
// statement_timeout of a step.
//
// Negative control: a wait with no bound of its own is lifted over the role's default, and lasts as
// long as the step.
func TestAStepThatHangsAfterItsCancelIsNotWaitedForForever(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openStoreWithALongStep(t)
	s.searchIndexStepTimeout = 7500 * time.Millisecond
	letGo := holdStepGate(t, s)
	pid, work := beginLongStep(t, s, true, true)
	built := buildElsewhere(t, s, pid)
	hangs := work()
	awaitAsleep(t, s, pid)
	ended, err := s.EndSearchIndexStepWaitedFor(ctx)
	if !ended || ReadCancellation(ctx, err) != TimedOut {
		t.Errorf("beside a step that hangs after its cancel a process answers %v, %v, want its cancel and its own statement_timeout", ended, err)
	}
	if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
		t.Errorf("after the wait gave up a process answers %v, %v, want no second cancel", ended, err)
	}
	letGo()
	if err := testwait.Receive(t, "the step to end", hangs); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the step ended with %v, want a cancel", err)
	}
	if err := testwait.Receive(t, "the build to end", built); err != nil {
		t.Errorf("the build beside the step: %v", err)
	}
	if !cleanedUp(t, s) {
		t.Error("the clean-up of the step did not get to its end")
	}
}

// A process cancels its own step at the limit, though nobody waits for it, and once: while the step
// cleans up, neither that process nor another one cancels it again, although a build waits by then.
// The step is one that was cut off, and its clean-up gets to its end.
//
// Negative controls: a step that only its statement_timeout ends is not cut off at the limit; where
// a look takes no lease of the cancels, another process ends the clean-up.
func TestAStepAtItsLimitGetsOneCancelHoweverLongItCleansUp(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openStoreWithALongStep(t)
	fake := clocktest.New(time.Unix(0, 0))
	s.locking.Clock = fake
	letGo := holdStepGate(t, s)
	done := make(chan error, 1)
	go func() {
		_, err := s.CompactSearchIndex(ctx, compactedIndex)
		done <- err
	}()
	fake.AwaitArmed(t, "the step's first look", 1)
	pid := awaitStepAsleep(t, s)
	fake.Set(time.Unix(0, 0).Add(SearchIndexStepTimeout))
	awaitAtStepGate(t, s, "the step to clean up")

	built := buildElsewhere(t, s, pid)
	if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
		t.Errorf("beside the clean-up another process answers %v, %v, want no second cancel", ended, err)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("beside the clean-up the step's process looks again at %v, want no further look", armed)
	}
	letGo()
	if err := testwait.Receive(t, "the step to end", done); !errors.Is(err, ErrSearchIndexStepCut) || errors.Is(err, ErrSearchIndexStepGaveWay) {
		t.Errorf("the step at its limit answered %v, want %v", err, ErrSearchIndexStepCut)
	}
	if err := testwait.Receive(t, "the build to end", built); err != nil {
		t.Errorf("the build beside the step: %v", err)
	}
	if !cleanedUp(t, s) {
		t.Error("the clean-up of the step did not get to its end")
	}
}

// A step that is near its statement_timeout is left to it, though a build waits: the timeout is then
// the one cancel, and the clean-up gets to its end. That holds for another process, where the step's
// own has stopped, and for the step's own process that looks again after a standstill past the limit.
//
// Negative control: a process that may cancel until the statement_timeout does so here, and the
// timeout ends the clean-up, which then does not count.
func TestAStepNearItsStatementTimeoutIsLeftToIt(t *testing.T) {
	t.Parallel()
	for _, stops := range []bool{true, false} {
		t.Run(fmt.Sprintf("its process has stopped: %v", stops), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openStoreWithALongStep(t)
			s.searchIndexStepTimeout = 12 * time.Second
			fake := clocktest.New(time.Unix(0, 0))
			s.locking.Clock = fake
			letGo := holdStepGate(t, s)
			process, stop := context.WithCancel(ctx)
			defer stop()
			done := make(chan error, 1)
			go func() {
				_, err := s.CompactSearchIndex(process, compactedIndex)
				done <- err
			}()
			first := fake.AwaitArmed(t, "the step's first look", 1)[0]
			pid := awaitStepAsleep(t, s)
			if stops {
				stop()
				if err := testwait.Receive(t, "the process to stop beside its step", done); !errors.Is(err, context.Canceled) {
					t.Fatalf("the step whose process stopped answered %v, want %v", err, context.Canceled)
				}
			}
			built := buildElsewhere(t, s, pid)
			awaitOlder(t, s, pid, searchIndexStepLastCancel(s.searchIndexStepTimeout))

			if stops {
				if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
					t.Fatalf("near the step's statement_timeout another process answers %v, %v, want no cancel; the clean-up got to its end: %v", ended, err, cleanedUp(t, s))
				}
			} else {
				back := first.Add(s.searchIndexStepTimeout)
				fake.Set(back)
				testwait.UntilBeforeAnswer(t, "the look after the one that came back past the limit", "the step", done, func() (struct{}, bool) {
					return struct{}{}, slices.Contains(fake.Armed(), back.Add(searchIndexStepLookInterval))
				})
			}
			if olderThan(t, s, pid, searchIndexStepStatementTimeout(s.searchIndexStepTimeout)) {
				t.Fatal("the look was over only after the step's statement_timeout, so it shows nothing")
			}
			awaitAtStepGate(t, s, "the step to clean up")
			awaitOlder(t, s, pid, searchIndexStepStatementTimeout(s.searchIndexStepTimeout)+time.Second)
			letGo()
			if !stops {
				if err := testwait.Receive(t, "the step to end", done); !errors.Is(err, ErrSearchIndexStepCut) {
					t.Errorf("the step answered %v, want %v", err, ErrSearchIndexStepCut)
				}
			}
			if err := testwait.Receive(t, "the build to end", built); err != nil {
				t.Errorf("the build beside the step: %v", err)
			}
			awaitStepLeaseFree(t, s)
			if !cleanedUp(t, s) {
				t.Error("the clean-up of the step did not get to its end")
			}
		})
	}
}

// Another process ends only a step. A session that holds the lease of the steps in exclusive mode, as
// a step does, but has another name keeps it, though a build waits for that session too.
//
// Negative controls: a query that asks for the lease alone cancels the session with the lease, and
// one that asks for the name alone the session without it.
func TestAnotherProcessEndsOnlyAStep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		what        string
		name, lease bool
		want        bool
	}{
		{what: "a step", name: true, lease: true, want: true},
		{what: "a session with the lease of the steps in exclusive mode and another name", lease: true},
		{what: "a session with the name of a step and no lease", name: true},
	} {
		t.Run(row.what, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openStoreWithALongStep(t)
			pid, done := startLongStep(t, s, row.name, row.lease)
			built := buildElsewhere(t, s, pid)
			if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || ended != row.want {
				t.Errorf("beside %s that a build waits for, a process answers %v, %v, want %v", row.what, ended, err, row.want)
			}
			if !row.want {
				awaitAsleep(t, s, pid)
				if _, err := s.Pool.Exec(ctx, `select pg_cancel_backend($1)`, int64(pid)); err != nil {
					t.Fatal(err)
				}
			}
			if err := testwait.Receive(t, "the session to end", done); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
				t.Errorf("the session ended with %v, want a cancel", err)
			}
			if err := testwait.Receive(t, "the build to end", built); err != nil {
				t.Errorf("the build: %v", err)
			}
		})
	}
}

// A step runs on in PostgreSQL past the end of its process, which stopped and cancelled nothing or was
// killed, though the server looks for clients that are gone and ends long transactions. Its session
// keeps the lease of the steps, so the step of the next process joins nothing meanwhile. The join is
// published and stands, although nobody reads its answer, and then the next process gets the lease.
// The stand-in for bm25_compact_step waits for a lock that the test holds before it joins.
//
// Negative controls: a step that ends with its process's context is cancelled at the stop, and leaves
// its segments as they were; one that the server may end is gone after the kill.
func TestAStepRunsOnPastItsProcesssEndAndItsJoinStands(t *testing.T) {
	t.Parallel()
	for _, killed := range []bool{false, true} {
		t.Run(fmt.Sprintf("the process was killed: %v", killed), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, standInFirst)
			before := oweAJoin(t, s, 0)
			seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
			seedSearchItemsExec(t, s, "the stand-in", fmt.Sprintf(`create function stand_in.bm25_compact_step(index regclass) returns boolean
				language plpgsql as $$ begin
					perform pg_advisory_xact_lock(%d);
					return public.bm25_compact_step(index);
				end $$`, stepGate))
			letGo := holdStepGate(t, s)
			process, kill := processOf(t, s)
			living, stop := context.WithCancel(ctx)
			defer stop()
			done := make(chan error, 1)
			go func() {
				_, err := process.CompactSearchIndex(living, compactedIndex)
				done <- err
			}()
			awaitAtStepGate(t, s, "the step to begin")
			if killed {
				kill()
				if err := testwait.Receive(t, "the process to be gone", done); err == nil {
					t.Fatal("the step whose process was killed answered no error")
				}
			} else {
				stop()
				if err := testwait.Receive(t, "the process to stop beside its step", done); !errors.Is(err, context.Canceled) || errors.Is(err, ErrSearchIndexStepCut) {
					t.Fatalf("the step whose process stopped answered %v, want %v and no cut", err, context.Canceled)
				}
			}
			outwaitTheServer(t, s)

			if step, err := s.CompactSearchIndex(ctx, compactedIndex); !errors.Is(err, ErrSearchIndexStepHeld) {
				t.Fatalf("beside the step that runs on, the next process's step answered %+v, %v, want %v", step, err, ErrSearchIndexStepHeld)
			}
			letGo()
			awaitStepLeaseFree(t, s)
			if after := compactionLevels(t, s); after.Levels[0] >= before.Levels[0] || after.Levels[1] <= before.Levels[1] {
				t.Errorf("the step that ran on moved the segments from %v to %v, want its join to stand", before.Levels, after.Levels)
			}
		})
	}
}

// runBeside runs statement in a session of its own, where a read of a bm25 index's segments pauses for
// as long as pause under the locks it has then. The session ends with the test.
func runBeside(t *testing.T, s *Store, pause time.Duration, statement string) (pid uint32, ended <-chan struct{}) {
	t.Helper()
	ctx := testwait.Context(t)
	const pauseSetting = "pg_textsearch.debug_segment_graph_snapshot_pause_ms"
	var settable bool
	if err := s.Pool.QueryRow(ctx, `select has_parameter_privilege($1, 'SET')`, pauseSetting).Scan(&settable); err != nil {
		t.Fatal(err)
	}
	if !settable {
		testdb.SkipOutsideCI(t, "the test login may not set "+pauseSetting+", which takes a superuser or a grant")
	}
	conn := connectForTest(t, ctx, s)
	pid = conn.PgConn().PID()
	if _, err := conn.Exec(ctx, fmt.Sprintf(`set %s = %d`, pauseSetting, pause.Milliseconds())); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := conn.Exec(ctx, statement); err != nil && !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Errorf("%s: %v", statement, err)
		}
	}()
	t.Cleanup(func() {
		if _, err := s.Pool.Exec(context.Background(), `select pg_cancel_backend($1)`, int64(pid)); err != nil {
			t.Error(err)
		}
		testwait.ReceiveInCleanup(t, statement+" to end", done)
	})
	return pid, done
}

// indexLocked is the bm25 index on which the session pid has pg_textsearch's lock, or waits for it.
func indexLocked(t *testing.T, s *Store, pid uint32, granted bool) (index string) {
	t.Helper()
	if err := s.Pool.QueryRow(testwait.Context(t), `select coalesce((select objid::regclass::text from pg_locks
		where pid = $1 and locktype = 'object' and classid = 'pg_am'::regclass and granted = $2 limit 1), '')`, int64(pid), granted).Scan(&index); err != nil {
		t.Fatal(err)
	}
	return index
}

// asTableOwner is s under a role that owns search_items and may not read what other roles' sessions
// do: there pg_stat_activity shows no kind of the VACUUM's process.
func asTableOwner(t *testing.T, s *Store) *Store {
	t.Helper()
	seedSearchItemsExec(t, s, "the table's owner", `alter table search_items owner to dispatch_app`)
	owner, _ := singleConnection(t, s)
	if _, err := owner.Pool.Exec(testwait.Context(t), `set role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	owner.searchIndexStepLockTimeout = 500 * time.Millisecond
	return owner
}

// A step on an index whose lock a VACUUM or an ANALYZE has, or waits for, joins nothing and does
// not wait for that lock. These are started by hand, which PostgreSQL ends for no waiting session;
// the automatic VACUUM is TestASearchIndexStepLetsAnAutomaticVacuumFinish (cmd/dispatch).
//
// Negative controls: a step that does not look waits until its lock timeout beside all three; one
// that looks for locks that are held alone waits beside the last.
func TestAStepStandsAsideForAVacuum(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"VACUUM", "ANALYZE"} {
		t.Run(command+" that holds the index's lock", func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStore(t)
			oweAJoin(t, s, 0)
			owner := asTableOwner(t, s)
			pid, _ := runBeside(t, s, 2*time.Second, command+` search_items`)
			var hidden bool
			if err := owner.Pool.QueryRow(ctx, `select backend_type is null from pg_stat_activity where pid = $1`, int64(pid)).Scan(&hidden); err != nil || !hidden {
				t.Fatalf("the owner of the table may not read the kind of the %s's process: %v, %v; want that", command, hidden, err)
			}
			testwait.Until(t, "a step beside the "+command+" on one index", func() (struct{}, bool) {
				index := indexLocked(t, s, pid, true)
				if index == "" {
					return struct{}{}, false
				}
				step, err := owner.CompactSearchIndex(ctx, index)
				if indexLocked(t, s, pid, true) != index {
					return struct{}{}, false
				}
				if !errors.Is(err, ErrSearchIndexStepBesideVacuum) || step.Ran {
					t.Errorf("beside the %s on %s the step answers %+v, %v, want %v", command, index, step, err, ErrSearchIndexStepBesideVacuum)
				}
				return struct{}{}, true
			})
		})
	}
	t.Run("VACUUM that waits for the index's lock", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		s := openTestStore(t)
		owner := asTableOwner(t, s)
		until := func(ended <-chan struct{}, holds func() bool) {
			for !holds() {
				select {
				case <-ended:
					return
				case <-time.After(testwait.Poll):
				}
			}
		}
		segments := 0
		// The reader pauses under a lock inside the index that the other session's join needs at its end.
		// Until then that join keeps the lock for which the VACUUM waits. A round in which the VACUUM did
		// not wait from before the step until after it says nothing, and another one follows.
		testwait.Until(t, "a step beside a VACUUM that waits for the index's lock", func() (struct{}, bool) {
			oweAJoin(t, s, segments)
			segments += 9
			reader, read := runBeside(t, s, 3*time.Second, `select bm25_summarize_index('`+compactedIndex+`')`)
			until(read, func() (reads bool) {
				if err := s.Pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and relation = $2::text::regclass)`, int64(reader), compactedIndex).Scan(&reads); err != nil {
					t.Fatal(err)
				}
				return reads
			})
			joiner, joined := runBeside(t, s, 0, `select bm25_compact_step('`+compactedIndex+`')`)
			until(joined, func() bool { return indexLocked(t, s, joiner, true) == compactedIndex })
			vacuum, vacuumed := runBeside(t, s, 0, `vacuum search_items`)
			waits := func() bool { return indexLocked(t, s, vacuum, false) == compactedIndex }
			until(vacuumed, waits)
			step, err := owner.CompactSearchIndex(ctx, compactedIndex)
			waited := waits()
			for _, ended := range []<-chan struct{}{read, joined, vacuumed} {
				testwait.Receive(t, "the sessions beside the step to end", ended)
			}
			if waited && (!errors.Is(err, ErrSearchIndexStepBesideVacuum) || step.Ran) {
				t.Errorf("beside a VACUUM that waits the step answers %+v, %v, want %v", step, err, ErrSearchIndexStepBesideVacuum)
			}
			return struct{}{}, waited
		})
	})
}

// What takes SHARE UPDATE EXCLUSIVE on search_items and leaves the bm25 indexes alone keeps no step
// from its join.
//
// Negative control: a step that looks at the table's lock alone stands aside.
func TestAStepJoinsBesideAnotherHolderOfTheVacuumsTableLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	oweAJoin(t, s, 0)
	tx, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `lock table search_items in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Errorf("beside a session with that lock alone the step answers %+v, %v, want its join", step, err)
	}
}

// Two processes never join at once: a step that finds the lease of the steps held joins nothing, and
// joins once it is free.
//
// Negative control: a step that does not try the lease joins beside the other one.
func TestAStepThatFindsAnotherProcesssStepJoinsNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	before := oweAJoin(t, s, 0)
	other, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !takeStepLease(t, other) {
		t.Fatal("another process's step did not get the free lease")
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); !errors.Is(err, ErrSearchIndexStepHeld) {
		t.Fatalf("the step beside another one answered %+v, %v, want %v", step, err, ErrSearchIndexStepHeld)
	}
	if after := compactionLevels(t, s); !slices.Equal(after.Levels, before.Levels) {
		t.Fatalf("the refused step moved the segments from %v to %v", before.Levels, after.Levels)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Fatalf("once the lease was free the step answered %+v, %v, want a join", step, err)
	}
}

// A step that its limits end says whether it lost a join: at its statement_timeout, and at a lock
// it waited for after it had worked, it did, and at a lock it waited for from its start it did not.
// A stand-in for bm25_compact_step, first on the store's search_path, takes a known time and waits
// for a lock the test holds.
func TestAStepThatALimitEndsSaysWhetherItLostItsJoin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		body                 string
		statement, lockLimit time.Duration
		want                 error
	}{
		{"its statement_timeout", `perform pg_sleep(60)`, 200 * time.Millisecond, time.Minute, ErrSearchIndexStepCut},
		{"a lock after its work", `perform pg_sleep(1); perform pg_advisory_xact_lock(4711)`, time.Minute, 2 * time.Second, ErrSearchIndexStepCut},
		{"a lock from its start", `perform pg_advisory_xact_lock(4711)`, time.Minute, 2 * time.Second, ErrSearchIndexStepBusy},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
			})
			before := compactionLevels(t, s)
			seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
			seedSearchItemsExec(t, s, "the stand-in", `create function stand_in.bm25_compact_step(regclass) returns boolean
				language plpgsql as 'begin `+row.body+`; return true; end'`)
			holder, err := connectForTest(t, ctx, s).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(4711)`); err != nil {
				t.Fatal(err)
			}
			s.searchIndexStepTimeout, s.searchIndexStepLockTimeout = row.statement, row.lockLimit
			step, err := s.CompactSearchIndex(ctx, compactedIndex)
			if !errors.Is(err, row.want) || step.Ran || !slices.Equal(step.LevelsBefore, before.Levels) {
				t.Fatalf("the step answered %+v, %v, want %v over %v", step, err, row.want, before.Levels)
			}
			if lost := errors.Is(err, ErrSearchIndexStepCut); lost && !slices.Equal(step.Levels, before.Levels) {
				t.Errorf("the step that was cut off says it left %v, want %v", step.Levels, before.Levels)
			}
		})
	}
}
