package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// writeCountTriggers is how many of the three write-count triggers embeddings carries.
func writeCountTriggers(t *testing.T, database *Store) int {
	t.Helper()
	var n int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'`).Scan(&n); err != nil {
		t.Fatalf("count the write-count triggers: %v", err)
	}
	return n
}

// openWriteCountsStore is a migrated test database with the write counts' triggers installed, as
// the server's maintenance pass installs them (usecases.RunMaintenanceSweep).
func openWriteCountsStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	if _, _, err := InstallEmbeddingsWriteCountsTriggers(context.Background(), database.Pool); err != nil {
		t.Fatalf("install the write counts' triggers: %v", err)
	}
	return database
}

// holdEmbeddings opens a session of its own that holds SHARE UPDATE EXCLUSIVE on embeddings, the
// lock a vacuum to prevent wraparound, a manual VACUUM or a concurrent index build holds, none of
// which Postgres cancels for a lock request, and answers the transaction that holds it.
func holdEmbeddings(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Close(context.Background()) })
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `lock table public.embeddings in share update exclusive mode`); err != nil {
		t.Fatalf("hold embeddings: %v", err)
	}
	return tx
}

// lockGate is a pgx tracer that stops each statement locking embeddings for the install, after it
// signals the first one's arrival, until the test releases it.
type lockGate struct {
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *lockGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.TrimSpace(data.SQL), "lock table public.embeddings") {
		g.once.Do(func() { close(g.arrived) })
		<-g.release
	}
	return ctx
}

func (g *lockGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type installLockTimer struct{ waited time.Duration }

type installLockStarted struct{}

func (*installLockTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "lock table public.embeddings in share row exclusive mode" {
		return context.WithValue(ctx, installLockStarted{}, time.Now())
	}
	return ctx
}

func (timer *installLockTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if started, ok := ctx.Value(installLockStarted{}).(time.Time); ok {
		timer.waited += time.Since(started)
	}
}

// raceTracer is a pgx tracer that holds each install's first statement locking embeddings until
// need installs have reached it, then lets them all go at once, so they request the lock together
// with all of their lock timeout left; a later lock statement passes. An install that waits for
// the others longer than ten seconds goes on, and the tracer records that. It also keeps every
// statement error that is duplicate_object (SQLSTATE 42710), so a test sees one an install met
// even where the install retried or swallowed it.
type raceTracer struct {
	mu         sync.Mutex
	need       int
	arrived    int
	open       chan struct{}
	late       bool
	duplicates []string
}

func newRaceTracer(need int) *raceTracer {
	return &raceTracer{need: need, open: make(chan struct{})}
}

func (r *raceTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.HasPrefix(strings.TrimSpace(data.SQL), "lock table public.embeddings") {
		return ctx
	}
	r.mu.Lock()
	select {
	case <-r.open:
		r.mu.Unlock()
		return ctx
	default:
	}
	r.arrived++
	if r.arrived == r.need {
		close(r.open)
	}
	r.mu.Unlock()
	select {
	case <-r.open:
	case <-time.After(10 * time.Second):
		r.mu.Lock()
		r.late = true
		r.mu.Unlock()
	}
	return ctx
}

func (r *raceTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ReadSQLState(data.Err).Is(pgerrcode.DuplicateObject) {
		r.mu.Lock()
		r.duplicates = append(r.duplicates, data.Err.Error())
		r.mu.Unlock()
	}
}

// timedOut reports whether an install waited for the others longer than ten seconds.
func (r *raceTracer) timedOut() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.late
}

// seen is every duplicate_object the tracer kept.
func (r *raceTracer) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.duplicates)
}

