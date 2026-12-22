// Command natsimage runs nats-server containers of the published releases for one test binary of
// the daemon module, through the Testcontainers NATS module, and removes them when that binary is
// done with them. The daemon's test binaries start themselves again (internal/daemon's idle rig),
// so they link no testcontainers-go, whose package init each start would pay
// (.github/scripts/testcontainers_links.py says what it costs). This command links it instead,
// and a test binary starts it at most once, on its first container, and keeps it until the binary
// ends (packages/daemon/internal/testnats, container.go).
//
// It serves the helper package's service over its standard input and output, which removes every
// container it started when that input ends or the command is signalled. A container is the
// release's image (imageOf), with the NATS module's JetStream and debug and protocol trace, its
// monitoring endpoint, its configuration at /etc/nats.conf when the start gives one, capped at one
// CPU and 512 MiB, its server's log written to the start's Log file as it comes; a start answers
// once the server has logged that it is ready. A release whose binary
// LEGION_TEST_NATS_SERVER_<release> names runs as a process of that binary instead (serverOf,
// startProcess), with the same JetStream, trace, monitoring endpoint and configuration, on a
// machine that has no Docker.
//
// It is a test fixture: nothing deployed runs it, and it lives under internal/testnats so nothing
// outside this module imports it.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/containerhelper/containerlog"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/cmd/natsimage/helper"
)

// images is the image of each release a request may name, as .github/ci-images.yaml copies them
// and CI pulls them before the tests run (testnats.Image's doc): 2.15.4 is the clustered hub's
// image, HubImage.
var images = map[string]string{
	"2.10.29": testnats.LegacyImage,
	"2.15.4":  testnats.HubImage,
}

// imageOf is the image a start runs for release: the reference the variable
// LEGION_TEST_NATS_IMAGE_<release, dots as underscores> holds when it is set, else images'. A
// target whose images Bazel loads into Docker passes their loaded references there, so no start
// pulls one, as Docker would for a digest reference it holds under a tag alone.
func imageOf(release string) (string, bool) {
	image, ok := images[release]
	if !ok {
		return "", false
	}
	if given := os.Getenv("LEGION_TEST_NATS_IMAGE_" + strings.ReplaceAll(release, ".", "_")); given != "" {
		return given, true
	}
	return image, true
}

// monitorPort is the container port of the server's monitoring endpoint, which the NATS module
// exposes; -m opens it.
const monitorPort = "8222/tcp"

func main() { os.Exit(helper.Run(startRelease)) }

// startRelease runs args' release as the package comment says: as a process of the binary serverOf
// names for it, or else as a container through the Testcontainers NATS module. It answers after
// the process publishes its ports or the container reports readiness.
func startRelease(ctx context.Context, args helper.StartArgs, log *os.File) (helper.StartReply, func() error, error) {
	binary, err := serverOf(args.Release)
	if err != nil {
		return helper.StartReply{}, nil, err
	}
	if binary != "" {
		return startProcess(ctx, binary, args, log)
	}
	image, ok := imageOf(args.Release)
	if !ok {
		return helper.StartReply{}, nil, fmt.Errorf("no image of nats-server %s is declared; the releases are 2.10.29 and 2.15.4", args.Release)
	}
	options := []testcontainers.ContainerCustomizer{
		testcontainers.WithCmdArgs("-m", "8222"),
		testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
			// One CPU and 512 MiB, as every container the repository's tests start is capped on a
			// shared host: a test server holds a few small streams.
			config.NanoCPUs = 1_000_000_000
			config.Memory = 512 << 20
		}),
		testcontainers.WithLogConsumers(containerlog.To(log)),
		// The line nats-server logs once its client and monitoring listeners are up, in v2.10 and
		// v2.15 alike; the module's own wait is for the client port alone.
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
	}
	if args.Config != "" {
		options = append(options, tcnats.WithConfigFile(strings.NewReader(args.Config)))
	}
	ctr, err := tcnats.Run(ctx, image, options...)
	var reply helper.StartReply
	if err == nil {
		reply.Container = ctr.GetContainerID()
		reply.URL, err = ctr.ConnectionString(ctx)
	}
	if err == nil {
		reply.Monitor, err = ctr.PortEndpoint(ctx, monitorPort, "http")
	}
	if err != nil {
		return helper.StartReply{}, nil, errors.Join(fmt.Errorf("start nats-server %s (%s): %w", args.Release, image, err), testcontainers.TerminateContainer(ctr))
	}
	return reply, func() error { return testcontainers.TerminateContainer(ctr) }, nil
}
