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
// store's network or on the host's, its output written to the start's Log file as it comes. No
// container publishes a port (testbridge.NoPublish): a start, and an action that starts a server
// again, answers each server's own address on the store's network, where the test dials it, and
// the reader reaches the servers by their aliases there.
//
// It is a test fixture: nothing deployed runs it. It sits outside internal/dispatch, whose
// packages reach Envoy's internal ones only through its public ones (.golangci-boundaries.yml), so
// it takes internal/testnats' and internal/testbridge's own.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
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
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testnats"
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

// The ports the servers listen on in their containers: NATS's client port, ClickHouse's HTTP and
// native interfaces, and the reader's HTTP server, at the address telemetrytest gives it on a
// store's network, 0.0.0.0:4195.
const (
	natsPort             = "4222"
	clickHouseHTTPPort   = "8123"
	clickHouseNativePort = "9000"
	readerPort           = "4195"
)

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

// startDeadline bounds a ClickHouse server's start until it answers /ping, and the Keeper's until
// it answers ruok. It is the 60 s that testcontainers' WithWaitStrategy puts on every wait it is
// given (testcontainers-go v0.41.0, options.go), the bound the store's NATS start keeps, and no
// measurement of ClickHouse's start sets a longer one: ClickHouse 26.8 answers /ping within about
// 10 s of its start on a dev box.
const startDeadline = 60 * time.Second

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

// start runs args' store or reader.
func start(ctx context.Context, args helper.StartArgs, log *os.File) (helper.StartReply, func() error, error) {
	switch args.Kind {
	case helper.KindStore:
		return startStore(ctx, args)
	case helper.KindReader:
		return startReader(ctx, args, log)
	}
	return helper.StartReply{}, nil, fmt.Errorf("a start runs a %s or a %s, not %q", helper.KindStore, helper.KindReader, args.Kind)
}

// act does args' action to one container of a running start: a server of a store (Store, Server)
// stopped, killed, or started again, after which it answers that server's addresses at its own
// address on the store's network, which Docker can assign anew at each start; or a reader (Store,
// the reader's id) killed.
func act(ctx context.Context, args helper.StartArgs) (helper.StartReply, error) {
	ctr, bridge, err := actedOn(args)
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
		if err := ctr.Start(ctx); err != nil {
			return helper.StartReply{}, err
		}
		server, err := serverAddresses(ctx, args.Server, ctr, bridge)
		if err != nil {
			return helper.StartReply{}, err
		}
		return helper.StartReply{Servers: []helper.Server{server}}, nil
	}
	return helper.StartReply{}, fmt.Errorf("an action is %s, %s or %s, not %q", helper.ActionStop, helper.ActionKill, helper.ActionStart, args.Action)
}

