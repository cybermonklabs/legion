package store

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNoConnectionGate is HoldConnectionsForTest's and ReleaseConnectionsForTest's answer on a
// pool Open made without WithConnectionGate: production's, and every test's that asked for none.
var ErrNoConnectionGate = errors.New("the pool has no connection gate: Open was not given WithConnectionGate")

// ConnectionHoldBound is the longest a hold keeps new connections waiting. A harness that holds
// the pool and then dies never releases it, and the process would then wait on every connection
// it opens for the rest of its life; past this bound the gate opens by itself.
const ConnectionHoldBound = 30 * time.Second

// connectionGate decides when a connection of the pool may dial its server. While it is held, a
// dial waits for its release, for ConnectionHoldBound, or for the dial's own context, whichever
// comes first.
type connectionGate struct {
	mu sync.Mutex
	// open is closed while the gate is open, so a dial that finds it closed goes straight on.
	open chan struct{}
	// holds counts the holds, so the bound of an earlier hold cannot open a later one.
	holds uint64
}

func newConnectionGate() *connectionGate {
	open := make(chan struct{})
	close(open)
	return &connectionGate{open: open}
}

func (g *connectionGate) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.open:
		g.open = make(chan struct{})
	default:
	}
	g.holds++
	held := g.holds
	time.AfterFunc(ConnectionHoldBound, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.holds == held {
			g.openLocked()
		}
	})
}

func (g *connectionGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.openLocked()
}

func (g *connectionGate) openLocked() {
	select {
	case <-g.open:
	default:
		close(g.open)
	}
}

func (g *connectionGate) wait(ctx context.Context) error {
	g.mu.Lock()
	open := g.open
	g.mu.Unlock()
	select {
	case <-open:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// held reports whether a dial would wait at the gate now.
func (g *connectionGate) held() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.open:
		return false
	default:
		return true
	}
}

// WithConnectionGate gives the pools Open creates a gate a test harness holds while it replaces
// the database under the server (HoldConnectionsForTest, ReleaseConnectionsForTest). Every
// connection opened from the shared pool's configuration dials through the gate: the shared
// pool's, every separate pool's, Listener's and Dedicated's, and the server process registry's.
// cmd/dispatch passes it only under DISPATCH_TEST_HOOKS=1, which no deployment sets.
func WithConnectionGate() OpenOption {
	return func(options *openOptions) {
		options.gate = true
	}
}

// gateDials makes every dial of config wait for gate first.
func gateDials(config *pgxpool.Config, gate *connectionGate) {
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if err := gate.wait(ctx); err != nil {
			return nil, err
		}
		return dial(ctx, network, address)
	}
}

// HoldConnectionsForTest stops the server from using its database, so a test harness can copy or
// replace the database under it: no connection dials until ReleaseConnectionsForTest or
// ConnectionHoldBound, and every pool closes its idle connections at once and each acquired one as
// it comes back (pgxpool's Reset). A connection held for longer, a listener's or a lease's, stays
// connected; the harness ends its backend, and its owner dials again through the gate.
func (p *Pool) HoldConnectionsForTest() error {
	if p.gate == nil {
		return ErrNoConnectionGate
	}
	p.gate.hold()
	p.resetConnections()
	return nil
}

// ReleaseConnectionsForTest lets connections dial again after HoldConnectionsForTest. It closes
// every idle connection first, so no caller is handed one whose backend the harness ended while
// the pool was held.
func (p *Pool) ReleaseConnectionsForTest() error {
	if p.gate == nil {
		return ErrNoConnectionGate
	}
	p.resetConnections()
	p.gate.release()
	return nil
}

// DatabaseHeld reports whether HoldConnectionsForTest holds the database now: false on a pool with
// no gate, which is production's. The server's listeners redial at once while it is true
// (pglisten.RedialAtOnceWhile), rather than after a second or more of backoff: the harness ends
// their backends during the hold, and a listener that dials at once waits at the gate and
// connects as the hold is released, to the database the harness put in place.
func (p *Pool) DatabaseHeld() bool {
	if p.gate == nil {
		return false
	}
	return p.gate.held()
}

// resetConnections resets the shared pool and every separate pool opened so far.
func (p *Pool) resetConnections() {
	p.mu.Lock()
	pools := []*pgxpool.Pool{p.pool, p.rooms, p.roomAppends, p.health, p.listen, p.leases, p.outbox, p.compaction, p.textTrees, p.horizon}
	p.mu.Unlock()
	for _, pool := range pools {
		if pool != nil {
			pool.Reset()
		}
	}
}
