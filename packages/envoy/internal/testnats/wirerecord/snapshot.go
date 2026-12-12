//go:build unix

package wirerecord

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
)

// StoreSnapshot is a read of every stream of a store and of every durable consumer of each, each
// list in name order.
type StoreSnapshot struct {
	Streams []StreamSnapshot `json:"streams"`
}

// StreamSnapshot is one stream's identity and the durables on it: the fields CompareSnapshots
// compares, and the stream's whole info as JetStream answered it (Info), its config among it.
type StreamSnapshot struct {
	Name string `json:"name"`
	// ID is the identity the stream's metadata names (consumernames.StreamIdentityMetadataKey,
	// which internal/bus's StreamIDMetadataKey is), empty where it names none.
	ID        string             `json:"id"`
	Created   time.Time          `json:"created"`
	Subjects  []string           `json:"subjects"`
	FirstSeq  uint64             `json:"first_seq"`
	LastSeq   uint64             `json:"last_seq"`
	Config    json.RawMessage    `json:"config"`
	Info      json.RawMessage    `json:"info"`
	Consumers []ConsumerSnapshot `json:"consumers"`
}

// ConsumerSnapshot is one durable consumer's settings and position, with its whole info as
// JetStream answered it (Info). An ephemeral consumer, whose config names no durable, is no part of
// a snapshot: it has a name of its own each time a program makes it, and goes with the program.
type ConsumerSnapshot struct {
	Name          string   `json:"name"`
	Filters       []string `json:"filters"`
	AckPolicy     string   `json:"ack_policy"`
	DeliverPolicy string   `json:"deliver_policy"`
	// Delivered is the stream sequence the consumer has delivered through, AckFloor the one every
	// message up to which is acknowledged, and Pending how many messages of its filters it has
	// still to deliver.
	Delivered uint64          `json:"delivered"`
	AckFloor  uint64          `json:"ack_floor"`
	Pending   uint64          `json:"pending"`
	Config    json.RawMessage `json:"config"`
	Info      json.RawMessage `json:"info"`
}

// Snapshot reads every stream of the account conn reaches and every durable consumer of each.
func Snapshot(ctx context.Context, conn *natsgo.Conn) (StoreSnapshot, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return StoreSnapshot{}, fmt.Errorf("open JetStream: %w", err)
	}
	names := js.StreamNames(ctx)
	var streams []string
	for name := range names.Name() {
		streams = append(streams, name)
	}
	if err := names.Err(); err != nil {
		return StoreSnapshot{}, fmt.Errorf("list the streams: %w", err)
	}
	slices.Sort(streams)
	snapshot := StoreSnapshot{Streams: []StreamSnapshot{}}
	for _, name := range streams {
		stream, err := js.Stream(ctx, name)
		if err != nil {
			return StoreSnapshot{}, fmt.Errorf("read the stream %s: %w", name, err)
		}
		info := stream.CachedInfo()
		read := StreamSnapshot{
			Name:      name,
			ID:        info.Config.Metadata[consumernames.StreamIdentityMetadataKey],
			Created:   info.Created,
			Subjects:  slices.Clone(info.Config.Subjects),
			FirstSeq:  info.State.FirstSeq,
			LastSeq:   info.State.LastSeq,
			Consumers: []ConsumerSnapshot{},
		}
		if read.Config, read.Info, err = encoded(info.Config, info); err != nil {
			return StoreSnapshot{}, fmt.Errorf("write the info of %s: %w", name, err)
		}
		consumers := stream.ListConsumers(ctx)
		for consumer := range consumers.Info() {
			if consumer.Config.Durable == "" {
				continue
			}
			filters := slices.Clone(consumer.Config.FilterSubjects)
			if consumer.Config.FilterSubject != "" {
				filters = append([]string{consumer.Config.FilterSubject}, filters...)
			}
			durable := ConsumerSnapshot{
				Name:          consumer.Name,
				Filters:       filters,
				AckPolicy:     consumer.Config.AckPolicy.String(),
				DeliverPolicy: consumer.Config.DeliverPolicy.String(),
				Delivered:     consumer.Delivered.Stream,
				AckFloor:      consumer.AckFloor.Stream,
				Pending:       consumer.NumPending,
			}
			if durable.Config, durable.Info, err = encoded(consumer.Config, consumer); err != nil {
				return StoreSnapshot{}, fmt.Errorf("write the info of %s/%s: %w", name, consumer.Name, err)
			}
			read.Consumers = append(read.Consumers, durable)
		}
		if err := consumers.Err(); err != nil {
			return StoreSnapshot{}, fmt.Errorf("list the consumers of %s: %w", name, err)
		}
		slices.SortFunc(read.Consumers, func(a, b ConsumerSnapshot) int { return strings.Compare(a.Name, b.Name) })
		snapshot.Streams = append(snapshot.Streams, read)
	}
	return snapshot, nil
}

