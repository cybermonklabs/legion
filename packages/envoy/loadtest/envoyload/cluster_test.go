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
// above it the route measured, beside production's reading of each link.
// The record keeps each link those routes cross with the median and the most of their readings,
// and the gate fails naming each link whose median is more than 0.15 ms above its reading, and no
// other. A run on the listener dials its peers' cluster ports directly.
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
		proxiesDir := filepath.Join(workDir, "control", routeProxiesContainer)
		file := filepath.Join(proxiesDir, routeProxyFile(server.Name))
		writeTestFiles(t, proxiesDir, map[string][]byte{routeProxyFile(server.Name): workloadRaw(proxies)})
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
	record := w.nativeJobsRecord(nil, nil)
	w.recordMu.Unlock()
	read, readings := map[string]bool{}, map[[2]string][]float64{}
	var excess []float64
	for _, route := range record.Routes {
		link, _ := reading.link(route.From, route.To)
		crosses := (route.From == route.Server && route.To == route.Remote) || (route.From == route.Remote && route.To == route.Server)
		if !crosses || route.SetMS != link.RoundTripMS || route.RTTMS < route.SetMS ||
			math.Abs(route.OverMS-(route.RTTMS-route.SetMS)) > 1e-9 || route.ReadAt.IsZero() {
			t.Errorf("the record's route %+v does not carry its link's reading and its round trip's excess over it", route)
		}
		readings[[2]string{route.From, route.To}] = append(readings[[2]string{route.From, route.To}], route.RTTMS)
		excess = append(excess, route.OverMS)
		read[route.Server+" "+route.Remote] = true
	}
	over := false
	for _, link := range record.Links {
		ms := slices.Sorted(slices.Values(readings[[2]string{link.From, link.To}]))
		set, _ := reading.link(link.From, link.To)
		if len(ms) == 0 || link.Routes != len(ms) || link.SetMS != set.RoundTripMS || link.MaxMS != ms[len(ms)-1] ||
			link.MedianMS != (ms[(len(ms)-1)/2]+ms[len(ms)/2])/2 || math.Abs(link.OverMS-(link.MedianMS-link.SetMS)) > 1e-9 {
			t.Errorf("the record's link %+v is not the median and most of its routes' readings %v above its reading", link, ms)
		}
		named := routesErr != nil && strings.Contains(routesErr.Error(), fmt.Sprintf("on the link from %s to %s read a median", link.From, link.To))
		if past := link.OverMS > 0.15; past != named {
			t.Errorf("the gate names the link from %s to %s %t (%v), its median more than 0.15 ms above its reading %t", link.From, link.To, named, routesErr, past)
		}
		over = over || link.OverMS > 0.15
	}
	if len(record.Links) != len(readings) || over != (routesErr != nil) {
		t.Errorf("the record holds links %+v of routes on %d links, and the gate answers %v; want each link, and a failure exactly where a link's median is more than 0.15 ms above it", record.Links, len(readings), routesErr)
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
	if record.ProductionRouteRTT != reading {
		t.Errorf("the record's delays on the routes are %s, want production's reading of each link", workloadRaw(record.ProductionRouteRTT))
	}

	listener := &loadWorkload{opts: w.opts}
	if routes, advertise := listener.clusterRoutes(w.opts.Servers[0]); advertise != "" || !slices.Equal(routes, []string{
		"nats://" + w.opts.Servers[1].hostPort(w.opts.Servers[1].ClusterPort), "nats://" + w.opts.Servers[2].hostPort(w.opts.Servers[2].ClusterPort)}) {
		t.Errorf("a listener run's routes are %v advertising %q, want its peers' cluster ports and nothing advertised", routes, advertise)
	}
}

