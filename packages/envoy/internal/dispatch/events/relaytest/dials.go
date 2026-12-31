package relaytest

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// ListenerDials records each connection a listener dialed (Wrap).
type ListenerDials struct {
	mu       sync.Mutex
	conns    []*pgx.Conn
	inFlight int
}

// Wrap answers dial, recording what it connects.
func (l *ListenerDials) Wrap(dial func(context.Context) (*pgx.Conn, error)) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		l.mu.Lock()
		l.inFlight++
		l.mu.Unlock()
		conn, err := dial(ctx)
		l.mu.Lock()
		defer l.mu.Unlock()
		l.inFlight--
		if err == nil {
			l.conns = append(l.conns, conn)
		}
		return conn, err
	}
}

// Dialed answers each connection dialed so far, the closed ones included.
func (l *ListenerDials) Dialed() []*pgx.Conn {
	conns, _ := l.Settled()
	return conns
}

// Settled answers what Dialed does, and whether no dial is under way.
func (l *ListenerDials) Settled() ([]*pgx.Conn, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.conns), l.inFlight == 0
}

// PIDs answers the backend of each connection dialed.
func (l *ListenerDials) PIDs() []int32 { return PIDsOf(l.Dialed()) }

// PIDsOf answers the backend of each connection of conns.
func PIDsOf(conns []*pgx.Conn) []int32 {
	pids := make([]int32, 0, len(conns))
	for _, conn := range conns {
		pids = append(pids, int32(conn.PgConn().PID()))
	}
	return pids
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// WaitListening waits until a connection of dials holds a LISTEN.
func WaitListening(t *testing.T, database queryRower, what string, dials *ListenerDials) {
	t.Helper()
	testwait.Until(t, what+" (how many of its backends hold one)", func() (int, bool) {
		pids := dials.PIDs()
		var count int
		if err := database.QueryRow(context.Background(),
			`select count(*) from pg_stat_activity where pid = any($1) and (query like 'listen %' or query = '-- ping')`, pids,
		).Scan(&count); err != nil {
			t.Fatalf("count the backends of %s: %v", what, err)
		}
		return count, count > 0
	})
}
