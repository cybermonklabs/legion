package store

import (
	"cmp"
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
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

func takeLease(t *testing.T, tx pgx.Tx, lease string) (took bool) {
	t.Helper()
	took, err := duty.TryTransactionLease(testwait.Context(t), tx, lease)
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
		return takeLease(t, tx, searchIndexCompactionLease)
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
	// Each statement is one message, so the cancel does not wait for the answer to a prepare, which the process would not hear.
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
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
	if lease && !takeLease(t, tx, searchIndexCompactionLease) {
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

// A write-out of the indexes has the name and the lease of a step, and neither its limit nor its look:
// each of its statements has 4 minutes, and no process and no operator cancels it, though a build waits
// for it. The stand-in for bm25_spill_index keeps the limit that it finds, and waits at the gate.
//
// Negative controls: a write-out with the limit of the steps finds 15 minutes; a look that takes it for
// a step ends it.
func TestAWriteOutKeepsItsFourMinutesAndNoLookEndsIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
	})
	seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
	seedSearchItemsExec(t, s, "the limit of a write-out in seconds", `create sequence stand_in.write_out_limit`)
	seedSearchItemsExec(t, s, "the stand-in", fmt.Sprintf(`create function stand_in.bm25_spill_index(text) returns integer
		language plpgsql as $$ begin
			perform setval('stand_in.write_out_limit', extract(epoch from current_setting('statement_timeout')::interval)::bigint);
			perform pg_advisory_xact_lock(%d);
			return null;
		end $$`, stepGate))
	seedSearchItemsExec(t, s, "a table that no write-out touches", `create table stand_in.elsewhere (v int)`)
	letGo := holdStepGate(t, s)
	wrote := make(chan error, 1)
	go func() {
		_, err := s.WriteOutSearchIndexes(ctx, SearchItemsUnwritten{before: "0"}, false)
		wrote <- err
	}()
	awaitAtStepGate(t, s, "the write-out to reach the gate")
	var pid int64
	if err := s.Pool.QueryRow(ctx, `select pid from pg_stat_activity where datname = current_database() and application_name = $1`,
		SearchIndexStepApplicationName).Scan(&pid); err != nil {
		t.Fatalf("find the write-out by the name of a step: %v", err)
	}
	built := buildElsewhere(t, s, uint32(pid))
	if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
		t.Errorf("beside a write-out that a build waits for, a process answers %v, %v, want that it ended nothing", ended, err)
	}
	if held, ended, err := s.EndSearchIndexStep(ctx); err != nil || !held || ended {
		t.Errorf("beside a write-out an operator hears %v, %v, %v, want that there is no step", held, ended, err)
	}
	letGo()
	if err := testwait.Receive(t, "the write-out to end", wrote); err != nil {
		t.Errorf("the write-out ended with %v, want that it worked to its end", err)
	}
	if err := testwait.Receive(t, "the build to end", built); err != nil {
		t.Errorf("the build beside the write-out: %v", err)
	}
	var limit float64
	if err := s.Pool.QueryRow(ctx, `select last_value::float8 from stand_in.write_out_limit`).Scan(&limit); err != nil || limit != (4*time.Minute).Seconds() {
		t.Errorf("a write-out has %v s for a statement (%v), want 4 minutes", limit, err)
	}
}

