package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/testnatsstream"
)

const readyPace = time.Second

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "natsd: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("natsd", flag.ContinueOnError)
	calloutDir := flags.String("callout-keys", "", "run behind an auth callout whose keys are in (or are made in) this directory")
	staticSeed := flags.String("callout-static-seed", "", "with -callout-keys, the seed file (made when absent) of one user that the server admits with no callout and with every right")
	envoyStream := flags.Bool("envoy-stream", false, "provision the Envoy notification stream before reporting it ready")
	clickHouseDurable := flags.Bool("clickhouse-durable", false, "with -envoy-stream, create ClickHouse's consumer on the stream, as a listener does; a Dispatch that stops waits 5 s for a consumer that is missing")
	privateProjects := flags.Bool("private-projects", false, "provision the private-projects topology row")
	claimFor := flags.Int("claim-for", 0, "with no -a, claim the address for this process id (a script's own, which outlasts a restart) rather than for natsd's own; the claim is free once that process exits, and a later claim sweeps its file")
	help := func() { flags.PrintDefaults() }
	opts, err := natsserver.ConfigureOptions(flags, args, help, help, help)
	if err != nil {
		return err
	}
	if opts == nil {
		return nil
	}
	if (*envoyStream || *privateProjects) && *calloutDir != "" {
		return errors.New("-envoy-stream and -private-projects cannot be used with -callout-keys")
	}
	if *clickHouseDurable && !*envoyStream {
		return errors.New("-clickhouse-durable needs -envoy-stream")
	}
	if *staticSeed != "" && *calloutDir == "" {
		return errors.New("-callout-static-seed needs -callout-keys")
	}
	host, release, err := listenHost(opts.Host, *claimFor)
	if err != nil {
		return err
	}
	defer release()
	if *calloutDir != "" {
		config, err := calloutConfig(*calloutDir, *staticSeed)
		if err != nil {
			return err
		}
		if err := opts.ProcessConfigFile(config); err != nil {
			return fmt.Errorf("read %s: %w", config, err)
		}
	}
	testnats.ListenOn(opts, host)
	opts.JetStream = true
	opts.NoSigs = true
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		return err
	}
	srv.ConfigureLogger()
	stopped := make(chan struct{})
	go func() {
		srv.WaitForShutdown()
		close(stopped)
	}()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	defer srv.WaitForShutdown()
	defer srv.Shutdown()
	go srv.Start()
	ready := make(chan struct{})
	go func() {
		for !srv.ReadyForConnections(readyPace) {
			select {
			case <-stopped:
				return
			default:
			}
		}
		close(ready)
	}()
	select {
	case <-ready:
		var streamName string
		if *envoyStream {
			config, err := testnatsstream.Provision([]string{srv.ClientURL()}, testnatsstream.Settings{
				Replicas: 1, Environment: testnats.SeedOnly(""),
			})
			if err != nil {
				return err
			}
			streamName = config.Name
		}
		if *clickHouseDurable {
			if err := withJetStream(srv.ClientURL(), func(js nats.JetStreamContext) error {
				durable := bus.ClickHouseDurableConfig()
				_, err := js.AddConsumer(streamName, &durable)
				return err
			}); err != nil {
				return fmt.Errorf("create %s on %s: %w", bus.ClickHouseDurable, streamName, err)
			}
		}
		if *privateProjects {
			if err := withJetStream(srv.ClientURL(), func(js nats.JetStreamContext) error {
				return bustest.ProvisionPrivateProjects(js, 1)
			}); err != nil {
				return err
			}
			fmt.Println("natsd: provisioned KV_envoy_private_projects")
		}
		if streamName != "" {
			fmt.Printf("natsd: provisioned %s\n", streamName)
		}
		<-signals
	case <-signals:
	case <-stopped:
		return fmt.Errorf("the server on %s:%d shut down before it accepted a connection", opts.Host, opts.Port)
	}
	return nil
}

func withJetStream(url string, do func(nats.JetStreamContext) error) error {
	conn, err := nats.Connect(url)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	return do(js)
}

