//go:build unix

// Command provision makes webhook intake's stores as stores.Declared declares them, the
// processor's three durables among them (its two on the delivery stream and its one on the
// pending stream), each with -copies copies, on the NATS server or cluster -url names, through the
// connection of the user -creds names. It is the fixture of the proof at the head and of the load
// harness, whose three-server clusters hold the stores with stores.Copies copies: in production
// the hub's topology provisioning makes them, and once that provisioning's code is in this module
// this command calls it instead. Neither intake program makes a store (R3 of the intake spec) and
// neither program's grant may (R2), so the stores are made through a provisioning user's
// connection alone:
//
//	go run ./internal/intake/stores/testdata/provision -url nats://127.0.0.1:4222 -creds provision.seed -copies 3
//
// With -ci-events it also makes ENVOY_CI_EVENTS, the CI lane's stream, from the tests' one
// declaration of it (proctest.CIEvents), with the same -copies, for the proof and the harness,
// whose processor publishes the CI lane: the hub's topology provisioning makes that stream in
// production, no intake program makes or checks it, and this command holds no declaration of its
// own. Without the flag it makes the declared stores alone.
//
// A store the server already holds with the declared settings is kept as it is, since JetStream
// answers a create of an identical stream or consumer with the one it holds; one it holds with
// other settings is refused, naming it, and left as it is, so a rerun changes no store. It prints
// one line for each store and each durable it made or kept, and exits 1 at the first store it
// could not make.
//
// It lives under testdata so that no program imports it and `go list ./...` lists it nowhere.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/stores"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "provision:", err)
		os.Exit(1)
	}
}

// run parses args, connects, and makes each declared store, and with -ci-events the CI lane's
// stream after them, writing a line for each to out and the usage to usage.
func run(args []string, out, usage io.Writer) error {
	flags := flag.NewFlagSet("provision", flag.ContinueOnError)
	flags.SetOutput(usage)
	url := flags.String("url", nats.DefaultURL, "the NATS server, or the cluster's servers separated by commas, to make the stores on")
	creds := flags.String("creds", "", "the file of the provisioning user's credential: a NATS credentials file (a user JWT and its seed) or an nkey seed file; none connects with no credential")
	copies := flags.Int("copies", stores.Copies, "the copies of each store and durable: one on a single server, three on the proof's and the harness's clusters")
	ciEvents := flags.Bool("ci-events", false, "also make ENVOY_CI_EVENTS, the CI lane's stream, as the tests declare it, with -copies copies")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", flags.Args())
	}
	if *copies < 1 {
		return fmt.Errorf("-copies %d: a store holds at least one copy", *copies)
	}
	options := []nats.Option{nats.Name("intake-provision")}
	if *creds != "" {
		credential, err := credentialOf(*creds)
		if err != nil {
			return err
		}
		options = append(options, credential)
	}
	conn, err := nats.Connect(*url, options...)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", *url, err)
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return fmt.Errorf("open JetStream on %s: %w", *url, err)
	}
	declared := stores.Declared(*copies)
	if *ciEvents {
		stream := proctest.CIEvents(*copies)
		declared = append(declared, stores.Store{Name: stream.Name, Stream: &stream})
	}
	for _, store := range declared {
		if err := makeStore(js, store); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s: made or kept as declared, copies %d\n", store.Name, *copies)
		for _, consumer := range store.Consumers {
			fmt.Fprintf(out, "%s > %s: made or kept as declared, copies %d\n", store.Name, consumer.Durable, *copies)
		}
	}
	return nil
}

// credentialOf is the connect option of the credential the file at path holds: a NATS credentials
// file, which holds a user JWT, or else an nkey seed, decorated or bare.
func credentialOf(path string) (nats.Option, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-creds: %w", err)
	}
	if bytes.Contains(contents, []byte("-----BEGIN NATS USER JWT-----")) {
		return nats.UserCredentials(path), nil
	}
	option, err := nats.NkeyOptionFromSeed(path)
	if err != nil {
		return nil, fmt.Errorf("-creds %s holds neither a credentials file nor an nkey seed: %w", path, err)
	}
	return option, nil
}

// makeStore makes store on js as the declaration gives it: a stream and then each of its durables,
// a key-value bucket or an object store.
func makeStore(js nats.JetStreamContext, store stores.Store) error {
	var err error
	switch {
	case store.Stream != nil:
		if _, err = js.AddStream(store.Stream); err != nil {
			break
		}
		for _, consumer := range store.Consumers {
			if _, err := js.AddConsumer(store.Stream.Name, &consumer); err != nil {
				return fmt.Errorf("make the durable %s of %s: %w", consumer.Durable, store.Name, err)
			}
		}
	case store.KeyValue != nil:
		_, err = js.CreateKeyValue(store.KeyValue)
	case store.Object != nil:
		_, err = js.CreateObjectStore(store.Object)
	default:
		return fmt.Errorf("the declaration's store %s is neither a stream, a bucket nor an object store", store.Name)
	}
	if err != nil {
		return fmt.Errorf("make %s: %w", store.Name, err)
	}
	return nil
}
