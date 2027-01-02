package serviceend

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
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

type request struct {
	grace  time.Duration
	conn   *net.TCPConn
	cancel context.CancelCauseFunc

	mu            sync.Mutex
	watched, over bool
}

// CutsEnded lets Watch and DropUnsent reach the connection of each request to server. Call it once server has its own
// ConnContext.
func CutsEnded(server *http.Server) {
	connContext := server.ConnContext
	server.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		if connContext != nil {
			ctx = connContext(ctx, conn)
		}
		if wrapped, ok := conn.(interface{ Raw() net.Conn }); ok {
			conn = wrapped.Raw()
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			ctx = context.WithValue(ctx, connectionKey{}, tcp)
		}
		return ctx
	}
}

func connectionOf(ctx context.Context) *net.TCPConn {
	conn, _ := ctx.Value(connectionKey{}).(*net.TCPConn)
	return conn
}

// DropUnsent makes the close of the request's connection discard bytes that have not reached its peer.
// Without it the system can keep sending queued bytes after the caller has been refused.
func DropUnsent(ctx context.Context) {
	if conn := connectionOf(ctx); conn != nil {
		_ = conn.SetLinger(0)
	}
}

// Running serves plain requests, which Watch can end. grace is how long a handler may still answer after Watch has
// ended its context. Without one the connection closes first, so that a handler that returns when its
// context ends cannot make a cut answer look complete. A route that upgrades its connection stays out of Running:
// its own check closes it with a code.
func Running(grace time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancelCause(r.Context())
		running := &request{grace: grace, conn: connectionOf(ctx), cancel: cancel}
		defer running.end()
		next(w, r.WithContext(context.WithValue(ctx, requestKey{}, running)))
	}
}

// Watch judges service again each second until the handler of ctx's request returns. On ErrEnded, and where
// ErrUnanswered lasts for RunningLimit, it closes the connection with all that waits on it and ends the request's
// context. An answer whose handler has returned was given while the service's right stood, so the service may still
// read it to its end. Only the first call for a request counts, and a request outside Running has none.
func (c *Checker) Watch(ctx context.Context, service Service, issued time.Time) {
	running, plain := ctx.Value(requestKey{}).(*request)
	if c == nil || !plain || !running.watch() {
		return
	}
	asking := context.WithoutCancel(ctx)
	var unansweredSince time.Time
	var step func()
	step = func() {
		if running.isOver() {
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
	r.cancel(nil)
}

func (r *request) isOver() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.over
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
	if r.over || r.conn == nil {
		return
	}
	_ = r.conn.SetLinger(0)
	_ = r.conn.Close()
}
