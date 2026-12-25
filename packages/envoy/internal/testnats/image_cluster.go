//go:build natslive

package testnats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"
	natsgo "github.com/nats-io/nats.go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testport"
)

// imageStoreDir is where a member of an image cluster keeps its JetStream store.
const imageStoreDir = "/data"

// imageRoutePort is the port each member of an image cluster takes its peers' routes on, inside
// the cluster's own network, where no other process reaches it.
const imageRoutePort = 6222

// ImageCluster is n containers of one NATS image routed into one JetStream cluster on a Docker
// network of their own (StartImageCluster), as the clustered hub runs its servers: a test of a
// property the hub's own nats-server version decides runs on it, where every other test runs the
// module's nats-server in process (StartCluster).
type ImageCluster struct {
	members []*ImageMember
}

// ImageMember is one member of an ImageCluster: its container, its server_name and the addresses
// Docker publishes its client and monitoring ports at.
type ImageMember struct {
	name string
	ctr  testcontainers.Container

	mu sync.Mutex
	// url and monitor are the member's client URL and its monitoring endpoint's, as its last start
	// published them.
	url, monitor string
	// stopped is set from Stop until Start, and paused from Pause until Unpause.
	stopped, paused bool
}

// StartImageCluster runs n containers of image, each a nats-server whose configuration is its own
// cluster block and then config (an authorization block every member enforces alike, as
// StartClusterConfig takes it), attached to a Docker network of the cluster's own under its
// server_name (n1, n2, …), each routed to every other there. Each keeps its JetStream store in its
// own container, so a Stop and a Start keep it, carries the CPU and memory limits every test
// container does, and is removed with the network when the test ends. It returns once the cluster
// is ready (AwaitReady): a config that declares users names a no_auth_user whose account has
// JetStream, as for StartClusterConfig. Where the test's target loads the image (bazel/images),
// image is the tag the target loads it under, as LoadedHubImage gives HubImage's, since that
// target's Docker cannot pull.
//
// Each member's client and monitoring ports are published as startImage publishes a lone image
// server's: on a loopback address of the member's own where the Docker daemon is this machine,
// and at Docker's default binding otherwise, and a start Docker refuses as in use is tried again on
// a fresh address. Members advertise no client URL of their own, so a client reaches each one only
// at its published address and never at one inside the cluster's network.
func StartImageCluster(t testing.TB, image string, n int, config string) *ImageCluster {
	t.Helper()
	if n < 1 {
		t.Fatalf("an image cluster needs at least 1 server, not %d", n)
	}
	ctx := context.Background()
	local, err := localDaemon(ctx)
	if err != nil {
		t.Fatalf("find where the Docker daemon publishes a container's ports: %v", err)
	}
	nw, err := network.New(ctx)
	// Registered before any member starts, so the network goes after every member's removal.
	testcontainers.CleanupNetwork(t, nw)
	if err != nil {
		t.Fatalf("make the image cluster's network: %v", err)
	}
	routes := make([]string, n)
	for i := range n {
		routes[i] = strconv.Quote(fmt.Sprintf("nats-route://%s:%d", memberName(i), imageRoutePort))
	}
	c := &ImageCluster{members: make([]*ImageMember, n)}
	for i := range n {
		member := &ImageMember{name: memberName(i)}
		member.ctr = startImageMember(t, image, imageMemberConfig(member.name, routes)+config, member.name, nw, local)
		member.publish(t)
		c.members[i] = member
	}
	c.AwaitReady(t)
	return c
}

// imageMemberConfig is the configuration of the image cluster member named name, before the
// configuration StartImageCluster was given: its server_name, its client, monitoring and route
// listeners on every address of its container, JetStream with its store at imageStoreDir, and
// routes to every member, itself among them, which nats-server leaves out.
func imageMemberConfig(name string, routes []string) string {
	return fmt.Sprintf(`server_name: %q
listen: "0.0.0.0:%d"
http: "0.0.0.0:%d"
jetstream { store_dir: %q }
cluster {
  name: "envoy-test"
  listen: "0.0.0.0:%d"
  no_advertise: true
  routes: [ %s ]
}
`, name, imageClientPort.Int(), imageMonitorPort.Int(), imageStoreDir, imageRoutePort, strings.Join(routes, ", "))
}

