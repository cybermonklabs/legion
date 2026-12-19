// Command storeimage runs the event store's servers and its reader in containers for one test
// binary, through Testcontainers, and removes them when that binary is done with them. The test
// binaries of cmd/dispatch and cmd/listener start themselves again, so neither they nor
// telemetrytest, which they import, link testcontainers-go, whose package init each start would
// pay (.github/scripts/testcontainers_links.py says what it costs). This command links it instead,
// and a test binary starts it at most once, on its first store, and keeps it until the binary ends
// (telemetrytest, storeimage.go). It is internal/testnats/cmd/natsimage's shape for the store.
//
// It serves the helper package's service over its standard input and output, which removes every
// container and network it started when that input ends or the command is signalled. A store is a
// Docker network of its own with NATS (the start's configuration, half a CPU and 256 MiB) at
// natsAlias and ClickHouse (the start's server and users configuration, capped at 1 GiB) at
// clickHouseAlias; a start answers once ClickHouse answers /ping. A reader is Redpanda Connect on
// a store's network or on the host's, its output written to the start's Log file as it comes. A
// Postgres is the server a test of the store runs Dispatch on where its target names no Postgres
// service (a requires-docker target takes none): internal/testpg's container, its settings copied.
//
// It is a test fixture: nothing deployed runs it, and it lives under telemetrytest so nothing
// outside this module imports it.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest/cmd/storeimage/helper"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Image is the ClickHouse server the store's tests run: ghcr.io/cybermonklabs/legion/ci, the copy
// of clickhouse-server 26.8.34.13 (.github/ci-images.yaml), the release the transcript store runs.
// keep it a single-line string constant: CI reads it.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:8b28eb09479c36c4533eec7a6268917d04ba3a6fd90e3f4205f70e761b6d7779"

// ReaderImage is the reader the store's tests run where no binary is given:
// ghcr.io/cybermonklabs/legion/ci, the copy of redpandadata/connect 4.123.0 (.github/ci-images.yaml).
// keep it a single-line string constant: CI reads it.
const ReaderImage = "ghcr.io/cybermonklabs/legion/ci@sha256:ab3201976be78c5c3cf96abe4931a208b450cea368ad181c0e3e413429b2fc3e"

// PostgresImage is the Postgres a Postgres start runs: CI's Postgres service, PostgreSQL 18.6 with
// pgvector 0.8.7 and pg_textsearch 1.5.1 preloaded (.github/ci-images.yaml's pgvector-textsearch
// row), the image internal/testpg starts (testpg.Image), copied here because Dispatch reaches
// Envoy's internal packages only through its public ones (.golangci-boundaries.yml). keep it a
// single-line string constant: CI reads it.
const PostgresImage = "ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6"

// The containers' names on the store's network, where the reader reaches them.
const (
	natsAlias       = "nats"
	clickHouseAlias = "clickhouse"
)

// readerPort is the container port of the reader's HTTP server on a store's network: the address
// telemetrytest gives it there is 0.0.0.0:4195.
const readerPort = "4195/tcp"

// The containers' limits (docs/testing/containers-a-test-starts.md): ClickHouse capped at 1 GiB,
// as the plan's container is, with telemetrytest's clickhouse/legion.xml sized to fit it; NATS,
// which holds a few hundred small messages, at half a CPU and 256 MiB; the reader, one process
// reading a few hundred small messages, at half a CPU and 256 MiB.
const (
	clickHouseNanoCPUs = 2_000_000_000
	clickHouseMemory   = 1 << 30
	natsNanoCPUs       = 500_000_000
	natsMemory         = 256 << 20
	readerNanoCPUs     = 500_000_000
	readerMemory       = 256 << 20
)

// startDeadline bounds ClickHouse's start until it answers: ClickHouse 26.8 answers /ping within
// about 10 s of its start on a dev box, so a minute and more is a server that will not start.
const startDeadline = 3 * time.Minute

// networkRemoval bounds the retries of a store network's removal: removeAll removes a store and
// its reader at once, and Docker refuses to remove a network while the reader's endpoint on it
// stays, which its removal takes a moment to drop.
const networkRemoval = 30 * time.Second

func main() { os.Exit(helper.Run(start)) }

// stores is each running store's network, by the store's id, which a reader of the store joins.
var stores = struct {
	sync.Mutex
	networks map[string]*testcontainers.DockerNetwork
}{networks: map[string]*testcontainers.DockerNetwork{}}

// start runs args' store, reader or Postgres.
func start(ctx context.Context, args helper.StartArgs, log *os.File) (helper.StartReply, func() error, error) {
	switch args.Kind {
	case helper.KindStore:
		return startStore(ctx, args)
	case helper.KindReader:
		return startReader(ctx, args, log)
	case helper.KindPostgres:
		return startPostgres(ctx, args)
	}
	return helper.StartReply{}, nil, fmt.Errorf("a start runs a %s, a %s or a %s, not %q", helper.KindStore, helper.KindReader, helper.KindPostgres, args.Kind)
}