// encoded is config and info written as JSON.
func encoded(config, info any) (json.RawMessage, json.RawMessage, error) {
	configJSON, err := json.Marshal(config)
	if err != nil {
		return nil, nil, err
	}
	infoJSON, err := json.Marshal(info)
	return configJSON, infoJSON, err
}

// CompareSnapshots answers how after, a later read of one store, differs from before, or nothing
// where it differs in no way the store's identity and its consumers' positions forbid:
//   - the same streams, each with the same identity, creation time, subjects and config, and a first
//     sequence no lower;
//   - on each stream the same durables, each with the same filters, acknowledgement policy, deliver
//     policy and config, and a delivered sequence and an acknowledgement floor no lower.
//
// A position may move on, since a program delivers at its start what its predecessor left pending,
// so a reset floor is a difference and a floor that moved forward is none; a renamed durable is one
// gone and one new. A stream's last sequence and a durable's pending count are read and not
// compared: a program's start writes its leases, its registrations and Dispatch's server.started
// whatever its build. A push durable's deliver subject is no part of its compared config: each bind
// takes a fresh inbox there, a run-local token as Normalize's inbox is.
func CompareSnapshots(before, after StoreSnapshot) []Difference {
	var differences []Difference
	differ := func(where, format string, args ...any) {
		differences = append(differences, Difference{Where: where, What: fmt.Sprintf(format, args...)})
	}
	later := map[string]StreamSnapshot{}
	for _, stream := range after.Streams {
		later[stream.Name] = stream
	}
	for _, earlier := range before.Streams {
		where := "stream " + earlier.Name
		stream, ok := later[earlier.Name]
		if !ok {
			differ(where, "is gone")
			continue
		}
		delete(later, earlier.Name)
		if stream.ID != earlier.ID {
			differ(where, "identity %q became %q", earlier.ID, stream.ID)
		}
		if !stream.Created.Equal(earlier.Created) {
			differ(where, "creation time %s became %s", earlier.Created.Format(time.RFC3339Nano), stream.Created.Format(time.RFC3339Nano))
		}
		if !slices.Equal(stream.Subjects, earlier.Subjects) {
			differ(where, "subjects %q became %q", earlier.Subjects, stream.Subjects)
		}
		if !sameConfig(earlier.Config, stream.Config) {
			differ(where, "config %s became %s", earlier.Config, stream.Config)
		}
		if stream.FirstSeq < earlier.FirstSeq {
			differ(where, "first sequence %d went back to %d", earlier.FirstSeq, stream.FirstSeq)
		}
		differences = append(differences, compareConsumers(earlier, stream)...)
	}
	for _, name := range sortedNames(later) {
		differ("stream "+name, "is new")
	}
	return differences
}

// compareConsumers is CompareSnapshots' answer for the durables of before and after, two reads of
// one stream.
func compareConsumers(before, after StreamSnapshot) []Difference {
	var differences []Difference
	differ := func(where, format string, args ...any) {
		differences = append(differences, Difference{Where: where, What: fmt.Sprintf(format, args...)})
	}
	later := map[string]ConsumerSnapshot{}
	for _, consumer := range after.Consumers {
		later[consumer.Name] = consumer
	}
	for _, earlier := range before.Consumers {
		where := "consumer " + before.Name + "/" + earlier.Name
		consumer, ok := later[earlier.Name]
		if !ok {
			differ(where, "is gone")
			continue
		}
		delete(later, earlier.Name)
		if !slices.Equal(consumer.Filters, earlier.Filters) {
			differ(where, "filters %q became %q", earlier.Filters, consumer.Filters)
		}
		if consumer.AckPolicy != earlier.AckPolicy {
			differ(where, "ack policy %s became %s", earlier.AckPolicy, consumer.AckPolicy)
		}
		if consumer.DeliverPolicy != earlier.DeliverPolicy {
			differ(where, "deliver policy %s became %s", earlier.DeliverPolicy, consumer.DeliverPolicy)
		}
		if !sameConfig(earlier.Config, consumer.Config, "deliver_subject") {
			differ(where, "config %s became %s", earlier.Config, consumer.Config)
		}
		if consumer.Delivered < earlier.Delivered {
			differ(where, "delivered sequence %d went back to %d", earlier.Delivered, consumer.Delivered)
		}
		if consumer.AckFloor < earlier.AckFloor {
			differ(where, "ack floor %d went back to %d", earlier.AckFloor, consumer.AckFloor)
		}
	}
	for _, name := range sortedNames(later) {
		differ("consumer "+after.Name+"/"+name, "is new")
	}
	return differences
}

// sameConfig reports whether before and after, two configs as Snapshot writes them, hold the same
// fields and values but for the fields ignored names.
func sameConfig(before, after json.RawMessage, ignored ...string) bool {
	fields := func(config json.RawMessage) map[string]any {
		var read map[string]any
		if json.Unmarshal(config, &read) != nil {
			return nil
		}
		for _, name := range ignored {
			delete(read, name)
		}
		return read
	}
	return reflect.DeepEqual(fields(before), fields(after))
}

func sortedNames[T any](set map[string]T) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
