//go:build natslive

package testnats

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testport"
)

const imageConfigPath = "/etc/nats/nats-server.conf"

var (
	clientListening  = regexp.MustCompile(`Listening for client connections on (\S+:\d+)`)
	monitorListening = regexp.MustCompile(`Starting http monitor on (\S+:\d+)`)
)

// StartImageConfig runs image as a NATS test container whose whole configuration is config, at
// /etc/nats/nats-server.conf, with the arguments -c /etc/nats/nats-server.conf and then serverArgs
// (so -js for JetStream), removed when the test ends (even when its start fails). It returns the
// container with its client URL once the server answers a client with no credential (awaitAuth):
// with anonymous false, by refusing it; with anonymous true, by admitting it, as a configuration
// naming a no_auth_user makes it. Both official image variants take arguments that start with a
// flag as nats-server's own. Its address is startImage's.
func StartImageConfig(t testing.TB, image, config string, serverArgs []string, anonymous bool) (*tcnats.NATSContainer, string) {
	t.Helper()
	ctr, uri := startImage(t, image, config, serverArgs)
	awaitAuth(t, uri, anonymous)
	return ctr, uri
}

func StartImageReady(t testing.TB, image, config string, serverArgs []string, options ...testcontainers.ContainerCustomizer) (*tcnats.NATSContainer, string) {
	t.Helper()
	return startImage(t, image, config, serverArgs, options...)
}

func ImageMonitor(t testing.TB, ctr *tcnats.NATSContainer) string {
	t.Helper()
	return "http://" + loggedAddress(t, ctr, monitorListening, "monitoring")
}

func StartImageIsolated(t testing.TB, image, config string, serverArgs []string) *tcnats.NATSContainer {
	t.Helper()
	ctr, err := tcnats.Run(context.Background(), image, imageStart(config, serverArgs, "", left(t))...)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start NATS on %s on Docker's default bridge network: %v", image, err)
	}
	return ctr
}

const imageStoreDir = "/data"

// ImageStore is a Docker volume of t's own, removed when t ends, as the options that make an image
// server keep its JetStream store there (StartImageReady's options). A test that changes a
// server's configuration over the same store stops the first container and starts a fresh one on
// the same store, on a fresh address, rather than start the stopped one again (StartImageReady says
// why).
func ImageStore(t testing.TB) []testcontainers.ContainerCustomizer {
	t.Helper()
	name := "testnats-store-" + rand.Text()
	t.Cleanup(func() {
		provider, err := testcontainers.NewDockerProvider()
		if err != nil {
			t.Errorf("remove the store volume %s: %v", name, err)
			return
		}
		defer func() {
			if err := provider.Close(); err != nil {
				t.Errorf("close the Docker provider that removes the store volume %s: %v", name, err)
			}
		}()
		if err := provider.Client().VolumeRemove(context.Background(), name, true); err != nil {
			t.Errorf("remove the store volume %s: %v", name, err)
		}
	})
	return []testcontainers.ContainerCustomizer{
		testcontainers.WithMounts(testcontainers.VolumeMount(name, imageStoreDir)),
		testcontainers.WithCmdArgs("-sd", imageStoreDir),
	}
}

func startImage(t testing.TB, image, config string, serverArgs []string, options ...testcontainers.ContainerCustomizer) (*tcnats.NATSContainer, string) {
	t.Helper()
	args := append(append([]string(nil), serverArgs...), "-a", testport.LoopbackIP().String(), "-p", "-1")
	ctr, err := tcnats.Run(context.Background(), image, append(imageStart(config, args, "host", left(t)), options...)...)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start NATS on %s: %v", image, err)
	}
	address := loggedAddress(t, ctr, clientListening, "client")
	reachable(t, address)
	return ctr, "nats://" + address
}

func imageStart(config string, args []string, network container.NetworkMode, ready time.Duration) []testcontainers.ContainerCustomizer {
	return []testcontainers.ContainerCustomizer{
		testcontainers.WithCmd(append([]string{"-c", imageConfigPath}, args...)...),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(config),
			ContainerFilePath: imageConfigPath,
			FileMode:          0o644,
		}),
		testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.NetworkMode = network
			hostConfig.NanoCPUs = 1_000_000_000
			hostConfig.Memory = 512 << 20
		}),
		testbridge.NoPublish(),
		testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
	}
}

func loggedAddress(t testing.TB, ctr testcontainers.Container, line *regexp.Regexp, what string) string {
	t.Helper()
	logs, err := ctr.Logs(context.Background())
	if err != nil {
		t.Fatalf("read the log of NATS container %s for its %s address: %v", ctr.GetContainerID(), what, err)
	}
	defer logs.Close()
	text, err := io.ReadAll(logs)
	if err != nil {
		t.Fatalf("read the log of NATS container %s for its %s address: %v", ctr.GetContainerID(), what, err)
	}
	found := line.FindAllSubmatch(text, -1)
	if len(found) == 0 {
		t.Fatalf("the server of NATS container %s logged no line %q, so its %s address is unknown; its log:\n%s", ctr.GetContainerID(), line, what, text)
	}
	return string(found[len(found)-1][1])
}

func reachable(t testing.TB, address string) {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: left(t)}).Dial("tcp", address)
	if err != nil {
		t.Fatalf("%s could not be reached from this process (%v): the NATS container runs on its Docker daemon's network (--network host), so the test must run in that network namespace, as with CI's test Docker, the job's own Docker or a rootful Docker on this Linux machine", address, err)
	}
	_ = conn.Close()
}
