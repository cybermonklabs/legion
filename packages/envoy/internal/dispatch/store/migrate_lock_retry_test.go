package store

//ci:builds packages/envoy ./internal/dispatch/store/testdata/migrateset TestMigrateSetIndexTimeoutIsPerInvocation builds the standalone helper with cmdtest.BuildCommand

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withOwedTrigger is censusBase plus a pending 0002 that adds a row trigger to things: a function and
// a create trigger, which takes SHARE ROW EXCLUSIVE on things and so waits behind an open write.
func withOwedTrigger() fstest.MapFS {
	return fstest.MapFS{
		"migrations/0001_things.up.sql": censusBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_owed.up.sql": {Data: []byte(
			"create function owe() returns trigger language plpgsql as $$ begin return null; end $$;\n" +
				"create trigger things_owed after insert on things for each row execute function owe();")},
	}
}

// holdWrite opens a connection of its own and leaves a transaction open that has written to
// things, holding ROW EXCLUSIVE on it, as a request that writes and has not committed does. It
// returns the transaction and the holder's backend pid.
func holdWrite(t *testing.T, store *Store) (pgx.Tx, uint32) {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Rollback(context.Background()) })
	if _, err := held.Exec(ctx, "insert into things (id, kind) values (1, 'written')"); err != nil {
		t.Fatal(err)
	}
	return held, holder.PgConn().PID()
}

