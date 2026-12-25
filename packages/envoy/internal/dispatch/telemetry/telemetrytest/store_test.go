package telemetrytest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestOnlyAStoreThatStartedItsServersHandsOutTheRemoteNATSOptIn(t *testing.T) {
	_, natsURL := testnats.Start(t)
	clickHouse := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(clickHouse.Close)

	given := Start(t, Options{ClickHouseURL: clickHouse.URL, NATSURL: natsURL, WithoutCI: true})
	if value, set := given.NATSEnv()[bus.AllowRemoteEnvVar]; set {
		t.Errorf("a store given the servers TELEMETRY_CLICKHOUSE_URL and TELEMETRY_NATS_URL name hands its processes %s=%s, want no opt-in: the test started no server there", bus.AllowRemoteEnvVar, value)
	}
	if value, set := streamSettings(given.id).Environment(bus.AllowRemoteEnvVar); set {
		t.Errorf("a store given the servers TELEMETRY_CLICKHOUSE_URL and TELEMETRY_NATS_URL provisions its streams with %s=%s, want no opt-in", bus.AllowRemoteEnvVar, value)
	}

	started := startStore(t, Options{WithoutCI: true}, helper.StartReply{ID: "planted-store", ClickHouseURL: clickHouse.URL, NATSURL: natsURL,
		Servers: []helper.Server{{Name: "clickhouse", URL: clickHouse.URL}}})
	if value := started.NATSEnv()[bus.AllowRemoteEnvVar]; value != "1" {
		t.Errorf("a store that started its own servers hands its processes %s=%q, want 1: its NATS is at an address on a Docker network", bus.AllowRemoteEnvVar, value)
	}
	if value, _ := streamSettings(started.id).Environment(bus.AllowRemoteEnvVar); value != "1" {
		t.Errorf("a store that started its own servers provisions its streams with %s=%q, want 1", bus.AllowRemoteEnvVar, value)
	}
}
