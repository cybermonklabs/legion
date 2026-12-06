// Command natsd runs one nats-server in this process, in the foreground, until it is signalled.
// It is the bus of packages/envoy/scripts/e2e-local.sh and packages/envoy/scripts/e2e-refill.sh,
// each of which builds it beside the listener it builds: an agent's machine has no container
// runtime, so neither script can run the NATS image. e2e-refill.sh also stops, kills and restarts
// it under a running listener, and a restart reads back the JetStream store the directory holds.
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
// It is a test fixture, not a product. Nothing deployed runs it: it listens on loopback by
// default (-a changes the host), has no users but the callout's, keeps its JetStream store
// wherever the caller says and never cleans it up, and lives under internal/testnats so nothing
// outside this module can import it. The server the tests run is the one testnats starts (nats.go);
// this is the same server for a shell script's sake.
//
// With -ready-file <path> it atomically writes JSON after its listeners are ready. client_url
// names the bound client address, including the port the kernel chose for -p 0 or -p -1.
// monitor_url names the bound monitoring address when monitoring is enabled.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/testnats"
)

// readyPace is how often the wait for the server to accept connections asks again; it bounds
// nothing. The server's own failures end this command: Start reports a listen error, a port
// another process holds among them, through the logger's Fatalf, which exits 1 naming it, and a
// server that shuts down before it accepts any connection ends the wait below. A server that is
// merely slow to start, as on a loaded machine, is waited for for as long as it takes, since every
// caller's own wait for the port has no bound either.
const readyPace = time.Second

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "natsd: %v\n", err)
		os.Exit(1)
	}
}

// run serves until a signal shuts the server down.
func run(args []string) error {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	srv, err := start(args)
	if err != nil || srv == nil {
		return err
	}
	defer func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	<-signals
	return nil
}

// start takes nats-server's flags plus -callout-keys and -ready-file. The default host remains
// 127.0.0.1. The native -a, -addr and -net flags select another host.
func start(args []string) (*natsserver.Server, error) {
	flags := flag.NewFlagSet("natsd", flag.ContinueOnError)
	calloutDir := flags.String("callout-keys", "", "run behind an auth callout whose keys are in (or are made in) this directory")
	readyFile := flags.String("ready-file", "", "atomically write bound client_url and optional monitor_url as JSON to this file once ready")
	help := func() { flags.PrintDefaults() }
	opts, err := natsserver.ConfigureOptions(flags, args, help, help, help)
	if err != nil {
		return nil, err
	}
	if opts == nil {
		// -v, -h or -help_tls: ConfigureOptions has printed what was asked for.
		return nil, nil
	}
	if *calloutDir != "" {
		config, err := calloutConfig(*calloutDir)
		if err != nil {
			return nil, err
		}
		if err := opts.ProcessConfigFile(config); err != nil {
			return nil, fmt.Errorf("read %s: %w", config, err)
		}
	}
	if opts.Host == "" {
		opts.Host = "127.0.0.1"
	}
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
		return nil, err
	}
	succeeded := false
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
	for !srv.ReadyForConnections(readyPace) {
		select {
		case <-stopped:
			return nil, fmt.Errorf("the server on %s:%d shut down before it accepted a connection", opts.Host, opts.Port)
		default:
		}
	}
	if *readyFile != "" {
		if err := writeReadyFile(*readyFile, srv, opts); err != nil {
			return nil, fmt.Errorf("write the ready file: %w", err)
		}
	}
	succeeded = true
	return srv, nil
}

type readyAddresses struct {
	ClientURL  string `json:"client_url"`
	MonitorURL string `json:"monitor_url,omitempty"`
}

// writeReadyFile publishes complete URLs from the bound listeners, never from requested ports.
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