// A migration queued behind an open write gives up at its lock_timeout, rolls back, holding
// nothing while it pauses, and tries again; once the writer commits, the next attempt applies it.
// The timed-out attempt is logged with the lock, the writer and the writer's diagnosis.
//
// The store runs under production's Timeout, 5 s, on a fake clock: the logged lock and writer are
// what the lock watch read, and its reading must land inside the wait (watchReadsTheWait). Under a
// shorter Timeout a runner whose wait gives up sooner passes - one that sets a shorter lock_timeout
// after its pin, locks NOWAIT, or bounds the wait by anything else short of 5 s - and no assertion
// that ends sooner fails on each of those. So the test waits out the 5 s:
// the first attempt's wait for the writer, read on the database's clock from the moment
// pg_locks gives as its start (lockWaitBegan) to the runner's pause after it (waitedSince), lasts
// at least 5 s, which each of those fails. The wall clock from migrate's start would not do: it
// also counts what the runner does before that wait begins, so a slow start lets a shorter wait
// pass. The writer commits in the pause the runner arms on the store's clock once its first
// attempt has timed out (awaitThePause), and the test then moves the clock past that pause.
func TestMigrateTriesALockTimeoutAgainAndAppliesOnceTheWriterCommits(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs, logtest.SetDefault) to read the runner's attempt lines.
	ctx := context.Background()
	store, _ := migratedToOne(t)
	fake := underLocking(store, 0)
	logs := captureLogs(t)
	held, pid := holdWrite(t, store)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, withOwedTrigger()) }()
	// The trigger's wait for the writer, which the runner's pause after the first attempt, or
	// migrate's return, says is over.
	pause := fake.Now().Add(retryPause(1))
	began := lockWaitBegan(t, store, "relation", func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) })
	watchReadsTheWait(t, store, fake, "things", "ShareRowExclusiveLock")
	// Past the first attempt's lock_timeout and into the pause, then let the writer go.
	awaitThePause(t, fake, 1)
	if waited := waitedSince(t, store, began); waited < pgmigrate.LockTimeout {
		t.Errorf("the first attempt gave up %s after its wait for the writer began, on the database's clock, short of the store's %s lock_timeout: something shorter ended its wait",
			waited.Round(time.Millisecond), pgmigrate.LockTimeout)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(retryPause(1))
	if err := testwait.Receive(t, "migrate to return once the writer committed", migrated); err != nil {
		t.Fatalf("migrate once the writer committed: %v", err)
	}
	if got := schemaVersion(t, store); got != 2 {
		t.Errorf("schema version = %d, want 2", got)
	}
	out := logs.String()
	holder := "pid " + strconv.FormatUint(uint64(pid), 10)
	for _, want := range []string{
		"the runner tries it again", "migration=0002_things_owed.up.sql", "attempt=1", "attempts=3",
		"gave up waiting for ShareRowExclusiveLock on things", holder, "diagnosis of " + holder,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("logs lack %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "attempt=2") {
		t.Errorf("a second attempt timed out after the writer committed:\n%s", out)
	}
}

// A migration whose lock wait outlasts its lock_timeout on every attempt fails the runner after
// pgmigrate.LockTimeoutAttempts attempts, applies nothing, and its error names the writer it was
// queued behind with the writer's diagnosis. Each attempt is logged.
//
// The store runs under production's Timeout on a fake clock: the error's writer is what the lock
// watch read, and its reading must land inside the wait (everyAttemptTimesOut).
func TestMigrateFailsNamingTheWriterOnceEveryAttemptTimesOut(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs, logtest.SetDefault) to read and count the runner's attempt lines.
	ctx := context.Background()
	store, _ := migratedToOne(t)
	fake := underLocking(store, 0)
	logs := captureLogs(t)
	_, pid := holdWrite(t, store)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, withOwedTrigger()) }()
	everyAttemptTimesOut(t, store, fake, "things", "ShareRowExclusiveLock")
	err := testwait.Receive(t, "migrate to give up after its last attempt", migrated)
	var lockTimeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &lockTimeout) || lockTimeout.Migration != "0002_things_owed.up.sql" {
		t.Fatalf("migrate = %v, want a lock timeout of 0002", err)
	}
	holder := "pid " + strconv.FormatUint(uint64(pid), 10)
	for _, want := range []string{
		"after 3 attempts:", "gave up waiting for ShareRowExclusiveLock on things",
		"it was queued behind " + holder,
		"diagnosis of " + holder + ", read when refused: state idle in transaction, xact_start ",
		"relation things RowExclusiveLock granted",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
	if got := schemaVersion(t, store); got != 1 {
		t.Errorf("schema version = %d, want 1: the migration must not apply", got)
	}
	out := logs.String()
	if n := strings.Count(out, "migration=0002_things_owed.up.sql"); n != pgmigrate.LockTimeoutAttempts {
		t.Errorf("logged %d timed-out attempts, want %d:\n%s", n, pgmigrate.LockTimeoutAttempts, out)
	}
	if !strings.Contains(out, "on its last attempt; the runner fails") {
		t.Errorf("logs lack the last attempt:\n%s", out)
	}
}

