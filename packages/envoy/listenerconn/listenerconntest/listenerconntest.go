// Package listenerconntest checks how a client of the Envoy listener keeps its connections.
package listenerconntest

import (
	"context"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerconn"
)

type pipeListener struct {
	conns chan net.Conn
	ended chan struct{}
}

func (l pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.ended:
		return nil, net.ErrClosed
	}
}

func (l pipeListener) Close() error   { close(l.ended); return nil }
func (l pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

// RequireUnusedConnectionClosed fails t unless a client closes a connection that has carried no
// request before a listener closes it, listenerconn.FirstRequestLimit after it accepted it. A burst
// leaves the client such a connection: a call went out on another that came free while it was dialled.
// The client must have closed it by then, or a POST sent as the listener closes it is lost.
//
// newClient runs in the test's bubble. It answers the client, whose transport is an *http.Transport,
// and one call of it, which a stand-in of the listener answers 200 with an empty JSON list.
func RequireUnusedConnectionClosed(t *testing.T, newClient func(baseURL string) (client *http.Client, call func(context.Context) error)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		listener := pipeListener{conns: make(chan net.Conn), ended: make(chan struct{})}
		var mu sync.Mutex
		opened, closed := []net.Conn{}, map[net.Conn]time.Time{}
		answer := make(chan struct{})
		server := &http.Server{ReadHeaderTimeout: listenerconn.FirstRequestLimit,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				<-answer
				_, _ = w.Write([]byte(`[]`))
			}),
			ConnState: func(conn net.Conn, state http.ConnState) {
				mu.Lock()
				defer mu.Unlock()
				switch state {
				case http.StateNew:
					opened = append(opened, conn)
				case http.StateClosed:
					closed[conn] = time.Now()
				}
			}}
		go func() { _ = server.Serve(listener) }()
		defer server.Close()

		client, call := newClient("http://listener.example")
		defer client.CloseIdleConnections()
		dialled := make(chan struct{})
		var dials atomic.Int32
		transport := client.Transport.(*http.Transport)
		transport.Proxy = nil
		transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
			if dials.Add(1) == 2 {
				<-dialled
			}
			near, far := net.Pipe()
			listener.conns <- far
			return near, nil
		}
		answered := make(chan error, 2)
		for range 2 {
			go func() { answered <- call(t.Context()) }()
			synctest.Wait()
		}
		close(answer)
		for range 2 {
			if err := <-answered; err != nil {
				t.Fatalf("a call of the burst = %v, want the stand-in's empty list", err)
			}
		}
		close(dialled)
		synctest.Wait()
		since := time.Now()
		last := func() (conns int, closedAt time.Time) {
			mu.Lock()
			defer mu.Unlock()
			return len(opened), closed[opened[len(opened)-1]]
		}
		if conns, closedAt := last(); conns != 2 || !closedAt.IsZero() {
			t.Fatalf("the burst opened %d connections and the last is closed at %s, want 2 and an open one that has carried no request", conns, closedAt)
		}

		time.Sleep(2 * listenerconn.FirstRequestLimit)
		synctest.Wait()
		if _, closedAt := last(); closedAt.IsZero() || closedAt.Sub(since) >= listenerconn.FirstRequestLimit {
			t.Fatalf("the unused connection was closed after %s, want by the client, before the listener's %s", closedAt.Sub(since), listenerconn.FirstRequestLimit)
		}
	})
}
