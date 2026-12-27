//go:build natslive

package testnats

import (
	"context"
	"errors"
	"net"

	"github.com/docker/go-connections/nat"
	"github.com/testcontainers/testcontainers-go"
)

const imageClientPort nat.Port = "4222/tcp"

const imageStartTries = 5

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