// The retry proof changes only one invocation's concurrent-index bound. Its writer stays until
// every attempt has timed out and the child has failed. An ordinary call on that same Store uses
// the production bound on another table, so mutating Store.locking cannot pass unnoticed. After
// the failed child exits, a fresh process repairs the same database, including its INVALID index.
// This measures the one-second proof, not a wait of production's five-minute index bound.
func TestMigrateSetIndexTimeoutIsPerInvocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, databaseURL := migratedToOne(t)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "migrateset", Target: "./testdata/migrateset"})
	const proofTimeout = time.Second
	const indexFile = "0003_things_kind.up.sql"
	const indexSQL = "-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);"
	t.Logf("safety_index_timeout=%s proof_index_timeout=%s", pgmigrate.IndexBuildLockTimeout, proofTimeout)

	// Observe the settings inside successful statements, not just the option's Go value.
	// The proof's transactional migration and every version insert must still see 5s.
	if _, err := store.Pool.Exec(ctx, `
		create table index_timeouts (index_name text, lock_timeout text);
		create function record_index_timeout() returns event_trigger language plpgsql as $$
		begin
			insert into index_timeouts
			select c.relname, current_setting('lock_timeout')
			from pg_event_trigger_ddl_commands() d join pg_class c on c.oid = d.objid
			where d.classid = 'pg_class'::regclass;
		end $$;
		create event trigger record_index_timeout on ddl_command_end when tag in ('CREATE INDEX')
			execute function record_index_timeout();
		create table version_timeouts (version bigint, lock_timeout text);
		create function record_version_timeout() returns trigger language plpgsql as $$
		begin
			insert into version_timeouts values (new.version, current_setting('lock_timeout'));
			return new;
		end $$;
		create trigger record_version_timeout before insert on schema_migrations
			for each row execute function record_version_timeout();
	`); err != nil {
		t.Fatal(err)
	}
	base := censusBase["migrations/0001_things.up.sql"]
	transactional := &fstest.MapFile{Data: []byte("create table proof_transaction_timeout as select current_setting('lock_timeout') as lock_timeout")}
	proofSet := fstest.MapFS{
		"migrations/0001_things.up.sql":        base,
		"migrations/0002_proof_timeout.up.sql": transactional,
		"migrations/" + indexFile:              {Data: []byte(indexSQL)},
	}
	// Omit the failed migration only from this independent ordinary-call control. It builds on
	// another table while the writer stays, then the child exits with the original proof error.
	ordinarySet := fstest.MapFS{
		"migrations/0001_things.up.sql":        base,
		"migrations/0002_proof_timeout.up.sql": transactional,
		"migrations/0004_ordinary.up.sql": {Data: []byte(
			"-- pgmigrate:non-transactional\ncreate index concurrently if not exists proof_timeout_index on proof_transaction_timeout (lock_timeout);")},
	}
	writeSet := func(set fstest.MapFS) string {
		directory := t.TempDir()
		for name, file := range set {
			path := filepath.Join(directory, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, file.Data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return directory
	}
	proofDirectory, ordinaryDirectory := writeSet(proofSet), writeSet(ordinarySet)
	type invocation struct {
		Directory         string
		IndexBuildTimeout time.Duration
	}
	start := func(name string, invocations ...invocation) *cmdtest.Process {
		input, err := json.Marshal(invocations)
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(testwait.Context(t), binary)
		command.Env = append(os.Environ(), "DISPATCH_TEST_DATABASE_URL="+databaseURL)
		command.Stdin = bytes.NewReader(input)
		return cmdtest.Start(t, name, command)
	}
	held, _ := holdWrite(t, store)
	failed := start("one-second proof followed by an ordinary call",
		invocation{Directory: proofDirectory, IndexBuildTimeout: proofTimeout},
		invocation{Directory: ordinaryDirectory})
	failed.WaitExit(t, "all three proof attempts and the ordinary-call control")
	output := failed.Output.String()
	t.Logf("retry proof process:\n%s", output)
	if code := failed.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("proof exit = %d, want 1:\n%s", code, output)
	}
	type timeoutAttempt struct {
		Time        time.Time
		Migration   string
		Attempt     int
		Attempts    int
		LockTimeout string `json:"lock_timeout"`
		Pause       time.Duration
		Reason      string
	}
	var attempts []timeoutAttempt
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		var record timeoutAttempt
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode child log %q: %v", line, err)
		}
		if record.Migration == indexFile && record.Attempt != 0 {
			attempts = append(attempts, record)
		}
	}
	if len(attempts) != pgmigrate.LockTimeoutAttempts {
		t.Fatalf("timed-out attempts = %d, want %d:\n%s", len(attempts), pgmigrate.LockTimeoutAttempts, output)
	}
	for i, attempt := range attempts {
		if attempt.Attempt != i+1 || attempt.Attempts != 3 || attempt.LockTimeout != "1000ms" ||
			!strings.Contains(attempt.Reason, "SQLSTATE 55P03") {
			t.Errorf("attempt %d = %+v, want a one-second lock timeout", i+1, attempt)
		}
		if i < len(attempts)-1 && attempt.Pause != retryPause(i+1) {
			t.Errorf("attempt %d pause = %s, want %s", i+1, attempt.Pause, retryPause(i+1))
		}
		if i > 0 {
			if elapsed, minimum := attempt.Time.Sub(attempts[i-1].Time), retryPause(i)+proofTimeout; elapsed < minimum {
				t.Errorf("attempt %d followed the previous timeout by %s, short of the real pause and next wait %s", i+1, elapsed, minimum)
			}
		}
	}
	var applied int
	if err := store.Pool.QueryRow(ctx, "select count(*) from schema_migrations where version = 3").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 0 {
		t.Fatalf("failed proof recorded %d applied rows", applied)
	}
	var leftover uint32
	var valid bool
	if err := store.Pool.QueryRow(ctx, `select indexrelid, indisvalid from pg_index
		where indexrelid = 'things_kind'::regclass and indrelid = 'things'::regclass`).Scan(&leftover, &valid); err != nil || valid {
		t.Fatalf("failed proof's index = oid %d valid %v, error %v; want an INVALID leftover", leftover, valid, err)
	}
	var ordinaryTimeout, transactionalTimeout string
	if err := store.Pool.QueryRow(ctx, `select lock_timeout from index_timeouts
		where index_name = 'proof_timeout_index'
			and exists (select from schema_migrations where version = 4)`).Scan(&ordinaryTimeout); err != nil {
		t.Fatalf("ordinary invocation on the proof's Store: %v:\n%s", err, output)
	}
	if err := store.Pool.QueryRow(ctx, "select lock_timeout from proof_transaction_timeout").Scan(&transactionalTimeout); err != nil {
		t.Fatal(err)
	}
	if ordinaryTimeout != "5min" || transactionalTimeout != "5s" {
		t.Errorf("ordinary index bound = %q, proof transactional bound = %q; want 5min and 5s", ordinaryTimeout, transactionalTimeout)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// No reset, index removal or database copy: restart on the exact failed-attempt database.
	restarted := start("fresh-process restart", invocation{Directory: proofDirectory})
	restarted.WaitExit(t, "the holder released the failed-attempt database")
	t.Logf("restart process:\n%s", restarted.Output.String())
	if code := restarted.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("restart exit = %d, want 0:\n%s", code, restarted.Output.String())
	}
	var rebuilt uint32
	if err := store.Pool.QueryRow(ctx, `select indexrelid, indisvalid from pg_index
		where indexrelid = 'things_kind'::regclass and indrelid = 'things'::regclass`).Scan(&rebuilt, &valid); err != nil {
		t.Fatal(err)
	}
	if !valid || rebuilt == leftover {
		t.Errorf("restart index = oid %d valid %v, want VALID and rebuilt from oid %d", rebuilt, valid, leftover)
	}
	var complete int
	if err := store.Pool.QueryRow(ctx, `select count(*), count(*) filter
		(where name = $1 and checksum = $2 and applied_checksum = $2 and applied_at is not null)
		from schema_migrations where version = 3`, indexFile, pgmigrate.Checksum([]byte(indexSQL))).Scan(&applied, &complete); err != nil {
		t.Fatal(err)
	}
	if applied != 1 || complete != 1 {
		t.Errorf("restart recorded %d rows, %d complete; want one complete applied row", applied, complete)
	}
	var wrongVersionBounds int
	if err := store.Pool.QueryRow(ctx, "select count(*) from version_timeouts where lock_timeout <> '5s'").Scan(&wrongVersionBounds); err != nil {
		t.Fatal(err)
	}
	if wrongVersionBounds != 0 {
		t.Errorf("%d version inserts lost the transactional default of 5s", wrongVersionBounds)
	}
	if store.locking.Timeout != 0 || store.locking.IndexBuildTimeout != 0 || store.locking.Clock != nil || store.clk() != clock.Real() {
		t.Errorf("ordinary Store's defaults changed: %+v, clock %T", store.locking, store.clk())
	}
}
