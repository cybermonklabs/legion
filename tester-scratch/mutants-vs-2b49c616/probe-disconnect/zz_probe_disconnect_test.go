package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZProbeDisconnectLeavesReadyzReady(t *testing.T) {
	const machine = "probe-machine"
	server, seed, _ := outboxInboxServer(t, machine, true)
	proxy := testnats.StartProxy(t, server.URL())
	conn := dialOutboxAs(t, proxy.URL(), seed, machine)
	database := storetest.Open(t)
	testwait.Until(t, "the outbox's connection connected", func() (bool, bool) { return true, conn.Connected() })
	code, body := readyzOf(t, database, conn)
	t.Logf("OBSERVE before the cut: /readyz %d %+v, health outbox_nats=%v", code, body, healthOf(t, database, conn)["outbox_nats"])
	proxy.Cut()
	testwait.Until(t, "the outbox's connection lost", func() (bool, bool) { return true, !conn.Client.Connected() })
	code, body = readyzOf(t, database, conn)
	health := healthOf(t, database, conn)
	t.Logf("OBSERVE after the cut: /readyz %d %+v, health outbox_nats=%v outbox_inbox_refused=%v", code, body, health["outbox_nats"], health["outbox_inbox_refused"])
	if code != http.StatusOK {
		t.Errorf("/readyz %d after a disconnect, want 200", code)
	}
	if health["outbox_nats"] != false {
		t.Errorf("health outbox_nats %v after a disconnect, want false", health["outbox_nats"])
	}
}
