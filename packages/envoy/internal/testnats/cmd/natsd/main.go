// Command natsd runs one nats-server in this process, in the foreground, until it is signalled.
// It is the bus of packages/envoy/scripts/e2e-local.sh and packages/envoy/scripts/e2e-refill.sh,
// each of which builds it beside the listener it builds: an agent's machine has no container
// runtime, so neither script can run the NATS image. e2e-refill.sh also stops, kills and restarts
// it under a running listener, and a restart reads back the JetStream store the directory holds.
//
// With -envoy-stream it provisions ENVOY_NOTIFICATIONS with one replica and no byte limit
// after NATS accepts connections. Wait for "natsd: provisioned ENVOY_NOTIFICATIONS" before
// starting a client that needs the stream. -envoy-stream cannot be used with -callout-keys.
//
// With -callout-keys <dir> it runs the configuration testnats.StartWithCallout runs instead, on
// options of its own, so it keeps nats-server's short first PING as a deployed hub does: every
// client but the auth service's own user is sent to the auth service (packages/envoy/scripts/
// dev-stack.sh --callout runs that service in its brokers). The service's user, the issuer and the
// curve key are made the first time, as testnats.NewCalloutKeys makes them, and written to
// service.seed, issuer.seed and xkey.seed in dir, each readable by its owner alone, beside the
// server's configuration (nats.conf); a later start on the same dir keeps them, so a restarted
// server still answers to the brokers that read them.
//
// It is a test fixture, not a product. Nothing deployed runs it. Each server claims its own
// loopback address unless -a supplies one, so concurrent stacks cannot take its ports while it
// restarts. -claim-for assigns that claim to a script that outlasts a server restart.
// -ready-file atomically reports the bound client and optional monitoring URLs after provisioning.
package main

import (
	"encoding/json"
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
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/testnatsstream"
)

// readyPace is how often the wait for the server to accept connections asks again; it bounds
// nothing. The server's own failures end this command: Start reports a listen error, a port
// another process holds among them, through the logger's Fatalf, which exits 1 naming it, and a
// server that shuts down before it accepts any connection ends the wait below. A server that is
// merely slow to start, as on a loaded machine, is waited for for as long as it takes, and a
// signal during that wait shuts it down as it shuts down a server that is ready.
const readyPace = time.Second

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "natsd: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	srv, release, err := start(args, signals)
	if err != nil || srv == nil {
		return err
	}
	defer func() {
		srv.Shutdown()
		srv.WaitForShutdown()
		release()
	}()
	<-signals
	return nil
}

