//go:build natslive

// The container-backed half of the rig, built only under the natslive tag. Envoy's tests run a
// nats-server in the test process (nats.go), which needs no container runtime; what is here runs
// a published NATS image instead, which the natslive lane uses to check the rig's helpers against
// the server an operator deploys. Keeping it behind the tag keeps testcontainers out of every
// other build of this package, and the guard in nats_test.go keeps it out of the rest of the
// module.
//
// A server here runs on the Docker daemon's network (NetworkMode host) and binds its client port,
// and its monitoring port where a caller opens it with -m -1, on a loopback address of its own
// (testport.LoopbackIP) and a port the kernel chooses there (-a, -p -1); the start reads both from
// the server's log. A port Docker publishes on a host port of its own choosing is one its allocator
// picks, without asking the kernel whether another program holds it, and ten taken ports in a row
// fail the start, "address already in use"
// (docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md). So the
// test runs in the daemon's network namespace, as with CI's test Docker, the job's own Docker or a
// rootful Docker on this Linux machine, and a start elsewhere fails naming it (reachable); and a
// configuration given here opens no other listener, which on that network would be the machine's
// port. StartImageIsolated runs a server on a bridge network instead, for a test that needs the
// container's own loopback and fixed ports.

package testnats

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testport"
)

// imageConfigPath is where StartImageConfig puts a server's configuration: the path the alpine
// images' default command reads its configuration from.
const imageConfigPath = "/etc/nats/nats-server.conf"

// The lines nats-server logs, in 2.10 and 2.15 alike, once it has bound its client port and its
// monitoring port, each with the address and port it bound; it logs both before it is ready.
var (
	clientListening  = regexp.MustCompile(`Listening for client connections on (\S+:\d+)`)
	monitorListening = regexp.MustCompile(`Starting http monitor on (\S+:\d+)`)
)

// StartImageConfig runs image as a NATS test container whose whole configuration is config, at
// /etc/nats/nats-server.conf, with the arguments -c /etc/nats/nats-server.conf and then serverArgs
// (so -js for JetStream), removed when the test ends (even when its start fails). It returns the
// container with its client URL once the server answers a client with no credential (awaitAuth):
// with anonymous false, by refusing it; with anonymous true, by admitting it, as a configuration
// naming a no_auth_user makes it. Both official image variants take arguments that start with a
// flag as nats-server's own. Its address is startImage's.
func StartImageConfig(t testing.TB, image, config string, serverArgs []string, anonymous bool) (*tcnats.NATSContainer, string) {
	t.Helper()
	ctr, uri := startImage(t, image, config, serverArgs)
	awaitAuth(t, uri, anonymous)
	return ctr, uri
}

// StartImageReady runs the container StartImageConfig runs, on config, and returns it with its
// client URL once nats-server logs that it is ready, with no client's wait: for a configuration
// that admits no probe from outside (an auth callout holds a client with no credential, and a
// task's configuration may name no user the probe could be). nats-server 2.15.1 and 2.15.3 log
// that line once its client listener is open. Such a test starts the container on its final
// configuration rather than stop it and start it again on another: a server started again binds
// a port the kernel chooses anew, which the URL returned here does not name.
// options go after the start's own (startImage): a volume mount, say, for a store a later
// container of the same test reads again.
func StartImageReady(t testing.TB, image, config string, serverArgs []string, options ...testcontainers.ContainerCustomizer) (*tcnats.NATSContainer, string) {
	t.Helper()
	return startImage(t, image, config, serverArgs, options...)
}

// ImageMonitor is the monitoring endpoint, http://<address>:<port>, of the server a container of
// StartImageConfig or StartImageReady runs, whose serverArgs open monitoring with -m -1: the
// address and port the server logged it bound.
func ImageMonitor(t testing.TB, ctr *tcnats.NATSContainer) string {
	t.Helper()
	return "http://" + loggedAddress(t, ctr, monitorListening, "monitoring")
}

// StartImageIsolated runs image on config with serverArgs, as StartImageReady does, on Docker's
// default bridge network rather than the daemon's, publishing none of its ports
// (testbridge.NoPublish), and returns it once nats-server logs that it is ready. Its loopback and
// its ports are its own, as an ECS task's are, so serverArgs may name fixed ports; nothing outside
// the container reaches them, and the test reaches the server through Exec alone.
func StartImageIsolated(t testing.TB, image, config string, serverArgs []string) *tcnats.NATSContainer {
	t.Helper()
	ctr, err := tcnats.Run(context.Background(), image, imageStart(config, serverArgs, "", left(t))...)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start NATS on %s on Docker's default bridge network: %v", image, err)
	}
	return ctr
}

// imageStoreDir is where an image server given a store of its own (ImageStore) keeps JetStream.
const imageStoreDir = "/data"

