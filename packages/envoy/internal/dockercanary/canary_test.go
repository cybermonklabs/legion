package dockercanary

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testbridge"
)

const (
	declaredEnv   = "LEGION_TEST_CANARY_IMAGE"
	undeclaredEnv = "LEGION_TEST_CANARY_UNDECLARED_IMAGE"
)

const closedCgroup = "LEGION_TEST_NET_CGROUP"

const reachTimeout = 2 * time.Second

var jobServers = []string{"127.0.0.1:5432", "127.0.0.1:9092"}

var diagCounters = []string{"OutMsgs", "OutDestUnreachs", "OutRateLimitGlobal", "OutRateLimitHost", "InDestUnreachs", "LockDroppedIcmps", "OutOfWindowIcmps"}

func icmpStat() map[string]int64 {
	values := map[string]int64{}
	for _, source := range [][2]string{{"/proc/net/snmp", "Icmp:"}, {"/proc/net/netstat", "TcpExt:"}} {
		data, err := os.ReadFile(source[0])
		if err != nil {
			continue
		}
		var header []string
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 || fields[0] != source[1] {
				continue
			}
			if header == nil {
				header = fields[1:]
				continue
			}
			for i, field := range fields[1:] {
				if i < len(header) {
					var v int64
					_, _ = fmt.Sscan(field, &v)
					values[header[i]] = v
				}
			}
			break
		}
	}
	return values
}

func icmpDelta(before, after map[string]int64) string {
	var parts []string
	for _, name := range diagCounters {
		if _, known := after[name]; !known {
			parts = append(parts, name+"=absent")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s+%d", name, after[name]-before[name]))
	}
	return strings.Join(parts, " ")
}

func diagNow() string { return time.Now().UTC().Format("15:04:05.000") }

func diagSysctl() string {
	var parts []string
	for _, path := range []string{"/proc/sys/kernel/osrelease", "/proc/sys/net/ipv4/icmp_ratelimit", "/proc/sys/net/ipv4/icmp_ratemask", "/proc/sys/net/ipv4/icmp_msgs_per_sec", "/proc/sys/net/ipv4/icmp_msgs_burst", "/proc/sys/net/ipv4/ip_forward", "/proc/sys/net/netfilter/nf_conntrack_count", "/proc/sys/net/netfilter/nf_conntrack_max", "/proc/sys/net/ipv4/tcp_syn_retries"} {
		data, err := os.ReadFile(path)
		value := strings.TrimSpace(string(data))
		if err != nil {
			value = "unreadable"
		}
		parts = append(parts, path+"="+value)
	}
	return strings.Join(parts, " ")
}

func TestMain(m *testing.M) {
	stop := make(chan struct{})
	done := make(chan struct{})
	if !slices.ContainsFunc(os.Args, func(arg string) bool { return strings.HasPrefix(arg, "-test.list") }) {
		go func() {
			conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				fmt.Fprintf(os.Stderr, "DIAG flood: %v\n", err)
				return
			}
			target := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}
			sent := 0
			for {
				select {
				case <-stop:
					fmt.Fprintf(os.Stderr, "DIAG flood sent %d datagrams\n", sent)
					return
				default:
				}
				_, _ = conn.WriteTo([]byte{0}, target)
				sent++
			}
		}()
	}
	go func() {
		defer close(done)
		last := icmpStat()
		fmt.Fprintf(os.Stderr, "DIAG %s start %s icmp %v\n", diagNow(), diagSysctl(), last)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			now := icmpStat()
			changed := false
			for _, name := range diagCounters {
				if now[name] != last[name] {
					changed = true
				}
			}
			if changed {
				fmt.Fprintf(os.Stderr, "DIAG %s icmp %s\n", diagNow(), icmpDelta(last, now))
				last = now
			}
		}
	}()
	code := m.Run()
	close(stop)
	<-done
	os.Exit(code)
}

func image(t *testing.T, variable string) string {
	t.Helper()
	reference := os.Getenv(variable)
	if reference == "" {
		t.Fatalf("%s names no image: the target declares it (bazel/sh/defs.bzl, images)", variable)
	}
	testbridge.RequireReaperOff(t)
	return reference
}

func limited(config *container.HostConfig) {
	config.NanoCPUs = 1_000_000_000
	config.Memory = 128 << 20
}

func start(t *testing.T) (testcontainers.Container, string) {
	t.Helper()
	return serve(t, image(t, declaredEnv), testbridge.DefaultBridge)
}