// actedOn is the container args' action is done to, with the network of its store: a server of a
// running store, or a running reader, which takes a kill alone (a reader killed is started anew,
// as a pod's container is) and is answered with no network.
func actedOn(args helper.StartArgs) (*testcontainers.DockerContainer, *testcontainers.DockerNetwork, error) {
	stores.Lock()
	defer stores.Unlock()
	switch args.Kind {
	case helper.KindStore:
		store, ok := stores.byID[args.Store]
		if !ok {
			return nil, nil, fmt.Errorf("no store %s of this process runs, so it has no server to %s", args.Store, args.Action)
		}
		ctr, ok := store.servers[args.Server]
		if !ok {
			return nil, nil, fmt.Errorf("the store %s has no server %q", args.Store, args.Server)
		}
		return ctr, store.network, nil
	case helper.KindReader:
		if args.Action != helper.ActionKill {
			return nil, nil, fmt.Errorf("a reader takes a %s alone, not a %s: one killed is started anew", helper.ActionKill, args.Action)
		}
		ctr, ok := stores.readers[args.Store]
		if !ok {
			return nil, nil, fmt.Errorf("no reader %s of this process runs, so it has none to kill", args.Store)
		}
		return ctr, nil, nil
	}
	return nil, nil, fmt.Errorf("an action is done to a %s's server or to a %s, not to a %q", helper.KindStore, helper.KindReader, args.Kind)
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

// startStore runs args' NATS and ClickHouse in containers on a network of their own, where a
// reader reaches them at natsAlias and clickHouseAlias, and answers their addresses there: one
// server, or, with args.Replicas 2, a Keeper and then two servers that keep their replicated state
// in it.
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
	natsContainer, err := tcnats.Run(ctx, cmp.Or(args.NATSImage, testnats.HubImage), network.WithNetwork([]string{natsAlias}, bridge),
		tcnats.WithConfigFile(strings.NewReader(args.NATSConfig)),
		testcontainers.WithHostConfigModifier(limited(natsNanoCPUs, natsMemory)),
		testbridge.NoPublish(),
		// The line nats-server logs once its listeners are up, in place of the NATS module's own
		// wait, a dial of a published client port.
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")))
	started = append(started, natsContainer)
	if err != nil {
		return fail(fmt.Errorf("start the store's NATS: %w", err))
	}
	natsAddress, err := testbridge.Address(ctx, natsContainer, bridge.Name)
	if err != nil {
		return fail(fmt.Errorf("read the store's NATS address: %w", err))
	}
	reply := helper.StartReply{
		ID:                bridge.ID,
		NATSURL:           "nats://" + net.JoinHostPort(natsAddress, natsPort),
		NetworkNATSURL:    "nats://" + net.JoinHostPort(natsAlias, natsPort),
		NetworkClickHouse: net.JoinHostPort(clickHouseAlias, clickHouseNativePort),
	}
	names := []string{clickHouseAlias}
	if replicated {
		names = replicaNames
		keeper, err := testcontainers.Run(ctx, cmp.Or(args.ClickHouseImage, Image),
			network.WithNetwork([]string{keeperAlias}, bridge),
			testcontainers.WithFiles(testcontainers.ContainerFile{Reader: strings.NewReader(args.KeeperConfig), ContainerFilePath: keeperConfigPath, FileMode: 0o644}),
			testcontainers.WithEntrypoint("/usr/bin/clickhouse"),
			testcontainers.WithCmd("keeper", "--config-file="+keeperConfigPath),
			testcontainers.WithHostConfigModifier(limited(keeperNanoCPUs, keeperMemory)),
			testbridge.NoPublish(),
			// Keeper answers imok to ruok once it serves (four-letter word commands, which its
			// default list allows); the image's bash reaches its port with no client.
			testcontainers.WithWaitStrategy(wait.ForExec([]string{"bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/9181 && printf ruok >&3 && grep -q imok <&3"}).WithStartupTimeout(startDeadline)),
		)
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
		addresses, err := serverAddresses(ctx, name, server, bridge)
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
		testcontainers.WithHostConfigModifier(limited(clickHouseNanoCPUs, cmp.Or(args.ClickHouseMemory, clickHouseMemory))),
		testbridge.NoPublish(),
	)
	return testcontainers.Run(ctx, cmp.Or(args.ClickHouseImage, Image), options...)
}

// serverAddresses are the server name's addresses at its own address on bridge, as Docker reports
// it now, once it answers /ping there.
func serverAddresses(ctx context.Context, name string, server *testcontainers.DockerContainer, bridge *testcontainers.DockerNetwork) (helper.Server, error) {
	address, err := testbridge.Address(ctx, server, bridge.Name)
	if err != nil {
		return helper.Server{}, fmt.Errorf("read the address of the store's ClickHouse %s: %w", name, err)
	}
	addresses := helper.Server{
		Name:   name,
		URL:    "http://" + net.JoinHostPort(address, clickHouseHTTPPort),
		Native: net.JoinHostPort(address, clickHouseNativePort),
	}
	if err := awaitPing(ctx, addresses.URL+"/ping"); err != nil {
		return helper.Server{}, fmt.Errorf("start the store's ClickHouse %s: %w", name, err)
	}
	return addresses, nil
}

// awaitPing waits within startDeadline for url, ClickHouse's /ping at its address on the store's
// network, to answer 200: the command's own dial, since ClickHouse publishes no port for a wait of
// testcontainers' to read.
func awaitPing(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, startDeadline)
	defer cancel()
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("answered %s", response.Status)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s answered no 200 within %s: %w", url, startDeadline, err)
		case <-time.After(250 * time.Millisecond):
		}
	}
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
// network of the store args name, where it reaches the servers by their aliases and the start
// answers its own address, or, where args name no store, on the host's.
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
	var bridge *testcontainers.DockerNetwork
	if args.Store != "" {
		stores.Lock()
		store, ok := stores.byID[args.Store]
		stores.Unlock()
		if !ok {
			return helper.StartReply{}, nil, fmt.Errorf("no store %s of this process runs, so its reader has no network to join", args.Store)
		}
		bridge = store.network
		options = append(options, network.WithNetwork([]string{"reader"}, bridge))
	} else {
		host = func(hostConfig *container.HostConfig) {
			limited(readerNanoCPUs, readerMemory)(hostConfig)
			hostConfig.NetworkMode = "host"
		}
	}
	options = append(options, testcontainers.WithHostConfigModifier(host), testbridge.NoPublish())
	image := cmp.Or(args.ReaderImage, ReaderImage)
	reader, err := testcontainers.Run(ctx, image, options...)
	reply := helper.StartReply{}
	if err == nil {
		reply.ID = reader.GetContainerID()
		if bridge != nil {
			var address string
			address, err = testbridge.Address(ctx, reader, bridge.Name)
			reply.Address = net.JoinHostPort(address, readerPort)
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
