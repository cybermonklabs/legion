// Command provision makes the receiver's declared stores: the delivery stream, its two route
// durables and the body store, each with -copies copies, on the NATS server or cluster -url names,
// through the connection of the user -creds names. It uses stores.Declared, as the receiver's
// startup check does. The proof and the load harness use this command; production's topology
// provisioning makes the stores. The receiver itself creates no store or durable, so provisioning
// uses a separate user's connection:
//
//	go run ./internal/intake/stores/testdata/provision -url nats://127.0.0.1:4222 -creds provision.seed -copies 3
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

	"github.com/sjawhar/envoy/internal/intake/stores"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "provision:", err)
		os.Exit(1)
	}
}

// run parses args, connects, and makes each declared store, writing a line for each to out and
// the usage to usage.
func run(args []string, out, usage io.Writer) error {
	flags := flag.NewFlagSet("provision", flag.ContinueOnError)
	flags.SetOutput(usage)
	url := flags.String("url", nats.DefaultURL, "the NATS server, or the cluster's servers separated by commas, to make the stores on")
	creds := flags.String("creds", "", "the file of the provisioning user's credential: a NATS credentials file (a user JWT and its seed) or an nkey seed file; none connects with no credential")
	copies := flags.Int("copies", stores.Copies, "the copies of each store and durable: one on a single server, three on the proof's and the harness's clusters")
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
	for _, store := range stores.Declared(*copies) {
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
