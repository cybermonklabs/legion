// Package sandboxcanary holds a test that passes only in a network namespace of its own, the one
// linux-sandbox gives an action tagged block-network. A target that starts its own servers runs so
// (bazel/go/services.bzl), and its result is reused from the cache. Where Bazel ran such an action
// without that namespace, under processwrapper-sandbox or outside any sandbox, its tests could reach
// the runner's network and the servers a job runs on the runner's loopback, and the cache would
// still serve the result they gave.
package sandboxcanary

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// The bound on each attempt to reach something outside: in the sandbox each fails at once, since
// its namespace has no route, and a host whose firewall drops the packets fails no later than this.
const reachTimeout = 5 * time.Second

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

// The sandbox shows the host's files read-only, and a read-only mount stops no connect() on a
// socket. Through these the test would reach past its network namespace: Docker's daemon runs
// containers on the network, the system bus and systemd-resolved resolve names, and Postgres's
// socket is a job's server. CI's sandbox options (.github/actions/setup-bazel/sandbox.bazelrc)
// block each in the sandbox.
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

// A job's Postgres listens on the runner's 127.0.0.1:5432. In the sandbox's own namespace nothing
// answers there until the test listens on that port itself, and then a connection reaches the
// test's own listener, not the job's server.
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
