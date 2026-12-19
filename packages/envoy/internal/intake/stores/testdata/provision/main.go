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
// own. Without the flag it makes the declared stores alone. -ci-events-max-bytes gives that stream
// a byte limit of the run's own in place of the declaration's: a native proof whose prescribed
// publications exceed the declaration's small limit sets it from its run descriptor, before any
// program starts. It changes the byte limit alone; every other setting is the declaration's.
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
	ciEventsMaxBytes := flags.Int64("ci-events-max-bytes", 0, "with -ci-events, the CI lane stream's byte limit in place of the declaration's; 0 keeps the declaration's")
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
	if *ciEventsMaxBytes < 0 || (*ciEventsMaxBytes > 0 && !*ciEvents) {
		return fmt.Errorf("-ci-events-max-bytes %d: a positive byte limit of the CI lane's stream, given with -ci-events", *ciEventsMaxBytes)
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
		if *ciEventsMaxBytes > 0 {
			stream.MaxBytes = *ciEventsMaxBytes
		}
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
