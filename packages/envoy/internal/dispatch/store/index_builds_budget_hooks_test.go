//go:build testhooks

package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // logtest.SetDefault swaps the process logger.
func TestASmallBuildWithALeftoverIsOwedAtOnceUnderTheBudget(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()

	store, leftover, endHeldLock := leftoverDatabase(t)
	loaded, err := pgmigrate.LoadBuilt(leftoverSet, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	store.migrations = loaded
	store.budget = time.Minute
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate over the leftover under a budget of %v = %v, want nil", store.budget, err)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("schema_migrations records %v, want [1 2 3]", got)
	}
	if oid, valid, found := indexValidity(t, store, "a_k"); !found || valid || oid != leftover {
		t.Errorf("a_k is oid %d, valid %t, found %t; want the INVALID leftover %d still standing", oid, valid, found, leftover)
	}
	if _, valid, found := indexValidity(t, store, "b_k"); !found || !valid {
		t.Errorf("b_k found %t, valid %t; want a valid index, built within the budget the leftover left unspent", found, valid)
	}
	lines := loggedLines(records, owedByALeftover)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByALeftover)
	}
	stepLine(t, lines[0], "0002_a_k", "public.a_k", "public.a")
	if spent := loggedLines(records, owedByTheBudget); len(spent) != 0 {
		t.Errorf("the run logged %d lines reading %q, want none: the leftover spent nothing of the budget", len(spent), owedByTheBudget)
	}
	if got, want := declarations(t, store), ([]declaration{
		{Version: 2, Schema: "public", Table: "a", Index: "a_k", OwedSinceApplied: true},
		{Version: 3, Schema: "public", Table: "b", Index: "b_k", OwedSinceApplied: true},
	}); !slices.Equal(got, want) {
		t.Errorf("index_build_declarations = %+v, want %+v", got, want)
	}
	if got := owedNames(t, store); !slices.Equal(got, []string{"public.a_k"}) {
		t.Errorf("OwedIndexes = %q, want [public.a_k]", got)
	}
	if got := declaredNames(t, store); !slices.Equal(got, []string{"public.a_k"}) {
		t.Errorf("DeclaredIndexes = %q, want [public.a_k]", got)
	}
	if drops := loggedLines(records, "pgmigrate: dropping an INVALID index of this migration's own name, then building it again"); len(drops) != 0 {
		t.Errorf("the budgeted run attempted %d leftover drops, want none", len(drops))
	}
	if err := endHeldLock(); err != nil {
		t.Fatalf("commit the transaction that held a: %v", err)
	}
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	if err != nil || !slices.Equal(built, publicIndexes("a_k")) {
		t.Fatalf("BuildOwedIndexes after the holder committed = %q, %v; want [public.a_k], nil", built, err)
	}
	if oid, valid, found := indexValidity(t, store, "a_k"); !found || !valid || oid == leftover {
		t.Errorf("after the job a_k is oid %d, valid %t, found %t; want a valid replacement for leftover %d", oid, valid, found, leftover)
	}
	if got := owedNames(t, store); len(got) != 0 {
		t.Errorf("OwedIndexes after the job = %q, want none", got)
	}

	plain, plainLeftover, commit := leftoverDatabase(t)
	plainBounded, plainCancel := context.WithTimeout(ctx, time.Minute)
	defer plainCancel()
	plainStarted := time.Now()
	committed := make(chan error, 1)
	timer := time.AfterFunc(time.Second, func() { committed <- commit() })
	defer timer.Stop()
	if err := plain.migrate(plainBounded, leftoverSet); err != nil {
		t.Fatalf("migrate over the leftover with no budget = %v, want nil", err)
	}
	if took := time.Since(plainStarted); took < time.Second {
		t.Errorf("migrate with no budget returned %v after it started, before H committed at 1s: the leftover's drop did not wait for its lock", took)
	}
	if err := testwait.Receive(t, "H's commit", committed); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if oid, valid, found := indexValidity(t, plain, "a_k"); !found || !valid || oid == plainLeftover {
		t.Errorf("with no budget a_k is oid %d, valid %t, found %t; want a valid index built in place of the leftover %d", oid, valid, found, plainLeftover)
	}
}

