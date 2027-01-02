//go:build testhooks

package storetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATemplateBuildOutlastsTheRunnersOneSecondRestoreBound builds Open's template as
// migrateWithThisTree does, on a database whose first restore of the session settings after a
// non-transactional migration is held past pgmigrate's one-second cleanup bound of wall time.
// The store takes the Deadline that the build gives a template (templateLocking), so the runner
// arms its guarded restore bound and the build succeeds after the delayed restore.
func TestATemplateBuildOutlastsTheRunnersOneSecondRestoreBound(t *testing.T) {
	t.Parallel()
	p0 := time.Now()
	empty := Empty(t)
	probeSince("template Empty", p0)
	p0 = time.Now()
	config, err := pgxpool.ParseConfig(empty)
	if err != nil {
		t.Fatalf("parse the empty database's pool configuration: %v", err)
	}
	// first closes at the first restore the gate holds, or when the migration returns before
	// reaching one, so a migration that fails early fails the test with its own error at once.
	first := make(chan struct{})
	reachFirst := sync.OnceFunc(func() { close(first) })
	gate := &firstRestoreGate{started: make(chan struct{}), reached: reachFirst, release: make(chan struct{})}
	config.ConnConfig.Tracer = gate
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	traced := &store.Store{Pool: store.NewPool(pool)}
	closeThroughTheSharedWait(t, "the traced template pool", traced.Pool)
	end, bounded := testwait.GiveUpAt(t)
	database := underLocking(t, traced, templateLocking(end, bounded))
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()

	result := make(chan error, 1)
	go func() {
		result <- migrateTemplate(ctx, database)
		reachFirst()
	}()
	testwait.Receive(t, "the first session restore after a non-transactional migration to start, or the template migration to return before it", first)
	select {
	case <-gate.started:
	default:
		t.Fatalf("the template migration returned before its first session restore: %v", <-result)
	}
	probeSince("template to first restore", p0)
	p0 = time.Now()
	testwait.Span(t, 2*time.Second, "the restore must run past pgmigrate's one-second cleanup bound on the wall clock, which no event visible to the test marks")
	release()
	p0 = time.Now()
	if err := testwait.Receive(t, "the template migration to finish", result); err != nil {
		t.Fatalf("migrate the template: %v", err)
	}
	probeSince("template after release", p0)
}

// firstRestoreGate holds the first deferred restore of session_authorization until release
// closes, having closed started and called reached. PinSession resets session_authorization with
// SET, not set_config; the restore gives it back in a set_config statement of its own.
type firstRestoreGate struct {
	first   sync.Once
	started chan struct{}
	reached func()
	release chan struct{}
}

func (g *firstRestoreGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "select set_config($1, $2, false)" && len(data.Args) == 2 && data.Args[0] == "session_authorization" {
		g.first.Do(func() {
			close(g.started)
			g.reached()
			<-g.release
		})
	}
	return ctx
}

func (*firstRestoreGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
