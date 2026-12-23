package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// ownerLockStatement is the statement of the read phase's exclusive owner lock as the registry
// sends it.
var ownerLockStatement, _ = advisorystore.OwnerLocks(advisorystore.Exclusive, nil).SQL()

// ownerLockTrace records the keys of each owner-lock statement, grouped by round trip.
type ownerLockTrace struct {
	trips [][][]string
}

func (tr *ownerLockTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if q.SQL == ownerLockStatement {
		tr.trips = append(tr.trips, [][]string{q.Args[1].([]string)})
	}
	return ctx
}

func (*ownerLockTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *ownerLockTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var statements [][]string
	for _, q := range data.Batch.QueuedQueries {
		if q.SQL == ownerLockStatement {
			statements = append(statements, q.Arguments[1].([]string))
		}
	}
	if len(statements) > 0 {
		tr.trips = append(tr.trips, statements)
	}
	return ctx
}

func (*ownerLockTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*ownerLockTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestLockOwnersTakesEachKindInItsOwnStatement(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := testwait.Context(t)
	// storetest.Traced also reopens the pool with a tracer, but imports package store. The
	// test's tracer runs after the store's own chain, so the registry's tracer still times and
	// records each take (the dispatch-lock-order job runs this test).
	tr := &ownerLockTrace{}
	config := s.Pool.Config()
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, tr)
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if err := LockOwners(ctx, tx, owners.project, owners.issueA, owners.document); err != nil {
		t.Fatal(err)
	}
	keys := lockKeys([]Owner{owners.document, owners.issueA, owners.project})
	want := [][][]string{{{keys[0]}, {keys[1]}, {keys[2]}}}
	if !reflect.DeepEqual(tr.trips, want) {
		t.Errorf("owner-lock statements by round trip: got %v, want %v", tr.trips, want)
	}
	var held int
	if err := tx.QueryRow(ctx, `select count(*) from pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory' and granted and mode = 'ExclusiveLock'
		  and classid = $1::oid and objsubid = 2
		  and objid in (select hashtext(key)::oid from unnest($2::text[]) as keys(key))`,
		uint32(OwnerLockNamespace), keys).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != len(keys) {
		t.Errorf("held %d exclusive owner locks, want %d", held, len(keys))
	}
}

func TestAMixedLockAndAnInboxMarkOnOneIssueAndOneDocumentBothCommit(t *testing.T) {
	t.Parallel()
	s, owners := openOwnerLockStore(t)
	ctx := testwait.Context(t)
	issue := owners.issueA
	var documentID string
	// The previous build sorts both owners together by signed hashtext. Pick a document it
	// would lock after the issue, the opposite of the Inbox's two statements.
	if err := s.Pool.QueryRow(ctx, `
		insert into artifacts (id, created_by, kind, name, slug, project_key)
		select id::uuid, '{}', 'doc', 'Mixed owner test', 'mixed-owner-test', $2
		from (select md5(n::text)::uuid::text as id from generate_series(1, 1000) as n) as candidates
		where hashtext($1) < hashtext('artifact:' || id) limit 1
		returning id::text`, issue.LockKey(), owners.project.Key).Scan(&documentID); err != nil {
		t.Fatalf("seed a document that hashes after the issue: %v", err)
	}
	document := ArtifactOwner(documentID)

	inbox, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inbox.Rollback(context.Background()) }()
	if err := LockOwnersShared(ctx, inbox, document); err != nil {
		t.Fatalf("Inbox locks the document: %v", err)
	}

	writer, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writerCtx, cancelWriter := context.WithCancel(ctx)
	pid := writer.Conn().PgConn().PID()
	finished := make(chan struct{})
	var writerErr error
	go func() {
		defer close(finished)
		defer func() { _ = writer.Rollback(context.Background()) }()
		writerErr = LockOwners(writerCtx, writer, issue, document)
		if writerErr == nil {
			writerErr = writer.Commit(writerCtx)
		}
	}()
	defer func() {
		cancelWriter()
		<-finished
	}()

	testwait.Until(t, "the mixed writer to queue behind the Inbox", func() (struct{}, bool) {
		select {
		case <-finished:
			t.Fatalf("mixed writer finished before waiting for the document: %v", writerErr)
		default:
		}
		var waiting bool
		if err := s.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where pid = $1 and `+lockwaittest.Waiting+` and $2 = any(pg_blocking_pids(pid)))`,
			pid, inbox.Conn().PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return struct{}{}, waiting
	})

	if err := LockOwnersShared(ctx, inbox, issue); err != nil {
		t.Errorf("Inbox locks the issue: %v", err)
		_ = inbox.Rollback(ctx)
	} else if err := inbox.Commit(ctx); err != nil {
		t.Errorf("Inbox commits: %v", err)
	}
	testwait.Receive(t, "the mixed writer to finish", finished)
	if writerErr != nil {
		t.Errorf("mixed writer commits: %v", writerErr)
	}
}
