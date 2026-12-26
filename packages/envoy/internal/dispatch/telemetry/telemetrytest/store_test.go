package telemetrytest

import (
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestAStartWhoseContainersTheEnvironmentsProxyWouldTakeIsRefused(t *testing.T) {
	store := helper.StartReply{Servers: []helper.Server{{URL: "http://172.18.0.3:8123"}, {URL: "http://172.18.0.4:8123"}}}
	reader := helper.StartReply{Address: "172.18.0.5:4195"}
	service := helper.StartReply{Servers: []helper.Server{{URL: "http://127.0.0.1:8123"}}}
	const proxy = "http://person:not-a-secret@proxy.example:3128"
	for _, c := range []struct {
		name, upper, lower, noProxy string
		reply                       helper.StartReply
		want                        []string
	}{
		{"no proxy", "", "", "", store, nil},
		{"a store", proxy, "", "", store, []string{"HTTP_PROXY ", "172.18.0.3:8123", privateNetworks}},
		{"a store, by the lower-case name", "", proxy, "", store, []string{"http_proxy ", "172.18.0.3:8123"}},
		{"a store whose second server NO_PROXY leaves out", proxy, "", "172.18.0.3", store, []string{"172.18.0.4:8123"}},
		{"a store, as the refusal asks", proxy, "", privateNetworks, store, nil},
		{"a reader", proxy, "", "", reader, []string{"172.18.0.5:4195"}},
		{"a reader, as the refusal asks", proxy, "", privateNetworks, reader, nil},
		{"a loopback server", proxy, "", "", service, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			for name, value := range map[string]string{"HTTP_PROXY": c.upper, "http_proxy": c.lower, "NO_PROXY": c.noProxy, "no_proxy": "", "REQUEST_METHOD": ""} {
				t.Setenv(name, value)
			}
			got := proxyRefusal(c.reply)
			if (got == "") != (c.want == nil) || strings.Contains(got, "not-a-secret") {
				t.Fatalf("refusal %q, want one that names %q and not the proxy's password", got, c.want)
			}
			for _, word := range c.want {
				if !strings.Contains(got, word) {
					t.Errorf("refusal %q does not name %q", got, word)
				}
			}
		})
	}
}