func start(args []string, signals <-chan os.Signal) (*natsserver.Server, func(), error) {
	flags := flag.NewFlagSet("natsd", flag.ContinueOnError)
	calloutDir := flags.String("callout-keys", "", "run behind an auth callout whose keys are in (or are made in) this directory")
	readyFile := flags.String("ready-file", "", "atomically write bound client_url and optional monitor_url as JSON to this file once ready")
	envoyStream := flags.Bool("envoy-stream", false, "provision the Envoy notification stream before reporting it ready")
	claimFor := flags.Int("claim-for", 0, "with no -a, claim the address for this process id (a script's own, which outlasts a restart) rather than for natsd's own; the claim is free once that process exits, and a later claim sweeps its file")
	help := func() { flags.PrintDefaults() }
	opts, err := natsserver.ConfigureOptions(flags, args, help, help, help)
	if err != nil {
		return nil, nil, err
	}
	if opts == nil {
		// -v, -h or -help_tls: ConfigureOptions has printed what was asked for.
		return nil, nil, nil
	}
	if *envoyStream && *calloutDir != "" {
		return nil, nil, errors.New("-envoy-stream cannot be used with -callout-keys")
	}
	host, release, err := listenHost(opts.Host, *claimFor)
	if err != nil {
		return nil, nil, err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			release()
		}
	}()
	if *calloutDir != "" {
		config, err := calloutConfig(*calloutDir)
		if err != nil {
			return nil, nil, err
		}
		if err := opts.ProcessConfigFile(config); err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", config, err)
		}
	}
	testnats.ListenOn(opts, host)
	flags.Visit(func(f *flag.Flag) {
		if (f.Name == "p" || f.Name == "port") && opts.Port == 0 {
			// nats-server otherwise treats zero as its default port, including an omitted -p.
			opts.Port = natsserver.RANDOM_PORT
		}
	})
	opts.JetStream = true
	opts.NoSigs = true
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if !succeeded {
			srv.Shutdown()
			srv.WaitForShutdown()
		}
	}()
	srv.ConfigureLogger()
	stopped := make(chan struct{})
	go func() {
		srv.WaitForShutdown()
		close(stopped)
	}()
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
		if *envoyStream {
			config, err := testnatsstream.Provision([]string{srv.ClientURL()}, testnatsstream.Settings{
				Replicas: 1, Environment: testnats.SeedOnly(""),
			})
			if err != nil {
				return nil, nil, err
			}
			fmt.Printf("natsd: provisioned %s\n", config.Name)
		}
		if *readyFile != "" {
			if err := writeReadyFile(*readyFile, srv, opts); err != nil {
				return nil, nil, fmt.Errorf("write the ready file: %w", err)
			}
		}
	case <-signals:
		return nil, nil, nil
	case <-stopped:
		return nil, nil, fmt.Errorf("the server on %s:%d shut down before it accepted a connection", opts.Host, opts.Port)
	}
	succeeded = true
	return srv, release, nil
}

type readyAddresses struct {
	ClientURL  string `json:"client_url"`
	MonitorURL string `json:"monitor_url,omitempty"`
}

// Requested zero ports are not the ports a client can dial.
func writeReadyFile(path string, srv *natsserver.Server, opts *natsserver.Options) error {
	addr := srv.Addr()
	if addr == nil {
		return errors.New("the NATS server has no bound client address")
	}
	clientScheme := "nats://"
	if opts.TLSConfig != nil {
		clientScheme = "tls://"
	}
	addresses := readyAddresses{ClientURL: clientScheme + addr.String()}
	if addr := srv.MonitorAddr(); addr != nil {
		monitorScheme := "http://"
		if opts.HTTPSPort != 0 {
			monitorScheme = "https://"
		}
		addresses.MonitorURL = monitorScheme + addr.String()
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := json.NewEncoder(file).Encode(addresses); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// listenHost is the address natsd listens on, and what releases it: requested, the address -a
// gave, when it is a loopback address, released by nobody since the caller owns it; or, when -a
// gave none, an address testport.Claim claims for claimFor, else for this process. natsd releases
// only a claim of its own, on its way out. A claim for another process (-claim-for) is that
// process's, and nothing removes its file: once that process has exited the address is free, and
// the next claim on this machine sweeps the file (testport.Claim). Any other -a is refused: natsd
// listens on loopback only.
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

// calloutSeeds are the files -callout-keys keeps the three keys in.
var calloutSeeds = [3]string{"service.seed", "issuer.seed", "xkey.seed"}

// calloutConfig returns the path of the callout server's configuration in dir, written from the
// keys dir holds: made and written there the first time, when dir holds none of the three seeds,
// and read back on every start after, so the keys a broker read stay the server's. A dir holding
// some of the seeds but not all is refused naming the first one missing.
func calloutConfig(dir string) (string, error) {
	keys, err := readCalloutKeys(dir)
	if errors.Is(err, fs.ErrNotExist) {
		keys, err = writeCalloutKeys(dir)
	}
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(path, []byte(testnats.CalloutConfig(keys)), 0o600); err != nil {
		return "", fmt.Errorf("write the callout configuration: %w", err)
	}
	return path, nil
}

// readCalloutKeys reads the three seeds from dir, and answers fs.ErrNotExist only when none of
// them is there.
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

// writeCalloutKeys makes the three keys and writes their seeds to dir, each readable by its owner
// alone.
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
