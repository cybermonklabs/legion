// Command eventstoreimage runs the event store's servers and its reader in containers for one test
// binary, through Testcontainers, and removes them when that binary is done with them. The test
// binaries of cmd/dispatch and cmd/listener start themselves again, so neither they nor
// Dispatch's event store fixture (internal/dispatch/telemetry/telemetrytest), which they import,
// link testcontainers-go, whose package init each start would pay
// (.github/scripts/testcontainers_links.py says what it costs). This command links it instead,
// and a test binary starts it at most once, on its first store, and keeps it until the binary ends
// (telemetrytest, storeimage.go). It is internal/testnats/cmd/natsimage's shape for the store, and
// both serve internal/containerhelper's lifecycle.
//
// It serves the helper package's service over its standard input and output, which removes every
// container and network it started when that input ends or the command is signalled. A store is a
// Docker network of its own with NATS (the start's configuration, half a CPU and 256 MiB) at
// natsAlias and ClickHouse (the start's server and users configuration, capped at 1 GiB) at
// clickHouseAlias; a start answers once ClickHouse answers /ping. A store of two replicas has two
// ClickHouse servers, each at its own name (replicaNames) and at clickHouseAlias, which Docker's
// DNS resolves to every one that runs, as the deployment's headless Service resolves to both its
// replicas, and one Keeper at keeperAlias (the start's Keeper configuration, half a CPU and 256
// MiB), which a stop or a kill of a server leaves running. An action (act) stops a server, kills
// it, or starts it again on the disk it had, and kills a reader. A reader is Redpanda Connect on a
// store's network or on the host's, its output written to the start's Log file as it comes. A
// Postgres is the server a test of the store runs Dispatch on where its target names no Postgres
// service (a requires-docker target takes none): internal/testpg's container (testpg.StartContainer)
// with CI's connection settings (postgresCommand).
//
// It is a test fixture: nothing deployed runs it. It sits outside internal/dispatch, whose
// packages reach Envoy's internal ones only through its public ones (.golangci-boundaries.yml), so
// it starts testpg's Postgres rather than a copy of it.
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

	"github.com/sjawhar/envoy/internal/containerhelper/containerlog"
	"github.com/sjawhar/envoy/internal/eventstoreimage/helper"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testport/testloopback"
)

// Image is the ClickHouse server the store's tests run: ghcr.io/cybermonklabs/legion/ci, the copy
// of clickhouse-server 26.8.34.13 (.github/ci-images.yaml), the release the transcript store runs.
// keep it a single-line string constant: CI reads it.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:8b28eb09479c36c4533eec7a6268917d04ba3a6fd90e3f4205f70e761b6d7779"

// ReaderImage is the reader the store's tests run where no binary is given:
// ghcr.io/cybermonklabs/legion/ci, the copy of redpandadata/connect 4.123.0 (.github/ci-images.yaml).
// keep it a single-line string constant: CI reads it.
const ReaderImage = "ghcr.io/cybermonklabs/legion/ci@sha256:ab3201976be78c5c3cf96abe4931a208b450cea368ad181c0e3e413429b2fc3e"

// The containers' names on the store's network, where the reader reaches them. Every ClickHouse
// server of a store answers at clickHouseAlias; a store of two replicas names each server also
// by one of replicaNames, its host name, which its replica macro and its interserver host take
// (telemetrytest's clickhouse/replica.xml), and its Keeper keeperAlias.
const (
	natsAlias       = "nats"
	clickHouseAlias = "clickhouse"
	keeperAlias     = "keeper"
)

// replicaNames are the servers of a store of two replicas, in order.
var replicaNames = []string{"clickhouse-1", "clickhouse-2"}

// The files a server of a store of two replicas takes beside the start's server configuration
// (config.d/legion.xml): its replica configuration, merged after that one, and the environment
// variable it reads its server's name from.
const (
	replicaConfigPath = "/etc/clickhouse-server/config.d/replica.xml"
	replicaEnv        = "LEGION_REPLICA"
)

// keeperConfigPath is where the Keeper container reads the start's Keeper configuration.
const keeperConfigPath = "/etc/clickhouse-keeper/keeper.xml"

// readerPort is the container port of the reader's HTTP server on a store's network: the address
// telemetrytest gives it there is 0.0.0.0:4195.
const readerPort = "4195/tcp"

