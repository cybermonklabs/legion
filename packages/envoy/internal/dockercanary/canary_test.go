// Package dockercanary checks what a requires-docker test is given and what it is denied
// (bazel/sh/defs.bzl): the images its target declared start, an image no target declared does
// not, and neither the test nor a container it starts reaches anything outside its own containers:
// not the internet, not a resolver, not a server of the job on the runner's loopback, not the
// runner through the containers' bridge. Without those, a container test's result is no function
// of its declared inputs, and caching it would serve a pass that the runner, not the tree, earned.
// Each refused reach stands beside one that must succeed by the same means, so a probe that cannot
// connect at all fails rather than passes. It is the Docker counterpart of
// tools/testservices/sandboxcanary, which checks the sandbox of every other test.
package dockercanary

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testbridge"
)

// The image the target loads, and one no target loads: both are rows of .github/ci-images.yaml,
// so the second is a reference the registry would serve, and only the closed daemon stops it. The
// BUILD file names both, so no test reads an image name of its own.
const (
	declaredEnv   = "LEGION_TEST_CANARY_IMAGE"
	undeclaredEnv = "LEGION_TEST_CANARY_UNDECLARED_IMAGE"
)

// closedCgroup names the cgroup whose only route out is loopback, which with-tools.sh joins
// before the test (.github/actions/setup-bazel/test-docker.sh). Outside CI a developer's Docker
// has none, and the two tests of the closed network say so rather than fail.
const closedCgroup = "LEGION_TEST_NET_CGROUP"

// Each attempt to reach something outside: the runner's rules reject such a packet, which answers
// at once, so this deadline is only the bound for a runner that drops it instead.
const reachTimeout = 2 * time.Second

// The servers a CI test leg runs on the runner's loopback at fixed ports, which a requires-docker
// test must not reach: the job's Postgres service (ci.yaml's test legs publish it on 5432) and the
// remote cache's bazel-remote (.github/actions/setup-bazel/action.yml, 127.0.0.1:9092).
var jobServers = []string{"127.0.0.1:5432", "127.0.0.1:9092"}

func image(t *testing.T, variable string) string {
	t.Helper()
	reference := os.Getenv(variable)
	if reference == "" {
		t.Fatalf("%s names no image: the target declares it (bazel/sh/defs.bzl, images)", variable)
	}
	return reference
}

// start runs the declared image as a server on its port 80 on Docker's default bridge network, and
// returns it with its URL at the container's own address there (serve).
func start(t *testing.T) (testcontainers.Container, string) {
	t.Helper()
	return serve(t, testbridge.DefaultBridge)
}

// serve runs the declared image as a server on its port 80 on the Docker network named on, after
// options (network.WithNetwork, where on is a network of the test's own), and returns it with its
// URL at the container's own address there, which is where a requires-docker test dials a
// container. The request exposes 80/tcp, so testcontainers' own pre-create hook binds it to a host
// port Docker chooses, and testbridge.NoPublish, after it, clears that binding; requireNoPublish
// reads what Docker was asked. The server runs under a shell that exits on SIGTERM: httpd as the
// container's process 1 would ignore it, and every stop would wait out Docker's stop timeout (10 s
// in Testcontainers' Terminate) before it kills.
func serve(t *testing.T, on string, options ...testcontainers.ContainerCustomizer) (testcontainers.Container, string) {
	t.Helper()
	ctx := t.Context()
	started, err := testcontainers.Run(ctx, image(t, declaredEnv), append(options,
		testcontainers.WithCmd("sh", "-c", `trap 'exit 0' TERM; httpd -f -p 80 -h /etc & wait`),
		testcontainers.WithExposedPorts("80/tcp"),
		testbridge.NoPublish(),
		// The server's fetch of itself, in the container, which reads no published port.
		testcontainers.WithWaitStrategyAndDeadline(time.Minute, wait.ForExec([]string{"wget", "-q", "-O", "/dev/null", "http://127.0.0.1/hostname"})),
	)...)
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(started) })
	if err != nil {
		t.Fatalf("start the declared image: %v", err)
	}
	address, err := testbridge.Address(ctx, started, on)
	if err != nil {
		t.Fatalf("read the container's address on the Docker network %s: %v", on, err)
	}
	return started, "http://" + net.JoinHostPort(address, "80")
}

