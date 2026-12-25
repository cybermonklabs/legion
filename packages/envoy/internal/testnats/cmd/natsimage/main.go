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

const monitorPort = "8222/tcp"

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
		testcontainers.WithCmdArgs("-m", "8222"),
		testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
			config.NanoCPUs = 1_000_000_000
			config.Memory = 512 << 20
		}),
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