// The gate holds each link's routes to production's reading of it as like to like: production's
// is a day's median of the link's flows, and a route's one PING and PONG through two servers, so
// the median of a link's route readings may be at most 0.15 ms above the reading, and no reading
// below it. The readings of the c4d node's gate-only smoke at 1fa395a9 pass, the most over a link
// 0.091 ms although one route read 0.173 ms over; the old proxy's, on Go's timer, fail every link;
// and a route below its link's reading, which crossed no proxy, fails by itself.
func TestTheRouteGateHoldsEachLinksMedianToProductionsReading(t *testing.T) {
	t.Parallel()
	routes := func(from, to string, set float64, ms ...float64) []NATSRouteRTT {
		var out []NATSRouteRTT
		for _, m := range ms {
			out = append(out, NATSRouteRTT{Server: to, Remote: from, RTT: fmt.Sprintf("%.3fms", m), RTTMS: m, From: from, To: to, SetMS: set, OverMS: m - set})
		}
		return out
	}
	smoke := slices.Concat(
		routes("nats-1", "nats-0", 0.5086087528148034, 0.585, 0.58, 0.612, 0.562, 0.682, 0.597, 0.627, 0.603),
		routes("nats-2", "nats-0", 0.5042668295057803, 0.558, 0.61, 0.568, 0.583, 0.577, 0.579, 0.579, 0.584),
		routes("nats-2", "nats-1", 0.5044346364687609, 0.591, 0.623, 0.577, 0.614, 0.569, 0.592, 0.641, 0.572))
	old := slices.Concat(
		routes("nats-1", "nats-0", 0.509, 2.233, 2.188, 2.241, 2.248, 2.182, 2.277, 2.220, 2.232),
		routes("nats-2", "nats-0", 0.504, 2.199, 2.191, 2.176, 2.187, 2.180, 2.193, 2.214, 2.174),
		routes("nats-2", "nats-1", 0.504, 2.242, 2.184, 2.231, 2.201, 2.196, 2.181, 2.194, 2.210))
	below := slices.Concat(routes("nats-1", "nats-0", 0.509, 0.55, 0.56, 0.40), routes("nats-2", "nats-0", 0.504, 0.55))
	for _, row := range []struct {
		name    string
		routes  []NATSRouteRTT
		refused []string
	}{
		{"the node's smoke", smoke, nil},
		{"the old proxy on Go's timer", old, []string{"on the link from nats-1 to nats-0 read a median", "on the link from nats-2 to nats-0 read a median", "on the link from nats-2 to nats-1 read a median"}},
		{"a route that crossed no proxy", below, []string{"nats-0's route to nats-1 read 0.400ms, below production's 0.509 ms"}},
	} {
		links, err := routeGate(row.routes)
		if (err != nil) != (len(row.refused) > 0) {
			t.Errorf("%s: the gate answers %v over links %+v, want a refusal naming %v", row.name, err, links, row.refused)
			continue
		}
		for _, want := range row.refused {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: the gate's refusal %q names no %q", row.name, err, want)
			}
		}
	}
	links, _ := routeGate(smoke)
	if len(links) != 3 || links[0].From != "nats-1" || links[0].Routes != 8 || math.Abs(links[0].MedianMS-0.600) > 1e-9 || links[0].MaxMS != 0.682 || math.Abs(links[0].OverMS-(0.600-0.5086087528148034)) > 1e-9 {
		t.Errorf("the smoke's links are %+v, want nats-1 to nats-0 first, its 8 routes at a median of 0.600 ms and a most of 0.682 ms", links)
	}
}

