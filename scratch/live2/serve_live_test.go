package beside

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestServeForTheLiveRun is no test: it runs a real listener on a real NATS server for mail.mjs until
// the file "stop" is there. It is laid over the package for an acceptance run and is in no commit.
func TestServeForTheLiveRun(t *testing.T) {
	dir := os.Getenv("LIVE_DIR")
	if dir == "" {
		t.Skip("LIVE_DIR is not set")
	}
	server := listenerservertest.Start(t)
	proxy := testnats.StartProxy(t, server.NATSURL())
	js, err := testnats.Connect(t, server.NATSURL()).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	orders := make(chan func())
	order := func(f func()) {
		done := make(chan struct{})
		orders <- func() { defer close(done); f() }
		<-done
	}
	pass := func(w http.ResponseWriter, method, path string, body io.Reader) {
		request, _ := http.NewRequest(method, server.URL+path, body)
		request.Header.Set("Content-Type", "application/json")
		response, err := bearer{}.RoundTrip(request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = response.Body.Close() }()
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}
	stop := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /send", func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Target, Text, From string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		body, read := io.Pipe()
		go func() {
			_ = json.NewEncoder(read).Encode(listenerwire.SendRequest{TargetSession: m.Target, MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: "session-2", Message: m.Text, IdempotencyKey: m.Text}})
			_ = read.Close()
		}()
		pass(w, http.MethodPost, "/v1/messages/send", body)
	})
	mux.HandleFunc("POST /publish", func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Topic, Text string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		read, write := io.Pipe()
		go func() {
			_ = json.NewEncoder(write).Encode(listenerwire.PublishRequest{Topic: m.Topic, MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: "session-2", Message: m.Text, IdempotencyKey: m.Text}})
			_ = write.Close()
		}()
		pass(w, http.MethodPost, "/v1/messages/publish", read)
	})
	mux.HandleFunc("GET /registry/{session}", func(w http.ResponseWriter, r *http.Request) {
		pass(w, http.MethodGet, "/v1/registry/"+r.PathValue("session"), nil)
	})
	mux.HandleFunc("GET /consumer/{session}", func(w http.ResponseWriter, r *http.Request) {
		name, _ := bus.SessionConsumerName(r.PathValue("session"))
		info, err := js.ConsumerInfo(bus.Stream, name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"pending": info.NumPending, "unconfirmed": info.NumAckPending, "confirmed": info.AckFloor.Consumer, "delivered": info.Delivered.Consumer})
	})
	// Dispatch's side of the relay: each connection at view.sock is a viewer over NATS of the session named last.
	var viewed atomic.Value
	mux.HandleFunc("POST /viewed/{session}", func(_ http.ResponseWriter, r *http.Request) { viewed.Store(r.PathValue("session")) })
	views, err := net.Listen("unix", filepath.Join(dir, "view.sock"))
	if err != nil {
		t.Fatal(err)
	}
	nc := testnats.Connect(t, server.NATSURL())
	go func() {
		for {
			local, err := views.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = local.Close() }()
				far, err := acprelay.Dial(context.Background(), nc, viewed.Load().(string))
				if err != nil {
					t.Logf("no view: %v", err)
					return
				}
				go func() { _, _ = io.Copy(far, local); _ = far.Close() }()
				_, _ = io.Copy(local, far)
			}()
		}
	}()
	mux.HandleFunc("POST /restart", func(http.ResponseWriter, *http.Request) { order(func() { server.Restart(t) }) })
	mux.HandleFunc("POST /cut", func(http.ResponseWriter, *http.Request) { proxy.Cut() })
	mux.HandleFunc("POST /restore", func(http.ResponseWriter, *http.Request) { proxy.Restore() })
	mux.HandleFunc("POST /stop", func(http.ResponseWriter, *http.Request) { close(stop) })
	at, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = http.Serve(at, mux) }()
	said, _ := json.Marshal(map[string]string{"control": "http://" + at.Addr().String(), "listener": server.URL, "nats": proxy.URL(), "token": listenerservertest.SharedToken})
	if err := os.WriteFile(filepath.Join(dir, "envoy.json.new"), said, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "envoy.json.new"), filepath.Join(dir, "envoy.json")); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case f := <-orders:
			f()
		case <-stop:
			return
		}
	}
}