// The containers' limits (docs/testing/containers-a-test-starts.md): ClickHouse capped at 1 GiB,
// as the plan's container is, with telemetrytest's clickhouse/legion.xml sized to fit it, unless a
// start names another cap (StartArgs.ClickHouseMemory); NATS, which holds a few hundred small
// messages, at half a CPU and 256 MiB; the reader, one process reading a few hundred small
// messages, at half a CPU and 256 MiB.
const (
	clickHouseNanoCPUs = 2_000_000_000
	clickHouseMemory   = 1 << 30
	keeperNanoCPUs     = 500_000_000
	keeperMemory       = 256 << 20
	natsNanoCPUs       = 500_000_000
	natsMemory         = 256 << 20
	readerNanoCPUs     = 500_000_000
	readerMemory       = 256 << 20
)

// startDeadline bounds ClickHouse's start until it answers: ClickHouse 26.8 answers /ping within
// about 10 s of its start on a dev box, so a minute and more is a server that will not start.
const startDeadline = 3 * time.Minute

// stopGrace is how long a stop (helper.ActionStop) waits for a server to end after SIGTERM before
// Docker kills it: ClickHouse 26.8 ends within a few seconds of SIGTERM on a dev box once its
// queries end, and the reader's insert, its one query, waits at most 60 s (the reader's
// read_timeout); a server still up at 90 s is killed, as Docker's own stop would kill it.
const stopGrace = 90 * time.Second

// networkRemoval bounds the retries of a store network's removal: removeAll removes a store and
// its reader at once, and Docker refuses to remove a network while the reader's endpoint on it
// stays, which its removal takes a moment to drop.
const networkRemoval = 30 * time.Second

func main() { os.Exit(helper.Run(start, act)) }

// stores is each running store, by the store's id: its network, which a reader of the store
// joins, and its ClickHouse servers by name, which an action stops, kills and starts again; and
// each running reader's container, by the reader's id, which an action kills.
var stores = struct {
	sync.Mutex
	byID    map[string]*runningStore
	readers map[string]*testcontainers.DockerContainer
}{byID: map[string]*runningStore{}, readers: map[string]*testcontainers.DockerContainer{}}

// runningStore is a running store's network and its ClickHouse servers, by name.
type runningStore struct {
	network *testcontainers.DockerNetwork
	servers map[string]*testcontainers.DockerContainer
}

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

// act does args' action to one container of a running start: a server of a store (Store, Server)
// stopped, killed, or started again, after which it answers that server's addresses on the host,
// which Docker picks anew at each start; or a reader (Store, the reader's id) killed.
func act(ctx context.Context, args helper.StartArgs) (helper.StartReply, error) {
	ctr, err := actedOn(args)
	if err != nil {
		return helper.StartReply{}, err
	}
	switch args.Action {
	case helper.ActionStop:
		grace := stopGrace
		return helper.StartReply{}, ctr.Stop(ctx, &grace)
	case helper.ActionKill:
		return helper.StartReply{}, kill(ctx, ctr)
	case helper.ActionStart:
		if _, err := startRetrying("the "+args.What(), func() (struct{}, error) { return struct{}{}, ctr.Start(ctx) }); err != nil {
			return helper.StartReply{}, err
		}
		server, err := serverAddresses(ctx, args.Server, ctr)
		if err != nil {
			return helper.StartReply{}, err
		}
		return helper.StartReply{Servers: []helper.Server{server}}, nil
	}
	return helper.StartReply{}, fmt.Errorf("an action is %s, %s or %s, not %q", helper.ActionStop, helper.ActionKill, helper.ActionStart, args.Action)
}

// actedOn is the container args' action is done to: a server of a running store, or a running
// reader, which takes a kill alone (a reader killed is started anew, as a pod's container is).
func actedOn(args helper.StartArgs) (*testcontainers.DockerContainer, error) {
	stores.Lock()
	defer stores.Unlock()
	switch args.Kind {
	case helper.KindStore:
		store, ok := stores.byID[args.Store]
		if !ok {
			return nil, fmt.Errorf("no store %s of this process runs, so it has no server to %s", args.Store, args.Action)
		}
		ctr, ok := store.servers[args.Server]
		if !ok {
			return nil, fmt.Errorf("the store %s has no server %q", args.Store, args.Server)
		}
		return ctr, nil
	case helper.KindReader:
		if args.Action != helper.ActionKill {
			return nil, fmt.Errorf("a reader takes a %s alone, not a %s: one killed is started anew", helper.ActionKill, args.Action)
		}
		ctr, ok := stores.readers[args.Store]
		if !ok {
			return nil, fmt.Errorf("no reader %s of this process runs, so it has none to kill", args.Store)
		}
		return ctr, nil
	}
	return nil, fmt.Errorf("an action is done to a %s's server or to a %s, not to a %q", helper.KindStore, helper.KindReader, args.Kind)
}