// startImageMember runs the container of the image cluster member named name: image on config,
// attached to nw under name, its client and monitoring ports published as StartImageCluster says,
// and returns it once nats-server logs that it is ready. A start Docker refuses as in use is tried
// again, up to imageStartTries starts, and a failure names every refusal before it.
func startImageMember(t testing.TB, image, config, name string, nw *testcontainers.DockerNetwork, local bool) testcontainers.Container {
	t.Helper()
	publishOn := testport.LoopbackPorts
	if !local {
		// No address, so the start leaves Docker's default binding, and Docker picks the ports.
		publishOn = func(n int) (string, []int, error) { return "", make([]int, n), nil }
	}
	var refused []string
	for range imageStartTries {
		host, ports, err := publishOn(2)
		if err != nil {
			t.Fatalf("choose loopback ports to publish %s on: %v", name, err)
		}
		ctr, err := testcontainers.Run(context.Background(), image,
			testcontainers.WithExposedPorts(string(imageClientPort), string(imageMonitorPort)),
			testcontainers.WithCmd("-c", imageConfigPath),
			testcontainers.WithFiles(testcontainers.ContainerFile{
				Reader:            strings.NewReader(config),
				ContainerFilePath: imageConfigPath,
				FileMode:          0o644,
			}),
			network.WithNetwork([]string{name}, nw),
			testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
				// One CPU and 512 MiB, as every container the repository's tests start is capped.
				hostConfig.NanoCPUs = 1_000_000_000
				hostConfig.Memory = 512 << 20
				if host == "" {
					return
				}
				hostConfig.PortBindings = nat.PortMap{
					imageClientPort:  {{HostIP: host, HostPort: strconv.Itoa(ports[0])}},
					imageMonitorPort: {{HostIP: host, HostPort: strconv.Itoa(ports[1])}},
				}
			}),
			testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
		)
		if testport.AddressInUse(err) {
			refused = append(refused, fmt.Sprintf("%s: %v", host, errors.Join(err, testcontainers.TerminateContainer(ctr))))
			continue
		}
		testcontainers.CleanupContainer(t, ctr)
		if err != nil {
			t.Fatalf("start image cluster member %s on %s: %v\n%s", name, image, err, strings.Join(refused, "\n"))
		}
		return ctr
	}
	t.Fatalf("start image cluster member %s on %s: Docker refused every one of %d published addresses as in use:\n%s", name, image, imageStartTries, strings.Join(refused, "\n"))
	return nil
}

// publish reads where Docker published m's client and monitoring ports at its last start: on a
// daemon on another machine a start can publish them at other ports than the one before.
func (m *ImageMember) publish(t testing.TB) {
	t.Helper()
	url := "nats://" + publishedAddress(t, m.ctr, imageClientPort)
	monitor := "http://" + publishedAddress(t, m.ctr, imageMonitorPort)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.url, m.monitor = url, monitor
}

// publishedAddress is the host and port Docker published ctr's port at: the binding's own address,
// or the Docker daemon's host where the port took the default binding of every address.
func publishedAddress(t testing.TB, ctr testcontainers.Container, port nat.Port) string {
	t.Helper()
	ctx := context.Background()
	info, err := ctr.Inspect(ctx)
	if err != nil {
		t.Fatalf("inspect the NATS container: %v", err)
	}
	if info.NetworkSettings == nil || len(info.NetworkSettings.Ports[port]) == 0 {
		t.Fatalf("the NATS container publishes no %s", port)
	}
	binding := info.NetworkSettings.Ports[port][0]
	host := binding.HostIP
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		if host, err = ctr.Host(ctx); err != nil {
			t.Fatalf("read the Docker daemon's host: %v", err)
		}
	}
	return net.JoinHostPort(host, binding.HostPort)
}

// Member is member i of c.
func (c *ImageCluster) Member(i int) *ImageMember { return c.members[i] }

// Name is member i's server_name, the name JetStream reports it by in a stream's or a consumer's
// cluster information.
func (c *ImageCluster) Name(i int) string { return c.members[i].name }

// URLs are the members' client URLs, member i's at i, as each member's last start published them.
func (c *ImageCluster) URLs() []string {
	urls := make([]string, len(c.members))
	for i, member := range c.members {
		urls[i] = member.URL()
	}
	return urls
}

