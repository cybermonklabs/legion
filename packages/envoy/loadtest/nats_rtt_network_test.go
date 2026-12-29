package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestSharedRunDirectNATSProbeUsesTheSOCKSRoute(t *testing.T) {
	t.Parallel()
	_, target := testnats.Start(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	finished := make(chan error, 1)
	go func() {
		client, err := listener.Accept()
		if err != nil {
			finished <- err
			return
		}
		server, err := acceptSOCKS5(client)
		if err != nil {
			_ = client.Close()
			finished <- err
			return
		}
		go relay(server, client, 5*time.Millisecond, nil, nil)
		relay(client, server, 5*time.Millisecond, nil, nil)
		finished <- nil
	}()
	stats := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"connections": 1, "active_connections": 1, "listen": listener.Addr().String(), "added_rtt_ms": 10})
	}))
	defer stats.Close()
	file := filepath.Join(t.TempDir(), "rtt.json")
	proxy := listener.Addr().String()
	if err := runNATSRTT([]string{"-target", target, "-proxy", proxy, "-stats", stats.URL, "-dispatch-targets", target, "-dispatch-proxy", proxy, "-pod", "dispatch-1", "-phase", "before", "-expected-added-rtt", "10ms", "-production-rtt-ms", "10", "-production-source", "fixture PING/PONG", "-samples", "3", "-out", file}); err != nil {
		t.Fatal(err)
	}
	r, _, err := readStepFile[natsRTTRecord](file, "direct RTT", "an object", false)
	if err != nil || r.Error != "" || !r.RouteChecked || len(r.SamplesMS) != 3 || len(r.DirectSamplesMS) != 3 || r.Connections != 1 || r.ActiveConnections != 1 || r.ShaperListen != proxy || r.AddedRTTMS != 10 || r.ExpectedAddedRTTMS != 10 {
		t.Fatalf("probe = %+v, err %v", r, err)
	}
	for _, latency := range r.SamplesMS {
		if latency < 8 {
			t.Errorf("PING/PONG bypassed the 10 ms shaped route: %g ms", latency)
		}
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SOCKS relay did not close after the NATS probe")
	}
}

func TestSharedRunSOCKSRefusesAnUnsupportedCommand(t *testing.T) {
	t.Parallel()
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	finished := make(chan error, 1)
	go func() {
		defer func() { _ = server.Close() }()
		_, err := acceptSOCKS5(server)
		finished <- err
	}()
	_ = client.SetDeadline(time.Now().Add(time.Second))
	_, _ = client.Write([]byte{5, 1, 0})
	var greeting [2]byte
	if _, err := io.ReadFull(client, greeting[:]); err != nil || greeting != [2]byte{5, 0} {
		t.Fatalf("greeting = %v, %v", greeting, err)
	}
	_, _ = client.Write([]byte{5, 2, 0, 1})
	if err := <-finished; err == nil || !strings.Contains(err.Error(), "CONNECT only") {
		t.Fatalf("unsupported command = %v", err)
	}
}

func TestSharedRunNATSProbeRejectsHTTPReply(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
		_, _ = bufio.NewReader(conn).Peek(1)
	}()
	stats := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]int{"connections": 1})
	}))
	defer stats.Close()
	file := filepath.Join(t.TempDir(), "wrong-path.json")
	if err := runNATSRTT([]string{"-target", "nats://" + listener.Addr().String(), "-stats", stats.URL, "-samples", "1", "-out", file}); err != nil {
		t.Fatal(err)
	}
	r, _, err := readStepFile[natsRTTRecord](file, "direct RTT", "an object", false)
	if err != nil || !strings.Contains(r.Error, "NATS INFO") || len(r.SamplesMS) != 0 || natsRTTMeasure(&r).State != measureUnmeasured {
		t.Fatalf("HTTP response qualified NATS: %+v, %v", r, err)
	}
}