// A step for a full level has the whole limit, or the short one that its caller gave it, as its
// statement_timeout. Its own process's look right before the 15 minutes leaves both alone, though a build
// waits for the short one, and so do another process and an operator.
//
// Negative controls: a look that takes the short limit for its own, which is 0 for a step with the whole
// one, cancels that step; a look that does not pass over a step with a short limit cancels this one.
func TestAStepForAFullLevelIsCancelledByNoLookBeforeItsLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		shortLimit, timeout time.Duration
		awaited             bool
	}{
		{name: "the whole limit", timeout: searchIndexStepStatementTimeout(SearchIndexStepTimeout)},
		{name: "a short limit", shortLimit: time.Minute, timeout: time.Minute, awaited: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
			})
			seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
			seedSearchItemsExec(t, s, "the limit of a step in seconds", `create sequence stand_in.step_limit`)
			seedSearchItemsExec(t, s, "a full level", `create function stand_in.bm25_level_counts(regclass) returns integer[] language sql as 'select array[8]'`)
			seedSearchItemsExec(t, s, "the stand-in", fmt.Sprintf(`create function stand_in.bm25_compact_step(regclass) returns boolean
				language plpgsql as $$ begin
					perform setval('stand_in.step_limit', extract(epoch from current_setting('statement_timeout')::interval)::bigint);
					perform pg_advisory_xact_lock(%d);
					return true;
				end $$`, stepGate))
			seedSearchItemsExec(t, s, "a table that no step touches", `create table stand_in.elsewhere (v int)`)
			letGo := holdStepGate(t, s)
			start := time.Unix(0, 0)
			fake := clocktest.New(start)
			s.locking.Clock = fake
			type answer struct {
				step SearchIndexStep
				err  error
			}
			ended := make(chan answer, 1)
			go func() {
				step, err := s.CompactFullSearchIndex(ctx, SearchIndexLevels{Index: compactedIndex, Levels: []int32{8}}, row.shortLimit)
				ended <- answer{step, err}
			}()
			fake.AwaitArmed(t, "the step's first look", 1)
			awaitAtStepGate(t, s, "the step to reach the gate")
			var pid int64
			if err := s.Pool.QueryRow(ctx, `select pid from pg_stat_activity where datname = current_database() and application_name = $1`,
				SearchIndexStepApplicationName).Scan(&pid); err != nil {
				t.Fatalf("find the step by its name: %v", err)
			}
			built := make(<-chan error)
			if row.awaited {
				built = buildElsewhere(t, s, uint32(pid))
				if ended, err := s.EndSearchIndexStepWaitedFor(ctx); err != nil || ended {
					t.Errorf("beside a step with a short limit that a build waits for, a process answers %v, %v, want that it ended nothing", ended, err)
				}
				if held, ended, err := s.EndSearchIndexStep(ctx); err != nil || !held || ended {
					t.Errorf("beside a step with a short limit an operator hears %v, %v, %v, want that there is no step", held, ended, err)
				}
			}
			fake.Set(start.Add(SearchIndexStepTimeout - searchIndexStepLookInterval))
			testwait.Eventually(t, "the look to be over, or the step to end", func() bool {
				return len(ended) > 0 || slices.ContainsFunc(fake.Armed(), start.Add(SearchIndexStepTimeout).Equal)
			})
			letGo()
			if got := testwait.Receive(t, "the step to end", ended); got.err != nil || !got.step.Ran {
				t.Errorf("the step answers %+v, %v, want that it joined", got.step, got.err)
			}
			if row.awaited {
				if err := testwait.Receive(t, "the build to end", built); err != nil {
					t.Errorf("the build beside the step: %v", err)
				}
			}
			var limit float64
			if err := s.Pool.QueryRow(ctx, `select last_value::float8 from stand_in.step_limit`).Scan(&limit); err != nil || limit != row.timeout.Seconds() {
				t.Errorf("the step has %v s for its statement (%v), want %v", limit, err, row.timeout)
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

// jobsBuild is an index that a store of its own on s's database owes, on a table that no step
// touches. start lets the background job build it, and returns once that build waits for the session
// pid. Its session carries the job's name and waits for a lock without a limit.
func jobsBuild(t *testing.T, s *Store) (start func(pid uint32) <-chan error) {
	t.Helper()
	ctx := testwait.Context(t)
	job := storeWithPool(t, s.Pool.Config().ConnString(), func(*pgxpool.Config) {})
	set, err := extendedMigrations(fstest.MapFS{
		"29991231000010_owing.up.sql":   {Data: []byte("create table owing (v int)")},
		"29991231000011_owing_v.up.sql": {Data: markedBuildText("owing_v", "owing (v)")},
	})
	if err != nil {
		t.Fatal(err)
	}
	job.migrations = set
	job.largeTableBytes = -1
	if err := job.Migrate(ctx); err != nil {
		t.Fatalf("migrate the extra set, which records owing_v as owed: %v", err)
	}
	return func(pid uint32) <-chan error {
		t.Helper()
		built := make(chan error, 1)
		go func() {
			answer := <-startBuildOwedIndexes(ctx, job, nil, nil)
			if answer.err == nil && !slices.Contains(answer.built, IndexName{Schema: "public", Index: "owing_v"}) {
				answer.err = fmt.Errorf("the job built %v, want public.owing_v among them", answer.built)
			}
			built <- answer.err
		}()
		testwait.UntilBeforeAnswer(t, "the job's build to wait for the step", "the job", built, func() (struct{}, bool) {
			var waits bool
			err := s.Pool.QueryRow(ctx, `select coalesce(bool_or($2::int = any(pg_blocking_pids(pid))), false) from pg_stat_activity
				where datname = current_database() and application_name = $1`, IndexBuildApplication, int64(pid)).Scan(&waits)
			return struct{}{}, err == nil && waits
		})
		return built
	}
}

// A concurrent index build of another table does not wait out a step: the step's process sees at its
// next look that a session waits, and ends the step, whose clean-up runs to its end. That holds for
// any session, the one of the background job for owed indexes too. A look that finds nobody waiting
// leaves the step at work.
//
// Negative controls: a process that never looks leaves the build waiting for the step's whole
// minute; one that cancels at every look ends the step at the first; a look that passes over the
// job's session leaves its build waiting.
func TestAStepEndsForAConcurrentBuildThatWaitsForIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		builder string
		prepare func(t *testing.T, s *Store) (start func(pid uint32) <-chan error)
	}{
		{"another session", func(t *testing.T, s *Store) func(pid uint32) <-chan error {
			return func(pid uint32) <-chan error { return buildElsewhere(t, s, pid) }
		}},
		{"the job for owed indexes", jobsBuild},
	} {
		t.Run(row.builder, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openStoreWithALongStep(t)
			build := row.prepare(t, s)
			fake := clocktest.New(time.Unix(0, 0))
			s.locking.Clock = fake
			ended := make(chan error, 1)
			go func() {
				step, err := s.CompactSearchIndex(ctx, compactedIndex)
				if step.Ran {
					err = errors.Join(err, errors.New("the step worked to its end"))
				}
				ended <- err
			}()
			first := fake.AwaitArmed(t, "the step's first look for a session that waits", 1)[0]
			pid := awaitStepAsleep(t, s)
			fake.Set(first)
			second := first.Add(searchIndexStepLookInterval)
			testwait.UntilBeforeAnswer(t, "the look after the one that found nobody", "the step", ended, func() (struct{}, bool) {
				return struct{}{}, slices.Contains(fake.Armed(), second)
			})
			awaitAsleep(t, s, pid)

			built := build(pid)
			fake.Set(second)
			if err := testwait.Receive(t, "the step to end", ended); !errors.Is(err, ErrSearchIndexStepGaveWay) || errors.Is(err, ErrSearchIndexStepCut) {
				t.Errorf("the step that a build waited for answered %v, want %v", err, ErrSearchIndexStepGaveWay)
			}
			if err := testwait.Receive(t, "the build to end", built); err != nil {
				t.Errorf("the build beside the step: %v", err)
			}
			if !cleanedUp(t, s) {
				t.Error("the clean-up of the step did not get to its end")
			}
			awaitStepLeaseFree(t, s)
		})
	}
}