// TestTheCoverageStartComesAfterEveryWriteTheTriggersMiss pauses an install attempt after its
// transaction began and before it requests its lock (lockGate, on a pool of the test's own), and
// meanwhile commits a write of embeddings in a transaction of its own, as a writer of any build
// may: once the install completes, that write is counted or its transaction started before the
// recorded coverage start, so the counts hold every committed write of a transaction that started
// at or after the coverage start. A write whose transaction starts after the install is counted.
func TestTheCoverageStartComesAfterEveryWriteTheTriggersMiss(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	config := database.Pool.Config()
	gate := &lockGate{arrived: make(chan struct{}), release: make(chan struct{})}
	config.ConnConfig.Tracer = gate
	gated, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer gated.Close()
	// Deferred after the pool's close, so it runs first: a test that fails before it lets the
	// install go releases it here, and the paused connection comes back to the pool.
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate.release) }) }
	defer release()
	type outcome struct {
		start time.Time
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		start, _, err := InstallEmbeddingsWriteCountsTriggers(ctx, NewPool(gated))
		done <- outcome{start, err}
	}()
	select {
	case <-gate.arrived:
	case <-time.After(30 * time.Second):
		t.Fatal("the install did not reach its lock within 30 s")
	}
	written := countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-during-install', 'a row', 'h')`)
	release()
	var got outcome
	select {
	case got = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the install did not end within 30 s of its release")
	}
	if got.err != nil {
		t.Fatalf("the install: %v", got.err)
	}
	if counted := writeCountsAt(t, database, written)["insert"] == 1; !counted && !written.Before(got.start) {
		t.Fatalf("a write whose transaction started at %s, not before the recorded coverage start %s, is not counted",
			written.Format(time.RFC3339Nano), got.start.Format(time.RFC3339Nano))
	}
	after := countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-after-install', 'a row', 'h')`)
	if got := writeCountsAt(t, database, after); got["insert"] != 1 {
		t.Fatalf("a write after the install counted %v, want one insert", got)
	}
}

// triggerComments is the comment of each of the three triggers, by name, "" for none.
func triggerComments(t *testing.T, database *Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select tgname, coalesce(obj_description(oid, 'pg_trigger'), '') from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'`)
	if err != nil {
		t.Fatal(err)
	}
	comments := map[string]string{}
	for rows.Next() {
		var name, comment string
		if err := rows.Scan(&name, &comment); err != nil {
			t.Fatal(err)
		}
		comments[name] = comment
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return comments
}

// TestAMissingOrDisagreeingCoverageStartIsAnIncompleteInstallThatTheNextAttemptRepairs installs the
// triggers, then breaks the record of the coverage start two ways, a trigger with no comment and a
// trigger whose comment records another time: each makes embeddingsWriteCountsTriggersInstalled
// answer false, and the next attempt records one new coverage start, later than the one before, on
// all three, and creates no trigger.
func TestAMissingOrDisagreeingCoverageStartIsAnIncompleteInstallThatTheNextAttemptRepairs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	previous, _, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, breakage := range []struct{ what, statement string }{
		{"a trigger with no comment", `comment on trigger embeddings_write_counts_update on public.embeddings is null`},
		{"a trigger whose comment records another time", `comment on trigger embeddings_write_counts_delete on public.embeddings is '2026-01-01T00:00:00Z'`},
	} {
		execFixture(t, ctx, database, breakage.what, breakage.statement)
		if _, installed, err := embeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || installed {
			t.Fatalf("with %s, embeddingsWriteCountsTriggersInstalled answered %t, %v; want false", breakage.what, installed, err)
		}
		start, changed, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool)
		if err != nil || !changed || !start.After(previous) {
			t.Fatalf("with %s, the attempt answered %s, changed %t, %v; want a repair recording a start after %s",
				breakage.what, start.Format(time.RFC3339Nano), changed, err, previous.Format(time.RFC3339Nano))
		}
		want := start.Format(time.RFC3339Nano)
		if comments := triggerComments(t, database); len(comments) != 3 || comments["embeddings_write_counts_insert"] != want ||
			comments["embeddings_write_counts_update"] != want || comments["embeddings_write_counts_delete"] != want {
			t.Fatalf("with %s, after the repair the comments are %v, want %q on each of the three", breakage.what, comments, want)
		}
		if at, installed, err := embeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || !installed || !at.Equal(start) {
			t.Fatalf("with %s, after the repair embeddingsWriteCountsTriggersInstalled answered %s, %t, %v; want %s, true", breakage.what, at, installed, err, want)
		}
		previous = start
	}
}

