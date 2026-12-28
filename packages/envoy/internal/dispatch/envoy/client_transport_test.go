package envoy

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheListenerClientKeepsMoreThanTwoIdleConnections(t *testing.T) {
	const atOnce = 10
	var opened atomic.Int32
	arrived, done := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	release := make(chan struct{})
	listener := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			t.Errorf("the stand-in listener was asked %s %s, want GET /v1/sessions alone", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		held := release
		mu.Unlock()
		select {
		case arrived <- struct{}{}:
		case <-done:
			return
		}
		select {
		case <-held:
		case <-done:
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	listener.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	listener.Start()
	t.Cleanup(listener.Close)
	t.Cleanup(func() { close(done) })
	client := New(listener.URL)
	t.Cleanup(client.httpClient.CloseIdleConnections)

	round := func(name string) int32 {
		t.Helper()
		before := opened.Load()
		answered := make(chan error, atOnce)
		for range atOnce {
			go func() {
				_, err := client.Sessions(context.Background())
				answered <- err
			}()
		}
		for i := range atOnce {
			testwait.Receive(t, fmt.Sprintf("read %d of the %s round to reach the stand-in listener", i+1, name), arrived)
		}
		mu.Lock()
		close(release)
		release = make(chan struct{})
		mu.Unlock()
		for i := range atOnce {
			if err := testwait.Receive(t, fmt.Sprintf("answer %d of the %s round", i+1, name), answered); err != nil {
				t.Fatalf("a read of the %s round = %v, want the stand-in's empty list", name, err)
			}
		}
		return opened.Load() - before
	}

	if first := round("first"); first != atOnce {
		t.Fatalf("the first round opened %d connections, want %d: the stand-in holds each read until all have arrived", first, atOnce)
	}
	if second := round("second"); second != 0 {
		t.Fatalf("the second round opened %d new connections, want none: the first round's %d, idle again, carry it", second, atOnce)
	}
}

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

// A burst can leave the client a connection that has carried no request: its call went out on another
// that came free while it was dialled. The listener closes such a connection at its header limit, and a
// POST sent at that moment is lost, so the client must have closed it before.
func TestTheListenerClientClosesAnUnusedConnectionBeforeTheListenerDoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const headerLimit = 10 * time.Second
		listener := pipeListener{conns: make(chan net.Conn), ended: make(chan struct{})}
		var mu sync.Mutex
		opened, closed := []net.Conn{}, map[net.Conn]time.Time{}
		answer := make(chan struct{})
		server := &http.Server{ReadHeaderTimeout: headerLimit, IdleTimeout: time.Hour,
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

		client := New("http://listener.example")
		defer client.httpClient.CloseIdleConnections()
		dialled := make(chan struct{})
		var dials atomic.Int32
		client.httpClient.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
			if dials.Add(1) == 2 {
				<-dialled
			}
			near, far := net.Pipe()
			listener.conns <- far
			return near, nil
		}
		answered := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := client.Sessions(t.Context())
				answered <- err
			}()
			synctest.Wait()
		}
		close(answer)
		for range 2 {
			if err := <-answered; err != nil {
				t.Fatalf("a read of the burst = %v, want the stand-in's empty list", err)
			}
		}
		close(dialled)
		synctest.Wait()
		mu.Lock()
		unused, since := opened[len(opened)-1], time.Now()
		if len(opened) != 2 || !closed[unused].IsZero() {
			t.Fatalf("the burst opened %d connections and the last is closed at %s, want 2 and an open one that has carried no request", len(opened), closed[unused])
		}
		mu.Unlock()

		time.Sleep(2 * headerLimit)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if held := closed[unused].Sub(since); closed[unused].IsZero() || held >= headerLimit {
			t.Fatalf("the unused connection was closed after %s, want by the client, before the listener's %s", held, headerLimit)
		}
	})
}