// While a step's transaction stands, it holds the lease of the steps and no other advisory lock, so
// the worker of another process takes the search items lock and writes. Its session gives up a wait
// for a lock after 2 s.
//
// Negative control: a step that takes the search items lock makes the worker's batch fail.
func TestAWorkerBatchWritesWhileAStepsTransactionStands(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	seedSearchItemsProject(t, s)
	seedSearchItemsIssue(t, s, 1, "The comment's issue")
	drainSearchItems(t, s)
	before := oweAJoin(t, s, 0)
	seedSearchItemsExec(t, s, "a comment for the worker", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, 'written beside a step')`, searchItemsAlice)
	worker, _ := singleConnection(t, s)
	if _, err := worker.Pool.Exec(ctx, `set lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(_ context.Context, tx pgx.Tx) error {
		var locks, leases int
		if err := s.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where classid = $2::int::oid and objid = hashtext($3)::oid and objsubid = 2)
			  from pg_locks where locktype = 'advisory' and granted and pid = $1`,
			int64(tx.Conn().PgConn().PID()), duty.LeaseNamespace, searchIndexCompactionLease).Scan(&locks, &leases); err != nil || locks != 1 || leases != 1 {
			return fmt.Errorf("the step holds %d advisory locks, the lease of the steps %d times (%v), want that lease alone", locks, leases, err)
		}
		if taken, _, holds, err := worker.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || !holds || taken != 1 {
			return fmt.Errorf("the worker's batch beside the step took %d rows, held its lease %v and answered %v, want 1 row under the lease", taken, holds, err)
		}
		return nil
	}
	step, err := s.CompactSearchIndex(ctx, compactedIndex)
	if err != nil {
		t.Fatal(err)
	}
	if !step.Ran || step.Levels[0] >= before.Levels[0] || !slices.Equal(step.LevelsBefore, before.Levels) {
		t.Errorf("the step answered %+v from %v, want a join that leaves fewer segments at level 0", step, before.Levels)
	}
	requireSearchItems(t, commentsOf(storedSearchItems(t, s)), commentsOf(expectedSearchItems(t, s)))
}

func commentsOf(rows map[searchItemKey]searchItemRow) map[searchItemKey]searchItemRow {
	comments := map[searchItemKey]searchItemRow{}
	for key, row := range rows {
		if key.kind == "comment" {
			comments[key] = row
		}
	}
	return comments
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
	if !takeLease(t, other, searchIndexCompactionLease) {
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

// The two kinds of work on the bm25 indexes that have a transaction, a name and a lease of their own.
var searchIndexWorks = []struct {
	name, application, lease, otherLease string
	written                              string // where the rows that it must not write are counted
	statement, server                    string // its statement_timeout, and searchIndexStepSession where it sets that
	run                                  func(context.Context, *Store) error
}{
	{"a step", SearchIndexStepApplicationName, searchIndexCompactionLease, searchIndexWriteOutLease, "pg_stat_xact_all_tables", "20min", "0 0 error", func(ctx context.Context, s *Store) error {
		step, err := s.CompactSearchIndex(ctx, compactedIndex)
		if err == nil && !step.Ran {
			return errors.New("the step joined nothing")
		}
		return err
	}},
	{"a write-out", SearchIndexWriteOutApplicationName, searchIndexWriteOutLease, searchIndexCompactionLease, "pg_stat_xact_user_tables", "4min", "", func(ctx context.Context, s *Store) error {
		return s.writeOutSearchIndex(ctx, compactedIndex, true)
	}},
}

// A step or a write-out whose process freezes between its statement and its COMMIT loses its session
// at the limit that each session of the store has for sitting idle in a transaction, and another
// process gets the lease. The work stands: it was published before.
//
// Negative controls: where the pool's sessions have no such limit, or a step lifts it, the frozen
// one keeps the lease for as long as it is frozen.
func TestAStepFrozenBeforeItsCommitLosesItsSessionAndTheLease(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams[idleTransactionSetting] = "1000"
			})
			before := oweAJoin(t, s, 0)
			seedSearchItemsExec(t, s, "a message in the index's memory", savedMessage, "first")
			other := connectForTest(t, ctx, s)
			s.beforeSearchIndexStepCommit = func(context.Context, pgx.Tx) error {
				testwait.Eventually(t, "another process to get the lease of the frozen one", func() bool {
					tx, err := other.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback(ctx) }()
					return takeLease(t, tx, work.lease)
				})
				return nil
			}
			if err := work.run(ctx, s); !ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
				t.Fatalf("%s that froze answered %v, want its session ended for sitting idle", work.name, err)
			}
			if after := compactionLevels(t, s); slices.Equal(after.Levels, before.Levels) {
				t.Errorf("after %s that froze %s reads %v as before it, want its work to stand", work.name, compactedIndex, after.Levels)
			}
		})
	}
}

// A step and a write-out each run under limits and a name of their own, but under their session's
// limit on sitting idle, and their connection goes back to the pool with what it had. Neither writes
// a row of a table of Dispatch, which is what lets a read that waits for open writers of events pass over
// them (textVersionsOpenWritersQuery): a row of the test's own shows that the count sees one. A step
// writes none of a system table either, and a write-out changes its index's row in pg_class.
//
// Negative controls: a step that sets no statement_timeout, or lets the server end its session, reads
// the session's; a step that writes a row counts 1.
func TestAStepHasItsOwnLimitsAndNameAndWritesNoRow(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			migrated := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["client_connection_check_interval"] = "1s"
				config.ConnConfig.RuntimeParams["transaction_timeout"] = "1h"
			})
			oweAJoin(t, migrated, 0)
			seedSearchItemsExec(t, migrated, "a message in the index's memory", savedMessage, "first")
			s, _ := singleConnection(t, migrated)
			requireOwnLimitsAndNoRow(t, s, work.application, work.written, work.statement, work.server, work.run)
		})
	}
}

func requireOwnLimitsAndNoRow(t *testing.T, s *Store, application, written, statement, server string, run func(context.Context, *Store) error) {
	t.Helper()
	ctx := testwait.Context(t)
	const settings = `select current_setting('statement_timeout'), current_setting('lock_timeout'), current_setting('idle_in_transaction_session_timeout'), current_setting('application_name'),
		current_setting('client_connection_check_interval') || ' ' || current_setting('transaction_timeout') || ' ' || current_setting('client_min_messages')`
	writtenRows := `select coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0)::bigint from ` + written
	type bounds struct{ statement, lock, idle, name, server string }
	var before, inside, after bounds
	if err := s.Pool.QueryRow(ctx, settings).Scan(&before.statement, &before.lock, &before.idle, &before.name, &before.server); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, settings).Scan(&inside.statement, &inside.lock, &inside.idle, &inside.name, &inside.server); err != nil {
			t.Errorf("read the limits: %v", err)
			return nil
		}
		var rows, witness int64
		if err := tx.QueryRow(ctx, writtenRows).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("the transaction wrote %d rows (%v), want none", rows, err)
			return nil
		}
		if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('comment', 'witness')`); err != nil {
			t.Errorf("write the witness: %v", err)
			return nil
		}
		if err := tx.QueryRow(ctx, writtenRows).Scan(&witness); err != nil || witness != 1 {
			t.Errorf("control: after one insert the transaction counts %d rows (%v), want 1", witness, err)
		}
		return nil
	}
	if err := run(ctx, s); err != nil || inside.name == "" {
		t.Fatalf("the work answered %v (its transaction was read: %v)", err, inside.name != "")
	}
	if err := s.Pool.QueryRow(ctx, settings).Scan(&after.statement, &after.lock, &after.idle, &after.name, &after.server); err != nil {
		t.Fatal(err)
	}
	if want := (bounds{statement, "40s", before.idle, application, cmp.Or(server, before.server)}); inside != want {
		t.Errorf("the work ran under %+v, want %+v", inside, want)
	}
	if after != before || after.name == inside.name {
		t.Errorf("after the work its connection holds %+v, want what it held before it, %+v", after, before)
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

// A search at a past time is answered for a time after a running step or write-out began, since
// neither writes an event. Any other open transaction of the same role still ends the reach at its own
// start, since it may write an event that carries that time, and so does one that has the name without
// the lease that goes with it, or with that lease in shared mode, or the lease without the name.
//
// Negative controls: a query that does not leave the step out ends the reach at the step's start; a
// query that asks for the name alone, for the lease alone, for either lease, or for the lease in any
// mode, answers a reach after the start of the transaction that has it.
func TestAStepDoesNotHoldBackASearchAtAPastTime(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			requireNoHoldOnThePast(t, work.application, work.lease, work.otherLease, work.run)
		})
	}
}

