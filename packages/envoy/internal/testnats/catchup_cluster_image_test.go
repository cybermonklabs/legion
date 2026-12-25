//go:build natslive

package testnats

import (
	"context"
	"net"
	"net/url"
	"testing"

	"github.com/docker/go-connections/nat"
)

// Where the Docker daemon is local, each member of an image catch-up cluster publishes every port
// it exposes, the client's, the route's and the monitoring endpoint's, on a loopback address of the
// test's host alone, as StartImage publishes its client port, so no other host reaches the test
// accounts through the members' no_auth_user; and the member's client and monitoring URLs name the
// address and port each is published on. Where the daemon is remote, each port is still published.
func TestAnImageCatchupClusterPublishesItsPortsOnLoopbackAlone(t *testing.T) {
	local, err := localDaemon(context.Background())
	if err != nil {
		t.Fatalf("find where the Docker daemon publishes a container's ports: %v", err)
	}
	for i, ctr := range startCatchupImageContainers(t, HubImage, "") {
		info, err := ctr.Inspect(context.Background())
		if err != nil {
			t.Fatalf("inspect catch-up cluster member %s: %v", memberName(i), err)
		}
		for _, port := range catchupImagePorts {
			bindings := info.NetworkSettings.Ports[port]
			if len(bindings) == 0 {
				t.Errorf("member %s publishes no %s", memberName(i), port)
			}
			for _, binding := range bindings {
				if ip := net.ParseIP(binding.HostIP); local && (ip == nil || !ip.IsLoopback()) {
					t.Errorf("member %s publishes %s on %q:%s, want a loopback address alone", memberName(i), port, binding.HostIP, binding.HostPort)
				}
			}
		}
		if !local {
			continue
		}
		for _, published := range []struct {
			port   nat.Port
			scheme string
		}{{imageClientPort, "nats"}, {imageMonitorPort, "http"}} {
			address := imagePortURL(t, ctr, published.port, published.scheme)
			parsed, err := url.Parse(address)
			if err != nil {
				t.Fatalf("member %s's URL %q of %s: %v", memberName(i), address, published.port, err)
			}
			binding := info.NetworkSettings.Ports[published.port][0]
			if parsed.Hostname() != binding.HostIP || parsed.Port() != binding.HostPort {
				t.Errorf("member %s's URL of %s is %s, want the published %s:%s", memberName(i), published.port, address, binding.HostIP, binding.HostPort)
			}
		}
	}
}