// kill sends ctr's process SIGKILL, as `docker kill` does, and returns once Docker reports it
// ended. testcontainers' Stop sends SIGTERM first, which starts a server's shutdown, so the kill
// goes through testcontainers' Docker client.
func kill(ctx context.Context, ctr *testcontainers.DockerContainer) error {
	docker, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return fmt.Errorf("open Docker's client: %w", err)
	}
	defer docker.Close()
	id := ctr.GetContainerID()
	ended, failed := docker.ContainerWait(ctx, id, container.WaitConditionNotRunning)
	if err := docker.ContainerKill(ctx, id, "SIGKILL"); err != nil {
		return fmt.Errorf("kill %s: %w", id, err)
	}
	select {
	case <-ended:
		return nil
	case err := <-failed:
		return fmt.Errorf("wait for %s to end after its kill: %w", id, err)
	}
}

// limited is a host configuration modifier that sets a container's CPU and memory limits.
func limited(nanoCPUs, memory int64) func(*container.HostConfig) {
	return func(host *container.HostConfig) {
		host.NanoCPUs = nanoCPUs
		host.Memory = memory
	}
}

// startRetrying calls start, which starts what and has removed whatever it started when it fails
// (removedOnFailure), again while Docker refuses the start because a host port it picked to publish
// one of the container's ports is in use (testloopback.AddressInUse), up to testloopback.RetryAddressInUse's
// three calls, and writes each refusal to standard error, which the test binary's output holds
// (telemetrytest, storeimage.go). The containers this command starts publish their ports at
// Docker's default binding, where Docker picks each host port, and another process can hold the
// port it picks. Docker tries ten ports in a row before it refuses (moby v28.5.2,
// libnetwork/drivers/bridge/port_mapping_linux.go, bindHostPorts), and its allocator goes on from
// the last port it tried, so another start tries ten more. On the test-arm64 leg of CI runs
// 50567235157 and 50570316111 a reader's start failed so: "failed to bind host port for
// 0.0.0.0::10.211.0.4:4195/tcp: address already in use". start makes its container's options anew
// on each call, since testcontainers reads a file's reader to its end as it creates the container,
// before Docker refuses the publish (docs/testing/the-fixtures-a-test-takes-rather-than-copies.md).
func startRetrying[S any](what string, start func() (S, error)) (S, error) {
	var started S
	attempt := 0
	err := testloopback.RetryAddressInUse(func() error {
		attempt++
		var err error
		started, err = start()
		if testloopback.AddressInUse(err) {
			fmt.Fprintf(os.Stderr, "eventstoreimage: start %s, attempt %d: Docker refused a host port it picked as in use: %v\n", what, attempt, err)
		}
		return err
	})
	return started, err
}

// removedOnFailure answers a container start's container and error for startRetrying's start: on
// an error it removes the container and answers none.
func removedOnFailure[C testcontainers.Container](ctr C, err error) (C, error) {
	if err != nil {
		var none C
		return none, errors.Join(err, testcontainers.TerminateContainer(ctr))
	}
	return ctr, nil
}