// A native run's record is there from the start and keeps what the run read even where its gate
// fails: the route delay with production's reading of it, the pod, and
// whether the run was gate-only, with production's reading as the launcher wrote it, null where it
// wrote none, and the launcher's admission of the pod, with its node's class and machine type,
// null where it wrote none, which fails the record's end, since no machine type shows the run
// measured on C4D. The gate refuses a run with no reading of production, and one whose NATS
// version is not the one production serves, naming both versions.
func TestANativeRecordHoldsItsReadingsWhenTheGateFails(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := newMemoryStore()
	pod := NativePod{Name: "envoy-harness-run-1-abcde-xyz12", UID: "uid-1", Node: "gk3-node-1", Job: "envoy-harness-run-1-abcde"}
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{NATSVersion: "2.15.3", RouteRTT: nativeTestRouteRTT, GateOnly: true,
		Settings: NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000}}},
		opts: WorkloadRuntimeOptions{ClusterFolder: store}, nativePod: pod}
	w.startNativeCluster()
	finish := func(wantFailure string) (map[string]any, NativeJobsRecord) {
		t.Helper()
		var load LoadSections
		failures := w.finishNativeRecord(ctx, &load)
		if wantFailure == "" && len(failures) != 0 || wantFailure != "" && (len(failures) != 1 || !strings.Contains(failures[0].Detail, wantFailure)) {
			t.Fatalf("the record's end fails %v, want one failure naming %q, or none where that is empty", failures, wantFailure)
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
	_, got := finish("no admission")
	if got.Production != nil || got.Admission != nil || got.Pod != pod || !got.GateOnly || got.ProductionRouteRTT == nil ||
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
	admission := AdmissionRecord{SubmittedAt: submitted, BoundS: 1800, ReadAt: submitted.Add(3 * time.Minute), WithinBound: true, End: launchReady, Refusals: []NodeRefusal{},
		Jobs: []JobAdmission{{Name: pod.Job, Role: "driver", CreatedAt: new(submitted), AdmittedAt: new(submitted.Add(time.Second)),
			ReadyAt: new(submitted.Add(2 * time.Minute)), Pod: pod.Name, Node: pod.Node, Zone: "us-west1-b", ComputeClass: "build-timing-c4d", MachineType: "c4d-highmem-96-lssd"}}}
	if _, err := store.InsertOnce(ctx, attemptFolder(pod.Job)+admissionObject, "application/json", workloadRaw(admission)); err != nil {
		t.Fatal(err)
	}
	cluster, got := finish("")
	if p := got.Production; p == nil || len(p.NATS) != 3 || p.NATS[2].Version != "2.15.4" {
		t.Errorf("the record's production reading is %+v, want the launcher's", p)
	}
	if a := got.Admission; a == nil || len(a.Jobs) != 1 || a.Jobs[0].MachineType != "c4d-highmem-96-lssd" || a.Jobs[0].ComputeClass != "build-timing-c4d" || !a.Jobs[0].ReadyAt.Equal(submitted.Add(2*time.Minute)) {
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

// A native run's record is a timing measurement only where the launcher's admission record shows
// the run's Job on a C4D node: the end of a record whose Job's node has another machine type fails,
// naming the node and its machine type, and the record still holds the admission as written.
func TestANativeRecordOfANodeOutsideC4DFailsItsEnd(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pod := NativePod{Name: "envoy-harness-run-1-abcde-xyz12", UID: "uid-1", Node: "gk3-node-1", Job: "envoy-harness-run-1-abcde"}
	for _, row := range []struct{ name, machine, wantFailure string }{
		{"a C4D node", "c4d-highmem-96-lssd", ""},
		{"an N4D node", "n4d-highmem-48", `envoy-harness-run-1-abcde's pod's node "gk3-node-1" has machine type "n4d-highmem-48": a timing run measures only on C4D`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := newMemoryStore()
			submitted := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			admission := AdmissionRecord{SubmittedAt: submitted, BoundS: 1800, ReadAt: submitted.Add(3 * time.Minute), WithinBound: true, Refusals: []NodeRefusal{},
				Jobs: []JobAdmission{{Name: pod.Job, Role: "driver", CreatedAt: new(submitted), AdmittedAt: new(submitted.Add(time.Second)),
					ReadyAt: new(submitted.Add(2 * time.Minute)), Pod: pod.Name, Node: pod.Node, Zone: "us-west1-b", ComputeClass: "build-timing-c4d", MachineType: row.machine}}}
			if _, err := store.InsertOnce(ctx, attemptFolder(pod.Job)+admissionObject, "application/json", workloadRaw(admission)); err != nil {
				t.Fatal(err)
			}
			w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{NATSVersion: "2.15.4", RouteRTT: nativeTestRouteRTT,
				Settings: NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000}}},
				opts: WorkloadRuntimeOptions{ClusterFolder: store}, nativePod: pod}
			w.startNativeCluster()
			var load LoadSections
			failures := w.finishNativeRecord(ctx, &load)
			if row.wantFailure == "" && len(failures) != 0 {
				t.Errorf("the end of a record of a C4D node fails %v", failures)
			}
			if row.wantFailure != "" && (len(failures) != 1 || !strings.Contains(failures[0].Detail, row.wantFailure)) {
				t.Errorf("the end of a record of an %s node fails %v, want one failure naming %q", row.machine, failures, row.wantFailure)
			}
			var record struct {
				Jobs NativeJobsRecord `json:"native_jobs"`
			}
			if err := json.Unmarshal(load.Cluster, &record); err != nil {
				t.Fatal(err)
			}
			if a := record.Jobs.Admission; a == nil || len(a.Jobs) != 1 || a.Jobs[0].MachineType != row.machine || a.Jobs[0].Node != pod.Node {
				t.Errorf("the record's admission is %s, want the launcher's with node %s of machine type %s", workloadRaw(a), pod.Node, row.machine)
			}
		})
	}
}

