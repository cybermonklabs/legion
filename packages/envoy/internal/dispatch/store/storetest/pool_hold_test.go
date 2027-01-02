package storetest

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type stopsOnFatal struct {
	*testing.T
	failed   chan<- string
	returned <-chan struct{}
}

func (s stopsOnFatal) Fatalf(format string, args ...any) {
	select {
	case <-s.returned:
		s.T.Helper()
		s.T.Fatalf(format, args...)
	default:
	}
	s.failed <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (s stopsOnFatal) Fatal(args ...any) {
	select {
	case <-s.returned:
		s.T.Helper()
		s.T.Fatal(args...)
	default:
	}
	s.failed <- fmt.Sprint(args...)
	runtime.Goexit()
}

func fatalOf(t *testing.T, call func(t testing.TB)) string {
	failed := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		call(stopsOnFatal{T: t, failed: failed, returned: done})
	}()
	<-done
	select {
	case message := <-failed:
		return message
	default:
		return ""
	}
}

func TestPoolCleanupReportsAnAlreadyExpiredDeadline(t *testing.T) {
	t.Parallel()
	database := Open(t)
	deadline, _ := t.Deadline()
	probe := &poolCleanupProbe{TB: t, deadline: deadline}
	closeAllowed := make(chan struct{})
	_, pool := ReopenedWithPool(probe, database, func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns, config.MaxConns = 0, 0, 1
		config.BeforeClose = func(*pgx.Conn) { <-closeAllowed }
	})
	defer func() {
		close(closeAllowed)
		pool.Close()
	}()
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	stat := pool.Stat()
	if stat.AcquiredConns() != 0 || stat.ConstructingConns() != 0 || stat.IdleConns() != 1 {
		t.Fatalf("before cleanup: acquired=%d constructing=%d idle=%d, want one idle connection", stat.AcquiredConns(), stat.ConstructingConns(), stat.IdleConns())
	}
	probe.deadline = time.Now().Add(-time.Second)
	got := fatalOf(t, func(tb testing.TB) {
		probe.TB = tb
		probe.cleanup()
	})
	reportsTime := strings.Contains(got, "Go test budget spent") || strings.Contains(got, "since the connection deadline")
	if !reportsTime || !strings.Contains(got, "test ran out of time before closing a second pool") ||
		!strings.Contains(got, "past its deadline") || strings.Contains(got, "never given back") {
		t.Fatalf("an already expired cleanup of an idle pool reported %q, want the time spent before cleanup", got)
	}
}

type poolCleanupProbe struct {
	testing.TB
	deadline time.Time
	cleanup  func()
}

func (p *poolCleanupProbe) Deadline() (time.Time, bool) { return p.deadline, !p.deadline.IsZero() }
func (p *poolCleanupProbe) Cleanup(f func())            { p.cleanup = f }
