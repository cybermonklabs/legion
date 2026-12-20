package envoyload

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// reachTestNATS is a listener that greets each connection as a NATS server's client and cluster
// ports do, with an INFO line.
func reachTestNATS(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.WriteString(conn, "INFO {\"server_name\":\"nats-x\"}\r\n")
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return l.Addr().String()
}

// reachTestControl is a NATS pod's supervisor control that answers status.
func reachTestControl(t *testing.T) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(rw).Encode(nodeAnswer{Command: strings.TrimPrefix(r.URL.Path, "/")})
	}))
	t.Cleanup(s.Close)
	return strings.TrimPrefix(s.URL, "http://")
}

// A replica's supervisor reaches each NATS address it is given, and each NATS server through its
// delay proxy, which it starts for that where its program has not started it: a client or cluster
// port is reached when it greets with an INFO line, a control when it answers status, and one that
// does not answer is unreached, with its error.
func TestAReplicaSupervisorReachesEachNATSAddressThroughItsProxyAndDirectly(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	client, cluster, control := reachTestNATS(t), reachTestNATS(t), reachTestControl(t)
	dir := t.TempDir()
	listen := freeLoopbackAddr(t)
	writeTestFiles(t, dir, map[string][]byte{
		"proxy.json": []byte(`{"round_trip_ms":10,"routes":[{"server":"nats-0","listen":"` + listen + `","target":"` + client + `"}]}`),
	})
	s := &NodeSupervisor{Args: []string{"/bin/true"}, ProxyFile: filepath.Join(dir, "proxy.json")}
	t.Cleanup(s.closeProxies)
	targets := []reachTarget{{"nats-0", "client", client}, {"nats-0", "cluster", cluster}, {"nats-0", "control", control}, {"nats-1", "client", freeLoopbackAddr(t)}}
	body, err := json.Marshal(map[string]any{"targets": targets})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.do(ctx, "reach", body)
	if a.Error != "" {
		t.Fatalf("reach answers %+v", a)
	}
	got := map[string]NATSReach{}
	for _, r := range a.Reach {
		got[r.Server+"/"+r.Port] = r
	}
	for _, key := range []string{"nats-0/client_via_proxy", "nats-0/client", "nats-0/cluster", "nats-0/control"} {
		if r, ok := got[key]; !ok || !r.OK || r.Error != "" || r.MS < 0 {
			t.Errorf("%s was reached as %+v, want reached", key, r)
		}
	}
	// The greeting crosses the proxy one way, so its reach takes at least half the round trip.
	if r := got["nats-0/client_via_proxy"]; r.Address != listen || r.MS < 5 {
		t.Errorf("the reach through the proxy is %+v, want %s with at least half the proxy's 10 ms round trip", r, listen)
	}
	if r, ok := got["nats-1/client"]; !ok || r.OK || r.Error == "" {
		t.Errorf("a closed port was reached as %+v, want unreached with its error", r)
	}
}

// A gate-only run reaches each NATS pod's client, cluster and control addresses from the driver,
// and from each replica's supervisor through its delay proxy and directly, and the record holds each
// reach beside the pods, with the run's gate-only mode.
func TestTheGateOnlyRunReachesEachNATSPodFromTheDriverAndEachReplica(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{GateOnly: true, Settings: NativeSettings{Replicas: 1}}},
		opts: WorkloadRuntimeOptions{NATSPods: &NativeNATSPods{Run: "run-1", Bound: NativeNATSWaitBound}}}
	for _, server := range jobServers {
		client, cluster, control := reachTestNATS(t), reachTestNATS(t), reachTestControl(t)
		host, clientPort, _ := net.SplitHostPort(client)
		_, clusterPort, _ := net.SplitHostPort(cluster)
		w.opts.Servers = append(w.opts.Servers, WorkloadServer{Name: server, Host: host, ClientPort: atoiTest(t, clientPort), ClusterPort: atoiTest(t, clusterPort), ControlURL: "http://" + control})
	}
	dir := w.replicaControlDir(fanoutInstanceID(0))
	s := &NodeSupervisor{Args: []string{"/bin/true"}, ProxyFile: filepath.Join(dir, "proxy.json")}
	t.Cleanup(s.closeProxies)
	go func() { _ = s.serveControl(ctx, dir, "", 10*time.Millisecond) }()
	w.reachNATSPods(ctx)
	w.recordMu.Lock()
	got := w.nativeJobsRecord(nil)
	w.recordMu.Unlock()
	if !got.GateOnly {
		t.Error("the record does not say the run was gate-only")
	}
	seen := map[string]bool{}
	for _, r := range got.Reach {
		if !r.OK {
			t.Errorf("%s did not reach %s's %s at %s: %s", r.From, r.Server, r.Port, r.Address, r.Error)
		}
		seen[r.From+" "+r.Server+" "+r.Port] = true
	}
	for _, server := range jobServers {
		for _, want := range []string{"driver " + server + " client", "driver " + server + " cluster", "driver " + server + " control",
			"fanoutproto-0 " + server + " client_via_proxy", "fanoutproto-0 " + server + " client", "fanoutproto-0 " + server + " cluster", "fanoutproto-0 " + server + " control"} {
			if !seen[want] {
				t.Errorf("the record holds no reach %q: %s", want, workloadRaw(got.Reach))
			}
		}
	}
}

func atoiTest(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