// A small build that deadlocks with a session other than the job's is recorded as owed, as one the
// budget ends, and the run goes on: S, a session of no job's application_name, builds u_s on u and
// waits for W's open write of u, holding SHARE UPDATE EXCLUSIVE on u, and the run's marked build of
// u_k, under a budget of a minute, takes its snapshot and queues behind that lock. Once W commits,
// S's last wait waits for the build's snapshot, and the build's own deadlock check ends it with
// 40P01: that check comes 3 s after the build's wait starts, which leaves the test that long to
// commit W, and S's comes later. Migrate returns nil within half the budget, with u_k's version and
// the later 0003 recorded, u_k owed, and one budget line naming u_k, and S builds u_s. The control
// is a step that records no deadlock as owed: its run tries the build again, as it tries every
// attempt that lost a deadlock, and u_k is built rather than owed.
//
//nolint:paralleltest // logtest.SetDefault swaps the process logger, and which backend Postgres ends depends on whose deadlock check finds the cycle first, which other tests' load on the server can change.
func TestASmallBuildThatDeadlocksWithASessionOtherThanTheJobsIsOwed(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	_, databaseURL := openStepTestStore(t)
	deadlockCheckAfter := func(config *pgx.ConnConfig, bound string) { config.RuntimeParams["deadlock_timeout"] = bound }
	store := storeWithPool(t, databaseURL, func(config *pgxpool.Config) { deadlockCheckAfter(config.ConnConfig, "3s") })
	store.budget = time.Minute
	set := fstest.MapFS{
		"migrations/0001_u.up.sql":   {Data: []byte("create table u (id integer); insert into u select generate_series(1, 10)")},
		"migrations/0002_u_k.up.sql": {Data: markedBuildText("u_k", "u (id)")},
		"migrations/0003_v.up.sql":   {Data: []byte("create table v (id integer)")},
	}
	loaded, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	store.migrations = loaded
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_u.up.sql": set["migrations/0001_u.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	writer := connectForTest(t, ctx, store)
	w, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var committed error
	commit := func() error {
		once.Do(func() { committed = w.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = commit() })
	if _, err := w.Exec(ctx, "insert into u values (11)"); err != nil {
		t.Fatal(err)
	}
	config := store.Pool.Config().ConnConfig.Copy()
	deadlockCheckAfter(config, "20s")
	s, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect S: %v", err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	sPID, writerPID := s.PgConn().PID(), writer.PgConn().PID()
	built := startStatement(t, s, store, "create index concurrently u_s on u (id)")
	testwait.Until(t, "S's build of u_s to wait for W", func() (struct{}, bool) {
		var waits bool
		err := store.Pool.QueryRow(ctx, "select $2::int = any(pg_blocking_pids($1))", sPID, writerPID).Scan(&waits)
		return struct{}{}, err == nil && waits
	})
	migrated := make(chan error, 1)
	started := time.Now()
	go func() { migrated <- store.migrate(ctx, set) }()
	testwait.UntilBeforeAnswer(t, "the run's build of u_k to queue behind S's lock on u", "Migrate", migrated, func() (struct{}, bool) {
		var queued bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_locks l
			where l.locktype = 'relation' and not l.granted and l.relation = to_regclass('u') and l.pid <> $1
				and l.database = (select oid from pg_database where datname = current_database()))`, sPID).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	if err := commit(); err != nil {
		t.Fatalf("commit W: %v", err)
	}
	err = testwait.Receive(t, "migrate of u_k's build to return", migrated)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate of u_k's build, deadlocked with S, = %v after %v, want nil", err, took)
	}
	if took >= store.budget/2 {
		t.Errorf("migrate of u_k's build returned after %v, want within half the budget, %v: the deadlock, not the budget, ends the build", took, store.budget)
	}
	if err := testwait.Receive(t, "S's build of u_s to return", built); err != nil {
		t.Fatalf("S's build of u_s = %v, want nil once the run's build has ended", err)
	}
	if _, valid, found := indexValidity(t, store, "u_s"); !found || !valid {
		t.Errorf("u_s found %t, valid %t; want S's index valid", found, valid)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("schema_migrations records %v, want [1 2 3]", got)
	}
	if oid, valid, found := indexValidity(t, store, "u_k"); found && valid {
		t.Errorf("u_k is a valid index (oid %d), want it owed", oid)
	}
	if got := owedNames(t, store); !slices.Equal(got, []string{"public.u_k"}) {
		t.Errorf("OwedIndexes = %q, want [public.u_k]", got)
	}
	lines := loggedLines(records, owedByTheBudget)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByTheBudget)
	}
	stepLine(t, lines[0], "0002_u_k", "public.u_k", "public.u")
}

func leftoverDatabase(t *testing.T, opts ...OpenOption) (*Store, uint32, func() error) {
	t.Helper()
	ctx := context.Background()
	store, _ := openStepTestStore(t, opts...)
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_tables.up.sql": {Data: []byte("create table a (k integer); create table b (k integer)")}}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	endSnapshot, _ := holdSnapshot(t, store)
	builder := connectForTest(t, ctx, store)
	builderPID := builder.PgConn().PID()
	built := startStatement(t, builder, store, "create index concurrently a_k on a (k)")
	leftover := waitForInvalidIndex(t, store, "a_k")
	if _, err := store.Pool.Exec(ctx, "select pg_cancel_backend($1)", builderPID); err != nil {
		t.Fatalf("cancel the build of a_k: %v", err)
	}
	if err := testwait.Receive(t, "the cancelled build of a_k to return", built); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the cancelled build of a_k returned %v, want SQLSTATE 57014", err)
	}
	if err := endSnapshot(); err != nil {
		t.Fatalf("commit the snapshot that held the build of a_k: %v", err)
	}
	if _, valid, found := indexValidity(t, store, "a_k"); !found || valid {
		t.Fatalf("a_k found %t, valid %t once its build was cancelled; want an INVALID leftover", found, valid)
	}
	holder := connectForTest(t, ctx, store)
	h, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var committed error
	commit := func() error {
		once.Do(func() { committed = h.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = commit() })
	if _, err := h.Exec(ctx, "lock table a in share mode"); err != nil {
		t.Fatal(err)
	}
	var holdsSnapshot bool
	if err := store.Pool.QueryRow(ctx, "select backend_xmin is not null from pg_stat_activity where pid = $1", holder.PgConn().PID()).Scan(&holdsSnapshot); err != nil {
		t.Fatal(err)
	}
	if holdsSnapshot {
		t.Fatal("H holds a snapshot (backend_xmin is not null), want none, so that no concurrent build waits for it")
	}
	return store, leftover, commit
}

var leftoverSet = fstest.MapFS{
	"migrations/0001_tables.up.sql": {Data: []byte("create table a (k integer); create table b (k integer)")},
	"migrations/0002_a_k.up.sql":    {Data: markedBuildText("a_k", "a (k)")},
	"migrations/0003_b_k.up.sql":    {Data: markedBuildText("b_k", "b (k)")},
}