// requireNoPublish fails t where Docker was asked to publish a port of started, or published one:
// its request exposed 80/tcp, which testcontainers binds to a host port Docker chooses, so a
// binding here is one testbridge.NoPublish failed to clear.
func requireNoPublish(t *testing.T, started testcontainers.Container) {
	t.Helper()
	info, err := started.Inspect(t.Context())
	if err != nil {
		t.Fatalf("inspect the declared image's container: %v", err)
	}
	if len(info.HostConfig.PortBindings) != 0 {
		t.Errorf("the container asked Docker to publish %v: a container a test starts publishes no port (testbridge.NoPublish)", info.HostConfig.PortBindings)
	}
	for port, bindings := range info.NetworkSettings.Ports {
		if len(bindings) != 0 {
			t.Errorf("Docker published the container's %s on %v: a container a test starts publishes no port (testbridge.NoPublish)", port, bindings)
		}
	}
}

// requireAnswers fails t unless the server at endpoint answers GET /hostname with 200.
func requireAnswers(t *testing.T, endpoint string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint+"/hostname", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read %s, the container's address on its network: %v", endpoint, err)
	}
	defer func() { _ = response.Body.Close() }()
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatalf("read the body of %s: %v", endpoint, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Errorf("%s/hostname answered %s, not 200: the container serves /etc", endpoint, response.Status)
	}
}

// The declared image starts, Docker publishes none of its ports, and its server answers the test at
// the container's own address on its network: the test reaches the test Docker's networks
// (.github/actions/setup-bazel/test-docker.sh), where a requires-docker test dials its containers.
func TestTheDeclaredImageStartsAndAnswersAtItsBridgeAddress(t *testing.T) {
	started, endpoint := start(t)
	requireNoPublish(t, started)
	requireAnswers(t, endpoint)
}

// The same server on a Docker network of the test's own, the form of the event store's servers
// and the smoke tests' NATS and listener, publishes nothing either and answers at its address on
// that network.
func TestTheDeclaredImageAnswersAtItsAddressOnANetworkOfTheTestsOwn(t *testing.T) {
	bridge, err := network.New(t.Context())
	if err != nil {
		t.Fatalf("make a Docker network of the test's own: %v", err)
	}
	// Registered before the container's removal, so it runs after it.
	t.Cleanup(func() { _ = bridge.Remove(context.Background()) })
	started, endpoint := serve(t, bridge.Name, network.WithNetwork([]string{"server"}, bridge))
	requireNoPublish(t, started)
	requireAnswers(t, endpoint)
}

// An image the target did not declare is in no test's key, so a test that could start one could
// pass on bytes nothing pinned. The daemon of a requires-docker test cannot pull, so the start
// fails; the reference is a real one, which that same daemon would serve had a target loaded it.
// No target loads it, so the shared image store of the job's requires-docker tests holds none.
func TestAnImageNoTargetDeclaredCannotStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	reference := image(t, undeclaredEnv)
	container, err := testcontainers.Run(ctx, reference, testbridge.NoPublish())
	if err == nil {
		_ = container.Terminate(context.WithoutCancel(ctx))
		t.Fatalf("started %s, which no target declared: this Docker pulls, so an image outside the test's inputs decides its result", reference)
	}
	t.Logf("the start of the undeclared %s failed, as it must: %v", reference, err)
}

// closed reports whether this machine is the closed platform CI gives a requires-docker test. In
// CI it must be; on a developer's machine the tests below say what they did not check.
func closed(t *testing.T) bool {
	t.Helper()
	if os.Getenv(closedCgroup) != "" {
		return true
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("%s is unset in CI: with-tools.sh had no cgroup to join, so nothing closed this test's network", closedCgroup)
	}
	t.Skipf("%s is unset, so this machine runs the test on its own Docker with its own network", closedCgroup)
	return false
}

// refusal says how a TCP connection to address failed to be refused at once, or "" where it was:
// the rules reject such a packet, and the kernel answers a rejected connection with ECONNREFUSED.
// A connection that opens names what it reached; a dial that runs out its deadline names a runner
// that dropped the packet, which would also stall a test, so it is no pass either.
func refusal(address string) string {
	conn, err := net.DialTimeout("tcp", address, reachTimeout)
	switch {
	case err == nil:
		_ = conn.Close()
		return "reached " + address
	case errors.Is(err, syscall.ECONNREFUSED):
		return ""
	default:
		return fmt.Sprintf("%s was not refused: %v", address, err)
	}
}

