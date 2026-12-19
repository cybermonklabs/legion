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
// once the server has logged that it is ready.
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
	"sync"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/cmd/natsimage/helper"
)

// images is the image of each release a request may name, as .github/ci-images.yaml copies them:
// 2.15.4 is the clustered hub's image, HubImage. A requires-docker target loads each from its
// loader of //bazel/images and names the loaded tag (imageOf).
var images = map[string]string{
	"2.10.29": testnats.LegacyImage,
	"2.15.4":  testnats.HubImage,
}

// imageOf is the image a start runs for release: the reference the variable
// LEGION_TEST_NATS_IMAGE_<release, dots as underscores> holds when it is set, else images'. A
// target whose images Bazel loads into Docker passes their loaded tags there, so no start pulls
// one, as Docker would for a digest reference it holds under a tag alone. A loaded tag ends in the
// first eight hex of its row's digest (bazel/images/tags.bzl); one that does not end in the
// release's own image's is refused, since the target then loads another image than that one and
// its pass says nothing of the release.
func imageOf(release string) (string, error) {
	image, ok := images[release]
	if !ok {
		return "", fmt.Errorf("no image of nats-server %s is declared; the releases are 2.10.29 and 2.15.4", release)
	}
	variable := "LEGION_TEST_NATS_IMAGE_" + strings.ReplaceAll(release, ".", "_")
	given := os.Getenv(variable)
	if given == "" {
		return image, nil
	}
	if want := "-" + image[strings.LastIndex(image, ":")+1:][:8]; !strings.HasSuffix(given, want) {
		return "", fmt.Errorf("%s is %s, which does not end in %s, the start of the digest of %s: the target loads another image than nats-server %s's", variable, given, want, image, release)
	}
	return given, nil
}

// monitorPort is the container port of the server's monitoring endpoint, which the NATS module
// exposes; -m opens it.
const monitorPort = "8222/tcp"

func main() { os.Exit(helper.Run(startRelease)) }

// startRelease runs a container of args' release through the Testcontainers NATS module, as the
// package comment says, and answers once the server has logged that it is ready.
func startRelease(ctx context.Context, args helper.StartArgs, log *os.File) (helper.StartReply, func() error, error) {
	image, err := imageOf(args.Release)
	if err != nil {
		return helper.StartReply{}, nil, err
	}
	options := []testcontainers.ContainerCustomizer{
		testcontainers.WithCmdArgs("-m", "8222"),
		testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
			// One CPU and 512 MiB, as every container the repository's tests start is capped on a
			// shared host: a test server holds a few small streams.
			config.NanoCPUs = 1_000_000_000
			config.Memory = 512 << 20
		}),
		testcontainers.WithLogConsumers(&logFile{file: log}),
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

// logFile writes each line the server logs to its file as it comes.
type logFile struct {
	mu   sync.Mutex
	file *os.File
}

func (l *logFile) Accept(entry testcontainers.Log) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.file.Write(entry.Content)
}