// A native run's record holds each reading of the other pods on its node that the launcher wrote
// under its attempt's folder during the run, in the order taken, beside the admission record's
// reading at the launch's end.
func TestANativeRecordHoldsTheLaunchersReadingsOfItsNode(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := newMemoryStore()
	pod := NativePod{Name: "envoy-harness-run-1-abcde-xyz12", UID: "uid-1", Node: "gk3-node-1", Job: "envoy-harness-run-1-abcde"}
	submitted := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	resident := NodePod{Namespace: "kube-system", Name: "fluentbit-gke-x1", CPURequestM: 100, OwnerKind: "DaemonSet"}
	admission := AdmissionRecord{SubmittedAt: submitted, BoundS: 1800, ReadAt: submitted.Add(3 * time.Minute), WithinBound: true, End: launchReady, Refusals: []NodeRefusal{},
		Jobs: []JobAdmission{{Name: pod.Job, Role: "driver", CreatedAt: new(submitted), AdmittedAt: new(submitted.Add(time.Second)), ReadyAt: new(submitted.Add(2 * time.Minute)),
			Pod: pod.Name, Node: pod.Node, Zone: "us-west1-b", ComputeClass: "build-nosandbox-c4d", MachineType: "c4d-highmem-32",
			NodePods: &NodePods{ReadAt: submitted.Add(3 * time.Minute), Node: pod.Node, Pods: []NodePod{resident}}}}}
	readings := []NodePods{
		{ReadAt: submitted.Add(8 * time.Minute), Node: pod.Node, Pods: []NodePod{resident}},
		{ReadAt: submitted.Add(13 * time.Minute), Node: pod.Node, Pods: []NodePod{resident, {Namespace: "ci-builds", Name: "infra-build-q7", CPURequestM: 1500, OwnerKind: "Job", JobName: "infra-build"}}},
	}
	for object, value := range map[string]any{admissionObject: admission, nodePodsFolder + "000002.json": readings[1], nodePodsFolder + "000001.json": readings[0]} {
		object = attemptFolder(pod.Job) + object
		if _, err := store.InsertOnce(ctx, object, "application/json", workloadRaw(value)); err != nil {
			t.Fatal(err)
		}
	}
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{NATSVersion: "2.15.4", RouteRTT: nativeTestRouteRTT,
		Settings: NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000}}},
		opts: WorkloadRuntimeOptions{ClusterFolder: store}, nativePod: pod}
	w.startNativeCluster()
	var load LoadSections
	if failures := w.finishNativeRecord(ctx, &load); len(failures) != 0 {
		t.Fatalf("the record's end fails %v", failures)
	}
	var record struct {
		Jobs NativeJobsRecord `json:"native_jobs"`
	}
	if err := json.Unmarshal(load.Cluster, &record); err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(record.Jobs)))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/native_jobs").Validate(doc); err != nil {
		t.Errorf("the record's native_jobs %s violates the schema: %v", workloadRaw(record.Jobs), err)
	}
	if !reflect.DeepEqual(record.Jobs.NodePods, readings) {
		t.Errorf("the record's readings of the node's pods are %s, want the launcher's %s in order", workloadRaw(record.Jobs.NodePods), workloadRaw(readings))
	}
	if a := record.Jobs.Admission; a == nil || a.Jobs[0].NodePods == nil || !slices.Equal(a.Jobs[0].NodePods.Pods, []NodePod{resident}) {
		t.Errorf("the record's admission is %s, want the launcher's reading at the launch's end", workloadRaw(a))
	}
}