func listenHost(requested string, claimFor int) (string, func(), error) {
	if requested != "" {
		if ip := net.ParseIP(requested); ip == nil || !ip.IsLoopback() {
			return "", nil, fmt.Errorf("-a %s is no loopback address; natsd listens on loopback only", requested)
		}
		return requested, func() {}, nil
	}
	dir, owner := testport.ClaimDir(), os.Getpid()
	if claimFor < 0 {
		return "", nil, fmt.Errorf("-claim-for %d names no process", claimFor)
	}
	if claimFor != 0 {
		owner = claimFor
	}
	host, err := testport.Claim(dir, owner)
	if err != nil {
		return "", nil, err
	}
	if owner != os.Getpid() {
		return host, func() {}, nil
	}
	return host, func() {
		if err := testport.Release(dir, host, owner); err != nil {
			fmt.Fprintf(os.Stderr, "natsd: release the claim on %s: %v\n", host, err)
		}
	}, nil
}

var calloutSeeds = [3]string{"service.seed", "issuer.seed", "xkey.seed"}

func calloutConfig(dir, staticSeed string) (string, error) {
	keys, err := readCalloutKeys(dir)
	if errors.Is(err, fs.ErrNotExist) {
		keys, err = writeCalloutKeys(dir)
	}
	if err != nil {
		return "", err
	}
	var static []testnats.StaticUser
	if staticSeed != "" {
		public, err := staticUserKey(staticSeed)
		if err != nil {
			return "", err
		}
		static = append(static, testnats.StaticUser{NKey: public, Publish: []string{">"}, Subscribe: []string{">"}})
	}
	path := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(path, []byte(testnats.CalloutConfig(keys, static...)), 0o600); err != nil {
		return "", fmt.Errorf("write the callout configuration: %w", err)
	}
	return path, nil
}

func staticUserKey(path string) (string, error) {
	seed, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		seed, err = writeUserSeed(path)
	}
	if err != nil {
		return "", fmt.Errorf("the static user's seed: %w", err)
	}
	pair, err := nkeys.FromSeed(seed)
	if err != nil {
		return "", fmt.Errorf("%s holds no user's seed: %w", path, err)
	}
	public, err := pair.PublicKey()
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if !nkeys.IsValidPublicUserKey(public) {
		return "", fmt.Errorf("%s holds no user's seed", path)
	}
	return public, nil
}

func writeUserSeed(path string) ([]byte, error) {
	pair, err := nkeys.CreateUser()
	if err != nil {
		return nil, err
	}
	seed, err := pair.Seed()
	if err != nil {
		return nil, err
	}
	return seed, os.WriteFile(path, seed, 0o600)
}

func readCalloutKeys(dir string) (testnats.CalloutKeys, error) {
	var keys testnats.CalloutKeys
	targets := [3][2]*string{
		{&keys.ServiceSeed, &keys.ServicePublic},
		{&keys.IssuerSeed, &keys.IssuerPublic},
		{&keys.XKeySeed, &keys.XKeyPublic},
	}
	var missing []string
	for index, name := range calloutSeeds {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, name)
			continue
		}
		if err != nil {
			return keys, fmt.Errorf("read %s: %w", name, err)
		}
		pair, err := nkeys.FromSeed(raw)
		if err != nil {
			return keys, fmt.Errorf("%s holds no seed: %w", name, err)
		}
		public, err := pair.PublicKey()
		if err != nil {
			return keys, fmt.Errorf("%s: %w", name, err)
		}
		*targets[index][0], *targets[index][1] = string(raw), public
	}
	switch len(missing) {
	case 0:
		return keys, nil
	case len(calloutSeeds):
		return keys, fs.ErrNotExist
	}
	return keys, fmt.Errorf("%s holds some of the callout's seeds but not %s", dir, missing[0])
}

func writeCalloutKeys(dir string) (testnats.CalloutKeys, error) {
	keys, err := testnats.MakeCalloutKeys()
	if err != nil {
		return keys, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return keys, err
	}
	for index, seed := range [3]string{keys.ServiceSeed, keys.IssuerSeed, keys.XKeySeed} {
		if err := os.WriteFile(filepath.Join(dir, calloutSeeds[index]), []byte(seed), 0o600); err != nil {
			return keys, fmt.Errorf("write %s: %w", calloutSeeds[index], err)
		}
	}
	return keys, nil
}
