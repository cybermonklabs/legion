package envoyload

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/testwait"
)

// clusterTestWorkload is a native run's workload over the three servers of servers, each with its
// control directory under workDir, a port it advertises and a route proxy for each peer on ports of
// its own, whose route round trips are rtt's.
func clusterTestWorkload(t *testing.T, workDir string, rtt *ProductionRouteRTT) *loadWorkload {
	t.Helper()
	const each = 7
	ports := authFreePorts(t, each*len(jobServers))
	w := &loadWorkload{oc: &ObserverContext{WorkDir: workDir}, native: &nativeWorkload{run: &EffectiveNative{NATSVersion: "2.15.4", RouteRTT: rtt}},
		opts: WorkloadRuntimeOptions{HTTP: &http.Client{Timeout: 10 * time.Second}}}
	for i, name := range jobServers {
		p := ports[each*i:]
		server := WorkloadServer{Name: name, ClientPort: p[0], MonitorPort: p[1], ProfPort: p[2], ClusterPort: p[3], AdvertisePort: p[4],
			RouteProxyPorts: map[string]int{}, ControlDir: filepath.Join(workDir, "control", name)}
		for k, peer := range slices.DeleteFunc(slices.Clone(jobServers), func(s string) bool { return s == name }) {
			server.RouteProxyPorts[peer] = p[5+k]
		}
		w.opts.Servers = append(w.opts.Servers, server)
	}
	return w
}