// URL is every member's client URL in one, comma-separated, as nats.go takes a server list.
func (c *ImageCluster) URL() string { return strings.Join(c.URLs(), ",") }

// Name is m's server_name.
func (m *ImageMember) Name() string { return m.name }

// URL is m's client URL, as its last start published it.
func (m *ImageMember) URL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.url
}

// serving reports whether m runs and is not paused, so it answers a client and its peers.
func (m *ImageMember) serving() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.stopped && !m.paused
}

// monitorURL is m's monitoring endpoint, as its last start published it.
func (m *ImageMember) monitorURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.monitor
}

// Stop stops m's container, as an operator who stops a server does: nats-server takes the stop
// signal and shuts down, and the container keeps its store for the Start that follows.
func (m *ImageMember) Stop(t testing.TB) {
	t.Helper()
	if err := m.ctr.Stop(context.Background(), nil); err != nil {
		t.Fatalf("stop image cluster member %s: %v", m.name, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = true
}

// Start starts m's stopped container again, on the store and the configuration it had, and returns
// once Docker reports it started; a test then waits for the cluster (AwaitReady). Docker publishes
// its ports again at the start: on this machine at the address and ports they had, which another
// process can have taken while it was stopped, and on a daemon on another machine at ports Docker
// picks again (URL).
func (m *ImageMember) Start(t testing.TB) {
	t.Helper()
	if err := m.ctr.Start(context.Background()); err != nil {
		t.Fatalf("start image cluster member %s again: %v", m.name, err)
	}
	m.publish(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = false
}

// Pause freezes every process of m's container (docker pause), as a server whose host stops
// scheduling it: its connections stay open and nothing on them is answered until Unpause. A
// container still paused when the test ends is unpaused before its removal.
func (m *ImageMember) Pause(t testing.TB) {
	t.Helper()
	m.dockerCall(t, "pause", func(ctx context.Context, docker dockerClient, id string) error {
		return docker.ContainerPause(ctx, id)
	})
	m.mu.Lock()
	m.paused = true
	m.mu.Unlock()
	// Registered after the container's removal, so it runs before it.
	t.Cleanup(func() {
		m.mu.Lock()
		paused := m.paused
		m.mu.Unlock()
		if paused {
			m.Unpause(t)
		}
	})
}

// Unpause lets m's paused container run again (docker unpause).
func (m *ImageMember) Unpause(t testing.TB) {
	t.Helper()
	m.dockerCall(t, "unpause", func(ctx context.Context, docker dockerClient, id string) error {
		return docker.ContainerUnpause(ctx, id)
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.paused = false
}

// dockerClient is the part of the Docker client Pause and Unpause call.
type dockerClient interface {
	ContainerPause(ctx context.Context, id string) error
	ContainerUnpause(ctx context.Context, id string) error
}

// dockerCall runs call on m's container through the Docker daemon testcontainers reaches, and fails
// t naming what with the daemon's refusal.
func (m *ImageMember) dockerCall(t testing.TB, what string, call func(context.Context, dockerClient, string) error) {
	t.Helper()
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		t.Fatalf("%s image cluster member %s: %v", what, m.name, err)
	}
	defer provider.Close()
	if err := call(context.Background(), provider.Client(), m.ctr.GetContainerID()); err != nil {
		t.Fatalf("%s image cluster member %s: %v", what, m.name, err)
	}
}

// imageJSZ is the part of a member's /jsz answer AwaitReady reads: the JetStream meta group as the
// member sees it. Every member names the group's leader; only the leader lists its peers.
type imageJSZ struct {
	Meta *struct {
		Leader   string      `json:"leader"`
		Size     int         `json:"cluster_size"`
		Replicas []imagePeer `json:"replicas"`
	} `json:"meta_cluster"`
}

// imagePeer is one peer of the meta group as its leader's /jsz lists it.
type imagePeer struct {
	Name    string `json:"name"`
	Current bool   `json:"current"`
	Offline bool   `json:"offline"`
}

// AwaitReady waits until one serving member (running, not paused) leads the JetStream meta group of
// every member, every serving member names it, and it counts every other serving member as a
// current peer that is not offline, each read from the members' monitoring endpoints (/jsz); then
// until JetStream answers an account info through each serving member's client URL (Connect),
// which also makes each member's JetStream reply wildcard before a test's first request through
// it. Each wait lasts until the end of a wait on a server's own fact (testDeadline): a cluster of
// containers on a loaded machine can take longer than any fixed wait allows. A test calls it after
// it starts or unpauses a member, and after it stops or pauses one, before it asks JetStream for
// anything that needs the meta group.
func (c *ImageCluster) AwaitReady(t testing.TB) {
	t.Helper()
	client := &http.Client{Timeout: readWait}
	until(t, boundOf(t), "the image cluster's meta group to have a leader that counts every serving member current", func() (string, bool) {
		why := c.metaReady(client)
		return why, why == ""
	})
	for _, member := range c.members {
		if member.serving() {
			Connect(t, member.URL()).Close()
		}
	}
}

// metaReady is why the meta group is not ready yet (AwaitReady), or "" once it is.
func (c *ImageCluster) metaReady(client *http.Client) string {
	leader := ""
	var leaderView *imageJSZ
	for _, member := range c.members {
		if !member.serving() {
			continue
		}
		jsz, err := readJSZ(client, member.monitorURL())
		switch {
		case err != nil:
			return fmt.Sprintf("%s: %v", member.name, err)
		case jsz.Meta == nil || jsz.Meta.Leader == "":
			return member.name + " knows no meta leader"
		case leader != "" && jsz.Meta.Leader != leader:
			return fmt.Sprintf("%s names meta leader %s, another member %s", member.name, jsz.Meta.Leader, leader)
		}
		leader = jsz.Meta.Leader
		if member.name == leader {
			leaderView = jsz
		}
	}
	if leaderView == nil {
		return fmt.Sprintf("the meta leader %s is no serving member", leader)
	}
	if leaderView.Meta.Size != len(c.members) {
		return fmt.Sprintf("the meta leader %s counts a cluster of %d, not %d", leader, leaderView.Meta.Size, len(c.members))
	}
	for _, member := range c.members {
		if member.name == leader || !member.serving() {
			continue
		}
		at := slices.IndexFunc(leaderView.Meta.Replicas, func(peer imagePeer) bool { return peer.Name == member.name })
		if at < 0 || !leaderView.Meta.Replicas[at].Current || leaderView.Meta.Replicas[at].Offline {
			return fmt.Sprintf("the meta leader %s does not count %s as a current peer: %+v", leader, member.name, leaderView.Meta.Replicas)
		}
	}
	return ""
}

// readJSZ reads the /jsz answer of the monitoring endpoint at monitor.
func readJSZ(client *http.Client, monitor string) (*imageJSZ, error) {
	response, err := client.Get(monitor + "/jsz")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /jsz answered %s", response.Status)
	}
	var jsz imageJSZ
	if err := json.NewDecoder(response.Body).Decode(&jsz); err != nil {
		return nil, fmt.Errorf("decode the /jsz answer: %w", err)
	}
	return &jsz, nil
}

// MoveStreamLeader makes member i the leader of stream, a stream of more than one copy on the
// cluster, and returns once the stream reports member i as its leader with every copy current, as
// Cluster.MoveStreamLeader does for a cluster in this process: it asks the leader to step down with
// member i preferred, and asks again while another member leads. It connects as Connect does, with
// no credential.
func (c *ImageCluster) MoveStreamLeader(t testing.TB, stream string, i int) {
	t.Helper()
	conn := Connect(t, c.URL())
	defer conn.Close()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	want := c.Name(i)
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": want}})
	if err != nil {
		t.Fatalf("encode the step-down request: %v", err)
	}
	awaitInfo(t, fmt.Sprintf("stream %s to be led by %s with every copy current", stream, want),
		func() (*natsgo.StreamInfo, error) {
			info, err := js.StreamInfo(stream, natsgo.MaxWait(readWait))
			if err != nil || info.Cluster == nil || info.Cluster.Leader == want || info.Cluster.Leader == "" {
				return info, err
			}
			if _, err := conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, request, readWait); err != nil {
				return info, fmt.Errorf("ask %s to step down: %w", info.Cluster.Leader, err)
			}
			return info, nil
		},
		func(info *natsgo.StreamInfo) bool {
			return info.Cluster != nil && info.Cluster.Leader == want && settled(info.Cluster, info.Config.Replicas)
		},
		describeStream)
}
