package telemetrytest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsurl"
)

func TestOnlyAStoreThatStartedItsServersHandsOutTheRemoteNATSOptIn(t *testing.T) {
	_, natsURL := testnats.Start(t)
	clickHouse := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(clickHouse.Close)

	given := Start(t, Options{ClickHouseURL: clickHouse.URL, NATSURL: natsURL, WithoutCI: true})
	if value, set := given.NATSEnv()[natsurl.AllowRemoteEnvVar]; set {
		t.Errorf("a store given the servers TELEMETRY_CLICKHOUSE_URL and TELEMETRY_NATS_URL name hands its processes %s=%s, want no opt-in: the test started no server there", natsurl.AllowRemoteEnvVar, value)
	}

	started := startStore(t, Options{WithoutCI: true}, helper.StartReply{ID: "planted-store", ClickHouseURL: clickHouse.URL, NATSURL: natsURL,
		Servers: []helper.Server{{Name: "clickhouse", URL: clickHouse.URL}}})
	if value := started.NATSEnv()[natsurl.AllowRemoteEnvVar]; value != "1" {
		t.Errorf("a store that started its own servers hands its processes %s=%q, want 1: its NATS is at an address on a Docker network", natsurl.AllowRemoteEnvVar, value)
	}
}