func requireNoHoldOnThePast(t *testing.T, application, lease, otherLease string, run func(context.Context, *Store) error) {
	t.Helper()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	s.TextVersionsReachMargin = 10 * time.Millisecond
	seedSearchItemsExec(t, s, "a fill with nothing left to write", `
		insert into search_text_versions_fill (id, event_id, reach, rules)
		select 1, coalesce(max(id), 0), now() - interval '1 hour', $1 from events`, TextVersionsRules)
	oweAJoin(t, s, 0)
	justAfter := func(tx pgx.Tx) (start, cut time.Time) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select now()`).Scan(&start); err != nil {
			t.Fatal(err)
		}
		cut = start.Add(time.Millisecond)
		testwait.Eventually(t, "the database's clock to pass the cut and the margin", func() bool {
			return databaseNow(t, s.Pool).After(cut.Add(10 * s.TextVersionsReachMargin))
		})
		return start, cut
	}
	reached := false
	s.beforeSearchIndexStepCommit = func(_ context.Context, tx pgx.Tx) error {
		reached = true
		start, cut := justAfter(tx)
		if reach, ok, err := s.TextVersionsReach(ctx); err != nil || !ok || reach.Before(cut) {
			t.Errorf("beside the step, which began at %s, the reach is %s (%v, %v), want a time after that start", start, reach, ok, err)
		}
		for _, privilege := range []string{"INSERT", "UPDATE"} {
			var oldest *time.Time
			var hidden bool
			if err := s.Pool.QueryRow(ctx, textVersionsOpenWritersQuery, privilege).Scan(&oldest, &hidden); err != nil || hidden || oldest != nil && !oldest.After(start) {
				t.Errorf("with %s the oldest open writer began at %v (hidden %v, %v), want none as old as the step's %s", privilege, oldest, hidden, err, start)
			}
		}
		return nil
	}
	if err := run(ctx, s); err != nil || !reached {
		t.Fatalf("the work: %v (its transaction was read: %v)", err, reached)
	}

	for _, other := range []struct {
		what   string
		name   bool
		lease  string
		shared bool
	}{
		{what: "another transaction"},
		{what: "a transaction with the name and no lease", name: true},
		{what: "a transaction with the lease and another name", lease: lease},
		{what: "a transaction with the name and the lease of the other work", name: true, lease: otherLease},
		{what: "a transaction with the name and its lease in shared mode", name: true, shared: true},
	} {
		writer, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if other.name {
			if _, err := writer.Exec(ctx, `set local application_name = '`+application+`'`); err != nil {
				t.Fatal(err)
			}
		}
		if other.lease != "" && !takeLease(t, writer, other.lease) {
			t.Fatalf("%s did not get the free lease", other.what)
		}
		if other.shared {
			if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2))`, duty.LeaseNamespace, lease); err != nil {
				t.Fatal(err)
			}
		}
		start, _ := justAfter(writer)
		if reach, ok, err := s.TextVersionsReach(ctx); err != nil || !ok || reach.After(start) {
			t.Errorf("beside %s, which began at %s, the reach is %s (%v, %v), want a time no later than that start", other.what, start, reach, ok, err)
		}
		if err := writer.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// A write-out runs beside a step: while a step that has joined segments still holds its transaction
// open, and so the lease of the steps, a write-out adds a segment to the same index and clears the note of
// a row that was saved before. The note of a row saved in that moment would stay until the step commits,
// since a step takes a transaction ID as it publishes its join. It has none while it joins, so then it
// holds back no note (TestTheNotesAreClearedWhileAStepRuns).
//
// Negative control: a write-out under the lease of the steps answers ErrSearchIndexStepHeld and
// leaves the note.
func TestAWriteOutRunsBesideAStep(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	oweAJoin(t, s, 0)
	if err := s.LeaveSearchIndexJoinsToSteps(ctx); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, s, "a message", savedMessage, "first")
	reached := false
	s.beforeSearchIndexStepCommit = func(context.Context, pgx.Tx) error {
		s.beforeSearchIndexStepCommit = nil
		reached = true
		before := compactionLevels(t, s).Levels
		testwait.Eventually(t, "the write-out to clear every note beside the step", func() bool {
			due, err := s.SearchItemsUnwritten(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.WriteOutSearchIndexes(ctx, due, true); err != nil {
				t.Fatalf("the write-out beside a step answered %v", err)
			}
			return len(unwrittenNotes(t, s)) == 0
		})
		if after := compactionLevels(t, s).Levels; after[0] != before[0]+1 {
			t.Errorf("beside the step the write-out moved the segments of %s from %v to %v, want one more", compactedIndex, before, after)
		}
		return nil
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran || !reached {
		t.Fatalf("the step beside a write-out answers %+v, %v (its transaction was read: %v), want its join", step, err, reached)
	}
}

const savedMessage = `
	insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
	values ('message', $1, now(), 'message', $1, $1, to_tsvector('english', $1))`

func unwrittenNotes(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.Pool.Query(testwait.Context(t), `select id from search_items_unwritten order by id`)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return notes
}

func requireNotes(t *testing.T, s *Store, when string, want ...string) {
	t.Helper()
	if notes := unwrittenNotes(t, s); !slices.Equal(notes, want) {
		t.Errorf("%s the notes are %q, want %q", when, notes, want)
	}
}

// A write-out puts the memory of the indexes into segments and then clears the notes of the rows
// that were saved before it was due. The note of a later save stays, also one of a save that was open
// then. Where another process holds the lease, nothing is written and every note stays: beside the steps
// that is the lease of the write-outs, and between them that of the steps.
//
// Negative control: a write-out that clears the notes before it writes leaves none beside the held
// lease.
func TestAWriteOutClearsOnlyTheNotesOfTheRowsThatItWrote(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		besideSteps bool
		lease       string
	}{{"beside the steps", true, searchIndexWriteOutLease}, {"between the steps", false, searchIndexCompactionLease}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOnlyTheWrittenNotesCleared(t, row.besideSteps, row.lease)
		})
	}
}

func requireOnlyTheWrittenNotesCleared(t *testing.T, besideSteps bool, lease string) {
	t.Helper()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	if besideSteps {
		if err := s.LeaveSearchIndexJoinsToSteps(ctx); err != nil {
			t.Fatal(err)
		}
	}
	seedSearchItemsExec(t, s, "a message", savedMessage, "first")
	testwait.Eventually(t, "the first save to be older than every open transaction", func() bool {
		unwritten, err := s.SearchItemsUnwritten(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return unwritten.Rows == 1
	})
	open, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open.Exec(ctx, savedMessage, "second"); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, s, "a later message", savedMessage, "third")
	var due SearchItemsUnwritten
	testwait.Eventually(t, "the first save alone to be due", func() bool {
		if due, err = s.SearchItemsUnwritten(ctx); err != nil {
			t.Fatal(err)
		}
		return due.Rows == 1
	})
	other, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !takeLease(t, other, lease) {
		t.Fatal("another process's write-out did not get the free lease")
	}
	before := compactionLevels(t, s)
	if _, err := s.WriteOutSearchIndexes(ctx, due, besideSteps); !errors.Is(err, ErrSearchIndexStepHeld) {
		t.Fatalf("the write-out beside another one answered %v, want %v", err, ErrSearchIndexStepHeld)
	}
	requireNotes(t, s, "beside another write-out", "first", "third")
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteOutSearchIndexes(ctx, due, besideSteps); err != nil {
		t.Fatal(err)
	}
	if after := compactionLevels(t, s); after.Levels[0] != before.Levels[0]+1 {
		t.Errorf("the write-out moved the segments of %s from %v to %v, want one more", compactedIndex, before.Levels, after.Levels)
	}
	requireNotes(t, s, "after the write-out", "third")
	if err := open.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireNotes(t, s, "once the open save has ended", "second", "third")
}

