package natscensus_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscensus"
)

type clientsHub struct {
	t    *testing.T
	srv  *server.Server
	port *httptest.Server
}

func startClientsHub(t *testing.T, kept int) *clientsHub {
	t.Helper()
	opts := &server.Options{
		ServerName: "example-0", Host: testport.LoopbackIP().String(), Port: server.RANDOM_PORT, NoSigs: true, MaxClosedClients: kept,
		JetStream: true, StoreDir: t.TempDir(),
	}
	stores := server.NewAccount(alpha)
	opts.Accounts = []*server.Account{stores}
	opts.Users = []*server.User{{Username: "stores", Password: fixturePassword, Account: stores}, {Username: "plain", Password: fixturePassword}}
	h := &clientsHub{t: t}
	h.srv, _ = testnats.StartOptions(t, opts)
	account, err := h.srv.LookupAccount(alpha)
	require.NoError(t, err)
	require.NoError(t, account.EnableJetStream(nil, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("/varz", h.srv.HandleVarz)
	mux.HandleFunc("/healthz", h.srv.HandleHealthz)
	mux.HandleFunc("/connz", h.srv.HandleConnz)
	mux.HandleFunc("/jsz", h.srv.HandleJsz)
	h.port = httptest.NewServer(mux)
	t.Cleanup(h.port.Close)
	return h
}

func (h *clientsHub) connect(user, name string) *nats.Conn {
	h.t.Helper()
	nc, err := nats.Connect(h.srv.ClientURL(), nats.UserInfo(user, fixturePassword), nats.Name(name), nats.NoReconnect())
	require.NoError(h.t, err)
	h.t.Cleanup(nc.Close)
	return nc
}

func (h *clientsHub) end(nc *nats.Conn) {
	h.t.Helper()
	before := h.ended()
	nc.Close()
	h.awaitEnded(before + 1)
}

func (h *clientsHub) ended() int {
	h.t.Helper()
	answer, err := h.srv.Connz(&server.ConnzOptions{State: server.ConnClosed, Limit: 100})
	require.NoError(h.t, err)
	return answer.Total
}

func (h *clientsHub) awaitEnded(count int) {
	h.t.Helper()
	testwait.Eventually(h.t, "an ended connection in the server's list", func() bool { return h.ended() >= count })
}

func (h *clientsHub) read() natscensus.ServerClients {
	h.t.Helper()
	read, err := natscensus.ReadMonitoredClients(testwait.Context(h.t), []natscensus.MonitoredServer{{Name: "example-0", URL: h.port.URL}}, 0)
	require.NoError(h.t, err)
	require.Len(h.t, read, 1)
	return read[0]
}

// A server lists each open connection and each ended one with its times, the user that it admitted and its
// account, and $G where it names none. A login that it refused is not there, whatever user it named. The
// accounts that hold a stream are listed, and not those that could.
func TestLiveConnectionsAreReadFromTheMonitoringPort(t *testing.T) {
	t.Parallel()
	h := startClientsHub(t, 0)
	began := time.Now()
	require.Empty(t, h.read().Stores)
	stores := h.connect("stores", "example of a store")
	h.connect("plain", "example/of a name")
	h.end(h.connect("plain", "ended"))
	_, err := nats.Connect(h.srv.ClientURL(), nats.UserInfo("plain", "wrong"), nats.Name("refused"), nats.NoReconnect())
	require.Error(t, err)
	h.awaitEnded(2)
	js, err := stores.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "example", Subjects: []string{"example.>"}})
	require.NoError(t, err)

	read := h.read()
	require.NoError(t, read.Err)
	require.Equal(t, h.srv.ID(), read.ID)
	require.Equal(t, []string{alpha}, read.Stores)
	require.WithinRange(t, read.Now, began.Add(-time.Second), time.Now().Add(time.Second))
	require.False(t, read.EndedSince.After(began), "the list is whole since the server's start")
	shown := map[string]natscensus.ServerClient{}
	for _, client := range read.Clients {
		require.NotZero(t, client.ID)
		require.False(t, client.Started.Before(began.Add(-time.Second)))
		shown[client.Name] = client
	}
	require.Len(t, shown, 3)
	require.Equal(t, [2]string{"stores", alpha}, [2]string{shown["example of a store"].User, shown["example of a store"].Account})
	require.Equal(t, [2]string{"plain", "$G"}, [2]string{shown["example/of a name"].User, shown["example/of a name"].Account})
	require.Zero(t, shown["example of a store"].Ended)
	require.False(t, shown["ended"].Ended.Before(shown["ended"].Started))
	require.False(t, shown["ended"].Ended.After(read.Now))
}

