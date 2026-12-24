// Command natsd runs one nats-server in this process, in the foreground, until it is signalled.
// It is the bus of packages/envoy/scripts/e2e-local.sh and packages/envoy/scripts/e2e-refill.sh,
// each of which builds it beside the listener it builds, or takes both prebuilt (e2e-refill.sh's
// --binaries): an agent's machine has no container runtime, so neither can run the NATS image.
// e2e-refill.sh stops, kills and restarts it under a live listener; a restart reloads its store.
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Behind the callout it also makes every protected stream of the declared set (internal/streamset;
// each copied bucket with its own KV create, the rest with EnsureStreams) once it accepts
// connections, as an admin user of its own that only this process holds: the configuration names
// the admin's public key, made at each start, and its seed never leaves this process's memory. The
// dev stack's brokers answer no client but the operator with a stream create or update
// (BROKER_NATS_STREAMS_OPERATOR_MADE=true, natsgrant.ForCallout), and its listener and Dispatch run
// beside them with ENVOY_STREAMS_OPERATOR_MADE=1 and only read their streams, so the streams exist
// before any of them connects, as the operator's update makes them in a deployment. The admin's
// connection closes once they are made.
//
=======
// Behind the callout it also applies the topology table (testnats.Provision, the apply
// cmd/fixturebuckets runs) once it accepts connections, as an admin user of its own that only this
// process holds: the configuration names the admin's public key, made at each start, and its seed
// never leaves this process's memory. The dev stack's brokers answer no client but the operator
// with a stream create or update (BROKER_NATS_STREAMS_OPERATOR_MADE=true, natsgrant.ForCallout),
// and its listener and Dispatch run beside them with ENVOY_STREAMS_OPERATOR_MADE=1 and only read
// their streams, so every store exists before any of them connects, as the provisioning step makes
// them in a deployment. The admin's connection closes once the table is applied.
//
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// run parses args as nats-server parses its own command line (-a for the address, -p for the
// client port, -store_dir for the JetStream store), -callout-keys, -claim-for and -envoy-stream.
// It starts the server with JetStream and its log on stdout, and returns once a signal has shut
// it down.
func run(args []string) error {
	flags := flag.NewFlagSet("natsd", flag.ContinueOnError)
	calloutDir := flags.String("callout-keys", "", "run behind an auth callout whose keys are in (or are made in) this directory")
	envoyStream := flags.Bool("envoy-stream", false, "provision the Envoy notification stream before reporting it ready")
	claimFor := flags.Int("claim-for", 0, "with no -a, claim the address for this process id (a script's own, which outlasts a restart) rather than for natsd's own; the claim is free once that process exits, and a later claim sweeps its file")
	help := func() { flags.PrintDefaults() }
	opts, err := natsserver.ConfigureOptions(flags, args, help, help, help)
	if err != nil {
		return err
	}
	if opts == nil {
		// -v, -h or -help_tls: ConfigureOptions has printed what was asked for.
		return nil
	}
	if *envoyStream && *calloutDir != "" {
		return errors.New("-envoy-stream cannot be used with -callout-keys")
	}
	host, release, err := listenHost(opts.Host, *claimFor)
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
	opts.JetStream = true
	if opts.JetStreamMaxStore <= 0 {
		// The declared rows reserve the table's byte limits, past a small disk's free space, and
		// nats-server takes an explicit limit as given, with no read of the disk.
		opts.JetStreamMaxStore = int64(testnats.LargeFileStoreLimit)
	}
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
	// The signals are caught before the server starts, so one that comes as soon as the log names
	// the address (a script stops a stack it has only just started) still shuts the server down
	// and releases the claim, rather than killing the process with the claim left behind. The wait
	// for the server to accept connections runs beside the wait for a signal, so one that comes
	// while the server is still starting (JetStream reading back its store, say) does the same.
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
		if *envoyStream {
			config, err := testnatsstream.Provision([]string{srv.ClientURL()}, testnatsstream.Settings{
				Replicas: 1, Environment: testnats.SeedOnly(""),
			})
			if err != nil {
				return err
			}
			fmt.Printf("natsd: provisioned %s\n", config.Name)
		}
		<-signals
	case <-signals:
	case <-stopped:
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// adminUser is the admin user's grant behind the callout: the JetStream API, which making the
// declared streams calls, and the reply inboxes its answers come to.
func adminUser(nkey string) testnats.StaticUser {
	return testnats.StaticUser{NKey: nkey, Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}
}

// makeStreamsWait bounds making the declared streams.
const makeStreamsWait = time.Minute

// makeStreams makes every protected stream of the declared set on the server at url as admin, at
// one copy with no byte limit and the session bucket's own age, the settings the dev stack's
// programs run with, and closes its connection. A copied bucket (streamset.Stream.Copied) it
// creates directly, with the admin's own KV create and only when the server has none, as the
// writer hold's bucket workflows do: no program of a deployment creates one, so
// streamset.EnsureStreams, which opens it, is never what creates it.
func makeStreams(url string, admin nkeys.KeyPair) error {
	adminKey, err := admin.PublicKey()
	if err != nil {
		return err
	}
	conn, err := nats.Connect(url, nats.Nkey(adminKey, admin.Sign), nats.Name("natsd-admin"))
	if err != nil {
		return fmt.Errorf("connect as the admin user: %w", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), makeStreamsWait)
	defer cancel()
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		return err
	}
	for _, stream := range streamset.Declared(streamset.Settings{}) {
		if !stream.Copied {
			continue
		}
		if _, err := js.KeyValue(stream.Bucket.Bucket); !errors.Is(err, nats.ErrBucketNotFound) {
			if err != nil {
				return fmt.Errorf("read the copied bucket %s as the admin user: %w", stream.Name, err)
			}
			continue
		}
		if _, err := js.CreateKeyValue(stream.Bucket); err != nil {
			return fmt.Errorf("create the copied bucket %s as the admin user: %w", stream.Name, err)
		}
	}
	if err := streamset.EnsureStreams(ctx, conn, streamset.Settings{}); err != nil {
		return fmt.Errorf("make the declared streams as the admin user: %w", err)
	}
	fmt.Println("natsd: made the declared streams as its admin user")
	return nil
}

=======
// adminUser is the admin user's grant behind the callout: the JetStream API, which the table's
// apply calls, a superset of the topology identity's (natsgrant.Topology), and the reply inboxes its
// answers come to.
func adminUser(nkey string) testnats.StaticUser {
	return testnats.StaticUser{NKey: nkey, Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}
}

// makeStreamsWait bounds the table's apply.
const makeStreamsWait = time.Minute

// makeStreams applies the table on the server at url as admin (testnats.Provision), at one copy
// with the table's byte limits and session age, the settings the dev stack's programs run with,
// and closes its connection.
// It leaves out the session consumers' selection bucket, as cmd/fixturebuckets does: a pre-cut
// fixed-mode listener runs without it but waits at startup on a bucket with no cutover sentinel.
// Apply makes each remaining store the server lacks and moves each one it holds toward its row,
// so a restart on the same store changes nothing.
func makeStreams(url string, admin nkeys.KeyPair) error {
	adminKey, err := admin.PublicKey()
	if err != nil {
		return err
	}
	conn, err := nats.Connect(url, nats.Nkey(adminKey, admin.Sign), nats.Name("natsd-admin"))
	if err != nil {
		return fmt.Errorf("connect as the admin user: %w", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), makeStreamsWait)
	defer cancel()
	if _, err := testnats.Provision(ctx, conn, testnats.WithReplicas(1), testnats.WithoutSessionConsumersBucket()); err != nil {
		return fmt.Errorf("apply the table as the admin user: %w", err)
	}
	// scripts/lib/callout-stack.sh waits for this line before it starts what reads the stores.
	fmt.Println("natsd: made the declared streams as its admin user")
	return nil
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
