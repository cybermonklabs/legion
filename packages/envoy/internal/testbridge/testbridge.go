// Package testbridge runs a test's container with none of its ports published, and reads the
// address the test dials it at on its Docker network. A port Docker publishes on a host
// port of its own choosing is one its allocator picks, the port after its last choice, without
// asking the kernel whether another program holds it; ten taken ports in a row fail the start,
// "address already in use"
// (docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md). A
// bridged container has a network namespace and an address of its own, so its servers keep their
// fixed ports there and nothing asks this machine for one.
//
// It is the one place the event store's helper (internal/eventstoreimage), the smoke tests, the
// start gate's live tests (startgate), the NATS image rig (internal/testnats and its natsimage
// command) and the Docker canary take this from, so that each container they start publishes
// nothing the same way. It links testcontainers-go, so a package whose test binary starts itself
// again does not import it (docs/testing/containers-a-test-starts.md).
package testbridge

import (
	"context"
	"errors"
	"fmt"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
)

// DefaultBridge is the Docker network a container joins where its request names none.
const DefaultBridge = "bridge"

// NoPublish is a request option under which Docker publishes none of the container's ports.
// Testcontainers turns each port a request exposes, or each port the image declares where the
// request exposes none, into a binding to a host port Docker chooses, in a pre-create hook of its
// own. The pre-create hook NoPublish adds runs after that one and clears the bindings. A request's
// hooks are given no host configuration, so NoPublish wraps the request's host configuration
// modifier, which testcontainers calls with the configuration it then creates the container with,
// and keeps that configuration for its hook.
//
// It calls the modifier the request already holds first, so it goes after the option that sets it
// (testcontainers.WithHostConfigModifier replaces the modifier, and its hook then fails the start).
// Testcontainers applies the request's deprecated host fields (NetworkMode, Resources and the rest)
// only where a request sets no modifier, so a request under NoPublish sets them in its modifier.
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
					return nil
				},
			},
		})
		return nil
	}
}

// Address is the IP address ctr has on the Docker network named network, as Docker reports it at
// the call: a container started again can have another address there.
func Address(ctx context.Context, ctr testcontainers.Container, network string) (string, error) {
	info, err := ctr.Inspect(ctx)
	if err != nil {
		return "", fmt.Errorf("inspect container %s: %w", ctr.GetContainerID(), err)
	}
	if info.NetworkSettings != nil {
		if endpoint := info.NetworkSettings.Networks[network]; endpoint != nil && endpoint.IPAddress != "" {
			return endpoint.IPAddress, nil
		}
	}
	return "", fmt.Errorf("container %s has no address on the Docker network %s", ctr.GetContainerID(), network)
}
