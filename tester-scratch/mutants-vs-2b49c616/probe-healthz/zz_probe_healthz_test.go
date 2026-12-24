package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func zzHealthz(t *testing.T, conn *outboxConnection) (int, map[string]any) {
	t.Helper()
	database := storetest.Open(t)
	response := httptest.NewRecorder()
	dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{outbox: conn}, nil, nil, "", nil, nil, issuers{}, nil).
		ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var body map[string]any
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	return response.Code, body
}

func TestZZProbeHealthzStatusOnRefusalAndDisconnect(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		server, seed, _ := outboxInboxServer(t, "probe-refused", false)
		conn := dialOutboxAs(t, server.URL(), seed, "probe-refused")
		testwait.Until(t, "the server's refusal", func() (bool, bool) { return true, conn.refusal() != nil })
		code, body := zzHealthz(t, conn)
		t.Logf("OBSERVE refused: /healthz %d outbox_nats=%v outbox_inbox_refused=%v ok=%v", code, body["outbox_nats"], body["outbox_inbox_refused"], body["ok"])
	})
	t.Run("disconnect", func(t *testing.T) {
		server, seed, _ := outboxInboxServer(t, "probe-cut", true)
		proxy := testnats.StartProxy(t, server.URL())
		conn := dialOutboxAs(t, proxy.URL(), seed, "probe-cut")
		testwait.Until(t, "connected", func() (bool, bool) { return true, conn.Connected() })
		proxy.Cut()
		testwait.Until(t, "lost", func() (bool, bool) { return true, !conn.Client.Connected() })
		code, body := zzHealthz(t, conn)
		t.Logf("OBSERVE disconnect: /healthz %d outbox_nats=%v outbox_inbox_refused=%v ok=%v", code, body["outbox_nats"], body["outbox_inbox_refused"], body["ok"])
		if code != http.StatusOK {
			t.Errorf("/healthz %d after a disconnect, want 200", code)
		}
	})
}
