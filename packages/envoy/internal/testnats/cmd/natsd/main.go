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
// With -ci-evidence it makes the CI evidence bucket once the server takes connections, before it
// logs "ci evidence provisioned": the bucket of cistore.EvidenceBucketConfig's row, with only its
// copies (one, for this one server) and its byte limit (ciEvidenceTestBytes) reduced, which a
// listener with the GitHub webhook route opens and never makes. scripts/e2e-local.sh passes it and
// waits for that line before it starts its listener. A start on a store that holds the bucket
// already finds it as it is. It refuses -callout-keys beside it: behind the callout every client
// but the service's own is admitted by the service, which does not run yet, so no client of the
// account a listener writes in can make the bucket here.
//
// With -ci-evidence-at <url> it serves nothing: it makes the same bucket on the NATS server at url,
// logs the same line and exits, for a test of another module whose server is its own and which
// cannot import this module's internal packages (packages/daemon's intake tests). It runs alone.
//
// It is a test fixture, not a product. Nothing deployed runs it: it listens on loopback only, has
// no users but the callout's, keeps its JetStream store wherever the caller says and never cleans
// it up, and lives under internal/testnats so nothing outside this module can import it. The
// server the tests run is the one testnats starts (nats.go); this is the same server for a shell
// script's sake.
package main

import (
	"context"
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
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cistore"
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

// ciEvidenceTestBytes is the byte limit of the CI evidence bucket -ci-evidence makes: a run of a
// local surface writes a few heads, and the row's own byte limit is a production budget a
// developer's disk does not hold.
const ciEvidenceTestBytes = 64 << 20

// ciEvidenceProvisionedLine is the line -ci-evidence logs once the bucket is there, which
// scripts/e2e-local.sh waits for before it starts its listener.
const ciEvidenceProvisionedLine = "ci evidence provisioned"

// ciEvidenceWait bounds the making of the CI evidence bucket: one JetStream request to a server of
// this process, which a server that answers at all answers within milliseconds.
const ciEvidenceWait = 30 * time.Second

// run parses args as nats-server parses its own command line (-p for the client port, -store_dir
// for the JetStream store), with -callout-keys and -ci-evidence, starts the server (start), and
// returns once a signal has shut it down.
func run(args []string) error {
	srv, err := start(args)
	if err != nil || srv == nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	<-signals
	srv.Shutdown()
	srv.WaitForShutdown()
	return nil
}

// start starts the server args configure with JetStream on 127.0.0.1 and its log where nats-server
// writes it (stdout unless -l names a file), and returns it once it takes connections, the CI
// evidence bucket made first with -ci-evidence. It answers no server for -v, -h and -help_tls,
// whose answer nats-server has printed, and for -ci-evidence-at, which makes the bucket on another
// server and serves nothing.
func start(args []string) (*natsserver.Server, error) {
	flags := flag.NewFlagSet("natsd", flag.ContinueOnError)
	calloutDir := flags.String("callout-keys", "", "run behind an auth callout whose keys are in (or are made in) this directory")
	ciEvidence := flags.Bool("ci-evidence", false, "make the CI evidence bucket of a test (its row with one copy and a test byte limit) before serving, and log \""+ciEvidenceProvisionedLine+"\"")
	ciEvidenceAt := flags.String("ci-evidence-at", "", "make the CI evidence bucket of a test on the NATS server at this URL, log \""+ciEvidenceProvisionedLine+"\" and exit, serving nothing")
	help := func() { flags.PrintDefaults() }
	opts, err := natsserver.ConfigureOptions(flags, args, help, help, help)
	if err != nil {
		return nil, err
	}
	if opts == nil {
		// -v, -h or -help_tls: ConfigureOptions has printed what was asked for.
		return nil, nil
	}
	if *ciEvidenceAt != "" {
		if *ciEvidence || *calloutDir != "" {
			return nil, errors.New("-ci-evidence-at serves nothing, so it runs without -ci-evidence and -callout-keys")
		}
		conn, err := nats.Connect(*ciEvidenceAt, nats.Name("natsd ci evidence"))
		if err != nil {
			return nil, fmt.Errorf("connect to %s to make the CI evidence bucket: %w", *ciEvidenceAt, err)
		}
		defer conn.Close()
		if err := provisionCIEvidence(conn); err != nil {
			return nil, err
		}
		fmt.Println(ciEvidenceProvisionedLine)
		return nil, nil
	}
	if *ciEvidence && *calloutDir != "" {
		return nil, errors.New("-ci-evidence beside -callout-keys: behind the callout every client but the service's own is admitted by the service, which does not run yet, so natsd cannot make the bucket in the account a listener writes in")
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
	opts.Host = "127.0.0.1"
	opts.JetStream = true
	opts.NoSigs = true
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		return nil, err
	}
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
	if *ciEvidence {
		conn, err := nats.Connect("", nats.InProcessServer(srv), nats.Name("natsd ci evidence"))
		if err == nil {
			err = provisionCIEvidence(conn)
			conn.Close()
		}
		if err != nil {
			srv.Shutdown()
			srv.WaitForShutdown()
			return nil, err
		}
		srv.Noticef(ciEvidenceProvisionedLine)
	}
	return srv, nil
}

// provisionCIEvidence makes the CI evidence bucket through conn, from its row
// (cistore.EvidenceBucketConfig) with only its copies and byte limit reduced for one server: the
// bucket a deployment provisions before its listener starts. A bucket the server already holds with
// those settings is found as it is.
func provisionCIEvidence(conn *nats.Conn) error {
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	config := cistore.EvidenceBucketConfig()
	config.Replicas, config.MaxBytes = 1, ciEvidenceTestBytes
	ctx, cancel := context.WithTimeout(context.Background(), ciEvidenceWait)
	defer cancel()
	if _, err := js.CreateKeyValue(ctx, config); err != nil {
		return fmt.Errorf("make the CI evidence bucket %s: %w", config.Bucket, err)
	}
	return nil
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