// dueNotes reads the notes once as many of them as want can be cleared.
func dueNotes(t *testing.T, s *Store, want int) (due SearchItemsUnwritten) {
	t.Helper()
	testwait.Eventually(t, "the saves to be older than every open transaction", func() bool {
		var err error
		if due, err = s.SearchItemsUnwritten(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		return due.Rows == want
	})
	return due
}

// While pg_repack rebuilds search_items, a write-out writes nothing out and leaves every note, because the
// rows saved meanwhile stand in the memory of the new indexes. The next one after it does its work. The
// rebuild shows by pg_repack's trigger together with its lock. The trigger alone, which a rebuild that was
// stopped leaves behind, holds no note back, and neither does the lock alone, which a VACUUM takes.
//
// Negative controls: a write-out that does not look clears the note beside the rebuild; one that looks for
// the trigger alone, or for the lock alone, leaves the note in that row.
func TestAWriteOutLeavesTheNotesWhileSearchItemsIsRebuilt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		trigger, locked bool
		want            error
	}{
		{"a rebuild", true, true, ErrSearchItemsRebuilt},
		{"the trigger that a stopped rebuild left", true, false, nil},
		{"the lock of a VACUUM", false, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStore(t)
			if err := s.LeaveSearchIndexJoinsToSteps(ctx); err != nil {
				t.Fatal(err)
			}
			if row.trigger {
				if _, err := s.Pool.Exec(ctx, `
					create function repack_trigger() returns trigger language plpgsql as $$ begin return null; end $$;
					create trigger repack_trigger after insert or update or delete on search_items for each row execute function repack_trigger()`); err != nil {
					t.Fatal(err)
				}
			}
			rebuild, err := connectForTest(t, ctx, s).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if row.locked {
				if _, err := rebuild.Exec(ctx, `lock table search_items in share update exclusive mode`); err != nil {
					t.Fatal(err)
				}
			}
			seedSearchItemsExec(t, s, "a message", savedMessage, "saved")
			before := compactionLevels(t, s)
			if _, err := s.WriteOutSearchIndexes(ctx, dueNotes(t, s, 1), true); !errors.Is(err, row.want) {
				t.Fatalf("beside %s the write-out answers %v, want %v", row.name, err, row.want)
			}
			if row.want != nil {
				requireNotes(t, s, "beside "+row.name, "saved")
				if after := compactionLevels(t, s); !slices.Equal(after.Levels, before.Levels) {
					t.Errorf("beside %s the write-out moved the segments from %v to %v, want no move", row.name, before.Levels, after.Levels)
				}
				if err := rebuild.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := s.WriteOutSearchIndexes(ctx, dueNotes(t, s, 1), true); err != nil {
					t.Fatal(err)
				}
			}
			requireNotes(t, s, "after the write-out")
			if after := compactionLevels(t, s); after.Levels[0] != before.Levels[0]+1 {
				t.Errorf("the write-out moved the segments from %v to %v, want one more", before.Levels, after.Levels)
			}
		})
	}
}

// A REINDEX CONCURRENTLY of an index ends well beside the change of its option. It holds the lock that the
// change needs, and near its end it waits for the snapshot of each older transaction. So the change gives up
// after a moment, and the next call makes it. It says that it did nothing also where its answer comes a second
// after its lock timeout, as on a busy machine.
//
// Negative controls: where the change waits for that lock as long as a step does, PostgreSQL ends the rebuild
// or the change with "deadlock detected"; where the time of its answer decides, as for a step, the late answer
// says that the change lost its work.
func TestLeavingTheJoinsToTheStepsLetsAConcurrentReindexEnd(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = lateLockTimeouts{time.Second} })
	is := func(condition string, args ...any) (is bool) {
		t.Helper()
		if err := s.Pool.QueryRow(ctx, `select `+condition, args...).Scan(&is); err != nil {
			t.Fatal(err)
		}
		return is
	}
	writer, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, savedMessage, "open"); err != nil {
		t.Fatal(err)
	}
	pid, rebuilt := runBeside(t, s, 0, `reindex index concurrently `+compactedIndex)
	testwait.Eventually(t, "the rebuild to hold the index and wait for the open save", func() bool {
		return is(`exists (select from pg_locks where pid = $1 and relation = $2::text::regclass and granted and mode = 'ShareUpdateExclusiveLock')
			and exists (select from pg_locks where pid = $1 and locktype = 'virtualxid' and not granted)`, int64(pid), compactedIndex)
	})
	left := make(chan error, 1)
	go func() { left <- s.LeaveSearchIndexJoinsToSteps(ctx) }()
	testwait.Eventually(t, "the change to wait for the rebuild's lock, or to have given up", func() bool {
		return len(left) == 1 || is(`exists (select from pg_stat_activity where datname = current_database() and application_name = $1 and wait_event_type = 'Lock')`, SearchIndexStepApplicationName)
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the change to end", left); !errors.Is(err, ErrSearchIndexStepBusy) {
		t.Errorf("beside the rebuild the change answers %v, want %v", err, ErrSearchIndexStepBusy)
	}
	testwait.Receive(t, "the rebuild to end", rebuilt)
	if !is(`bool_and(indisvalid) from pg_index where indrelid = 'search_items'::regclass`) {
		t.Error("the rebuild left an invalid index")
	}
	if err := s.LeaveSearchIndexJoinsToSteps(ctx); err != nil {
		t.Errorf("after the rebuild the change answers %v", err)
	}
}

type lateLockTimeouts struct{ by time.Duration }

func (lateLockTimeouts) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (l lateLockTimeouts) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ReadSQLState(data.Err).Is(pgerrcode.LockNotAvailable) {
		time.Sleep(l.by)
	}
}

// A write-out clears a great number of notes in portions, each in a transaction of its own, so a write of
// a search item waits for one portion at most. It clears all that are due and leaves a later note.
//
// Negative control: a clearing of all due notes in one statement deletes 12,000 at once.
func TestAWriteOutClearsTheNotesInPortions(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	const notes = 2*searchItemsClearedAtOnce + 2000
	if _, err := s.Pool.Exec(ctx, `
		create table portions (transaction xid8, notes int);
		create function note_portion() returns trigger language plpgsql as $$
		begin insert into portions select pg_current_xact_id(), count(*) from gone; return null; end $$;
		create trigger portion after delete on search_items_unwritten referencing old table as gone
		  for each statement execute function note_portion();
		insert into search_items_unwritten select 'message', 'note ' || n, '3' from generate_series(1, `+fmt.Sprint(notes)+`) n;
		insert into search_items_unwritten values ('message', 'later', '9000000000000000000')`); err != nil {
		t.Fatal(err)
	}
	unwritten, err := s.SearchItemsUnwritten(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteOutSearchIndexes(ctx, unwritten, false); err != nil {
		t.Fatal(err)
	}
	requireNotes(t, s, "after the write-out", "later")
	var most, cleared, transactions int
	if err := s.Pool.QueryRow(ctx, `select max(notes), sum(notes), count(distinct transaction) from portions where notes > 0`).Scan(&most, &cleared, &transactions); err != nil {
		t.Fatal(err)
	}
	if most != searchItemsClearedAtOnce || cleared != notes || transactions != 3 {
		t.Errorf("the write-out cleared %d notes in %d transactions, at most %d in one; want %d in 3, at most %d", cleared, transactions, most, notes, searchItemsClearedAtOnce)
	}
}

// searchIndexDefinitions reads what an index build or a change of an option would change of the nine bm25
// indexes: the file, the row version and the options of each.
func searchIndexDefinitions(t *testing.T, s *Store) (definitions string) {
	t.Helper()
	if err := s.Pool.QueryRow(testwait.Context(t), `
		select string_agg(format('%s %s %s %s %s', c.relname, c.oid, c.relfilenode, c.reloptions, c.xmin), E'\n' order by c.relname)
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25'`).Scan(&definitions); err != nil {
		t.Fatal(err)
	}
	return definitions
}

// Beside the steps nothing is written out while an index lacks the option, since the write-out would join
// there. Once the joins are left to the steps, a write-out adds one segment to an index that owes a join and
// joins nothing, and it leaves the definition of every index as it was, down to the version of its row in
// pg_class, so no session reads one again. The builder takes no such index for another one.
//
// Negative control: a write-out without the option joins.
func TestAWriteOutBesideTheStepsJoinsNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	before := oweAJoin(t, s, 0)
	seedSearchItemsExec(t, s, "no note of the rows before", `delete from search_items_unwritten`)
	seedSearchItemsExec(t, s, "a message", savedMessage, "message")
	if _, err := s.WriteOutSearchIndexes(ctx, dueNotes(t, s, 1), true); !errors.Is(err, ErrSearchIndexJoinsInWrites) {
		t.Errorf("with indexes that join in their writes the write-out answers %v, want %v", err, ErrSearchIndexJoinsInWrites)
	}
	requireNotes(t, s, "after a write-out that did nothing", "message")
	if after := compactionLevels(t, s); !slices.Equal(after.Levels, before.Levels) {
		t.Errorf("the write-out that did nothing leaves the segments %v, want %v", after.Levels, before.Levels)
	}
	if err := s.LeaveSearchIndexJoinsToSteps(ctx); err != nil {
		t.Fatal(err)
	}
	definitions := searchIndexDefinitions(t, s)
	if _, err := s.WriteOutSearchIndexes(ctx, dueNotes(t, s, 1), true); err != nil {
		t.Fatal(err)
	}
	requireNotes(t, s, "after the write-out")
	before.Levels[0]++
	if after := compactionLevels(t, s); !slices.Equal(after.Levels, before.Levels) {
		t.Errorf("the write-out leaves the segments %v, want %v", after.Levels, before.Levels)
	}
	if after := searchIndexDefinitions(t, s); after != definitions {
		t.Errorf("the write-out changes the indexes to\n%s\nwant them as they were\n%s", after, definitions)
	}
	if results, err := s.BuildSearchIndexes(ctx); err != nil || len(results) != 0 {
		t.Errorf("the index builder answers %v, %v after the write-out, want no build", results, err)
	}
}