// On a native run each server's route to a peer dials the delay proxy of that ordered link, which
// relays to the peer's cluster port with production's round trip of the link, and each server
// advertises a port where nothing listens, so no route a server learns from gossip skips a proxy.
// Three servers so configured form their cluster with every route at least its link's round trip,
// as nats-server measures it, and the record keeps each server's routes as its /routez read them,
// each with the link it crosses, from the server that dialed it, that link's reading and how far
// above it the route measured, beside production's reading of each link and the delay to fan-out.
// The gate fails naming each route more than 0.15 ms above its link's reading, and no other. A run
// on the listener dials its peers' cluster ports directly.
func TestTheNativeClusterRoutesCrossEachLinksRouteDelay(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	reading := &ProductionRouteRTT{Metric: productionRouteRTTMetric, Window: productionRouteRTTWindow, Servers: map[string]string{}}
	for i, from := range jobServers {
		for j, to := range jobServers {
			if i != j {
				reading.Links = append(reading.Links, ProductionRouteLink{From: from, To: to, RoundTripMS: float64(30 + 10*i + 2*j)})
			}
		}
	}
	linkRTT := func(from, to string) time.Duration {
		link, _ := reading.link(from, to)
		return time.Duration(link.RoundTripMS * float64(time.Millisecond))
	}
	workDir := t.TempDir()
	w := clusterTestWorkload(t, workDir, reading)
	servers := make([]*natsserver.Server, 0, len(w.opts.Servers))
	for _, server := range w.opts.Servers {
		routes, advertise := w.clusterRoutes(server)
		var peers []string
		var want []replicaProxyRoute
		for _, peer := range w.opts.Servers {
			if peer.Name != server.Name {
				peers = append(peers, "nats://"+peer.routeProxyAddress(server.Name))
				want = append(want, replicaProxyRoute{Server: server.Name, From: peer.Name, Listen: server.routeProxyAddress(peer.Name),
					Target: server.hostPort(server.ClusterPort), RoundTripMS: float64(linkRTT(peer.Name, server.Name)) / float64(time.Millisecond)})
			}
		}
		if !slices.Equal(routes, peers) || advertise != server.hostPort(server.AdvertisePort) {
			t.Fatalf("%s's routes are %v advertising %s, want its links' proxies %v and its unserved port %d", server.Name, routes, advertise, peers, server.AdvertisePort)
		}
		proxies := w.routeProxyConfig(server)
		if !proxies.Cluster || proxies.Record || !slices.Equal(proxies.Routes, want) {
			t.Fatalf("%s's route proxies are %+v, want one for each peer's link to its own cluster port at that link's round trip %+v", server.Name, proxies, want)
		}
		file := filepath.Join(server.ControlDir, routeProxyFile)
		writeTestFiles(t, server.ControlDir, map[string][]byte{routeProxyFile: workloadRaw(proxies)})
		started, err := startReplicaProxies(file)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			for _, p := range started {
				_ = p.proxy.Close()
			}
		})
		config, err := RenderServerConfig(natsConfTemplate, ServerConfigOptions{ServerName: server.Name, ClusterName: "envoy-load",
			ClientPort: server.ClientPort, MonitorPort: server.MonitorPort, ProfPort: server.ProfPort, ClusterPort: server.ClusterPort,
			StoreDir: filepath.Join(workDir, "nats", server.Name), Routes: routes, ClusterAdvertise: advertise})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(workDir, server.Name+".conf")
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		srv, _ := authStartServer(t, path)
		servers = append(servers, srv)
	}
	testwait.Eventually(t, "each server to route to both peers with a measured round trip", func() bool {
		for _, srv := range servers {
			routez, err := srv.Routez(&natsserver.RoutezOptions{})
			if err != nil {
				return false
			}
			remotes := map[string]bool{}
			for _, route := range routez.Routes {
				measured, err := time.ParseDuration(route.RTT)
				if err != nil || measured <= 0 {
					return false
				}
				remotes[route.RemoteName] = true
			}
			if len(remotes) != len(servers)-1 {
				return false
			}
		}
		return true
	})
	// A pair's route survives as either server's connection, so it carries one of its two links.
	least := func(a, b string) time.Duration { return min(linkRTT(a, b), linkRTT(b, a)) }
	for i, srv := range servers {
		routez, err := srv.Routez(&natsserver.RoutezOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, route := range routez.Routes {
			if measured, _ := time.ParseDuration(route.RTT); measured < least(jobServers[i], route.RemoteName) {
				t.Errorf("%s's route to %s (%s:%d) has a round trip of %s, below its link's %s", jobServers[i], route.RemoteName, route.IP, route.Port, route.RTT, least(jobServers[i], route.RemoteName))
			}
		}
	}
	routesErr := w.readRoutes(ctx)
	w.recordMu.Lock()
	record := w.nativeJobsRecord(nil)
	w.recordMu.Unlock()
	read, over := map[string]bool{}, false
	var excess []float64
	for _, route := range record.Routes {
		link, _ := reading.link(route.From, route.To)
		crosses := (route.From == route.Server && route.To == route.Remote) || (route.From == route.Remote && route.To == route.Server)
		if !crosses || route.SetMS != link.RoundTripMS || route.RTTMS < route.SetMS ||
			math.Abs(route.OverMS-(route.RTTMS-route.SetMS)) > 1e-9 || route.ReadAt.IsZero() {
			t.Errorf("the record's route %+v does not carry its link's reading and its round trip's excess over it", route)
		}
		named := routesErr != nil && strings.Contains(routesErr.Error(), fmt.Sprintf("%s's route to %s read %s,", route.Server, route.Remote, route.RTT))
		if past := route.OverMS > 0.15; past != named {
			t.Errorf("the gate names %s's route to %s %t (%v), more than 0.15 ms above its link %t: %+v", route.Server, route.Remote, named, routesErr, past, route)
		}
		over = over || route.OverMS > 0.15
		excess = append(excess, route.OverMS)
		read[route.Server+" "+route.Remote] = true
	}
	if over != (routesErr != nil) {
		t.Errorf("the gate answers %v, want a failure exactly where a route is more than 0.15 ms above its link", routesErr)
	}
	// A link's reading and its reverse's differ by 8 ms or more, so routes given the reverse of the
	// link they cross read 8 ms or more above it; a loaded pod delays some routes' pings by as much,
	// but not most.
	if slices.Sort(excess); len(excess) == 0 || excess[(len(excess)-1)/2] >= 4 {
		t.Errorf("the record's routes read %v ms above their links' readings, want a median under 4 ms of routes each given the link it crosses", excess)
	}
	for _, server := range jobServers {
		for _, peer := range jobServers {
			if peer != server && !read[server+" "+peer] {
				t.Errorf("the record holds no route of %s to %s: %s", server, peer, workloadRaw(record.Routes))
			}
		}
	}
	if record.ProductionRouteRTT != reading || record.FanoutNATSRoundTripMS != 45 {
		t.Errorf("the record's delays are %s on the routes and %v ms to fan-out, want production's reading of each link and the deciding run's 45", workloadRaw(record.ProductionRouteRTT), record.FanoutNATSRoundTripMS)
	}

	listener := &loadWorkload{opts: w.opts}
	if routes, advertise := listener.clusterRoutes(w.opts.Servers[0]); advertise != "" || !slices.Equal(routes, []string{
		"nats://" + w.opts.Servers[1].hostPort(w.opts.Servers[1].ClusterPort), "nats://" + w.opts.Servers[2].hostPort(w.opts.Servers[2].ClusterPort)}) {
		t.Errorf("a listener run's routes are %v advertising %q, want its peers' cluster ports and nothing advertised", routes, advertise)
	}
}

