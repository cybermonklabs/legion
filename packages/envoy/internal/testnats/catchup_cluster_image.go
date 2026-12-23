//go:build natslive

package testnats

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/docker/go-connections/nat"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
)

// imageMonitorPort is the container port an image catch-up cluster's members serve monitoring on.
const imageMonitorPort nat.Port = "8222/tcp"

func init() { startCatchupImages = startCatchupImageMembers }

// startCatchupImageMembers starts three containers of image on a Docker network of their own,
// removed when the test ends, each reachable there by its member name, which routes to the other
// two as one cluster with JetStream and serves monitoring on imageMonitorPort, under
// authorization. It answers each member's client and monitoring URLs, once each server is ready
// (startImage).
func startCatchupImageMembers(t testing.TB, image, authorization string) []catchupImage {
	t.Helper()
	nw, err := network.New(context.Background())
	if err != nil {
		t.Fatalf("make the Docker network of the catch-up cluster: %v", err)
	}
	// Registered before any member starts, so it runs after each member's removal.
	t.Cleanup(func() {
		if err := nw.Remove(context.Background()); err != nil {
			t.Errorf("remove the Docker network of the catch-up cluster: %v", err)
		}
	})
	const members = 3
	routes := make([]string, members)
	for i := range members {
		routes[i] = fmt.Sprintf("%q", "nats-route://"+net.JoinHostPort(memberName(i), "6222"))
	}
	images := make([]catchupImage, members)
	for i := range members {
		config := fmt.Sprintf(`server_name: %q
http: %d
cluster {
  name: "envoy-test"
  listen: "0.0.0.0:6222"
  no_advertise: true
  routes: [ %s ]
}
`, memberName(i), imageMonitorPort.Int(), strings.Join(routes, ", ")) + authorization
		ctr, url := startImage(t, image, config, []string{"-js"}, network.WithNetwork([]string{memberName(i)}, nw))
		images[i] = catchupImage{url: url, monitor: imageMonitorURL(t, ctr)}
	}
	return images
}

// imageMonitorURL is the monitoring URL of ctr, a member startCatchupImageMembers started: its
// imageMonitorPort as Docker published it, at Docker's default binding.
func imageMonitorURL(t testing.TB, ctr testcontainers.Container) string {
	t.Helper()
	ctx := context.Background()
	host, err := ctr.Host(ctx)
	if err != nil {
		t.Fatalf("read the Docker daemon's host: %v", err)
	}
	port, err := ctr.MappedPort(ctx, imageMonitorPort)
	if err != nil {
		t.Fatalf("read the published port of %s: %v", imageMonitorPort, err)
	}
	return "http://" + net.JoinHostPort(host, port.Port())
}
