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
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

func TestTheListenerTransportsTimeoutsAreTheWindowOnTheRealClockAlone(t *testing.T) {
	defaults := http.DefaultTransport.(*http.Transport)
	for _, row := range []struct {
		name          string
		options       []Option
		header, shake time.Duration
	}{
		{name: "no option", header: CallWindow, shake: CallWindow},
		{name: "WithTimeout", options: []Option{WithTimeout(time.Second)}, header: time.Second, shake: time.Second},
		{name: "WithClock(clock.Real()) and WithTimeout", options: []Option{WithClock(clock.Real()), WithTimeout(time.Second)}, header: time.Second, shake: time.Second},
		{name: "WithClock on a fake", options: []Option{WithClock(clocktest.New(time.Time{}))}, header: defaults.ResponseHeaderTimeout, shake: defaults.TLSHandshakeTimeout},
		{name: "WithCallDeadline", options: []Option{WithCallDeadline(clock.DeadlineAt(time.Time{}, false))}, header: defaults.ResponseHeaderTimeout, shake: defaults.TLSHandshakeTimeout},
	} {
		t.Run(row.name, func(t *testing.T) {
			transport, ok := New("http://listener.invalid", row.options...).httpClient.Transport.(*http.Transport)
			if !ok {
				t.Fatal("New built no *http.Transport of its own")
			}
			if transport.MaxIdleConnsPerHost != listenerIdleConnections {
				t.Fatalf("the transport keeps %d idle connections per host, want %d", transport.MaxIdleConnsPerHost, listenerIdleConnections)
			}
			if transport.ResponseHeaderTimeout != row.header || transport.TLSHandshakeTimeout != row.shake {
				t.Fatalf("the transport's ResponseHeaderTimeout = %v and TLSHandshakeTimeout = %v, want %v and %v",
					transport.ResponseHeaderTimeout, transport.TLSHandshakeTimeout, row.header, row.shake)
			}
		})
	}
	given := &http.Client{}
	if client := New("http://listener.invalid", WithHTTPClient(given)); client.httpClient != given {
		t.Fatalf("a client given WithHTTPClient sends through %p, want the client it was given, %p", client.httpClient, given)
	}
}

// A read on the real clock that its window ends names that window (EndedWindow), though the
// transport's own wait for the answer's head, of the window's length, often ends it a moment
// before the window's context marks itself ended. Twenty reads, one after another, to a listener
// that never answers each end at their window.
func TestAReadTheTransportEndsAtItsWindowNamesTheWindow(t *testing.T) {
	const reads, window = 20, 20 * time.Millisecond
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(listener.Close)
	client := New(listener.URL, WithTimeout(window))
	t.Cleanup(client.httpClient.CloseIdleConnections)
	for read := range reads {
		_, err := client.Sessions(context.Background())
		if named, ok := EndedWindow(err); !ok || named != window.String() {
			t.Fatalf("read %d, which its %v window ended, = %v, and EndedWindow reads %q, %v from it; want %q, true", read+1, window, err, named, ok, window)
		}
	}
}
