package store

import (
	"context"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const issueRowSecurityMigration = "20261225194950_issue_row_security.up.sql"

// The runner's own bound is an hour here, so only the migration's ends its wait for the held read. Control: without
// its lock_timeout the second read gives up behind it.
func TestTheIssueRowSecurityMigrationHoldsNoReadBackForLong(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	db := openEmptyTestStore(t)
	seed := fstest.MapFS{
		"migrations/0001_issues.up.sql": {Data: []byte(`
			create table public.projects (key text primary key, visibility text not null);
			insert into public.projects (key, visibility) values ('visible', 'public'), ('private', 'private');
			create table public.project_privacy_preparations (project_key text not null, revision bigint not null, state text not null);
			create table public.issues (key text primary key, project_key text not null);
			insert into public.issues (key, project_key) values ('kept', 'visible'), ('hidden', 'private');`)},
	}
	for _, name := range []string{
		"20261225163000_request_roles.up.sql",
		"20261225163001_viewer_functions.up.sql",
	} {
		body, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		seed["migrations/"+name] = &fstest.MapFile{Data: body}
	}
	if err := db.migrate(ctx, seed); err != nil {
		t.Fatal(err)
	}
	reader, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.Background())
	var held string
	if err := reader.QueryRow(ctx, `select key from public.issues where key='kept'`).Scan(&held); err != nil || held != "kept" {
		t.Fatalf("hold a real issues read: row=%q err=%v", held, err)
	}
	body, err := migrationFiles.ReadFile("migrations/" + issueRowSecurityMigration)
	if err != nil {
		t.Fatal(err)
	}
	seed["migrations/"+issueRowSecurityMigration] = &fstest.MapFile{Data: body}
	fake := underLocking(db, time.Hour)
	pause := fake.Now().Add(retryPause(1))
	migrated := make(chan struct{})
	var migrationErr error
	go func() {
		defer close(migrated)
		migrationErr = db.migrate(ctx, seed)
	}()
	defer func() {
		cancel()
		<-migrated
	}()
	timedOut := func() bool { return slices.ContainsFunc(fake.Armed(), pause.Equal) }
	testwait.Until(t, "the issue row security migration to wait for the held read, or to have given up a try", func() (bool, bool) {
		var waiting bool
		err := db.Pool.QueryRow(ctx, `select exists (
			select from pg_locks where database=(select oid from pg_database where datname=current_database())
			and relation='public.issues'::regclass and mode='AccessExclusiveLock' and not granted
		)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-migrated:
			t.Fatalf("the issue row security migration returned beside a held read: %v", migrationErr)
		default:
		}
		reached := waiting || timedOut()
		return reached, reached
	})
	var second string
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '30s'`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select key from public.issues where key='kept'`).Scan(&second)
	}); err != nil || second != held {
		t.Fatalf("a second read of issues beside the waiting migration: row=%q err=%v", second, err)
	}
	fake.AwaitArmedAt(t, "the runner's pause after the migration gave up its first try", pause)
	if err := reader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(retryPause(1))
	testwait.Receive(t, "the issue row security migration to apply after the reader commits", migrated)
	if migrationErr != nil {
		t.Fatal(migrationErr)
	}
	var enabled, forced bool
	if err := db.Pool.QueryRow(ctx, `
		select relrowsecurity, relforcerowsecurity from pg_class where oid='public.issues'::regclass
	`).Scan(&enabled, &forced); err != nil || !enabled || forced {
		t.Fatalf("issue row security after the reader commits: enabled=%v forced=%v err=%v", enabled, forced, err)
	}
	request, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer request.Rollback(context.Background())
	if _, err := request.Exec(ctx, `
		set local role dispatch_app;
		select set_config('dispatch.viewer_sees', 'visible', true)
	`); err != nil {
		t.Fatal(err)
	}
	var visible []string
	if err := request.QueryRow(ctx, `select array_agg(key order by key) from public.issues`).Scan(&visible); err != nil || !slices.Equal(visible, []string{"kept"}) {
		t.Fatalf("the migrated policy must filter an unfiltered request read: rows=%v err=%v", visible, err)
	}
	if _, err := request.Exec(ctx, `insert into public.issues (key, project_key) values ('new-visible', 'visible')`); err != nil {
		t.Fatalf("the migrated policy must admit a visible-project write: %v", err)
	}
	if _, err := request.Exec(ctx, `insert into public.issues (key, project_key) values ('new-hidden', 'private')`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("the migrated policy must refuse a hidden-project write with SQLSTATE 42501: %v", err)
	}
	if got := schemaVersion(t, db); got != 20261225194950 {
		t.Fatalf("schema version=%d, want 20261225194950", got)
	}
}
