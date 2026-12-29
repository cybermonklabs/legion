package store

import (
	"context"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