// TestTheMigrationsLeaveTheWriteCountsTriggersToTheServer: a migrated database holds the table and
// the function of the write counts and no trigger of them, so no migration waits for a lock on
// embeddings, and nothing is counted: a write to embeddings adds no row. One install adds the
// three and records its time, between the database's clock before and after it, as each trigger's
// comment; a second finds them, changes nothing and answers the same time; and from the install on
// a write is counted.
func TestTheMigrationsLeaveTheWriteCountsTriggersToTheServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	if n := writeCountTriggers(t, database); n != 0 {
		t.Fatalf("a migrated database carries %d write-count triggers, want none", n)
	}
	if _, installed, err := embeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || installed {
		t.Fatalf("before the install, embeddingsWriteCountsTriggersInstalled answered %t, %v; want false", installed, err)
	}
	countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-before', 'a row', 'h')`)
	if rows := writeCountRows(t, database); len(rows) != 0 {
		t.Fatalf("a write before the install added %v to the write counts, want nothing", rows)
	}
	before := databaseNow(t, database.Pool)
	first, created, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool)
	if err != nil || !created {
		t.Fatalf("install: created %t, %v; want created", created, err)
	}
	after := databaseNow(t, database.Pool)
	if first.Before(before) || first.After(after) {
		t.Fatalf("the install recorded %s, want a time between %s and %s", first.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
	}
	var comments []string
	rows, err := database.Pool.Query(ctx, `select coalesce(obj_description(oid, 'pg_trigger'), '') from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var comment string
		if err := rows.Scan(&comment); err != nil {
			t.Fatal(err)
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := first.Format(time.RFC3339Nano); len(comments) != 3 || slices.ContainsFunc(comments, func(c string) bool { return c != want }) {
		t.Fatalf("the triggers' comments are %q, want %q on each of the three", comments, want)
	}
	second, created, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool)
	if err != nil || created || !second.Equal(first) {
		t.Fatalf("a second install answered %s, created %t, %v; want the first's time %s, not created", second.Format(time.RFC3339Nano), created, err, first.Format(time.RFC3339Nano))
	}
	if at, installed, err := embeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || !installed || !at.Equal(first) {
		t.Fatalf("after the install, embeddingsWriteCountsTriggersInstalled answered %s, %t, %v; want %s, true", at.Format(time.RFC3339Nano), installed, err, first.Format(time.RFC3339Nano))
	}
	started := countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-after', 'a row', 'h')`)
	if got := writeCountsAt(t, database, started); got["insert"] != 1 {
		t.Fatalf("a write after the install counted %v, want one insert", got)
	}
}

// TestTheWriteCountsTriggersInstallGivesUpBehindAHolderAndSucceedsOnceItLeaves: one attempt spends
// at most 1.5 seconds waiting for the lock. It answers ErrEmbeddingsWriteCountsTriggersHeld and
// adds no trigger. Once the holder commits, the install adds the three.
func TestTheWriteCountsTriggersInstallGivesUpBehindAHolderAndSucceedsOnceItLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	timer := &installLockTimer{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = timer })
	holder := holdEmbeddings(t, database)
	started := time.Now()
	_, _, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool)
	const lockBound = 1500 * time.Millisecond
	t.Logf("lock requests took %v in total, full install attempt took %v", timer.waited, time.Since(started))
	if !errors.Is(err, ErrEmbeddingsWriteCountsTriggersHeld) || timer.waited <= 0 || timer.waited > lockBound {
		t.Fatalf("the install behind a holder answered %v with a lock wait of %v; want ErrEmbeddingsWriteCountsTriggersHeld and a lock wait within %v", err, timer.waited, lockBound)
	}
	if n := writeCountTriggers(t, database); n != 0 {
		t.Fatalf("after the install the holder turned away, embeddings carries %d write-count triggers, want none", n)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, created, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool); err != nil || !created {
		t.Fatalf("the install once the holder left: created %t, %v; want created", created, err)
	}
	if n := writeCountTriggers(t, database); n != 3 {
		t.Fatalf("after the install once the holder left, embeddings carries %d write-count triggers, want 3", n)
	}
}