// ImageStore is a Docker volume of t's own, removed when t ends, as the options that make an image
// server keep its JetStream store there (StartImageReady's options). A test that changes a
// server's configuration over the same store stops the first container and starts a fresh one on
// the same store, on a fresh address, rather than start the stopped one again (StartImageReady says
// why).
func ImageStore(t testing.TB) []testcontainers.ContainerCustomizer {
	t.Helper()
	name := "testnats-store-" + rand.Text()
	// Registered before any container on the volume starts, so it runs after their removal.
	t.Cleanup(func() {
		provider, err := testcontainers.NewDockerProvider()
		if err != nil {
			t.Errorf("remove the store volume %s: %v", name, err)
			return
		}
		defer func() {
			if err := provider.Close(); err != nil {
				t.Errorf("close the Docker provider that removes the store volume %s: %v", name, err)
			}
		}()
		if err := provider.Client().VolumeRemove(context.Background(), name, true); err != nil {
			t.Errorf("remove the store volume %s: %v", name, err)
		}
	})
	return []testcontainers.ContainerCustomizer{
		testcontainers.WithMounts(testcontainers.VolumeMount(name, imageStoreDir)),
		testcontainers.WithCmdArgs("-sd", imageStoreDir),
	}
}

// startImage runs the container StartImageConfig runs, on the daemon's network with its client
// port on a loopback address of its own and a port the kernel chose there, and returns it with its
// client URL, nats://<address>:<port>, once this process reached that port (reachable), before
// any wait for the server to answer a client: each caller waits the way its configuration admits.
// options go after its own: a volume mount, say (testcontainers.WithMounts), never a host config
// modifier, of which a request keeps only the last and this one sets the network.
func startImage(t testing.TB, image, config string, serverArgs []string, options ...testcontainers.ContainerCustomizer) (*tcnats.NATSContainer, string) {
	t.Helper()
	args := append(append([]string(nil), serverArgs...), "-a", testport.LoopbackIP().String(), "-p", "-1")
	ctr, err := tcnats.Run(context.Background(), image, append(imageStart(config, args, "host", left(t)), options...)...)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start NATS on %s: %v", image, err)
	}
	address := loggedAddress(t, ctr, clientListening, "client")
	reachable(t, address)
	return ctr, "nats://" + address
}

// imageStart is the options of each start here: the arguments -c imageConfigPath and then args,
// config at imageConfigPath, the network mode network ("" for Docker's default bridge), one CPU and
// 512 MiB, as every container the repository's tests and proofs start is capped on a shared host
// (a test server holds a few small streams), no port published (testbridge.NoPublish), and a wait
// up to ready for the server's ready line: the time left of the test's wait on a server's own fact
// (left), in place of testcontainers' own 60 s for the strategy and again for the log line, since
// how long Docker takes to start a container on a loaded machine is not what any caller measures.
// That line replaces the NATS module's own wait, a dial of a published client port.
func imageStart(config string, args []string, network container.NetworkMode, ready time.Duration) []testcontainers.ContainerCustomizer {
	return []testcontainers.ContainerCustomizer{
		testcontainers.WithCmd(append([]string{"-c", imageConfigPath}, args...)...),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(config),
			ContainerFilePath: imageConfigPath,
			FileMode:          0o644,
		}),
		testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.NetworkMode = network
			hostConfig.NanoCPUs = 1_000_000_000
			hostConfig.Memory = 512 << 20
		}),
		testbridge.NoPublish(),
		testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
	}
}

// loggedAddress is the address and port, <address>:<port>, that the server ctr runs logged it
// bound, in the last line of its log that line matches; what names the listener in a failure. The
// start returned once the server logged that it was ready, which it logs after its listeners.
func loggedAddress(t testing.TB, ctr testcontainers.Container, line *regexp.Regexp, what string) string {
	t.Helper()
	logs, err := ctr.Logs(context.Background())
	if err != nil {
		t.Fatalf("read the log of NATS container %s for its %s address: %v", ctr.GetContainerID(), what, err)
	}
	defer logs.Close()
	text, err := io.ReadAll(logs)
	if err != nil {
		t.Fatalf("read the log of NATS container %s for its %s address: %v", ctr.GetContainerID(), what, err)
	}
	found := line.FindAllSubmatch(text, -1)
	if len(found) == 0 {
		t.Fatalf("the server of NATS container %s logged no line %q, so its %s address is unknown; its log:\n%s", ctr.GetContainerID(), line, what, text)
	}
	return string(found[len(found)-1][1])
}

// reachable fails t unless this process opens a TCP connection to address, where a server on the
// Docker daemon's network logged it listens for clients: a daemon whose network is not this
// process's (a DOCKER_HOST on another machine, Docker Desktop's machine, a rootless Docker) runs
// it where this process does not reach, and the start names that here rather than in each test.
// The dial waits for the time left of the test's wait on a server's own fact (left), since how
// long a loaded machine takes to answer is not what the start measures.
func reachable(t testing.TB, address string) {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: left(t)}).Dial("tcp", address)
	if err != nil {
		t.Fatalf("%s could not be reached from this process (%v): the NATS container runs on its Docker daemon's network (--network host), so the test must run in that network namespace, as with CI's test Docker, the job's own Docker or a rootful Docker on this Linux machine", address, err)
	}
	_ = conn.Close()
}