// A server keeps the last ended connections alone. Its list is then whole from the end of the first one
// that it still has, and from the moment of the answer where it has none.
func TestLiveConnectionsThatAServerNoLongerListsAreTold(t *testing.T) {
	t.Parallel()
	h := startClientsHub(t, 2)
	for i := range 2 {
		h.end(h.connect("plain", fmt.Sprintf("ended-%d", i)))
	}
	whole := h.read()
	require.NoError(t, whole.Err)
	require.False(t, whole.EndedSince.After(whole.Clients[0].Started))
	h.connect("plain", "third").Close()
	testwait.Eventually(t, "the third ended connection in the place of the first", func() bool {
		return !slices.ContainsFunc(h.read().Clients, func(c natscensus.ServerClient) bool { return c.Name == "ended-0" || c.Ended.IsZero() })
	})
	cut := h.read()
	require.NoError(t, cut.Err)
	require.Len(t, cut.Clients, 2)
	first := cut.Clients[0].Ended
	if cut.Clients[1].Ended.Before(first) {
		first = cut.Clients[1].Ended
	}
	require.Equal(t, first, cut.EndedSince)
}

// A server that cannot be read has the reason, and each other one its connections.
func TestLiveConnectionsOfAServerThatCannotBeReadAreAReason(t *testing.T) {
	t.Parallel()
	h := startClientsHub(t, 0)
	h.connect("plain", "example")
	var answers map[string]string
	broken := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if text, given := answers[r.URL.Path]; given {
			_, _ = io.WriteString(out, text)
			return
		}
		h.port.Config.Handler.ServeHTTP(out, r)
	}))
	t.Cleanup(broken.Close)
	id := h.srv.ID()
	for name, row := range map[string]struct {
		server  natscensus.MonitoredServer
		answers map[string]string
		want    string
	}{
		"no address":                       {natscensus.MonitoredServer{Name: "example-1"}, nil, "has no address"},
		"no answer":                        {natscensus.MonitoredServer{Name: "example-1", URL: "http://127.0.0.1:1"}, nil, "did not answer"},
		"another server at the address":    {natscensus.MonitoredServer{Name: "example-1", URL: broken.URL}, nil, "answered at the address"},
		"a list of another start":          {natscensus.MonitoredServer{Name: "example-0", URL: broken.URL}, map[string]string{"/connz": `{"server_id":"example","now":"2027-01-20T12:00:00Z","connections":[]}`}, "started anew"},
		"no list":                          {natscensus.MonitoredServer{Name: "example-0", URL: broken.URL}, map[string]string{"/connz": `{"server_id":"` + id + `","now":"2027-01-20T12:00:00Z"}`}, "no list"},
		"a list that is cut off":           {natscensus.MonitoredServer{Name: "example-0", URL: broken.URL}, map[string]string{"/connz": `{"server_id":"` + id + `","now":"2027-01-20T12:00:00Z","connections":[{"cid":1},`}, "no list"},
		"an answer that is no list at all": {natscensus.MonitoredServer{Name: "example-0", URL: broken.URL}, map[string]string{"/connz": "example"}, "no list"},
	} {
		answers = row.answers
		read, err := natscensus.ReadMonitoredClients(testwait.Context(t), []natscensus.MonitoredServer{{Name: "example-0", URL: h.port.URL}, row.server}, 0)
		require.NoError(t, err, name)
		require.NoError(t, read[0].Err, name)
		require.Len(t, read[0].Clients, 1, name)
		require.ErrorIs(t, read[1].Err, natscensus.ErrPartial, name)
		require.ErrorContains(t, read[1].Err, row.want, name)
		require.Equal(t, row.server.Name, read[1].Name, name)
		require.Empty(t, read[1].Clients, name)
		require.False(t, strings.Contains(read[1].Err.Error(), "127.0.0.1"), name)
	}
}
