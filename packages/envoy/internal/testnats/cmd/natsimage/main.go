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
// configuration at /etc/nats.conf when the start gives one, capped at one CPU and 512 MiB, its
// server's log written to the start's Log file as it comes; a start answers once the server has
// logged that it is ready, with the client and monitoring addresses it logged it bound. A release
// whose binary TESTNATS_SERVER_<release> names runs as a process of that binary instead (serverOf,
// startProcess), with the same JetStream, trace, monitoring endpoint and configuration, on a
// machine that has no Docker.
//
// The container runs on the Docker daemon's network (NetworkMode host), and its server binds its
// client and monitoring ports on 127.0.0.1 and ports the kernel chooses there (-p -1, -m -1): a
// port Docker publishes on a host port of its own choosing is one its allocator picks, without
// asking the kernel whether another program holds it, and ten taken ports in a row fail the start
// (docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md). So the
// test binary runs in the daemon's network namespace, and a start elsewhere fails naming it
// (reached); a configuration a start gives opens no other listener.
//
// It is a test fixture: nothing deployed runs it, and it lives under internal/testnats so nothing
// outside this module imports it.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/containerhelper/containerlog"
	"github.com/sjawhar/envoy/internal/testbridge"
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

// The lines nats-server logs, in 2.10 and 2.15 alike, once it has bound its client port and its
// monitoring port, each with the address and port it bound; it logs both before it is ready.
var (
	clientListening  = regexp.MustCompile(`Listening for client connections on (\S+:\d+)`)
	monitorListening = regexp.MustCompile(`Starting http monitor on (\S+:\d+)`)
)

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
		testcontainers.WithCmdArgs("-a", "127.0.0.1", "-p", "-1", "-m", "-1"),
		testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
			config.NetworkMode = "host"
			// One CPU and 512 MiB, as every container the repository's tests start is capped on a
			// shared host: a test server holds a few small streams.
			config.NanoCPUs = 1_000_000_000
			config.Memory = 512 << 20
		}),
		testbridge.NoPublish(),
		testcontainers.WithLogConsumers(containerlog.To(log)),
		// The line nats-server logs once its client and monitoring listeners are up, in v2.10 and
		// v2.15 alike; the module's own wait is a dial of a published client port.
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
	}
	if args.Config != "" {
		options = append(options, tcnats.WithConfigFile(strings.NewReader(args.Config)))
	}
	ctr, err := tcnats.Run(ctx, image, options...)
	var reply helper.StartReply
	if err == nil {
		reply.Container = ctr.GetContainerID()
		reply.URL, reply.Monitor, err = reached(ctx, ctr, args.Deadline)
	}
	if err != nil {
		return helper.StartReply{}, nil, errors.Join(fmt.Errorf("start nats-server %s (%s): %w", args.Release, image, err), testcontainers.TerminateContainer(ctr))
	}
	return reply, func() error { return testcontainers.TerminateContainer(ctr) }, nil
}

// reached answers the client URL and the monitoring endpoint of the server ctr runs, at the
// addresses and ports it logged it bound, once this process has read the monitoring endpoint's
// /varz there: a daemon whose network is not this process's (a DOCKER_HOST on another machine,
// Docker Desktop's machine, a rootless Docker) runs the server where this process does not reach,
// and the start names that rather than each test. The read waits until deadline, the caller's
// test's deadline less its margin, or with none until ctx ends, since how long a loaded machine
// takes to answer is not what the start measures.
func reached(ctx context.Context, ctr testcontainers.Container, deadline time.Time) (string, string, error) {
	logs, err := ctr.Logs(ctx)
	if err != nil {
		return "", "", fmt.Errorf("read the server's log: %w", err)
	}
	defer logs.Close()
	text, err := io.ReadAll(logs)
	if err != nil {
		return "", "", fmt.Errorf("read the server's log: %w", err)
	}
	var bound [2]string
	for i, line := range []*regexp.Regexp{clientListening, monitorListening} {
		found := line.FindAllSubmatch(text, -1)
		if len(found) == 0 {
			return "", "", fmt.Errorf("the server logged no line %q; its log:\n%s", line, text)
		}
		bound[i] = string(found[len(found)-1][1])
	}
	monitor := "http://" + bound[1]
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor+"/varz", nil)
	if err != nil {
		return "", "", err
	}
	answer, err := http.DefaultClient.Do(request)
	if err != nil && errors.Is(err, context.DeadlineExceeded) && !deadline.IsZero() {
		return "", "", fmt.Errorf("%s/varz did not answer by %s, the caller's test's deadline less its margin: %w", monitor, deadline.Format(time.RFC3339Nano), err)
	}
	if err != nil {
		return "", "", fmt.Errorf("%s could not be reached from this process (%v): the NATS container runs on its Docker daemon's network (--network host), so the test must run in that network namespace, as with CI's test Docker, the job's own Docker or a rootful Docker on this Linux machine", monitor, err)
	}
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("%s/varz answered %s", monitor, answer.Status)
	}
	return "nats://" + bound[0], monitor, nil
}