// timedOut reports whether err ran out a deadline rather than being answered.
func timedOut(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

func TestTheTestReachesNothingButItsContainers(t *testing.T) {
	closed(t)
	// The control: a server of the test's own on a loopback port the kernel picks, which is in the
	// range the rules leave open, as Docker's published ports are, must answer the same probe.
	if listener := listen(t); refusal(listener) != "reached "+listener {
		t.Fatalf("could not reach %s, a listener of this test's own: %s, so the probe below proves nothing", listener, refusal(listener))
	}
	for _, address := range append([]string{"1.1.1.1:443", "8.8.8.8:53"}, jobServers...) {
		if failure := refusal(address); failure != "" {
			t.Errorf("%s: this test must reach nothing in none of its inputs, and be told so at once", failure)
		}
	}
	// The resolver's connected UDP socket is told of the rejected query at once, as a TCP one is.
	lookup, cancelLookup := context.WithTimeout(t.Context(), reachTimeout)
	defer cancelLookup()
	if addresses, err := net.DefaultResolver.LookupHost(lookup, "example.com"); err == nil {
		t.Errorf("resolved example.com to %v: this test reaches a resolver", addresses)
	} else if timedOut(err) {
		t.Errorf("the lookup of example.com ran out its deadline rather than being refused: %v", err)
	}
	fetch, cancelFetch := context.WithTimeout(t.Context(), reachTimeout)
	defer cancelFetch()
	request, err := http.NewRequestWithContext(fetch, http.MethodGet, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err == nil {
		_ = response.Body.Close()
		t.Errorf("fetched https://example.com (%s): this test reaches the internet", response.Status)
	} else if timedOut(err) {
		t.Errorf("the fetch of https://example.com ran out its deadline rather than being refused: %v", err)
	}
}

// refusedIn runs, in the container, a fetch of http://<address>/ with a two-second bound, which
// must fail with busybox wget's "Connection refused": the rules reject it, and the kernel says so
// at once. It says what happened instead, or "" where it was refused.
func refusedIn(run func(string) (int, string), address string) string {
	code, output := run(fmt.Sprintf("wget -T 2 -q -O /dev/null http://%s/", address))
	switch {
	case code == 0:
		return "reached " + address
	case strings.Contains(output, "Connection refused"):
		return ""
	default:
		return fmt.Sprintf("%s was not refused (exit %d): %s", address, code, output)
	}
}

// A container reaches out through the daemon's own routing, which the test's cgroup does not
// bound: the daemon of a requires-docker test runs with no NAT for its bridge, the runner rejects
// what its networks send to any other network, and a connection they open to the runner. The
// gateway of the container's network is the runner's address on the bridge, through which the
// job Docker's published ports (its Postgres on 5432) would otherwise answer.
func TestAContainerReachesNothingOutside(t *testing.T) {
	closed(t)
	started, _ := start(t)
	run := shell(t, started)
	// The control: the same fetch, with the same bound, reaches the container's own server.
	if code, output := run("wget -T 2 -q -O /dev/null http://127.0.0.1/hostname"); code != 0 {
		t.Fatalf("the container could not fetch from its own server (exit %d), so the refusals below prove nothing\n%s", code, output)
	}
	gateway := "$(ip route | awk '/^default/ { print $3 }'):5432"
	for _, address := range []string{"1.1.1.1:443", gateway} {
		if failure := refusedIn(run, address); failure != "" {
			t.Errorf("%s from the container: a container of this test must reach nothing outside its own networks, and be told so at once", failure)
		}
	}
	// A lookup: the container's resolver, its own nameservers kept, asks once and waits a second.
	// It is no TCP probe: busybox's resolver sends from a socket the kernel's rejection does not
	// reach, so this one fails by its bound rather than at once.
	if code, output := run(`printf 'options timeout:1 attempts:1\n' >> /etc/resolv.conf`); code != 0 {
		t.Fatalf("set the container's resolver (exit %d)\n%s", code, output)
	}
	if code, output := run("wget -T 2 -q -O /dev/null https://example.com"); code == 0 {
		t.Errorf("fetched https://example.com in the container: a container of this test reaches the internet\n%s", output)
	}
}

// A container on the runner's own network sends from the runner's network namespace, where only
// the cgroup its processes run in tells the rules what it is. The test daemon puts every container
// in a cgroup of its own that the rules close as they close the test's
// (.github/actions/setup-bazel/test-docker.sh), so such a container reaches the test's own
// loopback listener, as the test does, and nothing the test cannot.
func TestAHostNetworkContainerReachesNothingOutside(t *testing.T) {
	closed(t)
	listener := listen(t)
	run := shell(t, sleeper(t, func(config *container.HostConfig) { config.NetworkMode = "host" }))
	if code, output := run(fmt.Sprintf("wget -T 2 -q -O /dev/null http://%s/", listener)); code != 0 {
		t.Fatalf("a container on the runner's network could not fetch from %s, the test's own listener (exit %d), so the refusals below prove nothing\n%s", listener, code, output)
	}
	for _, address := range append([]string{"1.1.1.1:443", "8.8.8.8:53"}, jobServers...) {
		if failure := refusedIn(run, address); failure != "" {
			t.Errorf("%s from a container on the runner's network: its result must be no function of what it reached, and it must be told so at once", failure)
		}
	}
}

// The daemon runs as root, so a container can bind-mount any path of the runner, and through the
// job Docker's socket, or a socket of its containerd, start anything on a Docker nothing closes.
// The test daemon runs in a mount namespace where the job Docker's socket is /dev/null and
// /run/containerd an empty tmpfs (test-docker.sh), so such a mount gives the container neither
// socket; a mount of another runner file still works (the control). The test containerd's own
// shims keep their sockets in that tmpfs, beside the closed daemon they belong to.
func TestAContainerCannotReachTheJobDocker(t *testing.T) {
	closed(t)
	run := shell(t, sleeper(t, func(config *container.HostConfig) {
		config.Binds = []string{
			"/etc/hostname:/runner-hostname:ro",
			"/var/run/docker.sock:/job-docker.sock",
			"/run/containerd:/job-containerd:ro",
		}
	}))
	if code, output := run("test -s /runner-hostname"); code != 0 {
		t.Fatalf("the container could not read /etc/hostname of the runner through its bind (exit %d), so the refusals below prove nothing\n%s", code, output)
	}
	if code, output := run("test -S /job-docker.sock"); code == 0 {
		t.Errorf("the job Docker's socket is a socket in the container: a container of this test reaches a Docker nothing closes\n%s", output)
	}
	for _, path := range []string{"/job-containerd/containerd.sock", "/job-containerd/containerd.sock.ttrpc"} {
		if code, output := run("test -S " + path); code == 0 {
			t.Errorf("%s is a socket in the container: a container of this test reaches the job's containerd, which nothing closes\n%s", path, output)
		}
	}
}

// listen answers each connection on a loopback port the kernel picks, in the range the rules leave
// open, as Docker's published ports are, with an empty HTTP 200, so busybox wget's fetch of it
// succeeds, and returns its address.
func listen(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on loopback: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(reachTimeout))
			_, _ = io.ReadAll(io.LimitReader(conn, 1))
			_, _ = io.WriteString(conn, "HTTP/1.0 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			_ = conn.Close()
		}
	}()
	return listener.Addr().String()
}

