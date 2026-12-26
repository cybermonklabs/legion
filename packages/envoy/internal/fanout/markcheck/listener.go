//go:build natslive

package markcheck

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// ListenerOptions are how a case starts a listener on the rig (StartListener).
type ListenerOptions struct {
	// NoConsumerGrant starts the listener of Dispatch's entry (fanouttest.RigDispatchListener), as
	// the listener beside envoy-dispatch runs: on Dispatch's grant, which holds no session
	// consumer's call, so it refuses each registration that asks for consumer delivery and repairs
	// nothing of the interests it observes.
	NoConsumerGrant bool
	// Proxy has the listener reach its member through a testnats proxy (Listener.Proxy), so a case
	// can hold what the listener sends there and freeze or cut its connection.
	Proxy bool
}

// listenerAPIToken is the bearer token of the rig listener's /v1.
const listenerAPIToken = "markcheck-listener-token"

// streamGenerationKey is the key of ENVOY_NOTIFICATIONS' metadata under which internal/bus reads the
// generation of the build whose settings the stream holds, and leaves to a newer build a stream
// whose generation is above its own.
const streamGenerationKey = "dispatch.stream-generation"

// Listener is cmd/listener running on the rig as one of its listener entries (StartListener).
type Listener struct {
	*listenertest.Listener
	options listenertest.Options
	// Proxy is the proxy the listener reaches its member through, nil without
	// ListenerOptions.Proxy. A restart dials it again.
	Proxy *testnats.Proxy
}

// StartListener starts cmd/listener, built from source as cmd/listener's own tests build it
// (listenertest.Binary), against member as the rig's listener entry, or Dispatch's with
// o.NoConsumerGrant: it presents the entry's projected token as natscred.ServiceUser, so the rig's
// callout admits it into CLIENTS with Cipher's grant of the entry, and reaches the stores across
// CLIENTS' imports. Before it starts, the listener's copied buckets are made in the account that
// holds them, three copies each, as the operator's `envoy-infra buckets` makes them, and
// ENVOY_NOTIFICATIONS' settings are marked a newer build's (bustest.FrozenGeneration), so the
// listener leaves the stream's shortened ages as the checks' settings give them, where it would
// otherwise reconcile them to its own. It returns once the listener answers /healthz healthy. A
// case runs one listener of each entry at a time: both of an entry would take one lease.
func (r *Rig) StartListener(t *testing.T, member int, o ListenerOptions) *Listener {
	t.Helper()
	entry := fanouttest.RigListener
	if o.NoConsumerGrant {
		entry = fanouttest.RigDispatchListener
	}
	if err := bustest.Provision(r.Ops.Conn("KV_"+bus.InterestBucket), 3); err != nil {
		t.Fatalf("make the listener's buckets: %v", err)
	}
	r.freezeNotificationsSettings(t)
	url := r.Servers[member].URL()
	var proxy *testnats.Proxy
	if o.Proxy {
		proxy = testnats.StartProxy(t, url)
		url = proxy.URL()
	}
	l := &Listener{Proxy: proxy, options: listenertest.Options{
		Binary:        listenertest.Binary(t, listenertest.Build{}),
		NATSURL:       url,
		MachineID:     entry.MachineID,
		Token:         listenerAPIToken,
		Env:           []string{natscred.ServiceTokenFileEnvVar + "=" + r.ListenerTokenFile(t, entry), bus.ReplicasEnvVar + "=3"},
		Unprovisioned: true,
	}}
	l.start(t)
	return l
}

// freezeNotificationsSettings marks ENVOY_NOTIFICATIONS' settings a newer build's than any
// listener's, once.
func (r *Rig) freezeNotificationsSettings(t *testing.T) {
	t.Helper()
	ctx := testnats.Context(t)
	js := r.Ops.JetStream(bus.Stream)
	stream, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read %s's settings: %v", bus.Stream, err)
	}
	cfg := stream.CachedInfo().Config
	if cfg.Metadata[streamGenerationKey] == bustest.FrozenGeneration {
		return
	}
	cfg.Metadata = maps.Clone(cfg.Metadata)
	cfg.Metadata[streamGenerationKey] = bustest.FrozenGeneration
	if _, err := js.UpdateStream(ctx, cfg); err != nil {
		t.Fatalf("mark %s's settings a newer build's: %v", bus.Stream, err)
	}
}

// start starts the listener of l's options and waits until it answers /healthz healthy.
func (l *Listener) start(t *testing.T) {
	t.Helper()
	l.Listener = listenertest.Start(t, l.options)
	answer := "no answer"
	testwait.Until(t, "the listener "+l.options.MachineID+" to answer /healthz healthy", func() (string, bool) {
		select {
		case <-l.Exited:
			t.Fatalf("the listener %s exited during its start with %s, last answering /healthz %s:\n%s", l.options.MachineID, l.Cmd.ProcessState, answer, l.Output.String())
		default:
		}
		response, err := http.Get(l.URL + "/healthz")
		if err != nil {
			answer = err.Error()
			return answer, false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			answer = fmt.Sprintf("%d, which is no health report: %v", response.StatusCode, err)
			return answer, false
		}
		answer = strconv.Itoa(response.StatusCode) + " " + health.Status + " " + health.Error
		return answer, health.Status == "healthy"
	})
}

// MetricsURL is the URL of the listener's /metrics.
func (l *Listener) MetricsURL() string { return l.URL + "/metrics" }

// Restart stops the listener as a deployment's stop does, with SIGTERM, waits for its exit, and
// starts it again with the same settings on a port of its own, returning once it answers /healthz
// healthy; MetricsURL names the new port.
func (l *Listener) Restart(t *testing.T) {
	t.Helper()
	l.Terminate(t)
	l.WaitExit(t, "the listener "+l.options.MachineID+"'s stop before its restart")
	l.start(t)
}
