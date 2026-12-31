package natscensus_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscensus"
)

type monitorPorts struct {
	servers []natscensus.MonitoredServer
	before  map[string]func(request int, out http.ResponseWriter) bool
	routes  map[string]string
}

func monitor(t *testing.T, c *censusCluster) *monitorPorts {
	t.Helper()
	p := &monitorPorts{before: map[string]func(int, http.ResponseWriter) bool{}, routes: map[string]string{}}
	for _, name := range names {
		m, requests := c.member(name), atomic.Int64{}
		port := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
			if act := p.before[name]; act != nil && act(int(requests.Add(1)), out) {
				return
			}
			switch r.URL.Path {
			case "/varz":
				m.srv.HandleVarz(out, r)
			case "/accountz":
				m.srv.HandleAccountz(out, r)
			case "/routez":
				text, given := p.routes[name]
				if !given {
					m.srv.HandleRoutez(out, r)
				} else if _, err := io.WriteString(out, text); err != nil {
					t.Error(err)
				}
			default:
				t.Errorf("a request to %s", r.URL)
			}
		}))
		t.Cleanup(port.Close)
		p.servers = append(p.servers, natscensus.MonitoredServer{Name: name, URL: port.URL})
	}
	return p
}

func (p *monitorPorts) read(t *testing.T) (map[string]natscensus.ServerAccounts, error) {
	t.Helper()
	read, err := natscensus.ReadMonitoredAccounts(testwait.Context(t), p.servers, 0)
	byName := map[string]natscensus.ServerAccounts{}
	for i, server := range read {
		if err == nil {
			require.Equal(t, names[i], server.Name)
		}
		byName[server.Name] = server
	}
	return byName, err
}

// The monitoring port gives each server's accounts and what it says of itself as the system account
// gives them. A server that starts anew or takes another file while it is read says so in After, also
// where another one still has its route to it from before. One that loaded a file and is back on the first
// is read again.
func TestLiveAccountsAreReadFromTheMonitoringPort(t *testing.T) {
	t.Parallel()
	config := func(name, file string) string {
		extra, weight := "", 40
		if file != "first" {
			weight = 60
		}
		if name == "n-2" {
			extra = userAccount(gamma)
		}
		return withMetadata(censusConfig(fmt.Sprintf("\n    mappings = { %q: [ { destination: %q, weight: %d } ] }", "orders", "orders.east", weight), extra), file)
	}
	c := startCensusCluster(t, func(name string) string { return config(name, "first") })
	port := monitor(t, c)
	first := func(name string) natscensus.ServerIdentity { return c.identity(name, "first") }

	read, err := port.read(t)
	require.NoError(t, err)
	signedIn, err := readAccounts(t, c, names, natscensus.Seam{})
	require.NoError(t, err)
	for _, m := range c.members {
		requireAccountsOf(t, m, read[m.name])
		require.Equal(t, first(m.name), read[m.name].Before)
		require.Equal(t, first(m.name), read[m.name].After)
		require.Len(t, read[m.name].Accounts, len(signedIn[m.name].Accounts))
	}

	second := c.member("n-2")
	take := func(file string) { c.reload(t, second, config(second.name, file)) }
	last := len(read[second.name].Accounts) + 3
	for _, row := range []struct {
		name string
		acts map[int]func()
		file string
		same bool
	}{
		{"another file", map[int]func(){3: func() { take("second") }}, "second", false},
		{"another file after the accounts", map[int]func(){last: func() { take("second") }}, "second", false},
		{"a new start", map[int]func(){3: func() { c.restart(t, second, "") }}, "first", false},
		{"another file and back", map[int]func(){3: func() { take("second") }, last: func() { take("first") }}, "first", true},
	} {
		before, start := first(second.name), 0
		port.routes["n-1"] = fmt.Sprintf(`{"routes":[{"remote_name":%q,"remote_id":%q}]}`, second.name, before.ID)
		port.before[second.name] = func(request int, _ http.ResponseWriter) bool {
			if start == 0 {
				start = request
			}
			if act := row.acts[request-start+1]; act != nil {
				act()
			}
			return false
		}
		read, err := port.read(t)
		require.NoError(t, err, row.name)
		require.Equal(t, before, read[second.name].Before, row.name)
		require.Equal(t, c.identity(second.name, row.file), read[second.name].After, row.name)
		require.Equal(t, row.same, before.Equal(read[second.name].After), row.name)
		if row.same {
			requireAccountsOf(t, second, read[second.name])
		}
		require.Equal(t, first("n-1"), read["n-1"].After, row.name)
		take("first")
	}
}

// A server of the cluster that nobody asked for is found by the routes of those that were, also where one of
// them alone has a route to it, as the system account finds it by its answer. An answer that does not list
// the routes is refused.
func TestLiveAccountsOfTheMonitoringPortsRefuseAServerThatNobodyAskedFor(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	port, ids := monitor(t, c), c.ids()
	_, err := port.read(t)
	require.NoError(t, err)

	port.routes["n-2"] = "{}"
	read, err := port.read(t)
	requirePartial(t, err, "n-2")
	require.ErrorContains(t, err, "/routez")
	requireHeard(t, ids, read, names...)

	port.servers = port.servers[:2]
	for _, routes := range []map[string]string{{}, {"n-1": `{"routes":[]}`}} {
		port.routes = routes
		read, err = port.read(t)
		requirePartial(t, err, "n-10")
		require.ErrorContains(t, err, "is no declared server")
		requireHeard(t, ids, read, names[:2]...)
	}
	_, err = readAccounts(t, c, names[:2], natscensus.Seam{})
	requirePartial(t, err, "n-10")
	require.ErrorContains(t, err, "is no declared server")
}

