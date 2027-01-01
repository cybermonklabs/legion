package skewpostgres

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	tclog "github.com/testcontainers/testcontainers-go/log"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testbridge"
)

type realDocker struct {
	extra    []testcontainers.ContainerCustomizer
	logger   tclog.Logger
	mu       sync.Mutex
	provider *testcontainers.DockerProvider
}

func (d *realDocker) dockerProvider() (*testcontainers.DockerProvider, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.provider == nil {
		options := []testcontainers.DockerProviderOption{testcontainers.WithDefaultBridgeNetwork(testbridge.DefaultBridge)}
		if d.logger != nil {
			options = append(options, testcontainers.WithLogger(d.logger))
		}
		provider, err := testcontainers.NewDockerProvider(options...)
		if err != nil {
			return nil, err
		}
		d.provider = provider
	}
	return d.provider, nil
}

func (d *realDocker) start(ctx context.Context, r request) (started, error) {
	req := testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:              r.image,
			Name:               r.name,
			Env:                r.env,
			Cmd:                r.cmd,
			HostConfigModifier: r.host,
		},
		Logger: d.logger,
	}
	for _, option := range append([]testcontainers.ContainerCustomizer{testbridge.NoPublish()}, d.extra...) {
		if err := option.Customize(&req); err != nil {
			return nil, err
		}
	}
	provider, err := d.dockerProvider()
	if err != nil {
		return nil, err
	}
	ctr, err := provider.CreateContainer(ctx, req.ContainerRequest)
	if err != nil {
		return nil, err
	}
	if !ctr.IsRunning() {
		if err := ctr.Start(ctx); err != nil {
			return nil, err
		}
	}
	return runningContainer{ctr}, nil
}

func (d *realDocker) withClient(do func(*testcontainers.DockerClient) error) error {
	provider, err := d.dockerProvider()
	if err != nil {
		return err
	}
	cli, ok := provider.Client().(*testcontainers.DockerClient)
	if !ok {
		return errors.New("the Testcontainers provider holds no Testcontainers Docker client")
	}
	return do(cli)
}

func (d *realDocker) daemon(context.Context) (string, error) {
	var host string
	err := d.withClient(func(cli *testcontainers.DockerClient) error {
		host = cli.DaemonHost()
		return nil
	})
	return host, err
}

func (d *realDocker) inspect(ctx context.Context, id string) (container.InspectResponse, error) {
	var info container.InspectResponse
	err := d.withClient(func(cli *testcontainers.DockerClient) error {
		result, err := cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		info = result.Container
		return err
	})
	return info, err
}

func (d *realDocker) imageID(ctx context.Context, image string) (string, error) {
	var id string
	err := d.withClient(func(cli *testcontainers.DockerClient) error {
		result, err := cli.ImageInspect(ctx, image)
		id = result.ID
		return err
	})
	return id, err
}

func (d *realDocker) bridgeAddress(ctx context.Context, name string) (string, error) {
	info, err := d.inspect(ctx, name)
	if err != nil {
		return "", err
	}
	if info.NetworkSettings != nil {
		if endpoint := info.NetworkSettings.Networks[testbridge.DefaultBridge]; endpoint != nil && endpoint.IPAddress.IsValid() {
			return endpoint.IPAddress.String(), nil
		}
	}
	return "", errors.New("the container " + name + " has no address on the Docker network " + testbridge.DefaultBridge)
}

func (d *realDocker) list(ctx context.Context, term, value string) ([]string, error) {
	var names []string
	err := d.withClient(func(cli *testcontainers.DockerClient) error {
		result, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add(term, value)})
		for _, item := range result.Items {
			name := item.ID
			if len(item.Names) > 0 {
				name = strings.TrimPrefix(item.Names[0], "/")
			}
			names = append(names, name)
		}
		return err
	})
	sort.Strings(names)
	return names, err
}

func (d *realDocker) remove(ctx context.Context, name string) error {
	return d.withClient(func(cli *testcontainers.DockerClient) error {
		_, err := cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		if cerrdefs.IsNotFound(err) {
			return errNoContainer
		}
		return err
	})
}

func (d *realDocker) session() string {
	return testcontainers.SessionID()
}

type runningContainer struct {
	ctr testcontainers.Container
}

func (c runningContainer) id() string {
	return c.ctr.GetContainerID()
}

func (c runningContainer) address(ctx context.Context) (string, error) {
	return testbridge.Address(ctx, c.ctr, testbridge.DefaultBridge)
}

func (c runningContainer) logs(ctx context.Context) ([]byte, error) {
	reader, err := c.ctr.Logs(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	return io.ReadAll(io.LimitReader(reader, 1<<20))
}

type pgxDatabase struct{}

func (pgxDatabase) query(ctx context.Context, address, password, statement string) ([][]string, error) {
	config, err := pgx.ParseConfig("host=" + address + " port=5432 user=postgres dbname=postgres sslmode=disable default_query_exec_mode=simple_protocol")
	if err != nil {
		return nil, err
	}
	config.Password = password
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, statement)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var answer [][]string
	for rows.Next() {
		raw := rows.RawValues()
		row := make([]string, len(raw))
		for i, value := range raw {
			row[i] = string(value)
		}
		answer = append(answer, row)
	}
	return answer, rows.Err()
}
