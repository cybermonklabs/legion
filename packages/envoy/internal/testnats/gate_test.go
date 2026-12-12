//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// StartGate takes its port from just below this machine's ephemeral range, which it reads from
// ephemeralRangePath. The test reads that file itself, as the rig does, and checks the ports of 20
// gates against it: a StartGate that stopped reading the file and took a band of its own fails
// here on every machine whose range does not start where that band ends.
func TestEveryGatePortLiesJustBelowThisMachinesEphemeralRange(t *testing.T) {
	t.Parallel()
	low := fallbackEphemeralLow
	text, err := os.ReadFile(ephemeralRangePath)
	if fields := strings.Fields(string(text)); err == nil && len(fields) == 2 {
		first, firstErr := strconv.Atoi(fields[0])
		last, lastErr := strconv.Atoi(fields[1])
		if firstErr == nil && lastErr == nil && 0 < first && first <= last && last <= 65535 {
			low = first
		}
	}
	server, _ := Start(t)
	for range 20 {
		gate := StartGate(t, server)
		address, err := url.Parse(gate.URL())
		if err != nil {
			t.Fatalf("parse the gate's URL %s: %v", gate.URL(), err)
		}
		port, err := strconv.Atoi(address.Port())
		if err != nil {
			t.Fatalf("read the port of the gate's URL %s: %v", gate.URL(), err)
		}
		if port >= low || port < low-gatePortCount {
			t.Errorf("a gate took port %d, want one of the %d ports below %d, the first port of this machine's ephemeral range (%s holds %q)", port, gatePortCount, low, ephemeralRangePath, text)
		}
	}
}

// A closed gate keeps its port. While it is closed a dial of its address is refused, as a client's
// failed reconnect needs, a program that binds the port without SO_REUSEADDR is refused, and no
// other gate can take the port; Open then listens on the same address again and a client connects
// through it. Each row is the control of one hold: with the reservation gone the bind succeeds and
// Open fails, with the claim gone the second gate's hold succeeds, and with the reservation
// listening the dial succeeds.
func TestAClosedGateKeepsItsPort(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	gate := StartGate(t, server)
	address, err := net.ResolveTCPAddr("tcp", gate.address)
	if err != nil {
		t.Fatalf("resolve the gate's address %s: %v", gate.address, err)
	}
	gate.Close()

	conn, err := (&net.Dialer{}).DialContext(Context(t), "tcp", gate.address)
	if err == nil {
		_ = conn.Close()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a dial of the closed gate at %s: %v, want connection refused", gate.address, err)
	}

	// A parallel test may start a child binary while the socket is open.
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("open the other program's socket: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: address.Port, Addr: [4]byte(address.IP.To4())})
	if err == nil {
		// The port was free: hold it listening, as a program that took it would, so the Open below
		// meets it.
		_ = syscall.Listen(fd, 16)
		t.Errorf("another program bound the closed gate's port %d", address.Port)
	} else if !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("another program's bind of the closed gate's port %d: %v, want address already in use", address.Port, err)
	}

	if claim, reservation, err := holdGatePort(address.IP, address.Port); err == nil {
		_ = syscall.Close(reservation)
		_ = claim.Close()
		t.Errorf("a second gate held the closed gate's port %d", address.Port)
	}

	gate.Open()
	until(t, boundOf(t), fmt.Sprintf("a connection through the reopened gate at %s", gate.URL()), func() (dialAttempt, bool) {
		nc, err := natsgo.Connect(gate.URL(), natsgo.NoReconnect())
		if err == nil {
			nc.Close()
		}
		return dialAttempt{conn: nc, err: err}, err == nil
	})
}
