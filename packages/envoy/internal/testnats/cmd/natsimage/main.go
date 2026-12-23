// Command natsimage runs nats-server containers of the published releases for one test binary of
// the daemon module, through the Testcontainers NATS module, and removes them when that binary is
// done with them. The daemon's test binaries start themselves again (internal/daemon's idle rig),
// so they link no testcontainers-go, whose package init each start would pay
// (.github/scripts/testcontainers_links.py says what it costs). This command links it instead,
// and a test binary starts it at most once, on its first container, and keeps it until the binary
// ends (packages/daemon/internal/testnats, container.go).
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

var images = map[string]string{
	"2.10.29": testnats.LegacyImage,
	"2.15.4":  testnats.HubImage,
}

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

var (
	clientListening  = regexp.MustCompile(`Listening for client connections on (\S+:\d+)`)
	monitorListening = regexp.MustCompile(`Starting http monitor on (\S+:\d+)`)
)

func main() { os.Exit(helper.Run(startRelease)) }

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
			config.NanoCPUs = 1_000_000_000
			config.Memory = 512 << 20
		}),
		testbridge.NoPublish(),
		testcontainers.WithLogConsumers(containerlog.To(log)),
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
