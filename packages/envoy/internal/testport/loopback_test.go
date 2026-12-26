package testport

import (
	"errors"
	"net"
	"testing"
)

// A start that publishes a container's port on an address LoopbackPorts chose retries on a fresh
// address only where AddressInUse matches the refusal, so each way Docker and the kernel refuse a
// held port must match, and a refusal for any other cause must not, or a broken start would be
// retried as a port clash.
func TestEachRefusalOfAHeldPortIsAnAddressInUse(t *testing.T) {
	held, err := ListenLoopback()
	if err != nil {
		t.Fatalf("ListenLoopback: %v", err)
	}
	defer held.Close()
	second, kernelErr := net.Listen("tcp", held.Addr().String())
	if kernelErr == nil {
		second.Close()
		t.Fatalf("a second listen on %s, which a listener holds, succeeded", held.Addr())
	}
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"the kernel's EADDRINUSE", kernelErr, true},
		{"Docker's refusal of a port another process holds", errors.New("Error response from daemon: failed to set up container networking: driver failed programming external connectivity on endpoint nats (61268875af96): failed to listen on TCP socket: address already in use"), true},
		{"Docker's refusal of a port its own record holds on 0.0.0.0", errors.New("Error response from daemon: failed to set up container networking: driver failed programming external connectivity on endpoint stupefied_albattani (61268875af96711eeee0c31d5d3a5b5eddb9fca33b65954511cab656a28abd45): Bind for 0.0.0.0:32851 failed: port is already allocated"), true},
		{"a refusal for another cause", errors.New("Error response from daemon: No such image: ghcr.io/cybermonklabs/legion/ci@sha256:fa092d22"), false},
		{"no error", nil, false},
	} {
		if got := AddressInUse(row.err); got != row.want {
			t.Errorf("%s: AddressInUse(%v) = %t, want %t", row.name, row.err, got, row.want)
		}
	}
}
