package store

import (
	"context"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDocumentBlockPositionMigrationDoesNotQueueBehindAReader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	db := openEmptyTestStore(t)
	const name = "migrations/20261223223505_document_block_position.up.sql"
	body, err := migrationFiles.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	seed := fstest.MapFS{
		"migrations/0001_document_blocks.up.sql": {Data: []byte(`
			create table document_blocks (block_id text primary key);
			insert into document_blocks (block_id) values ('kept');`)},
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
	if err := reader.QueryRow(ctx, `select block_id from document_blocks`).Scan(&held); err != nil || held != "kept" {
		t.Fatalf("hold a real document_blocks read: row=%q err=%v", held, err)
	}
	seed[name] = &fstest.MapFile{Data: body}
	fake := underLocking(db, 0)
	pause := fake.Now().Add(pgmigrate.LockRefusedRetryPause)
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
	testwait.Until(t, "the position migration to retry without queuing an exclusive lock", func() (bool, bool) {
		var waiting bool
		err := db.Pool.QueryRow(ctx, `select exists (
			select from pg_locks where database=(select oid from pg_database where datname=current_database())
			and relation='document_blocks'::regclass and mode='AccessExclusiveLock' and not granted
		)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			t.Fatal("the position migration queued AccessExclusiveLock behind a real reader")
		}
		select {
		case <-migrated:
			t.Fatalf("the position migration returned instead of retrying: %v", migrationErr)
		default:
		}
		armed := slices.ContainsFunc(fake.Armed(), pause.Equal)
		return armed, armed
	})
	var duringPause string
	if err := db.Pool.QueryRow(ctx, `select block_id from document_blocks`).Scan(&duringPause); err != nil || duringPause != held {
		t.Fatalf("a new document_blocks read during the retry: row=%q err=%v", duringPause, err)
	}
	if err := reader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(pgmigrate.LockRefusedRetryPause)
	testwait.Receive(t, "the position migration to apply after the reader commits", migrated)
	if migrationErr != nil {
		t.Fatal(migrationErr)
	}
	var position *int
	if err := db.Pool.QueryRow(ctx, `select position from document_blocks where block_id=$1`, held).Scan(&position); err != nil || position != nil {
		t.Fatalf("existing block must keep its row and get a null position: position=%v err=%v", position, err)
	}
	if got := schemaVersion(t, db); got != 20261223223505 {
		t.Fatalf("schema version=%d, want 20261223223505", got)
	}
}

func TestIssueRowSecurityMigrationDoesNotQueueBehindAReader(t *testing.T) {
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
	fake := underLocking(db, 0)
	pause := fake.Now().Add(pgmigrate.LockRefusedRetryPause)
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
	testwait.Until(t, "the issue row security migration to retry without queuing an exclusive lock", func() (bool, bool) {
		var waiting bool
		err := db.Pool.QueryRow(ctx, `select exists (
			select from pg_locks where database=(select oid from pg_database where datname=current_database())
			and relation='public.issues'::regclass and mode='AccessExclusiveLock' and not granted
		)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			t.Fatal("the issue row security migration queued AccessExclusiveLock behind a real reader")
		}
		select {
		case <-migrated:
			t.Fatalf("the issue row security migration returned instead of retrying: %v", migrationErr)
		default:
		}
		armed := slices.ContainsFunc(fake.Armed(), pause.Equal)
		return armed, armed
	})
	var duringPause string
	if err := db.Pool.QueryRow(ctx, `select key from public.issues where key='kept'`).Scan(&duringPause); err != nil || duringPause != held {
		t.Fatalf("a new issues read during the retry: row=%q err=%v", duringPause, err)
	}
	if err := reader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(pgmigrate.LockRefusedRetryPause)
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
	if _, err := request.Exec(ctx, `insert into public.issues (key, project_key) values ('new-hidden', 'private')`); !ReadSQLState(err).Is("42501") {
		t.Fatalf("the migrated policy must refuse a hidden-project write with SQLSTATE 42501: %v", err)
	}
	if got := schemaVersion(t, db); got != 20261225194950 {
		t.Fatalf("schema version=%d, want 20261225194950", got)
	}
}
