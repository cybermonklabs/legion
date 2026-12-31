package testbridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
)

const DefaultBridge = "bridge"

const reaperOff = "TESTCONTAINERS_RYUK_DISABLED"

// Client asks a container at its address on a Docker network. No proxy of the environment reaches
// that address, and net/http passes a proxy by for a loopback address alone.
var Client = &http.Client{Transport: withoutProxy()}

func withoutProxy() *http.Transport {
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = nil
	return direct
}

func RequireReaperOff(t testing.TB) {
	t.Helper()
	if value := os.Getenv(reaperOff); value != "true" {
		t.Fatalf("%s=%q, so testcontainers-go would start its reaper, Ryuk, whose container publishes a host port Docker chooses: run the test with %s=true, as its Bazel target does (docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md)", reaperOff, value, reaperOff)
	}
}

func NoPublish() testcontainers.CustomizeRequestOption {
	return func(req *testcontainers.GenericContainerRequest) error {
		modify := req.HostConfigModifier
		var kept *container.HostConfig
		req.HostConfigModifier = func(host *container.HostConfig) {
			if modify != nil {
				modify(host)
			}
			kept = host
		}
		req.LifecycleHooks = append(req.LifecycleHooks, testcontainers.ContainerLifecycleHooks{
			PreCreates: []testcontainers.ContainerRequestHook{
				func(context.Context, testcontainers.ContainerRequest) error {
					if kept == nil {
						return errors.New("testbridge.NoPublish kept no host configuration: an option after it replaced the request's host configuration modifier, so Docker would publish the container's ports")
					}
					kept.PortBindings = nil
					kept.PublishAllPorts = false
					return nil
				},
			},
		})
		return nil
	}
}

func Address(ctx context.Context, ctr testcontainers.Container, network string) (string, error) {
	info, err := ctr.Inspect(ctx)
	if err != nil {
		return "", fmt.Errorf("inspect container %s: %w", ctr.GetContainerID(), err)
	}
	if info.NetworkSettings != nil {
		if endpoint := info.NetworkSettings.Networks[network]; endpoint != nil && endpoint.IPAddress.IsValid() {
			return endpoint.IPAddress.String(), nil
		}
	}
	return "", fmt.Errorf("container %s has no address on the Docker network %s", ctr.GetContainerID(), network)
}
