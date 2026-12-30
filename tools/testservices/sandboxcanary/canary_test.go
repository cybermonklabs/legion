package sandboxcanary

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const reachTimeout = 5 * time.Second

func TestSandboxHostsMatchMountDigest(t *testing.T) {
	digest, configured := os.LookupEnv("LEGION_SANDBOX_HOSTS_DIGEST")
	if !configured {
		t.Skip("LEGION_SANDBOX_HOSTS_DIGEST is unset. The hosts mount check is inactive. Pull-request CI takes its sandbox options from the comparison base.")
	}
	if digest == "" {
		t.Fatal("LEGION_SANDBOX_HOSTS_DIGEST is empty")
	}
	runfiles := os.Getenv("TEST_SRCDIR")
	if runfiles == "" {
		t.Fatal("TEST_SRCDIR is unset")
	}
	runfile := os.Getenv("LEGION_SANDBOX_HOSTS_RUNFILE")
	if runfile == "" {
		t.Fatal("LEGION_SANDBOX_HOSTS_RUNFILE is unset or empty")
	}
	fixture, err := os.ReadFile(filepath.Join(runfiles, runfile))
	if err != nil {
		t.Fatalf("read hosts fixture: %v", err)
	}
	if len(fixture) == 0 {
		t.Fatal("hosts fixture is empty")
	}
	mounted, err := os.ReadFile("/etc/hosts")
	if err != nil {
		t.Fatalf("read /etc/hosts: %v", err)
	}
	if len(mounted) == 0 {
		t.Fatal("/etc/hosts is empty")
	}
	mountedSum := sha256.Sum256(mounted)
	if got := fmt.Sprintf("%x", mountedSum[:6]); got != digest {
		t.Fatalf("/etc/hosts has digest %s, want %s from LEGION_SANDBOX_HOSTS_DIGEST", got, digest)
	}
	fixtureSum := sha256.Sum256(fixture)
	if candidate := fmt.Sprintf("%x", fixtureSum[:6]); candidate != digest {
		t.Logf("/etc/hosts matches the digest from the comparison base (%s). The candidate fixture has a different digest (%s), so only the mount digest was checked.", digest, candidate)
		return
	}
	if !bytes.Equal(mounted, fixture) {
		t.Errorf("/etc/hosts differs from the committed fixture %s", runfile)
	}
}

// The mounted hosts file names no runner, so the sandbox's hostname must be one it maps to a
// loopback address in a row musl's resolver reads: musl takes the address from the row's first
// byte and needs whitespace after the name, so a row that starts with a space maps nothing, and
// a row that ends without a newline does not map its last name. This test asks every row that
// names the hostname to end with a newline. Else, where git has no identity configured, its
// lookup of the hostname goes to a nameserver that no action in a network namespace reaches, and
// Bazel's musl git waits out a 5 s resolver timeout.
func TestSandboxHostnameIsMappedByTheMountedHosts(t *testing.T) {
	want, configured := os.LookupEnv("LEGION_SANDBOX_HOSTNAME")
	if !configured {
		t.Skip("LEGION_SANDBOX_HOSTNAME is unset. The sandbox hostname check is inactive. Pull-request CI takes its sandbox options from the comparison base.")
	}
	if want == "" {
		t.Fatal("LEGION_SANDBOX_HOSTNAME is empty")
	}
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("read the hostname: %v", err)
	}
	if hostname != want {
		t.Fatalf("the sandbox hostname is %q, want %q from LEGION_SANDBOX_HOSTNAME", hostname, want)
	}
	hosts, err := os.ReadFile("/etc/hosts")
	if err != nil {
		t.Fatalf("read /etc/hosts: %v", err)
	}
	mapped := false
	for _, row := range strings.SplitAfter(string(hosts), "\n") {
		line, _, _ := strings.Cut(row, "#")
		fields := strings.Fields(line)
		if len(fields) < 2 || !slices.Contains(fields[1:], hostname) {
			continue
		}
		if !strings.HasPrefix(line, fields[0]) || !strings.HasSuffix(row, "\n") {
			t.Errorf("/etc/hosts row %q starts with a space or ends without a newline, so musl's resolver may skip it", row)
		}
		if address, err := netip.ParseAddr(fields[0]); err != nil || !address.IsLoopback() {
			t.Errorf("/etc/hosts maps the sandbox hostname %q to %q, which is no loopback address", hostname, fields[0])
		}
		mapped = true
	}
	if !mapped {
		t.Errorf("/etc/hosts maps no address to the sandbox hostname %q:\n%s", hostname, hosts)
	}
}