// A step of an index that leaves its joins to the steps joins eight segments of a level, and does not ask the
// extension while no level has as many. One whose caller gives it a limit is ended by that limit, says so, and
// leaves the segments as they were. A stand-in for bm25_compact_step takes the place of the second and the
// third step.
//
// Negative controls: a step that asks the extension without a full level answers that it joined some; one that
// answers a short limit as the whole one rests the index.
func TestAStepForAFullLevelJoinsEightAndAShortOneSaysThatItsLimitEndedIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
	})
	before := oweAJoin(t, s, 0)
	step, err := s.CompactFullSearchIndex(ctx, before, time.Minute)
	if want := before.Levels[0] - 8; err != nil || !step.Ran || step.NotShort || step.Levels[0] != want || step.Levels[1] != before.Levels[1]+1 {
		t.Fatalf("with %v the step answers %+v, %v, want eight of level 0 joined", before.Levels, step, err)
	}
	left := step.Levels
	seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
	seedSearchItemsExec(t, s, "the stand-in", `create function stand_in.bm25_compact_step(regclass) returns boolean
		language plpgsql as 'begin perform pg_sleep(5); return true; end'`)
	if step, err := s.CompactFullSearchIndex(ctx, SearchIndexLevels{Index: compactedIndex, Levels: left}, 0); err != nil || step.Ran || !slices.Equal(step.Levels, left) || !slices.Equal(compactionLevels(t, s).Levels, left) {
		t.Errorf("with %v the step answers %+v, %v, want nothing joined", left, step, err)
	}

	before = oweAJoin(t, s, 9)
	step, err = s.CompactFullSearchIndex(ctx, before, 200*time.Millisecond)
	if !errors.Is(err, ErrSearchIndexStepShort) || errors.Is(err, ErrSearchIndexStepCut) || step.Ran {
		t.Errorf("the step with a limit of 200 ms answers %+v, %v, want %v", step, err, ErrSearchIndexStepShort)
	}
	if after := compactionLevels(t, s); !slices.Equal(after.Levels, before.Levels) {
		t.Errorf("the step that was cut off leaves the segments %v, want %v", after.Levels, before.Levels)
	}
}

