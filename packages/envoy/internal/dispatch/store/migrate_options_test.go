package store

import (
	"errors"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMigrateSetOptionsDoNotShortenLaterInvocations(t *testing.T) {
	t.Parallel()
	store, _ := migratedToOne(t)
	fake := underLocking(store, 0)
	held, _ := holdWrite(t, store)
	ctx := testwait.Context(t)
	const indexFile = "migrations/0003_things_kind.up.sql"
	indexMigration := &fstest.MapFile{Data: []byte(
		"-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);")}
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
		indexFile:                       indexMigration,
	}
	migrated := make(chan error, 1)
	go func() {
		migrated <- store.MigrateSet(ctx, set, MigrateOptions{
			IndexBuildTimeout: time.Second,
			RetryBudget:       time.Second,
		})
	}()
	err := testwait.Receive(t, "the optioned invocation to fail while the writer stays", migrated)
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &timedOut) || timedOut.Migration != "0003_things_kind.up.sql" ||
		!timedOut.NonTransactional || timedOut.Timeout != time.Second || !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("optioned MigrateSet = %v; want the concurrent build's one-second lock timeout", err)
	}
	if got := schemaVersion(t, store); got != 1 {
		t.Fatalf("schema version after the blocked build = %d, want 1", got)
	}
	awaitTheMigrationKeyFree(t, store)

	pause := fake.Now().Add(retryPause(1))
	go func() { migrated <- store.MigrateSet(ctx, withOwedTrigger()) }()
	testwait.UntilBeforeAnswer(t, "the ordinary invocation's retry pause", "ordinary MigrateSet", migrated, func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, pause.Equal)
	})
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Set(pause)
	if err := testwait.Receive(t, "the ordinary invocation to apply after the writer commits", migrated); err != nil {
		t.Fatalf("ordinary MigrateSet after the writer commits: %v", err)
	}
	if got := schemaVersion(t, store); got != 2 {
		t.Fatalf("schema version after the ordinary invocation = %d, want 2", got)
	}

	if _, err := store.Pool.Exec(ctx, `
		create table index_timeouts (lock_timeout text);
		create function record_index_timeout() returns event_trigger language plpgsql as $$
		begin
			insert into index_timeouts values (current_setting('lock_timeout'));
		end $$;
		create event trigger record_index_timeout on ddl_command_end when tag in ('CREATE INDEX')
			execute function record_index_timeout();
	`); err != nil {
		t.Fatal(err)
	}
	set = withOwedTrigger()
	set[indexFile] = indexMigration
	if err := store.MigrateSet(ctx, set); err != nil {
		t.Fatalf("ordinary MigrateSet to finish the index: %v", err)
	}
	var bound string
	if err := store.Pool.QueryRow(ctx, "select lock_timeout from index_timeouts").Scan(&bound); err != nil {
		t.Fatalf("read the ordinary build's lock_timeout: %v", err)
	}
	if bound != "5min" {
		t.Errorf("the ordinary index build ran under lock_timeout %q, want 5min", bound)
	}
	if _, valid, found := indexValidity(t, store, "things_kind"); !found || !valid {
		t.Errorf("the ordinary invocation's index is found=%v, valid=%v; want both true", found, valid)
	}
	if got := schemaVersion(t, store); got != 3 {
		t.Errorf("schema version after the ordinary index build = %d, want 3", got)
	}
}
