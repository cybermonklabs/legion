package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestProofCountsWriteEventsRatherThanOuterRoundTrips(t *testing.T) {
	file := filepath.Join(t.TempDir(), "trace.tsv")
	out, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	type head struct{ host, method, path string }
	var mu sync.Mutex
	var peer []head
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/warm" {
			w.WriteHeader(204)
			return
		}
		mu.Lock()
		peer = append(peer, head{req.Host, req.Method, req.URL.Path})
		attempt := len(peer)
		mu.Unlock()
		if attempt == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "42")
		_, _ = io.WriteString(w, "body")
	}))
	defer server.Close()
	base := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	defer base.CloseIdleConnections()
	// Fully consume the warm response so the real transport reuses that connection. The peer
	// then reads and drops the next request; only Transport's own replay can produce its answer.
	warm, _ := http.NewRequest(http.MethodGet, "http://api.github.com/warm", nil)
	resp, err := base.RoundTrip(warm)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	var witnessed atomic.Int32
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		WroteHeaders: func() { witnessed.Add(1) },
	}), http.MethodGet, "http://api.github.com/rate_limit", nil)
	resp, err = (countingTransport{base: base, out: out}).RoundTrip(req)
	if err != nil || resp.Request != req {
		t.Fatalf("response changed: %v %v", resp, err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "body" {
		t.Fatalf("body=%q error=%v", body, err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	mu.Lock()
	defer mu.Unlock()
	if len(peer) != 2 || len(lines) != len(peer) || witnessed.Load() != int32(len(peer)) {
		t.Fatalf("peer request heads=%d trace rows=%d caller writes=%d; want two of each", len(peer), len(lines), witnessed.Load())
	}
	for i, line := range lines {
		row := strings.Split(line, "\t")
		if len(row) != 13 || row[3] != peer[i].host || row[4] != peer[i].method || row[5] != peer[i].path {
			t.Fatalf("trace row %d disagrees with independently received head: %q vs %+v", i, line, peer[i])
		}
		if i == 0 && (row[6] != "" || row[12] != "transport_error") {
			t.Fatalf("failed wire attempt lost its unknown answer: %q", line)
		}
		if i == 1 && (row[6] != "200" || row[8] != "42" || row[12] != "") {
			t.Fatalf("answer was not assigned to the second wire attempt: %q", line)
		}
	}
}
