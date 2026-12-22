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
// clickHouseAlias; a start answers once ClickHouse answers /ping. A reader is Redpanda Connect on
// a store's network or on the host's, its output written to the start's Log file as it comes. No
// container publishes a port (testbridge.NoPublish): a start answers each server's own address on
// the store's network, where the test dials it, and the reader reaches the servers by their
// aliases there.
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

// The containers' names on the store's network, where the reader reaches them.
const (
	natsAlias       = "nats"
	clickHouseAlias = "clickhouse"
)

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
	natsNanoCPUs       = 500_000_000
	natsMemory         = 256 << 20
	readerNanoCPUs     = 500_000_000
	readerMemory       = 256 << 20
)

// startDeadline bounds ClickHouse's start until it answers /ping. It is the 60 s that
// testcontainers' WithWaitStrategy puts on every wait it is given (testcontainers-go v0.41.0,
// options.go), the bound the store's NATS start keeps, and no measurement of ClickHouse's start
// sets a longer one: ClickHouse 26.8 answers /ping within about 10 s of its start on a dev box.
const startDeadline = 60 * time.Second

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

// limited is a host configuration modifier that sets a container's CPU and memory limits.
func limited(nanoCPUs, memory int64) func(*container.HostConfig) {
	return func(host *container.HostConfig) {
		host.NanoCPUs = nanoCPUs
		host.Memory = memory
	}
}

// startStore runs args' NATS and ClickHouse in containers on a network of their own, where a
// reader reaches them at natsAlias and clickHouseAlias, and answers their addresses there.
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
	clickHouse, err := testcontainers.Run(ctx, cmp.Or(args.ClickHouseImage, Image),
		network.WithNetwork([]string{clickHouseAlias}, bridge),
		testcontainers.WithEnv(map[string]string{"CLICKHOUSE_SKIP_USER_SETUP": "1"}),
		testcontainers.WithFiles(
			testcontainers.ContainerFile{Reader: strings.NewReader(args.ServerConfig), ContainerFilePath: "/etc/clickhouse-server/config.d/legion.xml", FileMode: 0o644},
			testcontainers.ContainerFile{Reader: strings.NewReader(args.UsersConfig), ContainerFilePath: "/etc/clickhouse-server/users.d/legion.xml", FileMode: 0o644},
		),
		testcontainers.WithHostConfigModifier(limited(clickHouseNanoCPUs, cmp.Or(args.ClickHouseMemory, clickHouseMemory))),
		testbridge.NoPublish(),
	)
	started = append(started, clickHouse)
	if err != nil {
		return fail(fmt.Errorf("start the store's ClickHouse: %w", err))
	}
	clickHouseAddress, err := testbridge.Address(ctx, clickHouse, bridge.Name)
	if err != nil {
		return fail(fmt.Errorf("read the store's ClickHouse address: %w", err))
	}
	reply := helper.StartReply{
		ID:                bridge.ID,
		ClickHouseURL:     "http://" + net.JoinHostPort(clickHouseAddress, clickHouseHTTPPort),
		ClickHouseNative:  net.JoinHostPort(clickHouseAddress, clickHouseNativePort),
		NATSURL:           "nats://" + net.JoinHostPort(natsAddress, natsPort),
		NetworkNATSURL:    "nats://" + net.JoinHostPort(natsAlias, natsPort),
		NetworkClickHouse: net.JoinHostPort(clickHouseAlias, clickHouseNativePort),
	}
	if err := awaitPing(ctx, reply.ClickHouseURL+"/ping"); err != nil {
		return fail(fmt.Errorf("start the store's ClickHouse: %w", err))
	}
	stores.Lock()
	stores.networks[bridge.ID] = bridge
	stores.Unlock()
	return reply, remove, nil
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
		var ok bool
		stores.Lock()
		bridge, ok = stores.networks[args.Store]
		stores.Unlock()
		if !ok {
			return helper.StartReply{}, nil, fmt.Errorf("no store %s of this process runs, so its reader has no network to join", args.Store)
		}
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
	return reply, func() error { return testcontainers.TerminateContainer(reader) }, nil
}