// A run whose launcher refused one attempt and ran the next is recorded from the last attempt
// alone: its driver reads its own attempt's admission record, which holds the refusal of the one
// before, and its own attempt's readings of its node, never the refused attempt's records, so the
// build pod that the refused attempt's node held is no part of the run's record, whose node
// readings a deciding run's judgement accepts.
func TestANativeRecordHoldsTheLaunchersRecordsOfItsOwnAttemptAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := newMemoryStore()
	refusedJob := "envoy-harness-run-1-abcde"
	pod := NativePod{Name: "envoy-harness-run-1-fghij-xyz12", UID: "uid-2", Node: "gk3-node-2", Job: "envoy-harness-run-1-fghij"}
	submitted := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	resident := NodePod{Namespace: "kube-system", Name: "fluentbit-gke-x1", CPURequestM: 100, OwnerKind: "DaemonSet"}
	build := NodePod{Namespace: "ci-builds", Name: "infra-build-q7", CPURequestM: 1500, OwnerKind: "Job", JobName: "infra-build"}
	job := func(name, podName, node string, at time.Duration) JobAdmission {
		return JobAdmission{Name: name, Role: "driver", SubmittedAt: submitted.Add(at), CreatedAt: new(submitted.Add(at)), AdmittedAt: new(submitted.Add(at + time.Second)),
			ReadyAt: new(submitted.Add(at + 2*time.Minute)), Pod: podName, Node: node, Zone: "us-west1-b", ComputeClass: "build-nosandbox-c4d", MachineType: "c4d-highmem-32",
			NodePods: &NodePods{ReadAt: submitted.Add(at + 3*time.Minute), Node: node, Pods: []NodePod{resident}}}
	}
	refusal := NodeRefusal{Job: refusedJob, Node: "gk3-node-1", Reason: refusalCoTenant, MachineFamily: "c4d", MachineType: "c4d-highmem-32", CoTenants: []NodePod{build},
		RefusedAt: submitted.Add(13 * time.Minute), LostS: 780, JobDeleted: true}
	refused := AdmissionRecord{SubmittedAt: submitted, BoundS: 1800, ReadAt: submitted.Add(3 * time.Minute), WithinBound: true, End: launchReady, Refusals: []NodeRefusal{},
		Jobs: []JobAdmission{job(refusedJob, refusedJob+"-xyz11", "gk3-node-1", 0)}}
	last := AdmissionRecord{SubmittedAt: submitted, BoundS: 1800, ReadAt: submitted.Add(16 * time.Minute), WithinBound: true, End: launchReady, Refusals: []NodeRefusal{refusal},
		Jobs: []JobAdmission{job(pod.Job, pod.Name, pod.Node, 13*time.Minute)}}
	own := []NodePods{{ReadAt: submitted.Add(21 * time.Minute), Node: pod.Node, Pods: []NodePod{resident}}, {ReadAt: submitted.Add(26 * time.Minute), Node: pod.Node, Pods: []NodePod{resident}}}
	for object, value := range map[string]any{
		attemptFolder(refusedJob) + admissionObject:                refused,
		attemptFolder(refusedJob) + nodePodsFolder + "000001.json": NodePods{ReadAt: submitted.Add(8 * time.Minute), Node: "gk3-node-1", Pods: []NodePod{resident}},
		attemptFolder(refusedJob) + nodePodsFolder + "000002.json": NodePods{ReadAt: submitted.Add(13 * time.Minute), Node: "gk3-node-1", Pods: []NodePod{resident, build}},
		attemptFolder(pod.Job) + admissionObject:                   last,
		attemptFolder(pod.Job) + nodePodsFolder + "000001.json":    own[0],
		attemptFolder(pod.Job) + nodePodsFolder + "000002.json":    own[1],
	} {
		if _, err := store.InsertOnce(ctx, object, "application/json", workloadRaw(value)); err != nil {
			t.Fatal(err)
		}
	}
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{NATSVersion: "2.15.4", RouteRTT: nativeTestRouteRTT, Deciding: true,
		Settings: NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000}}},
		opts: WorkloadRuntimeOptions{ClusterFolder: store}, nativePod: pod}
	w.startNativeCluster()
	var load LoadSections
	if failures := w.finishNativeRecord(ctx, &load); len(failures) != 0 {
		t.Fatalf("the record's end fails %v", failures)
	}
	var record struct {
		Jobs NativeJobsRecord `json:"native_jobs"`
	}
	if err := json.Unmarshal(load.Cluster, &record); err != nil {
		t.Fatal(err)
	}
	if got := string(workloadRaw(record.Jobs.Admission)); got != string(workloadRaw(last)) {
		t.Errorf("the record's admission is %s, want its own attempt's %s, which holds the refusal before it", got, workloadRaw(last))
	}
	if !reflect.DeepEqual(record.Jobs.NodePods, own) {
		t.Errorf("the record's readings of the node's pods are %s, want its own attempt's %s alone", workloadRaw(record.Jobs.NodePods), workloadRaw(own))
	}
	if err := decidingNodeErr(record.Jobs.Admission, record.Jobs.NodePods); err != nil {
		t.Errorf("the last attempt's record, whose node held no other build pod, is refused: %v", err)
	}
}
