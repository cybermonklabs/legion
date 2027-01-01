package natscensus_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
)

// The monitoring ports of a hub show each reader, a direct one too, which one server alone knows.
func TestLiveReadersAreReadFromTheMonitoringPort(t *testing.T) {
	t.Parallel()
	hub, nc := startHub(t)
	createReader(t, nc, server.ConsumerConfig{Name: "tap", DeliverSubject: "audit.in", Direct: true, InactiveThreshold: time.Hour})
	answers, err := natscensus.ReadMonitoredStores(testwait.Context(t), monitorsOf(hub), 0)
	require.NoError(t, err)
	require.Len(t, answers, 3)
	for i, answer := range answers {
		require.Equal(t, hub.Name(i), answer.Server)
	}
	found, err := natscensus.FindStoredReaders(serversOf(hub), answers, unchanged())
	require.ErrorIs(t, err, natscensus.ErrStoredReader)
	reader := onlyReader(t, found)
	require.Contains(t, serversOf(hub), reader.Server)
	reader.Server = ""
	require.Equal(t, natscensus.StoredReader{Account: "$G", Stream: "ORDERS", Name: "tap", DeliverSubject: "audit.in", Store: "AUDIT", Direct: true}, reader)
}

func monitorsOf(hub *testnats.Cluster) []natscensus.MonitoredServer {
	servers := make([]natscensus.MonitoredServer, len(hub.Servers))
	for i, member := range hub.Servers {
		servers[i] = natscensus.MonitoredServer{Name: hub.Name(i), URL: member.MonitorURL()}
	}
	return servers
}

// A server without a leader can lack the hub's newest readers, though it says that its JetStream is on. So its
// answer does not count.
func TestLiveReadersOfAServerWithoutTheNewestListAreRefused(t *testing.T) {
	t.Parallel()
	hub, nc := startHub(t)
	behind := (hub.Member(nc.ConnectedServerName()) + 1) % len(hub.Servers)
	hub.Servers[behind].Stop(t)
	createReader(t, nc, server.ConsumerConfig{Name: "copier", Durable: "copier", DeliverSubject: "audit.in"})
	for i, member := range hub.Servers {
		if i != behind {
			member.Stop(t)
		}
	}
	hub.Servers[behind].Start(t)
	alone := &testnats.Cluster{Servers: hub.Servers[behind : behind+1]}
	monitored(t, alone, "/healthz?js-enabled-only=true")
	require.NotContains(t, string(monitored(t, alone, wholeJSZ)[0].Data), `"copier"`)
	_, err := natscensus.ReadMonitoredStores(testwait.Context(t), monitorsOf(alone), 0)
	requirePartial(t, err, hub.Name(behind))
	require.ErrorContains(t, err, "/healthz")
}

// A server that does not answer, answers with an error or without an end, or is not ready before or after its
// answer gives nothing. The refusal names it and no address, and the other servers' answers stand beside it. The end of the caller's time is no silence of a server.
func TestLiveReadersOfAMonitoringPortThatFailsAreRefused(t *testing.T) {
	t.Parallel()
	ports := func(of map[question]func(out http.ResponseWriter)) []natscensus.MonitoredServer {
		servers := make([]natscensus.MonitoredServer, len(names))
		for i, name := range names {
			var mu sync.Mutex
			asked := map[string]int{}
			port := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked[r.URL.Path]++
				act := of[question{r.URL.Path, asked[r.URL.Path]}]
				mu.Unlock()
				if name == "n-2" && act != nil {
					act(out)
				} else if _, err := io.WriteString(out, name); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(port.Close)
			servers[i] = natscensus.MonitoredServer{Name: name, URL: port.URL}
		}
		return servers
	}
	const most = 64 << 20
	refuse := func(out http.ResponseWriter) { http.Error(out, "example-reason", http.StatusServiceUnavailable) }
	cut := func(http.ResponseWriter) { panic(http.ErrAbortHandler) }
	endless := func(out http.ResponseWriter) {
		_, err := out.Write(make([]byte, most+1))
		if err != nil && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
			t.Error(err)
		}
	}
	stores, askedAgain := question{"/jsz", 1}, question{"/jsz", 2}
	for name, row := range map[string]struct {
		servers []natscensus.MonitoredServer
		refused func(t *testing.T, err error, named ...string)
		says    string
	}{
		"not ready before its answer": {ports(map[question]func(http.ResponseWriter){{"/healthz", 1}: refuse}), requirePartial, "/healthz"},
		"not ready after its answer":  {ports(map[question]func(http.ResponseWriter){{"/healthz", 2}: refuse}), requirePartial, "/healthz"},
		"an error":                    {ports(map[question]func(http.ResponseWriter){stores: refuse}), requirePartial, "/jsz with the status 503"},
		"an answer without an end":    {ports(map[question]func(http.ResponseWriter){stores: endless}), requirePartial, "/jsz with more than"},
		"no answer":                   {ports(map[question]func(http.ResponseWriter){stores: cut, askedAgain: cut}), requireSilent, "did not answer /jsz"},
	} {
		answers, err := natscensus.ReadMonitoredStores(testwait.Context(t), row.servers, 0)
		row.refused(t, err, "n-2")
		require.ErrorContains(t, err, row.says, name)
		require.NotContains(t, err.Error(), "example-reason", name)
		require.NotContains(t, err.Error(), "127.0.0.1", name)
		require.Equal(t, []natscensus.JSZ{{Server: "n-1", Data: []byte("n-1")}, {Server: "n-10", Data: []byte("n-10")}}, answers, name)
	}

	answers, err := natscensus.ReadMonitoredStores(testwait.Context(t), ports(map[question]func(http.ResponseWriter){stores: func(out http.ResponseWriter) {
		if _, err := out.Write(make([]byte, most)); err != nil {
			t.Error(err)
		}
	}})[1:2], 0)
	require.NoError(t, err)
	require.Len(t, answers, 1)
	require.Len(t, answers[0].Data, most)

	servers := ports(nil)
	servers[1].URL = ""
	_, err = natscensus.ReadMonitoredStores(testwait.Context(t), servers, 0)
	requireSilent(t, err, "n-2")

	hold := make(chan struct{})
	held := ports(map[question]func(http.ResponseWriter){{"/healthz", 1}: func(http.ResponseWriter) { <-hold }})
	t.Cleanup(func() { close(hold) })
	_, err = natscensus.ReadMonitoredStores(testwait.Context(t), held[1:2], time.Millisecond)
	requireSilent(t, err, "n-2")

	ended, end := context.WithCancel(testwait.Context(t))
	_, err = natscensus.ReadMonitoredStores(ended, ports(map[question]func(http.ResponseWriter){stores: func(out http.ResponseWriter) { end(); cut(out) }}), 0)
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, natscensus.ErrServerSilent)

	_, err = natscensus.ReadMonitoredStores(t.Context(), nil, 0)
	require.ErrorIs(t, err, natscensus.ErrNoServer)
	_, err = natscensus.ReadMonitoredStores(t.Context(), servers, -time.Second)
	require.ErrorContains(t, err, "a wait of -1s")
}