// refuseTheUpdateTrigger makes the database refuse, at the end of its CREATE TRIGGER, the creation
// of the write counts' UPDATE trigger, by an event trigger, so an install attempt fails after it
// created the INSERT trigger.
const refuseTheUpdateTrigger = `
	create function test_refuse_write_counts_update() returns event_trigger language plpgsql as $$
	begin
	  if exists (select 1 from pg_event_trigger_ddl_commands() c
	             where c.object_identity like 'embeddings_write_counts_update on %') then
	    raise exception 'refused embeddings_write_counts_update';
	  end if;
	end $$;
	create event trigger test_refuse_write_counts_update on ddl_command_end when tag in ('CREATE TRIGGER')
	  execute function test_refuse_write_counts_update()`

// TestAnInstallThatFailsAfterItsFirstTriggerLeavesNone makes the database refuse the UPDATE
// trigger (refuseTheUpdateTrigger): the attempt creates the INSERT trigger, then fails at the
// UPDATE trigger and answers that error; embeddings is left with no write-count trigger and no
// coverage start, since the attempt is one transaction.
func TestAnInstallThatFailsAfterItsFirstTriggerLeavesNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	execFixture(t, ctx, database, "refuse the update trigger", refuseTheUpdateTrigger)
	_, created, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool)
	if err == nil || created || !strings.Contains(err.Error(), "refused embeddings_write_counts_update") {
		t.Fatalf("the install whose update trigger is refused answered created %t, %v; want the refusal", created, err)
	}
	if n := writeCountTriggers(t, database); n != 0 {
		t.Fatalf("after the failed install embeddings carries %d write-count triggers, want none: the attempt is one transaction", n)
	}
	if _, installed, err := embeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || installed {
		t.Fatalf("after the failed install, embeddingsWriteCountsTriggersInstalled answered %t, %v; want false", installed, err)
	}
}

// TestInstallsThatRaceEndWithTheThreeTriggersAndOneTime starts eight installs at once, as the
// servers of a roll and of two builds would at their boots, and makes them meet just before their
// lock: a tracer on the test's pool (raceTracer) holds each install's LOCK TABLE until all eight
// have read the catalog before their transaction and reached it, then lets them all request the
// lock together, with all of their lock timeout left. One installs, and each other one waits for
// the lock and reads the triggers under it, or gives up at its lock timeout behind the ones ahead
// of it, as an attempt does in production: no statement of any of them ends in duplicate_object,
// answered or not, exactly one created them, at least one other found them under the lock, every
// one that is done answers the same coverage start, and embeddings ends with the three triggers,
// each once. Without the eight meeting there, the first would commit before the others' catalog
// read, and an install that never reads the catalog again under its lock would pass.
func TestInstallsThatRaceEndWithTheThreeTriggersAndOneTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	config := database.Pool.Config()
	race := newRaceTracer(8)
	config.ConnConfig.Tracer = race
	traced, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	pool := NewPool(traced)
	errs := make([]error, 8)
	times := make([]time.Time, 8)
	created := make([]bool, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			times[i], created[i], errs[i] = InstallEmbeddingsWriteCountsTriggers(ctx, pool)
		})
	}
	wg.Wait()
	if race.timedOut() {
		t.Fatalf("the eight installs did not all reach their lock within 10 s (answers %v)", errs)
	}
	var first time.Time
	creators, readUnderLock, held := 0, 0, 0
	for i, err := range errs {
		switch {
		case err == nil:
			if created[i] {
				creators++
			} else {
				readUnderLock++
			}
			if first.IsZero() {
				first = times[i]
			} else if !times[i].Equal(first) {
				t.Errorf("install %d of the race answered %s, another %s; want one coverage start", i, times[i].Format(time.RFC3339Nano), first.Format(time.RFC3339Nano))
			}
		case errors.Is(err, ErrEmbeddingsWriteCountsTriggersHeld):
			// Eight attempts take the lock one after another, so a late one can wait longer than
			// its lock timeout behind the others under a loaded runner, and gives up, which is the
			// install's outcome in production too: the next maintenance pass tries again.
			held++
		default:
			t.Errorf("install %d of the race failed: %v", i, err)
		}
	}
	if seen := race.seen(); len(seen) > 0 {
		t.Errorf("the race's statements ended in duplicate_object %d times, even where an install did not answer it: %v", len(seen), seen)
	}
	if first.IsZero() || creators != 1 {
		t.Fatalf("the race's installs created the triggers %d times and answered %v; want one creator", creators, errs)
	}
	if readUnderLock == 0 {
		t.Fatalf("no install of the race waited for the creator's commit and found its triggers under the lock (%d gave up at the lock timeout); the race did not reach the catalog read under the lock", held)
	}
	t.Logf("of the eight installs: one created the triggers, %d found them under the lock, %d gave up at the lock timeout", readUnderLock, held)
	var names []string
	rows, err := database.Pool.Query(context.Background(), `select tgname from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%' order by tgname`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"embeddings_write_counts_delete", "embeddings_write_counts_insert", "embeddings_write_counts_update"}; !slices.Equal(names, want) {
		t.Fatalf("after the race embeddings carries %v, want %v", names, want)
	}
}