// sleeper starts the declared image doing nothing, under a shell that exits on SIGTERM (start says
// why), with its host configuration changed by modify and no port published (testbridge.NoPublish).
func sleeper(t *testing.T, modify func(*container.HostConfig)) testcontainers.Container {
	t.Helper()
	started, err := testcontainers.Run(t.Context(), image(t, declaredEnv),
		testcontainers.WithCmd("sh", "-c", `trap 'exit 0' TERM; sleep 600 & wait`),
		testcontainers.WithHostConfigModifier(modify),
		testbridge.NoPublish(),
	)
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(started) })
	if err != nil {
		t.Fatalf("start the declared image: %v", err)
	}
	return started
}

// shell returns a function that runs a script in the container and gives its exit status and its
// output, trimmed.
func shell(t *testing.T, started testcontainers.Container) func(string) (int, string) {
	t.Helper()
	return func(script string) (int, string) {
		t.Helper()
		code, reader, err := started.Exec(t.Context(), []string{"sh", "-c", script})
		if err != nil {
			t.Fatalf("run %q in the container: %v", script, err)
		}
		output, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read the output of %q: %v", script, err)
		}
		return code, trimmed(output)
	}
}

func trimmed(output []byte) string {
	text := strings.TrimSpace(string(output))
	if len(text) > 200 {
		return fmt.Sprintf("%s… (%d bytes)", text[:200], len(output))
	}
	return text
}
