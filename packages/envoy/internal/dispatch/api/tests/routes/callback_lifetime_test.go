//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestContextCallbackStopJoinsRunningCallback(t *testing.T) {
	t.Parallel()
	for _, alreadyCancelled := range []bool{false, true} {
		name := "cancel after registration"
		if alreadyCancelled {
			name = "register on an already cancelled context"
		}
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if alreadyCancelled {
					cancel()
				}
				started, release := make(chan struct{}), make(chan struct{})
				defer close(release)
				var completed atomic.Int32
				stop := core.OnContextEnd(ctx, func() {
					close(started)
					<-release
					completed.Add(1)
				})
				cancel()
				testwait.Receive(t, "the context callback to start", started)
				waited := make(chan struct{}, 2)
				for range 2 {
					go func() { stop(); waited <- struct{}{} }()
				}
				synctest.Wait()
				select {
				case <-waited:
					t.Fatal("the context callback's stop returned before its callback")
				default:
				}
				release <- struct{}{}
				for range 2 {
					testwait.Receive(t, "each context callback stop to join its return", waited)
				}
				stop()
				if got := completed.Load(); got != 1 {
					t.Fatalf("the joined context callback completed %d times, want once", got)
				}
			})
		})
	}
}

func TestContextCallbackStopPreventsPendingCallback(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		called := false
		stop := core.OnContextEnd(ctx, func() { called = true })
		stop()
		stop()
		cancel()
		synctest.Wait()
		if called {
			t.Fatal("a stopped context callback ran")
		}
	})
}

func TestContextCallbackStopRacingCancellationJoinsOrPreventsCallback(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		for range 100 {
			ctx, cancel := context.WithCancel(t.Context())
			called := make(chan struct{}, 1)
			stop := core.OnContextEnd(ctx, func() { called <- struct{}{} })
			cancelled := make(chan struct{})
			go func() { defer close(cancelled); cancel() }()
			stop()
			<-cancelled
			synctest.Wait()
			if len(called) > 1 {
				t.Fatal("a context callback ran more than once")
			}
		}
	})
}

type heldContextCallbackLog struct {
	buffer           bytes.Buffer
	entered, release chan struct{}
	calls            atomic.Int32
}

func (l *heldContextCallbackLog) Write(p []byte) (int, error) {
	if l.calls.Add(1) == 1 {
		close(l.entered)
	}
	<-l.release
	return l.buffer.Write(p)
}

func TestRequestContextReportJoinsItsCallbackBeforeHandlerReturns(t *testing.T) {
	t.Parallel()
	for _, alreadyCancelled := range []bool{false, true} {
		name := "cancel while the handler runs"
		if alreadyCancelled {
			name = "enter with an already cancelled request"
		}
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				logged := &heldContextCallbackLog{entered: make(chan struct{}), release: make(chan struct{})}
				releaseLog := sync.OnceFunc(func() { close(logged.release) })
				defer releaseLog()
				served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(slog.NewTextHandler(logged, nil))}})
				handling, finish := make(chan struct{}), make(chan struct{})
				finishHandler := sync.OnceFunc(func() { close(finish) })
				defer finishHandler()
				handler := api.ServerReportsContextEndForTest(served, func(w http.ResponseWriter, _ *http.Request) {
					close(handling)
					<-finish
					w.WriteHeader(http.StatusNoContent)
				})
				if alreadyCancelled {
					cancel()
				}
				request := httptest.NewRequest(http.MethodGet, "/callback-owner", nil).WithContext(ctx)
				request.RemoteAddr = "192.0.2.1:1234"
				response := httptest.NewRecorder()
				returned := make(chan struct{})
				go func() { defer close(returned); handler(response, request) }()
				testwait.Receive(t, "the reporting handler to enter", handling)
				cancel()
				testwait.Receive(t, "the real context report to reach its logger", logged.entered)
				finishHandler()
				synctest.Wait()
				select {
				case <-returned:
					t.Fatal("the reporting handler returned while its context callback was held")
				default:
				}
				releaseLog()
				testwait.Receive(t, "the reporting handler to join its context callback", returned)
				if response.Code != http.StatusNoContent || logged.calls.Load() != 1 {
					t.Fatalf("handler status=%d, context reports=%d; want 204 and one report", response.Code, logged.calls.Load())
				}
				for _, field := range []string{requestkit.ContextEndLineForTest, "method=GET", "path=/callback-owner", "remote=192.0.2.1:1234"} {
					if !strings.Contains(logged.buffer.String(), field) {
						t.Errorf("the context report omitted %q: %s", field, logged.buffer.String())
					}
				}
			})
		})
	}
}

func TestRequestContextReportPreventsItsPendingCallbackAtHandlerReturn(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		logged := &heldContextCallbackLog{entered: make(chan struct{}), release: make(chan struct{})}
		close(logged.release)
		served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(slog.NewTextHandler(logged, nil))}})
		handler := api.ServerReportsContextEndForTest(served, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(http.MethodGet, "/callback-owner", nil).WithContext(ctx))
		cancel()
		synctest.Wait()
		if response.Code != http.StatusNoContent || logged.calls.Load() != 0 {
			t.Fatalf("completed handler status=%d, context reports=%d; want 204 and no late report", response.Code, logged.calls.Load())
		}
	})
}

type contextCallbackListener struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *contextCallbackListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conn:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *contextCallbackListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (*contextCallbackListener) Addr() net.Addr {
	return &net.UnixAddr{Name: "context-callback", Net: "unix"}
}

type heldContextCallbackConn struct {
	net.Conn
	reading, entered, release chan struct{}
	read                      sync.Once
	closes, completed         atomic.Int32
}

func (c *heldContextCallbackConn) SetReadDeadline(at time.Time) error {
	c.read.Do(func() { close(c.reading) })
	return c.Conn.SetReadDeadline(at)
}

func (c *heldContextCallbackConn) Close() error {
	err := c.Conn.Close()
	if c.closes.Add(1) == 1 {
		close(c.entered)
		<-c.release
		c.completed.Add(1)
	}
	return err
}

func TestAgentListenerOwnerJoinsItsRunningContextCloseCallback(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
		serverConn, client := net.Pipe()
		defer func() { _ = client.Close() }()
		conn := &heldContextCallbackConn{Conn: serverConn, reading: make(chan struct{}), entered: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(conn.release) })
		defer release()
		incoming := &contextCallbackListener{conn: make(chan net.Conn, 1), closed: make(chan struct{})}
		defer func() { _ = incoming.Close() }()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		listener := &going.AgentListener{S: served.Server, Listener: incoming, Ctx: ctx, Cancel: cancel, Closed: make(chan struct{})}
		if !served.AgentListeners.Go(listener.Accept) {
			t.Fatal("the listener owner refused its first accept loop")
		}
		incoming.conn <- conn
		testwait.Receive(t, "the accepted call to start reading after callback registration", conn.reading)
		listener.Stop()
		testwait.Receive(t, "the actual cancellation callback to close the accepted connection", conn.entered)
		_ = incoming.Close()
		waited := make(chan struct{})
		go func() { defer close(waited); api.ServerWaitBackgroundForTest(served) }()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("the final background wait returned while the listener's context callback was held")
		default:
		}
		select {
		case <-listener.Closed:
			t.Fatal("the agent listener's owner returned while its context callback was held")
		default:
		}
		release()
		select {
		case <-waited:
		case <-time.After(time.Second):
			t.Fatal("the final background wait did not join the released context callback within 1 s")
		}
		if got := conn.completed.Load(); got != 1 {
			t.Fatalf("the listener's held context close completed %d times, want once", got)
		}
	})
}