// TestWritesBehindAHolderOfEmbeddingsAreCountedAndTheRollbackScriptGivesUp: with the triggers in
// place and embeddings held (holdEmbeddings), as a vacuum to prevent wraparound holds it, an insert,
// an update that replaces a vector and a delete by a session that knows nothing of the counts, as a
// process of the build rolled back to writes, commit within two seconds and are counted: the
// triggers and the table stay whatever build serves. The rollback script, run then, gives up at its
// own lock_timeout within two seconds, with the lock-timeout error, and drops nothing.
func TestWritesBehindAHolderOfEmbeddingsAreCountedAndTheRollbackScriptGivesUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openWriteCountsStore(t)
	seedWriteCountRows(t, database)
	holdEmbeddings(t, database)
	deadline := time.Now().Add(2 * time.Second)
	writeCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	tx, err := database.Pool.Begin(writeCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	started := transactionStart(t, tx)
	for _, statement := range []string{
		`insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-held', 'a row', 'h')`,
		`update embeddings set embedding = ` + writeCountsVector("0.03") + ` where kind = 'comment' and id = 'wc-vector'`,
		`delete from embeddings where kind = 'comment' and id = 'wc-delete'`,
	} {
		if _, err := tx.Exec(writeCtx, statement); err != nil {
			t.Fatalf("a write behind the holder: %q: %v", firstLine(statement), err)
		}
	}
	if err := tx.Commit(writeCtx); err != nil {
		t.Fatalf("commit the writes behind the holder: %v", err)
	}
	if got, want := writeCountsAt(t, database, started), map[string]int64{"insert": 1, "update_vector": 1, "delete": 1}; !mapsEqual(got, want) {
		t.Fatalf("the writes behind the holder counted %v, want %v", got, want)
	}
	script, err := migrationFiles.ReadFile("migrations/20261224022140_embeddings_write_counts.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	scriptStarted := time.Now()
	_, err = conn.Exec(ctx, string(script))
	if took := time.Since(scriptStarted); err == nil || !strings.Contains(err.Error(), "lock timeout") || took > 2*time.Second {
		t.Fatalf("the rollback script behind the holder answered %v after %v; want the lock-timeout error within 2s", err, took)
	}
	if n := writeCountTriggers(t, database); n != 3 {
		t.Fatalf("after the rollback script gave up, embeddings carries %d write-count triggers, want the 3", n)
	}
}

// mapsEqual reports whether two class counts hold the same classes and counts.
func mapsEqual(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func embeddingsWriteCountsTriggersInstalled(ctx context.Context, pool *Pool) (coverageStart time.Time, installed bool, err error) {
	present, start, err := writeCountsTriggers(ctx, pool)
	if err != nil || !complete(present, start) {
		return time.Time{}, false, err
	}
	return start, true, nil
}