// Each call leaves the joins to the steps on every index that lacks the option, also on one that was built anew
// without it, and changes no other. It does so under the lease of the steps, which a rebuild of search_items
// holds for its whole run, because the exchange of pg_repack refuses an old index whose options changed. Where
// every index has the option it needs no lease. The lock that a VACUUM holds on the table does not keep it back.
//
// Negative controls: a change under no lease comes beside the rebuild; a call that changes every index gives the
// others a new row version.
func TestTheJoinsAreLeftToTheStepsOnEachIndexThatLacksTheOption(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	leave := func(when string, want error) (definitions string) {
		t.Helper()
		if err := s.LeaveSearchIndexJoinsToSteps(ctx); !errors.Is(err, want) {
			t.Errorf("%s the store answers %v, want %v", when, err, want)
		}
		return searchIndexDefinitions(t, s)
	}
	built := searchIndexDefinitions(t, s)
	rebuild, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !takeLease(t, rebuild, searchIndexCompactionLease) {
		t.Fatal("the rebuild did not get the free lease")
	}
	if after := leave("beside a rebuild", ErrSearchIndexStepHeld); after != built {
		t.Errorf("beside a rebuild the indexes change to\n%s\nwant\n%s", after, built)
	}
	if err := rebuild.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	set := leave("after the rebuild", nil)
	if all := strings.Count(built, "\n") + 1; strings.Count(set, "compaction=manual") != all {
		t.Errorf("after the rebuild the indexes are\n%s\nwant the option on all %d", set, all)
	}

	var definition string
	if err := s.Pool.QueryRow(ctx, `select replace(pg_get_indexdef($1::text::regclass), ', compaction=manual', '')`, compactedIndex).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, s, "one index less", `drop index `+compactedIndex)
	seedSearchItemsExec(t, s, "the index built anew", definition)
	if missing := strings.Count(set, "compaction=manual") - strings.Count(searchIndexDefinitions(t, s), "compaction=manual"); missing != 1 {
		t.Fatalf("control: %d indexes lack the option, want the one built anew", missing)
	}
	vacuum, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vacuum.Exec(ctx, `lock table search_items in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	again := leave("with one index built anew, beside a VACUUM", nil)
	others := func(definitions string) []string {
		return slices.DeleteFunc(strings.Split(definitions, "\n"), func(line string) bool { return strings.HasPrefix(line, compactedIndex+" ") })
	}
	if strings.Count(again, "compaction=manual") != strings.Count(set, "compaction=manual") || !slices.Equal(others(again), others(set)) {
		t.Errorf("with one index built anew the indexes change from\n%s\nto\n%s\nwant the option on that one alone", set, again)
	}
	if !takeLease(t, vacuum, searchIndexCompactionLease) {
		t.Fatal("another session did not get the free lease")
	}
	if after := leave("with the option on every index, beside another step", nil); after != again {
		t.Errorf("with the option on every index the indexes change to\n%s\nwant\n%s", after, again)
	}
}

// TestAWriteOutGoesOnPastAnIndexThatFails writes out twice while one index fails. The other indexes
// are written. An index of the names that fails keeps no note, is logged each time, and is the answer.
// WriteOutSearchNames then tries it alone, until it is written. An index of the texts that fails keeps
// every note and is the write-out's error.
//
// Negative controls: a write-out that stops at the first error clears no note beside the failed index
// of the names; one that clears whatever failed loses the note beside the failed index of the texts.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the write-outs.
func TestAWriteOutGoesOnPastAnIndexThatFails(t *testing.T) {
	for _, row := range []struct {
		index       string
		notes, left []string
	}{
		{"search_items_name_bm25_issue", nil, []string{"search_items_name_bm25_issue"}},
		{"search_items_bm25_ask", []string{"first"}, nil},
	} {
		t.Run(row.index, func(t *testing.T) {
			logged := &logtest.Recorder{}
			logtest.SetDefault(t, logged)
			ctx := testwait.Context(t)
			s := openTestStore(t)
			seedSearchItemsExec(t, s, "the library's own write-out under another name", `alter function bm25_spill_index(text) rename to bm25_spill_index_itself`)
			seedSearchItemsExec(t, s, "a write-out that fails on one index", `create function bm25_spill_index(index_name text) returns integer language plpgsql as $$
				begin
					if index_name = '`+row.index+`' then raise exception 'planted'; end if;
					return bm25_spill_index_itself(index_name);
				end $$`)
			seedSearchItemsExec(t, s, "a message", savedMessage, "first")
			var due SearchItemsUnwritten
			testwait.Eventually(t, "the save to be due", func() (ready bool) {
				var err error
				if due, err = s.SearchItemsUnwritten(ctx); err != nil {
					t.Fatal(err)
				}
				return due.Rows == 1
			})
			before := compactionLevels(t, s)
			for range 2 {
				left, err := s.WriteOutSearchIndexes(ctx, due, false)
				if !slices.Equal(left, row.left) || (err != nil) != (row.left == nil) || err != nil && !strings.Contains(err.Error(), row.index) {
					t.Errorf("the write-out answers %v, %v, want the names %v or an error that names %s", left, err, row.left, row.index)
				}
			}
			if after := compactionLevels(t, s); after.Levels[0] != before.Levels[0]+1 {
				t.Errorf("the write-outs moved the segments of %s from %v to %v, want one more", compactedIndex, before.Levels, after.Levels)
			}
			requireNotes(t, s, "after two write-outs", row.notes...)
			lines := 0
			for _, record := range logged.Records() {
				if record.Message == searchNameIndexNotWrittenLine {
					lines++
				}
			}
			if lines != 2*len(row.left) {
				t.Errorf("the write-outs log %d lines of a failed index of the names, want %d", lines, 2*len(row.left))
			}
			if row.left == nil {
				return
			}
			seedSearchItemsExec(t, s, "a later message", savedMessage, "second")
			before = compactionLevels(t, s)
			if left, err := s.WriteOutSearchNames(ctx, row.left, false); err != nil || !slices.Equal(left, row.left) {
				t.Errorf("while %s fails the write-out of the names answers %v, %v, want it left", row.index, left, err)
			}
			seedSearchItemsExec(t, s, "the library's own write-out again", `create or replace function bm25_spill_index(index_name text) returns integer language sql as 'select bm25_spill_index_itself(index_name)'`)
			if left, err := s.WriteOutSearchNames(ctx, row.left, false); err != nil || len(left) != 0 {
				t.Errorf("once %s can be written the write-out of the names answers %v, %v, want none left", row.index, left, err)
			}
			if after := compactionLevels(t, s); !slices.Equal(after.Levels, before.Levels) {
				t.Errorf("the write-outs of the names moved the segments of %s from %v to %v", compactedIndex, before.Levels, after.Levels)
			}
			requireNotes(t, s, "after the write-outs of the names", "second")
		})
	}
}

// TestAKeyFillWhoseRowsMoveWritesNoNote fills the keys of search items, and each change gives every index new entries. The fill
// checks that a batch writes no other table, and a server of an earlier release checks the same. The trigger lets it pass: it
// writes no note and moves search_items_moved on.
//
// Negative control: a trigger that notes these rows stops the fill.
func TestAKeyFillWhoseRowsMoveWritesNoNote(t *testing.T) {
	t.Parallel()
	const items = 300
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		select 'ALPHA-' || n, 'ALPHA', n, 'Lantern ' || n, lpad(n::text, 20, '0'), '{"kind":"user","id":"carol"}' from generate_series(1, $1::int) n`, items)
	contentExec(t, database, `insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, text, search)
		select 'issue', key, project_key, key, now(), 'issue', key, title, to_tsvector('english', title) from issues where project_key = 'ALPHA'`)
	_, keys := rowSecurityStoredProtection(t, database, "search_items")
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `update search_items set `+strings.Join(keys, ` = null, `)+` = null`)
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `create index planted on search_items (subject_project); delete from search_items_unwritten; alter sequence search_items_moved restart`)
	fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.table != "search_items" })
	err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills)
	var stopped string
	var keyed, notes int
	var moved bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(stopped_because, ''), (select count(*) from search_items where subject_project = 'ALPHA'),
		(select count(*) from search_items_unwritten), (select is_called from search_items_moved) from key_fill_control`).Scan(&stopped, &keyed, &notes, &moved); err != nil {
		t.Fatal(err)
	}
	if err != nil || stopped != "" || keyed != items || notes != 0 || !moved {
		t.Errorf("the fill ends with %v, stopped by %q, with %d of %d items keyed, %d notes and the sequence moved on: %t; want no stop, every item, no note and true", err, stopped, keyed, items, notes, moved)
	}
}

// TestASaveOfALoginThatOwnsNothingLeavesItsNote runs the migration of the notes beside a login that has its rights on every
// table from before it and none on the notes, as the login of a server of an earlier release can have. The statements with
// which the worker of that release and of this one saves and deletes a row go through, and each save leaves its note. A
// person's move of a message changes the access keys of its row in the same write. The row that finds no room on its page
// gives each index an entry, and is noted; the one that stays on its page gives none, and is not.
//
// Negative control: with the rights of its caller the function ends the worker's save.
func TestASaveOfALoginThatOwnsNothingLeavesItsNote(t *testing.T) {
	t.Parallel()
	const moved, saved = "30000000-0000-4000-8000-000000000001", "30000000-0000-4000-8000-000000000002"
	ctx := testwait.Context(t)
	s := openTestStore(t)
	for _, direction := range []string{"down", "up"} {
		runNotesMigration(t, s, direction)
		seedSearchItemsExec(t, s, "no right on what a later migration makes", `alter default privileges in schema public revoke all on tables from dispatch_app;
			alter default privileges in schema public revoke all on sequences from dispatch_app`)
	}
	beginKeyFills(t, s)
	seedContentProjects(t, s)
	contentExec(t, s, `insert into messages (id, issue_key, author, body) select id::uuid, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Lantern' from unnest($1::text[]) id`, []string{moved, saved})
	login := func() *pgx.Conn {
		t.Helper()
		conn := connectForTest(t, ctx, s)
		if _, err := conn.Exec(ctx, `set role dispatch_app; set dispatch.viewer_sees = 'SEEDA,SEEDB'; set dispatch.viewer_open = 'true'`); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	save := func(conn *pgx.Conn, id, text string) error {
		one := func(value string) []string { return []string{value} }
		_, err := conn.Exec(ctx, upsertSearchItemsQuery, one("message"), one(id), one("SEEDA"), one("KEYCASE-1"), one(`{"kind":"user","id":"carol"}`),
			[]time.Time{time.Unix(0, 0)}, one("message"), one(id), one(""), one(text), one("'"+text+"':1"))
		return err
	}
	requireStep := func(what string, err error, project string, notes ...string) {
		t.Helper()
		var keyed string
		if readErr := s.Pool.QueryRow(ctx, `select coalesce((select subject_project from search_items where id = $1), '')`, moved).Scan(&keyed); err != nil || readErr != nil || keyed != project {
			t.Errorf("%s ends with %v and leaves the moved message's row in the project %q (%v), want no error and %q", what, err, keyed, readErr, project)
		}
		requireNotes(t, s, "after "+what, notes...)
		seedSearchItemsExec(t, s, "no note", `delete from search_items_unwritten`)
	}
	move := func(issue string) error {
		_, err := login().Exec(ctx, `update messages set issue_key = $2 where id = $1`, moved, issue)
		return err
	}
	worker := login()
	requireStep("the first save", save(worker, moved, "lantern"), "SEEDA", moved)
	seedSearchItemsExec(t, s, "as many rows as fill the page", `insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, text, search)
		select 'issue', 'KEYCASE-' || n, 'SEEDA', 'KEYCASE-1', now(), 'issue', 'KEYCASE-1', 'filler', '' from generate_series(3, 400) n`)
	seedSearchItemsExec(t, s, "no note", `delete from search_items_unwritten`)
	requireStep("the move of a row that finds no room on its page", move("KEYCASE-2"), "SEEDB", moved)
	requireStep("the move of a row that stays on its page", move("KEYCASE-1"), "SEEDA")
	requireStep("a save beside it", save(worker, saved, "lantern"), "SEEDA", saved)
	requireStep("a save of another text", save(worker, saved, "harbour"), "SEEDA", saved)
	_, err := worker.Exec(ctx, deleteSearchItemsQuery, []string{"message"}, []string{saved})
	requireStep("the deletion of a row", err, "SEEDA")

	seedSearchItemsExec(t, s, "the rights of its caller", `alter function note_search_items_unwritten() security invoker`)
	var refused *pgconn.PgError
	if err := save(worker, saved, "lantern"); !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
		t.Errorf("control: with the rights of its caller the save ends with %v, want SQLSTATE %s", err, pgerrcode.InsufficientPrivilege)
	}
}

