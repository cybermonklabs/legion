// Command provision makes the receiver's declared stores: the delivery stream, its two route
// durables and the body store, each with -copies copies, on the NATS server or cluster -url names,
// through the connection of the user -creds names. It uses stores.Declared, as the receiver's
// startup check does. The proof and the load harness use this command; production's topology
// provisioning makes the stores. The receiver itself creates no store or durable, so provisioning
// uses a separate user's connection:
//
//	go run ./internal/intake/stores/testdata/provision -url nats://127.0.0.1:4222 -creds provision.seed -copies 3
//
// Before creating a resource, the command reads its declared settings. An existing resource
// with matching settings is kept without another create request; a difference is refused,
// naming the setting, without updating it. It prints one line for each store and durable it
// made or kept, and exits 1 at the first resource it could not make or keep.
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
	"reflect"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/stores"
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
	kept, err := keepStore(js, store)
	if err != nil {
		return err
	}
	switch {
	case store.Stream != nil:
		if !kept {
			if _, err = js.AddStream(store.Stream); err != nil {
				break
			}
		}
		for _, consumer := range store.Consumers {
			if err := makeConsumer(js, store.Stream.Name, store.Stream.Replicas, consumer); err != nil {
				return fmt.Errorf("make the durable %s of %s: %w", consumer.Durable, store.Name, err)
			}
		}
	case store.KeyValue != nil:
		if !kept {
			_, err = js.CreateKeyValue(store.KeyValue)
		}
	case store.Object != nil:
		if !kept {
			_, err = js.CreateObjectStore(store.Object)
		}
	default:
		return fmt.Errorf("the declaration's store %s is neither a stream, a bucket nor an object store", store.Name)
	}
	if err != nil {
		return fmt.Errorf("make %s: %w", store.Name, err)
	}
	return nil
}

// setting is one declared value and the value the server holds for it.
type setting struct {
	name       string
	want, held any
}

func sameSettings(resource string, settings []setting) error {
	for _, s := range settings {
		if !reflect.DeepEqual(s.want, s.held) {
			return fmt.Errorf("keep %s: %s differs: declared %v, actual %v", resource, s.name, s.want, s.held)
		}
	}
	return nil
}

// keepStore avoids creating an existing stream again: the server can check a new
// storage reservation before it checks the existing name, even for identical settings.
func keepStore(js nats.JetStreamContext, store stores.Store) (bool, error) {
	var name string
	switch {
	case store.Stream != nil:
		name = store.Stream.Name
	case store.KeyValue != nil:
		name = "KV_" + store.KeyValue.Bucket
	case store.Object != nil:
		name = "OBJ_" + store.Object.Bucket
	default:
		return false, fmt.Errorf("the declaration's store %s is neither a stream, a bucket nor an object store", store.Name)
	}
	info, err := js.StreamInfo(name)
	if errors.Is(err, nats.ErrStreamNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", store.Name, err)
	}
	held := info.Config
	var settings []setting
	switch {
	case store.Stream != nil:
		want := store.Stream
		settings = []setting{
			{"subjects", slices.Sorted(slices.Values(want.Subjects)), slices.Sorted(slices.Values(held.Subjects))},
			{"retention", want.Retention, held.Retention},
			{"storage", want.Storage, held.Storage},
			{"num_replicas", want.Replicas, held.Replicas},
			{"discard", want.Discard, held.Discard},
			{"max_bytes", want.MaxBytes, held.MaxBytes},
			{"max_msgs", want.MaxMsgs, held.MaxMsgs},
			{"max_msg_size", want.MaxMsgSize, held.MaxMsgSize},
			{"duplicate_window", want.Duplicates, held.Duplicates},
			{"max_age", want.MaxAge, held.MaxAge},
		}
	case store.KeyValue != nil:
		want := store.KeyValue
		settings = []setting{
			{"storage", want.Storage, held.Storage},
			{"num_replicas", want.Replicas, held.Replicas},
			{"max_age", want.TTL, held.MaxAge},
			{"max_msgs_per_subject", int64(max(1, want.History)), held.MaxMsgsPerSubject},
		}
		if want.MaxBytes > 0 {
			settings = append(settings, setting{"max_bytes", want.MaxBytes, held.MaxBytes})
		}
		if want.MaxValueSize > 0 {
			settings = append(settings, setting{"max_msg_size", want.MaxValueSize, held.MaxMsgSize})
		}
	case store.Object != nil:
		want := store.Object
		settings = []setting{
			{"subjects", []string{"$O." + want.Bucket + ".C.>", "$O." + want.Bucket + ".M.>"}, slices.Sorted(slices.Values(held.Subjects))},
			{"retention", nats.LimitsPolicy, held.Retention},
			{"storage", want.Storage, held.Storage},
			{"num_replicas", want.Replicas, held.Replicas},
			{"discard", nats.DiscardNew, held.Discard},
			{"max_bytes", want.MaxBytes, held.MaxBytes},
			{"max_age", want.TTL, held.MaxAge},
			{"allow_rollup_hdrs", true, held.AllowRollup},
			{"allow_direct", true, held.AllowDirect},
		}
	}
	return true, sameSettings(store.Name, settings)
}

// AddConsumer's existing-consumer comparison omits filters and an unset
// inactivity threshold. Read those too, and create only an absent durable.
func makeConsumer(js nats.JetStreamContext, stream string, streamReplicas int, want nats.ConsumerConfig) error {
	info, err := js.ConsumerInfo(stream, want.Durable)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		_, err = js.AddConsumer(stream, &want)
		return err
	}
	if err != nil {
		return err
	}
	held := info.Config
	copies := held.Replicas
	if copies == 0 {
		copies = streamReplicas
	}
	return sameSettings(want.Durable, []setting{
		{"filter_subject", consumerFilters(want), consumerFilters(held)},
		{"deliver_subject", want.DeliverSubject, held.DeliverSubject},
		{"ack_policy", want.AckPolicy, held.AckPolicy},
		{"deliver_policy", want.DeliverPolicy, held.DeliverPolicy},
		{"max_deliver", want.MaxDeliver, held.MaxDeliver},
		{"ack_wait", want.AckWait, held.AckWait},
		{"max_ack_pending", want.MaxAckPending, held.MaxAckPending},
		{"num_replicas", want.Replicas, copies},
		{"inactive_threshold", want.InactiveThreshold, held.InactiveThreshold},
	})
}

func consumerFilters(c nats.ConsumerConfig) []string {
	if len(c.FilterSubjects) > 0 {
		return slices.Sorted(slices.Values(c.FilterSubjects))
	}
	if c.FilterSubject == "" {
		return nil
	}
	return []string{c.FilterSubject}
}
