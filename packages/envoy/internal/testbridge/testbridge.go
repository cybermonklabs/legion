package testbridge

import (
	"context"
	"errors"
	"fmt"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
)

const DefaultBridge = "bridge"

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
		if endpoint := info.NetworkSettings.Networks[network]; endpoint != nil && endpoint.IPAddress != "" {
			return endpoint.IPAddress, nil
		}
	}
	return "", fmt.Errorf("container %s has no address on the Docker network %s", ctr.GetContainerID(), network)
}