// A native run's record is there from the start and keeps what the run read even where its gate
// fails: the delay to fan-out and the route delay with production's reading of it, the pod, and
// whether the run was gate-only, with production's reading as the launcher wrote it, null where it
// wrote none, and the launcher's admission of the pod, with its node's class and machine type,
// null where it wrote none. The gate refuses a run with no reading of production, and one whose
// NATS version is not the one production serves, naming both versions.
func TestANativeRecordHoldsItsReadingsWhenTheGateFails(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := newMemoryStore()
	pod := NativePod{Name: "envoy-harness-run-1-abcde-xyz12", UID: "uid-1", Node: "gk3-node-1", Job: "envoy-harness-run-1-abcde"}
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{NATSVersion: "2.15.3", RouteRTT: nativeTestRouteRTT, GateOnly: true,
		Settings: NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000}}},
		opts: WorkloadRuntimeOptions{ClusterFolder: store}, nativePod: pod}
	w.startNativeCluster()
	finish := func() (map[string]any, NativeJobsRecord) {
		t.Helper()
		var load LoadSections
		if failures := w.finishNativeRecord(ctx, &load); len(failures) != 0 {
			t.Fatalf("the record's end fails %v", failures)
		}
		var cluster map[string]any
		if err := json.Unmarshal(load.Cluster, &cluster); err != nil || cluster == nil {
			t.Fatalf("the record's cluster is %s (%v), want one", load.Cluster, err)
		}
		var record struct {
			Jobs NativeJobsRecord `json:"native_jobs"`
		}
		if err := json.Unmarshal(load.Cluster, &record); err != nil {
			t.Fatal(err)
		}
		for ref, value := range map[string]any{"#/$defs/native_jobs": record.Jobs, "#/$defs/cluster": cluster} {
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(value)))
			if err != nil {
				t.Fatal(err)
			}
			if err := resultsSchema(t, ref).Validate(doc); err != nil {
				t.Errorf("the record's %s %s violates the schema: %v", ref, workloadRaw(value), err)
			}
		}
		return cluster, record.Jobs
	}

	if err := w.readNativeProduction(ctx); err == nil || !strings.Contains(err.Error(), "production") {
		t.Errorf("a gate with no reading of production answers %v, want a refusal naming it", err)
	}
	_, got := finish()
	if got.Production != nil || got.Admission != nil || got.Pod != pod || !got.GateOnly || got.FanoutNATSRoundTripMS != 45 || got.ProductionRouteRTT == nil ||
		len(got.ProductionRouteRTT.Links) != 6 || got.ProductionRouteRTT.Servers["nats-2"] != "envoy-nats-2" || got.ProductionRouteRTT.Query != nativeTestRouteRTT.Query {
		t.Errorf("the record of a run with no reading of production is %s", workloadRaw(got))
	}

	production := ProductionSpread{Namespace: "envoy", ReadAt: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC),
		NATS: []ProductionPod{{Pod: "envoy-nats-0", Node: "node-c", Zone: "us-west1-c", Image: "nats:2.15.4-alpine", Version: "2.15.4"},
			{Pod: "envoy-nats-1", Node: "node-b", Zone: "us-west1-b", Image: "nats:2.15.4-alpine", Version: "2.15.4"},
			{Pod: "envoy-nats-2", Node: "node-a", Zone: "us-west1-a", Image: "nats:2.15.4-alpine", Version: "2.15.4"}},
		Listeners: []ProductionPod{{Pod: "envoy-listener-1", Node: "node-l", Zone: "us-west1-b"}}}
	if _, err := store.InsertOnce(ctx, productionObject, "application/json", workloadRaw(production)); err != nil {
		t.Fatal(err)
	}
	if err := w.readNativeProduction(ctx); err == nil || !strings.Contains(err.Error(), "2.15.4") || !strings.Contains(err.Error(), "2.15.3") {
		t.Errorf("a run of 2.15.3 beside production's 2.15.4 answers %v, want a refusal naming both", err)
	}
	submitted := production.ReadAt.Add(time.Second)
	admission := AdmissionRecord{SubmittedAt: submitted, BoundS: 1800, ReadAt: submitted.Add(3 * time.Minute), WithinBound: true,
		Jobs: []JobAdmission{{Name: pod.Job, Role: "driver", CreatedAt: new(submitted), AdmittedAt: new(submitted.Add(time.Second)),
			ReadyAt: new(submitted.Add(2 * time.Minute)), Pod: pod.Name, Node: pod.Node, Zone: "us-west1-b", ComputeClass: "build-nosandbox-c4d", MachineType: "c4d-highmem-32"}}}
	if _, err := store.InsertOnce(ctx, admissionObject, "application/json", workloadRaw(admission)); err != nil {
		t.Fatal(err)
	}
	cluster, got := finish()
	if p := got.Production; p == nil || len(p.NATS) != 3 || p.NATS[2].Version != "2.15.4" {
		t.Errorf("the record's production reading is %+v, want the launcher's", p)
	}
	if a := got.Admission; a == nil || len(a.Jobs) != 1 || a.Jobs[0].MachineType != "c4d-highmem-32" || a.Jobs[0].ComputeClass != "build-nosandbox-c4d" || !a.Jobs[0].ReadyAt.Equal(submitted.Add(2*time.Minute)) {
		t.Errorf("the record's admission is %s, want the launcher's with the node's class and machine type", workloadRaw(a))
	}
	if _, ok := cluster["servers"]; !ok {
		t.Errorf("the record's cluster %s names no servers, not even none", workloadRaw(cluster))
	}
	if got, want := cluster["native_storage"], (map[string]any{"max_file_store_bytes": float64(5 << 30), "work_size_limit": "31Gi", "nats_ephemeral_storage": "9Gi"}); !reflect.DeepEqual(got, want) {
		t.Errorf("the record's storage is %v, want %v", got, want)
	}

	w.native.run.NATSVersion = "2.15.4"
	if err := w.readNativeProduction(ctx); err != nil {
		t.Errorf("a run of production's version is refused: %v", err)
	}
}
