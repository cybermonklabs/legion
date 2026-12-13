//go:build unix

package testnats

import (
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The three cases the repair added to nats_test.go, verbatim, in a file of their own so that the
// existing nats_test.go stays as main has it.

// StartConfig's KeepMonitorHost leaves the monitoring listener on the host the configuration and
// the arguments name, and where they name none, on every address, where nats-server binds it for a
// configuration that names no host (setBaselineOptions). Its port stays the rig's own choice, as
// every server's is. Without the option the rig binds it to the server's own loopback address
// (serverOptions), which is the control. infra/core's monitoring tests read the listener a start
// script's configuration places.
func TestTheMonitorKeepsTheConfiguredHost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		config       string
		options      []StartOption
		everyAddress bool
		host         func(server *Server) string
	}{
		{
			name:    "the host the configuration names",
			config:  "http: \"127.0.0.1:0\"\n",
			options: []StartOption{KeepMonitorHost()},
			host:    func(*Server) string { return "127.0.0.1" },
		},
		{
			name:         "no host in the configuration",
			config:       "server_name: monitor-host\n",
			options:      []StartOption{KeepMonitorHost()},
			everyAddress: true,
		},
		{
			name:   "control: the server's own address without the option",
			config: "http: \"127.0.0.1:0\"\n",
			host:   func(server *Server) string { return server.host },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, _ := StartConfig(t, row.config, nil, true, row.options...)
			monitor, err := url.Parse(server.MonitorURL())
			if err != nil {
				t.Fatalf("parse the monitoring URL %q: %v", server.MonitorURL(), err)
			}
			bound := net.ParseIP(monitor.Hostname())
			if row.everyAddress {
				if bound == nil || !bound.IsUnspecified() {
					t.Fatalf("the monitoring listener is on %s, want every address", monitor.Host)
				}
				return
			}
			if want := row.host(server); !bound.Equal(net.ParseIP(want)) {
				t.Fatalf("the monitoring listener is on %s, want host %s", monitor.Host, want)
			}
		})
	}
}

// StartConfig's AwaitSeed starts a server with an auth callout, which holds a client with no
// credential for its authorization timeout while it waits for a service that answers nothing yet,
// so StartConfig's own probe with no credential could not tell it ready. With the option it returns
// once the server admits the service's own user, which then connects at once.
func TestStartConfigAwaitsTheSeedItNames(t *testing.T) {
	t.Parallel()
	keys := NewCalloutKeys(t)
	_, uri := StartConfig(t, CalloutConfig(keys), []string{"-js"}, false, AwaitSeed(keys.ServiceSeed))
	conn, err := ConnectSeed(t, uri, keys.ServiceSeed)
	if err != nil {
		t.Fatalf("the auth service's user, which the start waited for, is refused: %v", err)
	}
	conn.Close()
}

// refusedSeedDeadline is the deadline TestStartConfigFailsAtOnceWhenItsServerRefusesTheSeed gives
// its recorder: the waits of the start it records end halfway to it (testDeadline), 30 s in, where
// the server's start and its refusal at the callout's timeout (CalloutAuthTimeout) take seconds.
const refusedSeedDeadline = time.Minute

// StartConfig's AwaitSeed fails the test at once, naming the user by its public key, when the
// server refuses the user it waits for: nats-server checks a user against the configuration it
// loaded before it accepted the connection, so every later try would be refused alike. The row
// starts a server with an auth callout and waits for a user its auth_users leaves out, as the hub's
// start in packages/envoy/infra/core once waited for the static user a row had taken out of its
// auth_users: the server sends that user to the callout and, with no service to answer, refuses it
// at its authorization timeout. The recorder's deadline is its own (refusedSeedDeadline), so a
// wait that tried the refusal again would fail the row 30 s in, naming its end, and not at the
// test binary's deadline.
func TestStartConfigFailsAtOnceWhenItsServerRefusesTheSeed(t *testing.T) {
	t.Parallel()
	keys := NewCalloutKeys(t)
	seed, public := User(t)
	began := time.Now()
	refused := deadlineRecorder{fatalRecorder: &fatalRecorder{TB: t}, deadline: began.Add(refusedSeedDeadline)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		StartConfig(refused, CalloutConfig(keys), []string{"-js"}, false, AwaitSeed(seed))
	}()
	receive(t, boundOf(t), "the start that waits for a user its server refuses to end", done)
	took := time.Since(began).Round(time.Millisecond)
	for _, want := range []string{"refused the nkey user " + public, "the server's configuration refuses that user"} {
		if !strings.Contains(refused.message, want) {
			t.Fatalf("a start waiting for a user its server refuses ended after %s with %q, want it to say %q", took, refused.message, want)
		}
	}
	t.Logf("the start failed %s after it began: %s", took, refused.message)
}