// limited is a host configuration modifier that sets a container's CPU and memory limits.
func limited(nanoCPUs, memory int64) func(*container.HostConfig) {
	return func(host *container.HostConfig) {
		host.NanoCPUs = nanoCPUs
		host.Memory = memory
	}
}

// startStore runs args' NATS and ClickHouse in containers on a network of their own, where a
// reader reaches them at natsAlias and clickHouseAlias, and answers their addresses.
func startStore(ctx context.Context, args helper.StartArgs) (helper.StartReply, func() error, error) {
	bridge, err := network.New(ctx)
	if err != nil {
		return helper.StartReply{}, nil, fmt.Errorf("make the store's network: %w", err)
	}
	var started []testcontainers.Container
	remove := func() error {
		var errs []error
		for _, ctr := range started {
			errs = append(errs, testcontainers.TerminateContainer(ctr))
		}
		errs = append(errs, removeNetwork(bridge))
		stores.Lock()
		delete(stores.networks, bridge.ID)
		stores.Unlock()
		return errors.Join(errs...)
	}
	fail := func(err error) (helper.StartReply, func() error, error) {
		return helper.StartReply{}, nil, errors.Join(err, remove())
	}
	natsContainer, err := tcnats.Run(ctx, cmp.Or(args.NATSImage, testnats.HubImage), network.WithNetwork([]string{natsAlias}, bridge),
		tcnats.WithConfigFile(strings.NewReader(args.NATSConfig)),
		testcontainers.WithHostConfigModifier(limited(natsNanoCPUs, natsMemory)))
	started = append(started, natsContainer)
	if err != nil {
		return fail(fmt.Errorf("start the store's NATS: %w", err))
	}
	reply := helper.StartReply{
		ID:                bridge.ID,
		NetworkNATSURL:    "nats://" + net.JoinHostPort(natsAlias, "4222"),
		NetworkClickHouse: net.JoinHostPort(clickHouseAlias, "9000"),
	}
	if reply.NATSURL, err = natsContainer.ConnectionString(ctx); err != nil {
		return fail(fmt.Errorf("read the store's NATS address: %w", err))
	}
	clickHouse, err := testcontainers.Run(ctx, cmp.Or(args.ClickHouseImage, Image),
		network.WithNetwork([]string{clickHouseAlias}, bridge),
		testcontainers.WithEnv(map[string]string{"CLICKHOUSE_SKIP_USER_SETUP": "1"}),
		testcontainers.WithFiles(
			testcontainers.ContainerFile{Reader: strings.NewReader(args.ServerConfig), ContainerFilePath: "/etc/clickhouse-server/config.d/legion.xml", FileMode: 0o644},
			testcontainers.ContainerFile{Reader: strings.NewReader(args.UsersConfig), ContainerFilePath: "/etc/clickhouse-server/users.d/legion.xml", FileMode: 0o644},
		),
		testcontainers.WithExposedPorts("8123/tcp", "9000/tcp"),
		testcontainers.WithHostConfigModifier(limited(clickHouseNanoCPUs, clickHouseMemory)),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/ping").WithPort("8123/tcp").WithStartupTimeout(startDeadline)),
	)
	started = append(started, clickHouse)
	if err != nil {
		return fail(fmt.Errorf("start the store's ClickHouse: %w", err))
	}
	if reply.ClickHouseURL, err = clickHouse.PortEndpoint(ctx, "8123/tcp", "http"); err != nil {
		return fail(fmt.Errorf("read the store's ClickHouse address: %w", err))
	}
	if reply.ClickHouseNative, err = clickHouse.PortEndpoint(ctx, "9000/tcp", ""); err != nil {
		return fail(fmt.Errorf("read the store's ClickHouse native address: %w", err))
	}
	stores.Lock()
	stores.networks[bridge.ID] = bridge
	stores.Unlock()
	return reply, remove, nil
}

// removeNetwork removes a store's network, trying again within networkRemoval while Docker refuses
// it, since a reader of the store being removed at the same moment may still hold an endpoint on
// it. The command has no test deadline, so the wait (testwait.InHelper) ends at networkRemoval.
func removeNetwork(bridge *testcontainers.DockerNetwork) error {
	deadline := time.Now().Add(networkRemoval)
	var err error
	waitErr := testwait.InHelper("storeimage", "Docker to remove the store's network "+bridge.Name, func() bool {
		err = bridge.Remove(context.Background())
		return err == nil || time.Now().After(deadline)
	})
	return errors.Join(err, waitErr)
}