func runNotesMigration(t *testing.T, s *Store, direction string) {
	t.Helper()
	seedSearchItemsExec(t, s, direction, notesMigration(t, direction))
}

func notesMigration(t *testing.T, direction string) string {
	t.Helper()
	text, err := migrationFiles.ReadFile("migrations/20261230080000_search_items_unwritten." + direction + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// The migration of the notes behind an open write of search_items, which can last long. It gives up by a
// limit of its own, so that a later write waits behind it no longer than that, and applies nothing.
func TestTheMigrationOfTheNotesGivesUpBehindAnOpenTransaction(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	runNotesMigration(t, s, "down")
	begin := func(on interface {
		Begin(ctx context.Context) (pgx.Tx, error)
	}) pgx.Tx {
		t.Helper()
		tx, err := on.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tx.Rollback(context.Background()) })
		return tx
	}
	saving, migrating := begin(s.Pool), begin(connectForTest(t, t.Context(), s))
	if _, err := saving.Exec(t.Context(), savedMessage, "open"); err != nil {
		t.Fatal(err)
	}
	if _, err := migrating.Exec(t.Context(), "set local lock_timeout = 0; set local statement_timeout = '20s'"); err != nil {
		t.Fatal(err)
	}
	_, err := migrating.Exec(t.Context(), notesMigration(t, "up"))
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != pgerrcode.LockNotAvailable {
		t.Errorf("behind an open save the migration ends with %v, want it given up at a limit of its own (%s)", err, pgerrcode.LockNotAvailable)
	}
}

// The migration of the notes, on an index that holds a row in its memory. It writes no index out, since
// the writes of search_items would wait with it for the searches that read the index. It moves the
// sequence on instead, which makes the worker's first pass write the indexes out. Each later save gets a
// note.
//
// Negative control: a migration that writes the index out leaves it one segment more.
func TestTheMigrationOfTheNotesLeavesTheIndexesToTheWorker(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	runNotesMigration(t, s, "down")
	seedSearchItemsExec(t, s, "a message without a note", savedMessage, "first")
	before := compactionLevels(t, s).Levels
	runNotesMigration(t, s, "up")
	if after := compactionLevels(t, s).Levels; !slices.Equal(after, before) {
		t.Errorf("the migration leaves %s with the segments %v, want %v as before it", compactedIndex, after, before)
	}
	requireNotes(t, s, "after the migration")
	if unwritten, err := s.SearchItemsUnwritten(testwait.Context(t)); err != nil || unwritten.Moved == 0 {
		t.Errorf("after the migration search_items_moved stands at %d (%v), want it moved on", unwritten.Moved, err)
	}
	seedSearchItemsExec(t, s, "a later message", savedMessage, "second")
	seedSearchItemsExec(t, s, "a changed message", `update search_items set text = 'changed' where id = 'first'`)
	requireNotes(t, s, "after a save and a change", "first", "second")
}

// TestABuiltKeywordIndexIsWrittenOutWithItsBuild saves a message between the build of its keyword
// index and the end of the builder's work, as a save beside a concurrent build puts a row into the
// new index's memory. That row's note can be cleared before the worker looks at the new index, so the
// builder writes the memory out itself, and a write-out after it finds nothing.
//
// Negative control: a builder that leaves the memory as it is leaves the row to the second write-out.
func TestABuiltKeywordIndexIsWrittenOutWithItsBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	seedSearchItemsExec(t, s, "a database without the index", `drop index `+compactedIndex)
	saved := 0
	s.searchIndexHooks.afterStatement = func(_ context.Context, statement string) error {
		if strings.Contains(statement, compactedIndex) {
			saved++
			seedSearchItemsExec(t, s, "a message beside the build", savedMessage, "late")
		}
		return nil
	}
	if _, err := s.BuildSearchIndexes(ctx); err != nil || saved != 1 {
		t.Fatalf("the build saved %d messages beside it: %v, want one", saved, err)
	}
	built := compactionLevels(t, s)
	seedSearchItemsExec(t, s, "a write-out", `select bm25_spill_index('`+compactedIndex+`')`)
	if again := compactionLevels(t, s); len(built.Levels) == 0 || built.Levels[0] != 1 || !slices.Equal(again.Levels, built.Levels) {
		t.Errorf("the built index has the segments %v, and %v after one more write-out, want one segment at the first level both times", built.Levels, again.Levels)
	}
}
