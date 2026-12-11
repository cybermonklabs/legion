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

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheListenerClientKeepsMoreThanTwoIdleConnections: the client New builds, given no
// WithHTTPClient, makes ten Sessions reads at once, the most mentions one comment resolves at
// once, twice over, and the second round opens no connection: each of the ten the first round
// opened is kept idle (listenerIdleConnections) and taken again. The stand-in listener holds every
// read of a round until all ten have arrived, so the ten are open together and each has a
// connection of its own.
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
	// Registered after the listener's Close, so it runs before it: a read a failed round left
	// held at the stand-in ends, and Close does not wait on it.
	t.Cleanup(func() { close(done) })
	client := New(listener.URL)
	t.Cleanup(client.httpClient.CloseIdleConnections)

	// round makes atOnce reads at once, releases them once all have arrived, waits for every
	// answer, and returns how many connections the round opened.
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