func TestNoInterfaceButLoopbackIsUp(t *testing.T) {
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatalf("list the network interfaces: %v", err)
	}
	loopback := false
	var outside []string
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		if i.Flags&net.FlagLoopback != 0 {
			loopback = true
			continue
		}
		outside = append(outside, i.Name)
	}
	if len(outside) > 0 {
		named := outside
		if len(named) > 5 {
			named = append(named[:5:5], fmt.Sprintf("%d more", len(outside)-5))
		}
		t.Errorf("interfaces %s are up, so the test shares a network namespace: Bazel ran it without linux-sandbox's block-network", strings.Join(named, ", "))
	}
	if !loopback {
		t.Errorf("no loopback interface is up among %d interfaces, so the servers a target starts have no address to answer on", len(interfaces))
	}
}

func TestNoAddressOutsideTheSandboxAnswers(t *testing.T) {
	for _, address := range []string{"1.1.1.1:443", "8.8.8.8:53", "[2606:4700:4700::1111]:443"} {
		conn, err := net.DialTimeout("tcp", address, reachTimeout)
		if err == nil {
			_ = conn.Close()
			t.Errorf("reached %s: the test reaches the network outside the sandbox", address)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), reachTimeout)
	defer cancel()
	if addresses, err := net.DefaultResolver.LookupHost(ctx, "github.com"); err == nil {
		t.Errorf("resolved github.com to %s: the test reaches a resolver outside the sandbox", strings.Join(addresses, ", "))
	}
}

func TestNoSocketOfTheHostAnswers(t *testing.T) {
	for _, path := range []string{
		"/run/docker.sock",
		"/var/run/docker.sock",
		"/run/dbus/system_bus_socket",
		"/run/systemd/resolve/io.systemd.Resolve",
		"/run/postgresql/.s.PGSQL.5432",
	} {
		conn, err := net.DialTimeout("unix", path, reachTimeout)
		if err == nil {
			_ = conn.Close()
			t.Errorf("connected to %s: the test reaches a socket of the host", path)
		}
	}
}

func TestTheLoopbackPortOfAJobsPostgresIsTheSandboxsOwn(t *testing.T) {
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:5432", reachTimeout); err == nil {
		_ = conn.Close()
		t.Fatal("reached a server on 127.0.0.1:5432 that the test did not start: the test shares the runner's loopback")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:5432")
	if err != nil {
		t.Fatalf("listen on 127.0.0.1:5432: %v: the test shares the loopback of a server that holds that port", err)
	}
	defer func() { _ = listener.Close() }()
	const greeting = "the sandbox's own listener"
	accepted := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			accepted <- err
			return
		}
		_, err = io.WriteString(conn, greeting)
		_ = conn.Close()
		accepted <- err
	}()
	conn, err := net.DialTimeout("tcp", "127.0.0.1:5432", reachTimeout)
	if err != nil {
		t.Fatalf("connect to the test's own listener on 127.0.0.1:5432: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(reachTimeout))
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read from 127.0.0.1:5432: %v", err)
	}
	if string(got) != greeting {
		t.Errorf("127.0.0.1:5432 answered %q, not the test's own listener's %q", got, greeting)
	}
	if err := <-accepted; err != nil {
		t.Errorf("the test's own listener on 127.0.0.1:5432: %v", err)
	}
}
