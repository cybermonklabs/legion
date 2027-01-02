package serviceend

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// RunningLimit is how long a request may still run once Cipher has been silent for SilenceLimit.
const RunningLimit = 50 * time.Second

const recheck = time.Second

type (
	connectionKey struct{}
	requestKey    struct{}
)

type connection struct {
	tcp  *net.TCPConn
	turn atomic.Int64
}

type request struct {
	conn   *connection
	turn   int64
	grace  time.Duration
	cancel context.CancelCauseFunc

	mu            sync.Mutex
	watched, over bool
	kept          *os.File
}

// CutsEnded lets Watch and DropUnsent reach the connection of each request to server. Call it once server has its
// own Handler and ConnContext. A request that begins with nothing unsent on its connection ends the watch of the
// requests before it there, since a proxy can send several callers' requests on one connection.
func CutsEnded(server *http.Server) {
	connContext, handler := server.ConnContext, server.Handler
	server.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		if connContext != nil {
			ctx = connContext(ctx, conn)
		}
		if wrapped, ok := conn.(interface{ Raw() net.Conn }); ok {
			conn = wrapped.Raw()
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			ctx = context.WithValue(ctx, connectionKey{}, &connection{tcp: tcp})
		}
		return ctx
	}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if conn := connectionOf(r.Context()); conn != nil && !unsent(conn.tcp) {
			conn.turn.Add(1)
		}
		handler.ServeHTTP(w, r)
	})
}

func connectionOf(ctx context.Context) *connection {
	conn, _ := ctx.Value(connectionKey{}).(*connection)
	return conn
}

// DropUnsent makes the close of the request's connection discard bytes that have not reached its peer.
// Without it the system can keep sending queued bytes after the caller has been refused.
func DropUnsent(ctx context.Context) {
	if conn := connectionOf(ctx); conn != nil {
		_ = conn.tcp.SetLinger(0)
	}
}

// Running serves plain requests, which Watch can end. grace is how long a handler may still answer after Watch has
// ended its context. Without one the connection closes first, so that a handler that returns when its
// context ends cannot make a cut answer look complete. A route that upgrades its connection stays out of Running:
// its own check closes it with a code.
func Running(grace time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancelCause(r.Context())
		running := &request{conn: connectionOf(ctx), grace: grace, cancel: cancel}
		if running.conn != nil {
			running.turn = running.conn.turn.Load()
		}
		defer running.end()
		next(w, r.WithContext(context.WithValue(ctx, requestKey{}, running)))
	}
}

// Watch judges service again each second while the request of ctx runs, and then while the system still holds bytes
// of its answer: most answers fit in the system's buffer, so their handler returns long before a slow client has
// them. On ErrEnded, and where ErrUnanswered lasts for RunningLimit, it closes the connection without those bytes and
// ends the request's context. Only the first call for a request counts, and a request outside Running has none.
func (c *Checker) Watch(ctx context.Context, service Service, issued time.Time) {
	running, plain := ctx.Value(requestKey{}).(*request)
	if c == nil || !plain || !running.watch() {
		return
	}
	asking := context.WithoutCancel(ctx)
	var unansweredSince time.Time
	var step func()
	step = func() {
		if running.sent() {
			return
		}
		err, now := c.Judge(asking, service, issued), c.clock.Now()
		switch {
		case !errors.Is(err, ErrUnanswered):
			unansweredSince = time.Time{}
		case unansweredSince.IsZero():
			unansweredSince = now
		}
		if errors.Is(err, ErrEnded) || !unansweredSince.IsZero() && now.Sub(unansweredSince) >= RunningLimit {
			running.cut(c.clock, err)
			return
		}
		c.clock.AfterFunc(recheck, step)
	}
	c.clock.AfterFunc(recheck, step)
}

func (r *request) watch() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	first := !r.watched
	r.watched = true
	return first
}

func (r *request) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.over = true
	if r.watched && r.conn != nil && unsent(r.conn.tcp) {
		r.kept, _ = r.conn.tcp.File()
	}
	r.cancel(nil)
}

func (r *request) sent() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sentLocked()
}

func (r *request) sentLocked() bool {
	if !r.over {
		return false
	}
	if r.conn != nil && r.conn.turn.Load() == r.turn && (unsent(r.conn.tcp) || r.kept != nil && unsent(r.kept)) {
		return false
	}
	if r.kept != nil {
		_ = r.kept.Close()
	}
	return true
}

func (r *request) cut(clk clock.Clock, cause error) {
	if r.grace == 0 {
		r.close()
		r.cancel(cause)
		return
	}
	r.cancel(cause)
	clk.AfterFunc(r.grace, r.close)
}

func (r *request) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == nil || r.sentLocked() {
		return
	}
	_ = r.conn.tcp.SetLinger(0)
	_ = r.conn.tcp.Close()
	if r.kept != nil {
		dropUnsent(r.kept)
		_ = r.kept.Close()
	}
}
