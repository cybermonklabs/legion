package pgmigrate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stallAtFailedStatementRestore holds the role restore only after the migration's statement
// returned an error. Its fields are read and written by the connection's one calling goroutine.
// PinSession's role reset, and a restore before the migration ran, cannot trigger this stall.
type stallAtFailedStatementRestore struct {
	forwarder   *stallingForwarder
	statement   string
	inStatement bool
	failed      bool
}

func (s *stallAtFailedStatementRestore) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.inStatement = data.SQL == s.statement
	if s.failed && len(data.Args) == 2 && data.Args[0] == "role" {
		s.forwarder.stall()
	}
	return ctx
}

func (s *stallAtFailedStatementRestore) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if s.inStatement {
		s.failed = data.Err != nil
	}
}

// A failed statement's restore keeps its one-second bound even when the transport holds the
// role statement in flight forever. The caller's context stays live and the fake clock never
// moves until the forwarder has swallowed bytes of that restore. Advancing it by one second
// must end the call, preserving both the statement's error and the restore's deadline error.
func TestExecNonTransactionalBoundsTheRestoreAfterAFailedStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testpg.URL(t)
	forwarder := startForwarder(t, dsn)
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	config.Host, config.Port = forwarder.addr.IP.String(), uint16(forwarder.addr.Port)
	// No fallback may bypass the forwarder, and TLS over this loopback hop buys nothing.
	config.TLSConfig, config.Fallbacks = nil, nil
	migration := indexMigration()
	config.Tracer = &stallAtFailedStatementRestore{forwarder: forwarder, statement: migration.SQL}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect through the forwarder: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })

	fake := clocktest.New(time.Unix(0, 0).UTC())
	locking := Locking{Clock: fake}
	done := make(chan error, 1)
	// No things table exists, so the admitted CREATE INDEX statement fails with undefined_table.
	go func() { done <- locking.ExecNonTransactional(ctx, conn, migration, nil) }()
	testwait.Until(t, "the forwarder to hold the failed statement's role restore", func() (bool, bool) {
		held := forwarder.holding()
		if !held {
			select {
			case err := <-done:
				t.Fatalf("ExecNonTransactional returned %v before the forwarder held its restore", err)
			default:
			}
		}
		return held, held
	})
	// Written independently of diagnosisCleanupTimeout so raising that constant fails this test.
	const bound = time.Second
	now, armed := fake.Now(), fake.Armed()
	if !slices.ContainsFunc(armed, now.Add(bound).Equal) {
		t.Fatalf("with the restore held, armed deadlines are %v at %v, want the restore's deadline at %v", armed, now, now.Add(bound))
	}
	fake.Advance(bound)
	err = testwait.Receive(t, "ExecNonTransactional to return at the failed restore's bound", done)
	if !forwarder.holding() {
		t.Fatal("ExecNonTransactional returned without its restore still held by the forwarder")
	}
	var statementErr *pgconn.PgError
	if !errors.As(err, &statementErr) || statementErr.Code != "42P01" {
		t.Fatalf("ExecNonTransactional returned %v, want the statement's undefined_table error", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "restore role") {
		t.Fatalf("ExecNonTransactional returned %v, want the role restore's deadline error", err)
	}
}