func serve(t *testing.T, reference, on string, options ...testcontainers.ContainerCustomizer) (testcontainers.Container, string) {
	t.Helper()
	ctx := t.Context()
	started, err := testcontainers.Run(ctx, reference, append(options,
		testcontainers.WithHostConfigModifier(limited),
		testcontainers.WithCmd("sh", "-c", `trap 'exit 0' TERM; httpd -f -p 80 -h /etc & wait`),
		testcontainers.WithExposedPorts("80/tcp"),
		testbridge.NoPublish(),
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

func requireAnswers(t *testing.T, endpoint string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint+"/hostname", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := testbridge.Client.Do(request)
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

func TestTheDeclaredImageStartsAndAnswersAtItsBridgeAddress(t *testing.T) {
	t.Parallel()
	started, endpoint := start(t)
	requireNoPublish(t, started)
	requireAnswers(t, endpoint)
}

func TestTheDeclaredImageAnswersAtItsAddressOnANetworkOfTheTestsOwn(t *testing.T) {
	t.Parallel()
	reference := image(t, declaredEnv)
	bridge, err := network.New(t.Context())
	if err != nil {
		t.Fatalf("make a Docker network of the test's own: %v", err)
	}
	t.Cleanup(func() { _ = bridge.Remove(context.Background()) })
	started, endpoint := serve(t, reference, bridge.Name, network.WithNetwork([]string{"server"}, bridge))
	requireNoPublish(t, started)
	requireAnswers(t, endpoint)
}

func TestAnImageNoTargetDeclaredCannotStart(t *testing.T) {
	t.Parallel()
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

func timedOut(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

func TestTheTestReachesNothingButItsContainers(t *testing.T) {
	t.Parallel()
	closed(t)
	if listener := listen(t); refusal(listener) != "reached "+listener {
		t.Fatalf("could not reach %s, a listener of this test's own: %s, so the probe below proves nothing", listener, refusal(listener))
	}
	for _, address := range append([]string{"1.1.1.1:443", "8.8.8.8:53"}, jobServers...) {
		if failure := refusal(address); failure != "" {
			t.Errorf("%s: this test must reach nothing in none of its inputs, and be told so at once", failure)
		}
	}
	t.Logf("DIAG %s begin lookups", diagNow())
	lookupBefore, lookupBegan := icmpStat(), time.Now()
	lookup, cancelLookup := context.WithTimeout(t.Context(), reachTimeout)
	defer cancelLookup()
	if addresses, err := net.DefaultResolver.LookupHost(lookup, "example.com"); err == nil {
		t.Errorf("resolved example.com to %v: this test reaches a resolver", addresses)
	} else if timedOut(err) {
		t.Errorf("the lookup of example.com ran out its deadline rather than being refused: %v", err)
	} else {
		t.Logf("DIAG lookup refused: %v", err)
	}
	t.Logf("DIAG %s lookup took %v; icmp %s", diagNow(), time.Since(lookupBegan), icmpDelta(lookupBefore, icmpStat()))
	fetchBefore, fetchBegan := icmpStat(), time.Now()
	defer func() {
		t.Logf("DIAG %s fetch took %v; icmp %s", diagNow(), time.Since(fetchBegan), icmpDelta(fetchBefore, icmpStat()))
	}()
	fetch, cancelFetch := context.WithTimeout(t.Context(), reachTimeout)
	defer cancelFetch()
	request, err := http.NewRequestWithContext(fetch, http.MethodGet, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	response, err := client.Do(request)
	if err == nil {
		_ = response.Body.Close()
		t.Errorf("fetched https://example.com (%s): this test reaches the internet", response.Status)
	} else if timedOut(err) {
		t.Errorf("the fetch of https://example.com ran out its deadline rather than being refused: %v", err)
	}
}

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

func TestAContainerReachesNothingOutside(t *testing.T) {
	t.Parallel()
	closed(t)
	t.Logf("DIAG %s begin", diagNow())
	defer func() { t.Logf("DIAG %s end", diagNow()) }()
	started, _ := start(t)
	t.Logf("DIAG %s started", diagNow())
	run := shell(t, started)
	if code, output := run("wget -T 2 -q -O /dev/null http://127.0.0.1/hostname"); code != 0 {
		t.Fatalf("the container could not fetch from its own server (exit %d), so the refusals below prove nothing\n%s", code, output)
	}
	gateway := "$(ip route | awk '/^default/ { print $3 }'):5432"
	for _, address := range []string{"1.1.1.1:443", gateway} {
		ctrBefore, before, began := ctrNetstat(t, started), icmpStat(), time.Now()
		failure := refusedIn(run, address)
		t.Logf("DIAG %s %s: %q after %v; icmp %s; container %s", diagNow(), address, failure, time.Since(began), icmpDelta(before, icmpStat()), icmpDelta(ctrBefore, ctrNetstat(t, started)))
		if failure != "" {
			diagDump(t, started, "ip addr; ip route; cat /proc/net/arp; ip neigh 2>&1; cat /etc/resolv.conf")
			t.Errorf("%s from the container: a container of this test must reach nothing outside its own networks, and be told so at once", failure)
		}
	}
	if code, output := run(`printf 'options timeout:1 attempts:1\n' >> /etc/resolv.conf`); code != 0 {
		t.Fatalf("set the container's resolver (exit %d)\n%s", code, output)
	}
	if code, output := run("wget -T 2 -q -O /dev/null https://example.com"); code == 0 {
		t.Errorf("fetched https://example.com in the container: a container of this test reaches the internet\n%s", output)
	}
}

func TestAHostNetworkContainerReachesNothingOutside(t *testing.T) {
	t.Parallel()
	closed(t)
	listener := listen(t)
	run := shell(t, sleeper(t, func(config *container.HostConfig) { config.NetworkMode = "host" }))
	if code, output := run(fmt.Sprintf("wget -T 2 -q -O /dev/null http://%s/", listener)); code != 0 {
		t.Fatalf("a container on the runner's network could not fetch from %s, the test's own listener (exit %d), so the refusals below prove nothing\n%s", listener, code, output)
	}
	for _, address := range append([]string{"1.1.1.1:443", "8.8.8.8:53"}, jobServers...) {
		before, began := icmpStat(), time.Now()
		failure := refusedIn(run, address)
		t.Logf("DIAG %s host %s: %q after %v; icmp %s", diagNow(), address, failure, time.Since(began), icmpDelta(before, icmpStat()))
		if failure != "" {
			t.Errorf("%s from a container on the runner's network: its result must be no function of what it reached, and it must be told so at once", failure)
		}
	}
}

func ctrNetstat(t *testing.T, started testcontainers.Container) map[string]int64 {
	values := map[string]int64{}
	_, reader, err := started.Exec(t.Context(), []string{"cat", "/proc/net/netstat", "/proc/net/snmp"}, tcexec.Multiplexed())
	if err != nil {
		return values
	}
	output, _ := io.ReadAll(reader)
	headers := map[string][]string{}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || (fields[0] != "TcpExt:" && fields[0] != "Icmp:") {
			continue
		}
		header, seen := headers[fields[0]]
		if !seen {
			headers[fields[0]] = fields[1:]
			continue
		}
		for i, field := range fields[1:] {
			if i < len(header) {
				var v int64
				_, _ = fmt.Sscan(field, &v)
				values[header[i]] = v
			}
		}
	}
	return values
}

func diagDump(t *testing.T, started testcontainers.Container, script string) {
	code, reader, err := started.Exec(t.Context(), []string{"sh", "-c", script}, tcexec.Multiplexed())
	if err != nil {
		t.Logf("DIAG dump: %v", err)
		return
	}
	output, _ := io.ReadAll(reader)
	t.Logf("DIAG dump (exit %d):\n%s", code, output)
}

func TestAContainerCannotReachTheJobDocker(t *testing.T) {
	t.Parallel()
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

func sleeper(t *testing.T, modify func(*container.HostConfig)) testcontainers.Container {
	t.Helper()
	started, err := testcontainers.Run(t.Context(), image(t, declaredEnv),
		testcontainers.WithCmd("sh", "-c", `trap 'exit 0' TERM; sleep 600 & wait`),
		testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
			limited(config)
			modify(config)
		}),
		testbridge.NoPublish(),
	)
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(started) })
	if err != nil {
		t.Fatalf("start the declared image: %v", err)
	}
	return started
}

func shell(t testing.TB, started testcontainers.Container) func(string) (int, string) {
	t.Helper()
	return func(script string) (int, string) {
		t.Helper()
		code, reader, err := started.Exec(t.Context(), []string{"sh", "-c", script}, tcexec.Multiplexed())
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
