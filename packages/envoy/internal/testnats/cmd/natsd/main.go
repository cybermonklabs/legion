// Command natsd runs one nats-server in this process, in the foreground, until it is signalled.
// It is the bus of packages/envoy/scripts/e2e-local.sh and packages/envoy/scripts/e2e-refill.sh,
// each of which builds it beside the listener it builds: an agent's machine has no container
// runtime, so neither script can run the NATS image. e2e-refill.sh also stops, kills and restarts
// it under a running listener, and a restart reads back the JetStream store the directory holds.
//
// With -core-only it disables JetStream and keeps core NATS publish/subscribe; that mode cannot
// be combined with -envoy-stream or -callout-keys.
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
// It is a test fixture, not a product. Nothing deployed runs it: it listens on loopback only, has
// no users but the callout's, keeps its JetStream store wherever the caller says and never cleans
// it up, and lives under internal/testnats so nothing outside this module can import it. The
// server the tests run is the one testnats starts (nats.go); this is the same server for a shell
// script's sake.
//
// Every listener it has binds one loopback address of its own (testnats.ListenOn): the address -a
// names, which must be a loopback address, or else one testport.Claim picks and claims. A caller
// reads the address from the log, on the line that already named the port (`Listening for client
// connections on <address>:<port>`), and dials that, never 127.0.0.1. The claim is natsd's own,
// released when it exits, unless -claim-for names another process: a script that restarts natsd on
// its old port starts it the first time with `-claim-for $$`, so the claim is the script's and
// outlasts the restart, and passes the address it read back with -a at every restart, so no other
// stack's server takes the address and the port while this one is down. Nothing removes such a
// claim's file: once the script has exited the address is free, and the next claim on this machine
// sweeps the file. Off Linux the address is 127.0.0.1, which every server there shares.
//
// With no -a, -claim-dir <directory> selects the registry for both claiming and releasing
// addresses; an empty value keeps testport.ClaimDir(). On Linux the directory must be owned by
// the current user with mode 0700 and is created with that mode when absent. It changes neither
// -claim-for ownership nor the rule that natsd releases only its own claim. An explicit -a
// bypasses the registry.
package main

import (
	"context"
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

// run catches shutdown signals before starting the server, including while it reads its store.
func run(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runWithContext(ctx, args, nil)
}

// runWithContext keeps JetStream enabled unless -core-only is set. When ready is non-nil it
// receives the running server before the wait for cancellation, so tests exercise this same
// command-line path without building another executable.
func runWithContext(ctx context.Context, args []string, ready func(*natsserver.Server)) error {
	flags := flag.NewFlagSet("natsd", flag.ContinueOnError)
	calloutDir := flags.String("callout-keys", "", "run behind an auth callout whose keys are in (or are made in) this directory")
	envoyStream := flags.Bool("envoy-stream", false, "provision the Envoy notification stream before reporting it ready")
	claimFor := flags.Int("claim-for", 0, "with no -a, claim the address for this process id (a script's own, which outlasts a restart) rather than for natsd's own; the claim is free once that process exits, and a later claim sweeps its file")
	claimDir := flags.String("claim-dir", "", "keep address claims in this owned directory instead of the shared claim directory")
	coreOnly := flags.Bool("core-only", false, "run core NATS without JetStream")
	help := func() { flags.PrintDefaults() }
	opts, err := natsserver.ConfigureOptions(flags, args, help, help, help)
	if err != nil {
		return err
	}
	if opts == nil {
		// -v, -h or -help_tls: ConfigureOptions has printed what was asked for.
		return nil
	}
	if *coreOnly && *calloutDir != "" {
		return fmt.Errorf("-core-only cannot be combined with -callout-keys")
	}
	if *envoyStream && *calloutDir != "" {
		return errors.New("-envoy-stream cannot be used with -callout-keys")
	}
	if *envoyStream && *coreOnly {
		return errors.New("-envoy-stream cannot be used with -core-only")
	}
	host, release, err := listenHost(opts.Host, *claimFor, *claimDir)
	if err != nil {
		return err
	}
	defer release()
	if *calloutDir != "" {
		config, err := calloutConfig(*calloutDir)
		if err != nil {
			return err
		}
		if err := opts.ProcessConfigFile(config); err != nil {
			return fmt.Errorf("read %s: %w", config, err)
		}
	}
	testnats.ListenOn(opts, host)
	opts.JetStream = !*coreOnly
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
	// Cancellation is already armed before Start, so it also stops a server still reading its
	// JetStream store. Every return waits for shutdown before releasing the address claim.
	defer srv.WaitForShutdown()
	defer srv.Shutdown()
	go func() {
		select {
		case <-ctx.Done():
			srv.Shutdown()
		case <-stopped:
		}
	}()
	go srv.Start()
	accepted := make(chan struct{})
	go func() {
		for !srv.ReadyForConnections(readyPace) {
			select {
			case <-stopped:
				return
			default:
			}
		}
		close(accepted)
	}()
	select {
	case <-accepted:
		if *envoyStream {
			config, err := testnatsstream.Provision([]string{srv.ClientURL()}, testnatsstream.Settings{
				Replicas: 1, Environment: testnats.SeedOnly(""),
			})
			if err != nil {
				return err
			}
			fmt.Printf("natsd: provisioned %s\n", config.Name)
		}
		if ready != nil {
			ready(srv)
		}
		select {
		case <-ctx.Done():
		case <-stopped:
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("the server on %s:%d shut down unexpectedly", opts.Host, opts.Port)
		}
	case <-ctx.Done():
	case <-stopped:
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("the server on %s:%d shut down before it accepted a connection", opts.Host, opts.Port)
	}
	return nil
}

// listenHost is the address natsd listens on, and what releases it: requested, the address -a
// gave, when it is a loopback address, released by nobody since the caller owns it; or, when -a
// gave none, an address testport.Claim claims for claimFor, else for this process. natsd releases
// only a claim of its own, on its way out. A claim for another process (-claim-for) is that
// process's, and nothing removes its file: once that process has exited the address is free, and
// the next claim on this machine sweeps the file (testport.Claim). Any other -a is refused: natsd
// listens on loopback only.
func listenHost(requested string, claimFor int, dir string) (string, func(), error) {
	if requested != "" {
		if ip := net.ParseIP(requested); ip == nil || !ip.IsLoopback() {
			return "", nil, fmt.Errorf("-a %s is no loopback address; natsd listens on loopback only", requested)
		}
		return requested, func() {}, nil
	}
	if dir == "" {
		dir = testport.ClaimDir()
	}
	owner := os.Getpid()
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
