//go:build unix

package testnats

import (
	"errors"
	"net"
	"net/url"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A closed gate, and a terminated server's URL, refuse every dial while the test binary starts
// child processes, as this package's parallel tests do when they run the binary again
// (testwait.RunChild and the rows that run a child of their own). A child forked while the address
// listens holds a copy of the listener until its exec closes it. So a close that leaves such a child
// holding the copy leaves the address listening, and a dial made just after the close is answered:
// it connects, or is reset when the child's exec drops the listener. A test that dials a closed
// gate, and TestTerminateEndsTheServerAndGivesUpItsPort, fail that way when a sibling test starts a
// child between their close and their dial. Each closer has a control row with no child started,
// where every dial is refused.
func TestAClosedAddressRefusesEveryDialWhileTheProcessStartsChildren(t *testing.T) {
	t.Parallel()
	for _, closer := range []struct {
		name   string
		rounds int
		// start readies the closer in one subtest and returns its round: close one listening
		// address and return it, with the func that makes it listen again where the closer can be
		// undone, or a fresh address in each round where it cannot.
		start func(t *testing.T) func() (address string, reopen func())
	}{
		{"a gate closed", 300, func(t *testing.T) func() (string, func()) {
			server, _ := Start(t)
			gate := StartGate(t, server)
			return func() (string, func()) {
				gate.Close()
				return gate.address, gate.Open
			}
		}},
		{"a server terminated", 40, func(t *testing.T) func() (string, func()) {
			return func() (string, func()) {
				server, uri := Start(t)
				server.Terminate(t)
				u, err := url.Parse(uri)
				if err != nil {
					t.Fatalf("parse %s: %v", uri, err)
				}
				return u.Host, func() {}
			}
		}},
	} {
		for _, children := range []bool{false, true} {
			name := closer.name + ", no child starts (the control)"
			if children {
				name = closer.name + ", children start beside it"
			}
			t.Run(name, func(t *testing.T) {
				closeOne := closer.start(t)
				stop := make(chan struct{})
				var starting sync.WaitGroup
				var started atomic.Int64
				if children {
					for range 4 {
						starting.Add(1)
						go func() {
							defer starting.Done()
							for {
								select {
								case <-stop:
									return
								default:
								}
								if exec.Command("true").Run() == nil {
									started.Add(1)
								}
							}
						}()
					}
				}
				defer func() {
					close(stop)
					starting.Wait()
				}()
				ctx := Context(t)
				answered, rounds := 0, 0
				// The row with children needs a child started while the closes run, and on a
				// loaded machine a fork can outlast a gate's rounds, which take well under a
				// second: it closes on until one has, to the end of the test's waits.
				for ; rounds < closer.rounds || (children && started.Load() == 0 && ctx.Err() == nil); rounds++ {
					address, reopen := closeOne()
					// The dial waits for the kernel's answer, to the end of the test's waits
					// (Context): a refusal, a connection or a reset. A loopback address answers
					// at once, but a dial bounded by a second of its own can end on a loaded
					// machine with "i/o timeout" before the process reads that answer, in the
					// control row as in the row with children.
					conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
					switch {
					case err == nil, errors.Is(err, syscall.ECONNRESET):
						if err == nil {
							_ = conn.Close()
						}
						answered++
						// The child that held the listener drops it at its exec, and the address
						// listens again only once no process holds the old listener: a dial is
						// refused then. Only the probe's answer is read, so its connection's close
						// says nothing.
						testwait.Until(t, "the child that held the listener at "+address+" to drop it at its exec", func() (string, bool) {
							probe, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
							if err == nil {
								_ = probe.Close()
								return "connected", false
							}
							return err.Error(), errors.Is(err, syscall.ECONNREFUSED)
						})
					case !errors.Is(err, syscall.ECONNREFUSED):
						t.Fatalf("round %d: a dial of the closed address %s: %v, want connection refused", rounds, address, err)
					}
					reopen()
				}
				if children && started.Load() == 0 {
					t.Errorf("no child process started beside the closes, so this row checked nothing")
				}
				if answered > 0 {
					t.Errorf("%d of %d dials of a closed address were answered (connected or reset), want every one refused", answered, rounds)
				}
			})
		}
	}
}
