//go:build unix

package testnats

import (
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

type Gate struct {
	t           testing.TB
	address     string
	server      string
	claim       net.Listener
	reservation int

	mu    sync.Mutex
	relay *relay
}

const (
	ephemeralRangePath   = "/proc/sys/net/ipv4/ip_local_port_range"
	fallbackEphemeralLow = 16000
	gatePortCount        = 1000
	gatePortFloor        = 2048
)

func gatePorts(text string) (first, count int, err error) {
	low := fallbackEphemeralLow
	if fields := strings.Fields(text); len(fields) == 2 {
		parsedLow, lowErr := strconv.Atoi(fields[0])
		parsedHigh, highErr := strconv.Atoi(fields[1])
		if lowErr == nil && highErr == nil && 0 < parsedLow && parsedLow <= parsedHigh && parsedHigh <= 65535 {
			low = parsedLow
		}
	}
	first = low - gatePortCount
	if first < gatePortFloor {
		return 0, 0, fmt.Errorf("the ephemeral range %q starts at port %d, so the %d ports below it would start at %d, under %d: no band there is free of both the kernel's own ports and the ones fixed services listen on", strings.TrimSpace(text), low, gatePortCount, first, gatePortFloor)
	}
	return first, gatePortCount, nil
}

func StartGate(t testing.TB, srv *Server) *Gate {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Fatalf("testnats: a gate holds its port with Linux's bind rules and an abstract unix socket, and this system is %s", runtime.GOOS)
		return nil
	}
	text, _ := os.ReadFile(ephemeralRangePath)
	first, count, err := gatePorts(string(text))
	if err != nil {
		t.Fatalf("choose a gate port: %v", err)
		return nil
	}
	var last error
	for range 100 {
		port := first + rand.IntN(count)
		ip := testport.LoopbackIP()
		claim, reservation, err := holdGatePort(ip, port)
		if err != nil {
			last = err
			continue
		}
		g := &Gate{t: t, address: net.JoinHostPort(ip.String(), strconv.Itoa(port)), server: strings.TrimPrefix(srv.URL(), "nats://"), claim: claim, reservation: reservation}
		listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: ip, Port: port})
		if err != nil {
			g.release()
			last = err
			continue
		}
		g.relay = newRelay(listener, g.target, false, "")
		t.Cleanup(g.release)
		t.Cleanup(g.Close)
		return g
	}
	t.Fatalf("hold a gate port: %v", last)
	return nil
}

func gateClaim(port int) string { return "@legion-testnats-gate-" + strconv.Itoa(port) }

func holdGatePort(ip net.IP, port int) (net.Listener, int, error) {
	claim, err := net.Listen("unix", gateClaim(port))
	if err != nil {
		return nil, -1, fmt.Errorf("claim port %d: %w", port, err)
	}
	reservation, _, err := testport.Reserve(&syscall.SockaddrInet4{Port: port, Addr: [4]byte(ip.To4())})
	if err != nil {
		_ = claim.Close()
		return nil, -1, fmt.Errorf("reserve %s:%d: %w", ip, port, err)
	}
	return claim, reservation, nil
}

func (g *Gate) release() {
	_ = syscall.Close(g.reservation)
	_ = g.claim.Close()
}

func (g *Gate) target() (string, error) { return g.server, nil }

func (g *Gate) URL() string { return "nats://" + g.address }

func (g *Gate) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.relay == nil {
		return
	}
	g.relay.Close(g.t)
	g.relay = nil
}

func (g *Gate) Open() {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.relay != nil {
		return
	}
	listener, err := net.Listen("tcp", g.address)
	if err != nil {
		g.t.Fatalf("open the gate at %s: %v", g.address, err)
		return
	}
	tcpListener, ok := listener.(*net.TCPListener)
	if !ok {
		_ = listener.Close()
		g.t.Fatalf("open the gate at %s: got %T, want *net.TCPListener", g.address, listener)
	}
	g.relay = newRelay(tcpListener, g.target, false, "")
}
