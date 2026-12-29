package sandboxcanary

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const reachTimeout = 5 * time.Second

func TestSandboxNameFilesMatchFixtures(t *testing.T) {
	digests, configured := os.LookupEnv("LEGION_SANDBOX_NAME_FILES")
	if !configured {
		t.Skip("LEGION_SANDBOX_NAME_FILES is unset. The name-file check is inactive with this configuration. Pull-request CI takes its sandbox options from the comparison base.")
	}
	runfiles := os.Getenv("TEST_SRCDIR")
	if runfiles == "" {
		t.Fatal("TEST_SRCDIR is unset")
	}
	var expectedDigests []string
	for _, file := range []struct{ path, variable string }{
		{"/etc/hosts", "LEGION_SANDBOX_HOSTS_RUNFILE"},
		{"/etc/resolv.conf", "LEGION_SANDBOX_RESOLV_CONF_RUNFILE"},
	} {
		runfile := os.Getenv(file.variable)
		if runfile == "" {
			t.Fatalf("%s does not name the fixture for %s", file.variable, file.path)
		}
		want, err := os.ReadFile(filepath.Join(runfiles, runfile))
		if err != nil {
			t.Fatalf("read the fixture for %s: %v", file.path, err)
		}
		digest := sha256.Sum256(want)
		expectedDigests = append(expectedDigests, fmt.Sprintf("%x", digest[:6]))
		got, err := os.ReadFile(file.path)
		if err != nil {
			t.Errorf("read %s: %v", file.path, err)
		} else if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the committed fixture %s", file.path, runfile)
		}
	}
	if want := strings.Join(expectedDigests, "-"); digests != want {
		t.Errorf("LEGION_SANDBOX_NAME_FILES=%q, want %q from the committed fixtures", digests, want)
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
