package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func writeCountTriggers(t *testing.T, database *Store) int {
	t.Helper()
	var n int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_trigger
		where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'`).Scan(&n); err != nil {
		t.Fatalf("count the write-count triggers: %v", err)
	}
	return n
}

func openWriteCountsStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	if _, _, err := InstallEmbeddingsWriteCountsTriggers(context.Background(), database.Pool); err != nil {
		t.Fatalf("install the write counts' triggers: %v", err)
	}
	return database
}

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
	var pgErr *pgconn.PgError
	if errors.As(data.Err, &pgErr) && pgErr.Code == "42710" {
		r.mu.Lock()
		r.duplicates = append(r.duplicates, data.Err.Error())
		r.mu.Unlock()
	}
}

func (r *raceTracer) timedOut() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.late
}

func (r *raceTracer) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.duplicates)
}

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
		if _, installed, err := EmbeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || installed {
			t.Fatalf("with %s, EmbeddingsWriteCountsTriggersInstalled answered %t, %v; want false", breakage.what, installed, err)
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
		if at, installed, err := EmbeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || !installed || !at.Equal(start) {
			t.Fatalf("with %s, after the repair EmbeddingsWriteCountsTriggersInstalled answered %s, %t, %v; want %s, true", breakage.what, at, installed, err, want)
		}
		previous = start
	}
}

func TestTheMigrationsLeaveTheWriteCountsTriggersToTheServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	if n := writeCountTriggers(t, database); n != 0 {
		t.Fatalf("a migrated database carries %d write-count triggers, want none", n)
	}
	if _, installed, err := EmbeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || installed {
		t.Fatalf("before the install, EmbeddingsWriteCountsTriggersInstalled answered %t, %v; want false", installed, err)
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
	if at, installed, err := EmbeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || !installed || !at.Equal(first) {
		t.Fatalf("after the install, EmbeddingsWriteCountsTriggersInstalled answered %s, %t, %v; want %s, true", at.Format(time.RFC3339Nano), installed, err, first.Format(time.RFC3339Nano))
	}
	started := countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-after', 'a row', 'h')`)
	if got := writeCountsAt(t, database, started); got["insert"] != 1 {
		t.Fatalf("a write after the install counted %v, want one insert", got)
	}
}

func TestTheWriteCountsTriggersInstallGivesUpBehindAHolderAndSucceedsOnceItLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	holder := holdEmbeddings(t, database)
	started := time.Now()
	_, _, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool)
	if took := time.Since(started); !errors.Is(err, ErrEmbeddingsWriteCountsTriggersHeld) || took > EmbeddingsWriteCountsTriggersLockTimeout+time.Second {
		t.Fatalf("the install behind a holder answered %v after %v; want ErrEmbeddingsWriteCountsTriggersHeld within %v", err, took, EmbeddingsWriteCountsTriggersLockTimeout+time.Second)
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
	if _, installed, err := EmbeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || installed {
		t.Fatalf("after the failed install, EmbeddingsWriteCountsTriggersInstalled answered %t, %v; want false", installed, err)
	}
}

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