// startStore runs args' NATS and ClickHouse in containers on a network of their own, where a
// reader reaches them at natsAlias and clickHouseAlias, and answers their addresses: one server,
// or, with args.Replicas 2, a Keeper and then two servers that keep their replicated state in it.
func startStore(ctx context.Context, args helper.StartArgs) (helper.StartReply, func() error, error) {
	if args.Replicas < 0 || args.Replicas > len(replicaNames) {
		return helper.StartReply{}, nil, fmt.Errorf("a store has one ClickHouse server or %d replicas, not %d", len(replicaNames), args.Replicas)
	}
	replicated := args.Replicas == len(replicaNames)
	if replicated && (args.ReplicaConfig == "" || args.KeeperConfig == "") {
		return helper.StartReply{}, nil, errors.New("a store of two replicas takes a replica configuration and a Keeper configuration")
	}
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
		delete(stores.byID, bridge.ID)
		stores.Unlock()
		return errors.Join(errs...)
	}
	fail := func(err error) (helper.StartReply, func() error, error) {
		return helper.StartReply{}, nil, errors.Join(err, remove())
	}
	natsContainer, err := startRetrying("the store's NATS", func() (*tcnats.NATSContainer, error) {
		return removedOnFailure(tcnats.Run(ctx, cmp.Or(args.NATSImage, testnats.HubImage), network.WithNetwork([]string{natsAlias}, bridge),
			tcnats.WithConfigFile(strings.NewReader(args.NATSConfig)),
			testcontainers.WithHostConfigModifier(limited(natsNanoCPUs, natsMemory))))
	})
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
	names := []string{clickHouseAlias}
	if replicated {
		names = replicaNames
		keeper, err := startRetrying("the store's Keeper", func() (*testcontainers.DockerContainer, error) {
			return removedOnFailure(testcontainers.Run(ctx, cmp.Or(args.ClickHouseImage, Image),
				network.WithNetwork([]string{keeperAlias}, bridge),
				testcontainers.WithFiles(testcontainers.ContainerFile{Reader: strings.NewReader(args.KeeperConfig), ContainerFilePath: keeperConfigPath, FileMode: 0o644}),
				testcontainers.WithEntrypoint("/usr/bin/clickhouse"),
				testcontainers.WithCmd("keeper", "--config-file="+keeperConfigPath),
				testcontainers.WithHostConfigModifier(limited(keeperNanoCPUs, keeperMemory)),
				// Keeper answers imok to ruok once it serves (four-letter word commands, which its
				// default list allows); the image's bash reaches its port with no client.
				testcontainers.WithWaitStrategy(wait.ForExec([]string{"bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/9181 && printf ruok >&3 && grep -q imok <&3"}).WithStartupTimeout(startDeadline)),
			))
		})
		started = append(started, keeper)
		if err != nil {
			return fail(fmt.Errorf("start the store's Keeper: %w", err))
		}
	}
	running := &runningStore{network: bridge, servers: map[string]*testcontainers.DockerContainer{}}
	for _, name := range names {
		server, err := startServer(ctx, args, bridge, name, replicated)
		started = append(started, server)
		if err != nil {
			return fail(fmt.Errorf("start the store's ClickHouse %s: %w", name, err))
		}
		addresses, err := serverAddresses(ctx, name, server)
		if err != nil {
			return fail(err)
		}
		running.servers[name] = server
		reply.Servers = append(reply.Servers, addresses)
	}
	reply.ClickHouseURL, reply.ClickHouseNative = reply.Servers[0].URL, reply.Servers[0].Native
	stores.Lock()
	stores.byID[bridge.ID] = running
	stores.Unlock()
	return reply, remove, nil
}

// startServer runs one ClickHouse server of args' store on bridge at name: the store's one server,
// or, where replicated, one of its two, also at clickHouseAlias, under its own host name, and
// with the replica configuration, which reads the server's name from replicaEnv.
func startServer(ctx context.Context, args helper.StartArgs, bridge *testcontainers.DockerNetwork, name string, replicated bool) (*testcontainers.DockerContainer, error) {
	return startRetrying("the store's ClickHouse "+name, func() (*testcontainers.DockerContainer, error) {
		aliases := []string{name}
		env := map[string]string{"CLICKHOUSE_SKIP_USER_SETUP": "1"}
		files := []testcontainers.ContainerFile{
			{Reader: strings.NewReader(args.ServerConfig), ContainerFilePath: "/etc/clickhouse-server/config.d/legion.xml", FileMode: 0o644},
			{Reader: strings.NewReader(args.UsersConfig), ContainerFilePath: "/etc/clickhouse-server/users.d/legion.xml", FileMode: 0o644},
		}
		options := []testcontainers.ContainerCustomizer{}
		if replicated {
			aliases = append(aliases, clickHouseAlias)
			env[replicaEnv] = name
			files = append(files, testcontainers.ContainerFile{Reader: strings.NewReader(args.ReplicaConfig), ContainerFilePath: replicaConfigPath, FileMode: 0o644})
			options = append(options, testcontainers.WithConfigModifier(func(config *container.Config) { config.Hostname = name }))
		}
		options = append(options,
			network.WithNetwork(aliases, bridge),
			testcontainers.WithEnv(env),
			testcontainers.WithFiles(files...),
			testcontainers.WithExposedPorts("8123/tcp", "9000/tcp"),
			testcontainers.WithHostConfigModifier(limited(clickHouseNanoCPUs, cmp.Or(args.ClickHouseMemory, clickHouseMemory))),
			testcontainers.WithWaitStrategy(wait.ForHTTP("/ping").WithPort("8123/tcp").WithStartupTimeout(startDeadline)),
		)
		return removedOnFailure(testcontainers.Run(ctx, cmp.Or(args.ClickHouseImage, Image), options...))
	})
}