// startReader runs args' reader on args' configuration file, its output appended to log: on the
// network of the store args name, where it reaches the servers by their aliases, or, where args
// name no store, on the host's.
func startReader(ctx context.Context, args helper.StartArgs, log *os.File) (helper.StartReply, func() error, error) {
	if log == nil {
		return helper.StartReply{}, nil, errors.New("a reader's start names the file its output goes to (Log)")
	}
	host := limited(readerNanoCPUs, readerMemory)
	options := []testcontainers.ContainerCustomizer{
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: args.ReaderConfig, ContainerFilePath: "/connect.yaml", FileMode: 0o644}),
		testcontainers.WithCmd("run", "/connect.yaml"),
		testcontainers.WithLogConsumers(&logTo{file: log}),
		testcontainers.WithEnv(args.Env),
	}
	if args.Store != "" {
		stores.Lock()
		bridge, ok := stores.networks[args.Store]
		stores.Unlock()
		if !ok {
			return helper.StartReply{}, nil, fmt.Errorf("no store %s of this process runs, so its reader has no network to join", args.Store)
		}
		options = append(options, network.WithNetwork([]string{"reader"}, bridge), testcontainers.WithExposedPorts(readerPort))
	} else {
		host = func(hostConfig *container.HostConfig) {
			limited(readerNanoCPUs, readerMemory)(hostConfig)
			hostConfig.NetworkMode = "host"
		}
	}
	options = append(options, testcontainers.WithHostConfigModifier(host))
	image := cmp.Or(args.ReaderImage, ReaderImage)
	reader, err := testcontainers.Run(ctx, image, options...)
	reply := helper.StartReply{}
	if err == nil {
		reply.ID = reader.GetContainerID()
		if args.Store != "" {
			reply.Address, err = reader.PortEndpoint(ctx, readerPort, "")
		}
	}
	if err != nil {
		return helper.StartReply{}, nil, errors.Join(fmt.Errorf("start the reader's container from %s: %w", image, err), testcontainers.TerminateContainer(reader))
	}
	return reply, func() error { return testcontainers.TerminateContainer(reader) }, nil
}

// postgresImage is the image a Postgres start runs: PostgresImage, or the tag args name, which a
// requires-docker target's Docker holds PostgresImage under (LEGION_TEST_PG_IMAGE, as testpg reads
// it): a loaded tarball records no registry digest, so PostgresImage would make that Docker pull,
// which it cannot. A tag ends in the first eight hex of its row's digest (bazel/images/tags.bzl);
// one that does not end in PostgresImage's names another image, and is refused, as testpg refuses
// it.
func postgresImage(loaded string) (string, error) {
	if loaded == "" {
		return PostgresImage, nil
	}
	if want := "-" + PostgresImage[strings.LastIndex(PostgresImage, ":")+1:][:8]; !strings.HasSuffix(loaded, want) {
		return "", fmt.Errorf("the Postgres image %s does not end in %s, the start of PostgresImage's digest: the target loads another image than PostgresImage (%s)", loaded, want, PostgresImage)
	}
	return loaded, nil
}

// postgresCommand is the server command of a Postgres start: the connection and extension settings
// of every CI lane's Postgres (bazel/postgres/pg_server.sh, and .github/scripts/
// postgres-service-settings.sh), since the tests that take this server run Dispatch processes,
// which refuse a server that allows fewer than testlimits.FullSizeServerConnections beyond its
// superuser reserve (testlimits.PoolBudget): 1055 is that number with Postgres's reserve of 3, as
// on those servers. testpg's container takes its image's default of 100, as its own tests need no
// more.
var postgresCommand = []string{
	"postgres",
	"-c", "max_connections=1055",
	"-c", "max_prepared_transactions=10",
	"-c", "shared_preload_libraries=pg_textsearch",
	"-c", "pg_textsearch.compress_segments=off",
}

// startPostgres runs args' Postgres as testpg starts its own (testpg's containerURL, its settings
// copied but its command, postgresCommand), waits for it to finish its first initialization and be
// ready again, and answers its postgres database's loopback connection URL.
func startPostgres(ctx context.Context, args helper.StartArgs) (helper.StartReply, func() error, error) {
	image, err := postgresImage(args.PostgresImage)
	if err != nil {
		return helper.StartReply{}, nil, err
	}
	postgres, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        image,
			Cmd:          postgresCommand,
			ExposedPorts: []string{"5432/tcp"},
			Env:          map[string]string{"POSTGRES_PASSWORD": "test"},
			// The data directory's parent on tmpfs leaves no anonymous volume behind (the image
			// declares one at /var/lib/postgresql, and its PostgreSQL 18 entrypoint refuses a mount at
			// the old /var/lib/postgresql/data), and with it the server fits in two CPUs and 2 GiB, as
			// every container the repository's tests start is capped on a shared host; tmpfs counts
			// against that memory.
			Tmpfs:              map[string]string{"/var/lib/postgresql": "rw"},
			HostConfigModifier: limited(2_000_000_000, 2<<30),
			WaitingFor:         wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
		},
		Started: true,
	})
	if err != nil {
		return helper.StartReply{}, nil, errors.Join(fmt.Errorf("start Postgres from %s: %w", image, err), testcontainers.TerminateContainer(postgres))
	}
	remove := func() error { return testcontainers.TerminateContainer(postgres) }
	endpoint, err := postgres.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		return helper.StartReply{}, nil, errors.Join(fmt.Errorf("read Postgres's address: %w", err), remove())
	}
	return helper.StartReply{ID: postgres.GetContainerID(), PostgresURL: "postgres://postgres:test@" + endpoint + "/postgres?sslmode=disable"}, remove, nil
}

// logTo appends a container's output to its file as it comes.
type logTo struct {
	mu   sync.Mutex
	file *os.File
}

func (l *logTo) Accept(line testcontainers.Log) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.file.Write(line.Content)
}
