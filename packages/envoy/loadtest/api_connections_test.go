package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// A server that answers nothing for a moment makes the driver open a connection for each request in
// flight. The driver keeps them all, so the next requests open none.
func TestTheDriverKeepsEachConnectionASlowServerMadeItOpen(t *testing.T) {
	t.Parallel()
	const inFlight = 2500
	var opened atomic.Int64
	var arrived sync.WaitGroup
	release := map[string]chan struct{}{"/first": make(chan struct{}), "/second": make(chan struct{})}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		arrived.Done()
		<-release[r.URL.Path]
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	client := newAPI(server.URL, "", driverIdleConns).client
	defer client.CloseIdleConnections()
	for _, round := range []string{"/first", "/second"} {
		arrived.Add(inFlight)
		var sent sync.WaitGroup
		for range inFlight {
			sent.Go(func() {
				resp, err := client.Get(server.URL + round)
				if err != nil {
					t.Errorf("a request in flight: %v", err)
					return
				}
				_ = resp.Body.Close()
			})
		}
		arrived.Wait()
		close(release[round])
		sent.Wait()
	}
	if n := opened.Load(); n != inFlight {
		t.Errorf("two rounds of %d requests in flight opened %d connections, want %d", inFlight, n, inFlight)
	}
}
