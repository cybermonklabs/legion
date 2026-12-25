//go:build natslive

package testnats

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testport"
)

const imageClientPort nat.Port = "4222/tcp"

const imageConfigPath = "/etc/nats/nats-server.conf"

const imageStartTries = 5

// hubImageEnv names the tag under which a requires-docker target loads HubImage's pull, the entry
// of //bazel/images:ci_nats_2_15_4_alpine in bazel/images/tags.bzl, which the target passes in env.
const hubImageEnv = "LEGION_TEST_NATS_HUB_IMAGE"

// LoadedHubImage is the image a test starts for HubImage: the tag hubImageEnv names where it is
// set, since a target's Docker cannot pull and a loaded image records no registry digest, and
// HubImage otherwise. It fails t on a tag that does not end in the first eight hex digits of
// HubImage's digest, which bazel/images/tags.bzl gives a tag of another pull.
func LoadedHubImage(t testing.TB) string {
	t.Helper()
	loaded := os.Getenv(hubImageEnv)
	if loaded == "" {
		return HubImage
	}
	if want := "-" + HubImage[strings.LastIndex(HubImage, ":")+1:][:8]; !strings.HasSuffix(loaded, want) {
		t.Fatalf("%s is %s, which does not end in %s, the start of HubImage's digest: the target loads another image than HubImage (%s)", hubImageEnv, loaded, want, HubImage)
	}
	return loaded
}

func startImage(t testing.TB, image, config string, serverArgs []string) string {
	t.Helper()
	local, err := localDaemon(context.Background())
	if err != nil {
		t.Fatalf("find where the Docker daemon publishes a container's ports: %v", err)
	}
	publishOn := testport.LoopbackPorts
	if !local {
		publishOn = func(n int) (string, []int, error) { return "", make([]int, n), nil }
	}
	var refused []string
	before := func() string {
		if len(refused) == 0 {
			return ""
		}
		return "\nafter Docker refused, as in use:\n" + strings.Join(refused, "\n")
	}
	for range imageStartTries {
		host, ports, err := publishOn(1)
		if err != nil {
			t.Fatalf("choose a loopback port to publish NATS on: %v%s", err, before())
		}
		address := "Docker's default binding"
		if host != "" {
			address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
		}
		ctr, err := startImageAt(image, config, serverArgs, host, ports[0], left(t))
		if testport.AddressInUse(err) {
			refused = append(refused, fmt.Sprintf("%s: %v", address, errors.Join(err, testcontainers.TerminateContainer(ctr))))
			continue
		}
		testcontainers.CleanupContainer(t, ctr)
		if err != nil {
			t.Fatalf("start NATS on %s at %s: %v%s", image, address, err, before())
		}
		return imageURL(t, ctr)
	}
	t.Fatalf("start NATS on %s: Docker refused every one of %d published addresses as in use:\n%s", image, imageStartTries, strings.Join(refused, "\n"))
	return ""
}

func startImageAt(image, config string, serverArgs []string, host string, port int, ready time.Duration) (*tcnats.NATSContainer, error) {
	return tcnats.Run(context.Background(), image,
		testcontainers.WithCmd(append([]string{"-c", imageConfigPath}, serverArgs...)...),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(config),
			ContainerFilePath: imageConfigPath,
			FileMode:          0o644,
		}),
		testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.NanoCPUs = 1_000_000_000
			hostConfig.Memory = 512 << 20
			if host == "" {
				return
			}
			if hostConfig.PortBindings == nil {
				hostConfig.PortBindings = nat.PortMap{}
			}
			hostConfig.PortBindings[imageClientPort] = []nat.PortBinding{{HostIP: host, HostPort: strconv.Itoa(port)}}
		}),
		testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
	)
}

func localDaemon(ctx context.Context) (local bool, err error) {
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, provider.Close()) }()
	host, err := provider.DaemonHost(ctx)
	if err != nil {
		return false, err
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback()), nil
}

func imageURL(t testing.TB, ctr *tcnats.NATSContainer) string {
	t.Helper()
	ctx := context.Background()
	info, err := ctr.Inspect(ctx)
	if err != nil {
		t.Fatalf("inspect the NATS container: %v", err)
	}
	if info.NetworkSettings == nil || len(info.NetworkSettings.Ports[imageClientPort]) == 0 {
		t.Fatalf("the NATS container publishes no %s", imageClientPort)
	}
	binding := info.NetworkSettings.Ports[imageClientPort][0]
	host := binding.HostIP
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		if host, err = ctr.Host(ctx); err != nil {
			t.Fatalf("read the Docker daemon's host: %v", err)
		}
	}
	return "nats://" + net.JoinHostPort(host, binding.HostPort)
}
