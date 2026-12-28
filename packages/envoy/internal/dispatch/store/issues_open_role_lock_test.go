package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const issuesOpenRoleMigration = "20261225194954_issues_open_role.up.sql"

// TestTheMigrationThatOpensIssuesHoldsNoReadBackForLong: the migration waits for a transaction that reads issues, and each
// later read waits behind it. The runner's own bound is an hour here, so only the migration's ends that wait.
func TestTheMigrationThatOpensIssuesHoldsNoReadBackForLong(t *testing.T) {
	t.Parallel()
	body, err := migrationFiles.ReadFile("migrations/" + issuesOpenRoleMigration)
	if err != nil {
		t.Fatal(err)
	}
	const bound = "set local lock_timeout = '3s';"
	if strings.Count(string(body), bound) != 1 {
		t.Fatalf("the migration does not bound its wait by %q", bound)
	}
	for _, c := range []struct {
		name, text, patience string
		heldBack             bool
	}{
		{"as shipped", string(body), "30s", false},
		{"control: without its bound", strings.Replace(string(body), bound, "", 1), "5s", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := readBesideWaitingMigration(t, c.text, c.patience, !c.heldBack)
			if heldBack := ReadSQLState(err).Is(pgerrcode.LockNotAvailable); heldBack != c.heldBack || err != nil && !heldBack {
				t.Errorf("a read that waits %s at most ends with %v, want it held back: %t", c.patience, err, c.heldBack)
			}
		})
	}
}

// readBesideWaitingMigration answers how a read of issues ends that begins while the migration waits for an older one. It
// lets the migration end afterwards, which takes a second try where the first gives up.
func readBesideWaitingMigration(t *testing.T, migration, patience string, givesUp bool) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	db := openEmptyTestStore(t)
	files := fstest.MapFS{"migrations/0001_issues.up.sql": {Data: []byte(`
		do $$ begin
			create role dispatch_open nologin noinherit nobypassrls;
		exception when duplicate_object or unique_violation then null;
		end $$;
		create table public.issues (key text primary key);
		insert into public.issues values ('kept');
		alter table public.issues enable row level security;`)}}
	if err := db.migrate(ctx, files); err != nil {
		t.Fatal(err)
	}
	reader, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.Background())
	var key string
	if err := reader.QueryRow(ctx, `select key from public.issues`).Scan(&key); err != nil {
		t.Fatalf("hold a read of issues: %v", err)
	}
	files["migrations/"+issuesOpenRoleMigration] = &fstest.MapFile{Data: []byte(migration)}
	fake := underLocking(db, time.Hour)
	pause := fake.Now().Add(retryPause(1))
	migrated := make(chan error, 1)
	go func() { migrated <- db.migrate(ctx, files) }()
	testwait.UntilBeforeAnswer(t, "the migration to wait for the held read, or to have given up a try", "the migration", migrated, func() (bool, bool) {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from pg_locks
			where relation = 'public.issues'::regclass and mode = 'AccessExclusiveLock' and not granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		reached := waiting || slices.ContainsFunc(fake.Armed(), pause.Equal)
		return reached, reached
	})
	ended := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, patience); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select key from public.issues`).Scan(&key)
	})
	if givesUp {
		fake.AwaitArmedAt(t, "the runner's pause after the migration gave up its first try", pause)
	}
	if err := reader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if givesUp {
		fake.Advance(retryPause(1))
	}
	if err := testwait.Receive(t, "the migration to apply after the reader ends", migrated); err != nil {
		t.Fatal(err)
	}
	contentWant(t, db, `select string_agg(polname, ',') from pg_policy where polrelid = 'public.issues'::regclass`, "dispatch_open_role")
	return ended
}
