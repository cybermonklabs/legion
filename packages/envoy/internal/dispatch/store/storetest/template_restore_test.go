package storetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATemplateBuildOutlastsTheRunnersOneSecondRestoreBound builds Open's template as
// migrateWithThisTree does, on a database whose first restore of the session settings after a
// non-transactional migration is held past pgmigrate's one-second cleanup bound of wall time: on the
// template clock that bound ends at the give-up, so the build succeeds (INFRA-6408, R6). On the
// real clock it fails with "restore session settings: timeout".
func TestATemplateBuildOutlastsTheRunnersOneSecondRestoreBound(t *testing.T) {
	t.Parallel()
	config, err := pgxpool.ParseConfig(Empty(t))
	if err != nil {
		t.Fatalf("parse the empty database's pool configuration: %v", err)
	}
	gate := &firstRestoreGate{started: make(chan struct{}), release: make(chan struct{})}
	config.ConnConfig.Tracer = gate
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	database := &store.Store{Pool: store.NewPool(pool)}
	closeThroughTheSharedWait(t, "the traced template pool", database.Pool)
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()

	result := make(chan error, 1)
	go func() { result <- migrateTemplate(ctx, database, templateClock(testdb.ConnectEnd(t))) }()
	testwait.Receive(t, "the first concurrent migration's session restore to start", gate.started)
	testwait.Span(t, 2*time.Second, "the restore must run past pgmigrate's one-second cleanup bound on the wall clock, which no event visible to the test marks")
	release()
	if err := testwait.Receive(t, "the template migration to finish", result); err != nil {
		t.Fatalf("migrate the template: %v", err)
	}

	var exists bool
	if err := database.Pool.QueryRow(ctx, "select to_regclass('public.embeddings') is not null").Scan(&exists); err != nil {
		t.Fatalf("read the template schema: %v", err)
	}
	if !exists {
		t.Fatal("the migrated template has no embeddings table")
	}
}

// firstRestoreGate holds the first deferred restore. PinSession resets session_authorization
// with SET, not set_config; the restore gives it back in its own set_config statement.
type firstRestoreGate struct {
	first   sync.Once
	started chan struct{}
	release chan struct{}
}

func (g *firstRestoreGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "select set_config($1, $2, false)" && len(data.Args) == 2 && data.Args[0] == "session_authorization" {
		g.first.Do(func() {
			close(g.started)
			<-g.release
		})
	}
	return ctx
}

func (*firstRestoreGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