// A second server that runs under the name of a declared one is found by the routes to it, as the system
// account finds it by the second answer. Each declared server still answers at its own address then.
func TestLiveAccountsOfTheMonitoringPortsRefuseASecondServerOfOneName(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	port, ids := monitor(t, c), c.ids()
	_, err := port.read(t)
	require.NoError(t, err)

	declared := c.member("n-2")
	second := &member{name: declared.name, host: testport.LoopbackIP().String(), config: declared.config}
	c.start(t, second)
	c.members = append(c.members, second)
	routed := func(from string) bool {
		routes, err := c.member(from).srv.Routez(nil)
		require.NoError(t, err)
		return slices.ContainsFunc(routes.Routes, func(route *server.RouteInfo) bool { return route.RemoteID == second.srv.ID() })
	}
	testwait.Eventually(t, "a route from n-1 to the second n-2", func() bool { return routed("n-1") })
	read, err := port.read(t)
	requirePartial(t, err, "n-2")
	require.ErrorContains(t, err, "runs under that name")
	requireHeard(t, ids, read, names...)
	_, err = readAccounts(t, c, names, natscensus.Seam{})
	requirePartial(t, err, "n-2")
	require.ErrorContains(t, err, "answered twice")

	second.stop()
	testwait.Eventually(t, "the routes to the second n-2 to end", func() bool { return !routed("n-1") && !routed("n-10") })
	_, err = port.read(t)
	require.NoError(t, err)
}

// A read from the monitoring port returns no accounts where a server has no address, does not answer,
// answers with an error, or where another server answers in its place. It names the server and gives what
// each one said of itself before. The end of the caller's time is no silence of a server.
func TestLiveAccountsOfAMonitoringPortThatFailsAreRefused(t *testing.T) {
	t.Parallel()
	c := startCensusCluster(t, nil)
	port, ids := monitor(t, c), c.ids()
	failing := func(at int, how func(out http.ResponseWriter)) map[string]func(int, http.ResponseWriter) bool {
		return map[string]func(int, http.ResponseWriter) bool{"n-2": func(request int, out http.ResponseWriter) bool {
			if request%100 < at {
				return false
			}
			how(out)
			return true
		}}
	}
	cut := func(out http.ResponseWriter) {
		conn, _, err := out.(http.Hijacker).Hijack()
		if err == nil {
			err = conn.Close()
		}
		if err != nil {
			t.Error(err)
		}
	}

	port.before = failing(1, cut)
	read, err := port.read(t)
	requireSilent(t, err, "n-2")
	requireHeard(t, ids, read, "n-1", "n-10")

	port = monitor(t, c)
	port.before = failing(3, cut)
	read, err = port.read(t)
	requireSilent(t, err, "n-2")
	require.NotContains(t, err.Error(), "127.0.0.1")
	requireHeard(t, ids, read, names...)

	port = monitor(t, c)
	port.before = failing(3, func(out http.ResponseWriter) { http.Error(out, "example-reason", http.StatusBadRequest) })
	read, err = port.read(t)
	requirePartial(t, err, "n-2")
	require.ErrorContains(t, err, strconv.Quote("$G"))
	require.NotContains(t, err.Error(), "example-reason")
	requireHeard(t, ids, read, names...)

	port = monitor(t, c)
	port.servers[1].URL = ""
	read, err = port.read(t)
	requireSilent(t, err, "n-2")
	requireHeard(t, ids, read, "n-1", "n-10")

	port = monitor(t, c)
	nobody := net.JoinHostPort(testport.LoopbackIP().String(), "1")
	port.servers[1].URL = "http://" + nobody
	read, err = port.read(t)
	requireSilent(t, err, "n-2")
	require.NotContains(t, err.Error(), nobody)
	requireHeard(t, ids, read, "n-1", "n-10")

	port = monitor(t, c)
	port.servers[1].URL = port.servers[0].URL
	read, err = port.read(t)
	requirePartial(t, err, "n-1", "n-2")
	requireHeard(t, ids, read, "n-1", "n-10")

	port = monitor(t, c)
	ended, end := context.WithCancel(testwait.Context(t))
	port.before = failing(3, func(out http.ResponseWriter) { end(); cut(out) })
	heard, err := natscensus.ReadMonitoredAccounts(ended, port.servers, 0)
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, natscensus.ErrServerSilent)
	require.NotEmpty(t, heard)

	port = monitor(t, c)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	port.before = failing(1, func(http.ResponseWriter) { <-hold })
	_, err = natscensus.ReadMonitoredAccounts(testwait.Context(t), port.servers[1:2], time.Millisecond)
	requireSilent(t, err, "n-2")

	_, err = natscensus.ReadMonitoredAccounts(t.Context(), nil, 0)
	require.ErrorIs(t, err, natscensus.ErrNoServer)
	_, err = natscensus.ReadMonitoredAccounts(t.Context(), port.servers, -time.Second)
	require.ErrorContains(t, err, "a wait of -1s")
}