// serverAddresses are the server name's addresses on the host, as server publishes them now.
func serverAddresses(ctx context.Context, name string, server *testcontainers.DockerContainer) (helper.Server, error) {
	addresses := helper.Server{Name: name}
	var err error
	if addresses.URL, err = server.PortEndpoint(ctx, "8123/tcp", "http"); err != nil {
		return helper.Server{}, fmt.Errorf("read the address of the store's ClickHouse %s: %w", name, err)
	}
	if addresses.Native, err = server.PortEndpoint(ctx, "9000/tcp", ""); err != nil {
		return helper.Server{}, fmt.Errorf("read the native address of the store's ClickHouse %s: %w", name, err)
	}
	return addresses, nil
}

// removeNetwork removes a store's network, trying again within networkRemoval while Docker refuses
// it, since a reader of the store being removed at the same moment may still hold an endpoint on
// it.
func removeNetwork(bridge *testcontainers.DockerNetwork) error {
	deadline := time.Now().Add(networkRemoval)
	for {
		err := bridge.Remove(context.Background())
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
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
		testcontainers.WithLogConsumers(containerlog.To(log)),
		testcontainers.WithEnv(args.Env),
	}
	if args.Store != "" {
		stores.Lock()
		store, ok := stores.byID[args.Store]
		stores.Unlock()
		if !ok {
			return helper.StartReply{}, nil, fmt.Errorf("no store %s of this process runs, so its reader has no network to join", args.Store)
		}
		options = append(options, network.WithNetwork([]string{"reader"}, store.network), testcontainers.WithExposedPorts(readerPort))
	} else {
		host = func(hostConfig *container.HostConfig) {
			limited(readerNanoCPUs, readerMemory)(hostConfig)
			hostConfig.NetworkMode = "host"
		}
	}
	options = append(options, testcontainers.WithHostConfigModifier(host))
	image := cmp.Or(args.ReaderImage, ReaderImage)
	// The options hold no reader a start consumes (the configuration is a host file's path), so each
	// start takes them as they are.
	reader, err := startRetrying("the reader's container from "+image, func() (*testcontainers.DockerContainer, error) {
		return removedOnFailure(testcontainers.Run(ctx, image, options...))
	})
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
	stores.Lock()
	stores.readers[reply.ID] = reader
	stores.Unlock()
	return reply, func() error {
		stores.Lock()
		delete(stores.readers, reply.ID)
		stores.Unlock()
		return testcontainers.TerminateContainer(reader)
	}, nil
}

// postgresCommand is the server command of a Postgres start: the connection and extension settings
// of every CI lane's Postgres (bazel/postgres/pg_server.sh, and .github/scripts/
// postgres-service-settings.sh), since the tests that take this server run Dispatch processes,
// which refuse a server that allows fewer than testlimits.FullSizeServerConnections beyond its
// superuser reserve (testlimits.PoolBudget): 1255 is the ceiling those servers allow, with room
// above that number and Postgres's reserve of 3, which
// TestThePostgresStartAllowsDispatchsTestProcesses checks. testpg's container takes its image's
// default of 100, as its own tests need no more.
var postgresCommand = []string{
	"postgres",
	"-c", "max_connections=1255",
	"-c", "max_prepared_transactions=10",
	"-c", "shared_preload_libraries=pg_textsearch",
	"-c", "pg_textsearch.compress_segments=off",
}

// startPostgres runs testpg's Postgres (testpg.StartContainer) from the image args name, ""
// for testpg.Image (testpg.ImageFor, which refuses a loaded tag of another image), with
// postgresCommand, and answers its postgres database's loopback connection URL.
func startPostgres(ctx context.Context, args helper.StartArgs) (helper.StartReply, func() error, error) {
	image, err := testpg.ImageFor(args.PostgresImage)
	if err != nil {
		return helper.StartReply{}, nil, err
	}
	server, err := startRetrying("Postgres from "+image, func() (testpg.Server, error) {
		return testpg.StartContainer(ctx, image, postgresCommand...)
	})
	if err != nil {
		return helper.StartReply{}, nil, err
	}
	return helper.StartReply{ID: server.ID, PostgresURL: server.URL}, server.Remove, nil
}
