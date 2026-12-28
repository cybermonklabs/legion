package topology_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

type single struct {
	api   *nats.Conn
	admin nats.JetStreamContext
}

func startServer(t *testing.T, storeLimit int64) *single {
	t.Helper()
	_, uri := testnats.StartConfig(t, fmt.Sprintf("jetstream { max_file_store: %d }", storeLimit), nil, true)
	api := testnats.Connect(t, uri, nats.CustomInboxPrefix(natsgrant.TopologyInbox))
	t.Cleanup(api.Close)
	return &single{api: api, admin: jetStreamOn(t, uri)}
}

func (s *single) streamConfig(t *testing.T, stream string) (nats.StreamConfig, bool) {
	t.Helper()
	info, err := s.admin.StreamInfo(stream, nats.Context(testwait.Context(t)))
	if errors.Is(err, nats.ErrStreamNotFound) {
		return nats.StreamConfig{}, false
	}
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	return info.Config, true
}

func (s *single) consumerConfig(t *testing.T, stream, durable string) (nats.ConsumerConfig, bool) {
	t.Helper()
	info, err := s.admin.ConsumerInfo(stream, durable, nats.Context(testwait.Context(t)))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return nats.ConsumerConfig{}, false
	}
	if err != nil {
		t.Fatalf("read consumer %s on %s: %v", durable, stream, err)
	}
	return info.Config, true
}

func (s *single) make(t *testing.T, config nats.StreamConfig, consumers ...nats.ConsumerConfig) {
	t.Helper()
	if _, err := s.admin.AddStream(&config, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("make stream %s: %v", config.Name, err)
	}
	for _, consumer := range consumers {
		if _, err := s.admin.AddConsumer(config.Name, &consumer, nats.Context(testwait.Context(t))); err != nil {
			t.Fatalf("make consumer %s on %s: %v", consumer.Durable, config.Name, err)
		}
	}
}

type found struct {
	refused []reconcile.Difference
	reasons []string
	enables []changeKey
	rooms   []string
	missing []string
	other   []error
}

func findingsOf(err error) found {
	var f found
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, each := range joined.Unwrap() {
				walk(each)
			}
			return
		}
		var refusal *reconcile.Refusal
		var room *reconcile.RoomRefusal
		var missing *reconcile.MissingBucket
		switch {
		case errors.As(err, &refusal):
			f.refused = append(f.refused, refusal.Difference)
			f.reasons = append(f.reasons, refusal.Reason)
			if refusal.Enable {
				f.enables = append(f.enables, changeKey{refusal.Stream, refusal.Consumer, refusal.Field})
			}
		case errors.As(err, &room):
			f.rooms = append(f.rooms, room.Stream)
		case errors.As(err, &missing):
			f.missing = append(f.missing, missing.Stream+" "+missing.Bucket)
		default:
			f.other = append(f.other, err)
		}
	}
	if err != nil {
		walk(err)
	}
	return f
}

func plainRow(name string, maxBytes int64) topology.Store {
	return topology.Store{Stream: &nats.StreamConfig{
		Name: name, Subjects: []string{"test." + name + ".>"}, Retention: nats.LimitsPolicy, MaxBytes: maxBytes,
		Discard: nats.DiscardNew, Storage: nats.FileStorage, Replicas: 1,
	}}
}

func copiedRow(bucket string, maxBytes int64) topology.Store {
	return topology.Store{
		Bucket: &nats.KeyValueConfig{Bucket: bucket, History: 1, MaxBytes: maxBytes, Storage: nats.FileStorage, Replicas: 1},
		Copied: true,
	}
}

// Apply makes no copied bucket (topology.Store.Copied): it names a missing one as missing, by its
// stream and bucket, makes every other store, and raises one the hub holds toward its row, under
// the hold and without it. The break it catches is an apply that makes a copied bucket again
// empty, which would lose each write a listener acknowledged.
func TestApplyNeverMakesACopiedBucketAndAdoptsOneTheHubHolds(t *testing.T) {
	t.Parallel()
	for _, hold := range []bool{false, true} {
		t.Run(fmt.Sprintf("hold %t", hold), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			missing, held, plain := copiedRow("copied_missing", 1<<20), copiedRow("copied_held", 2<<20), plainRow("PLAIN", 1<<20)
			made := held.Config()
			made.MaxBytes = 1 << 20
			s.make(t, made)

			changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{missing, held, plain}, reconcile.Options{Hold: hold})
			got := findingsOf(err)
			if !slices.Equal(got.missing, []string{"KV_copied_missing copied_missing"}) || len(got.refused)+len(got.rooms)+len(got.other) > 0 {
				t.Fatalf("apply returned %v, want KV_copied_missing named missing alone", err)
			}
			if _, there := s.streamConfig(t, "KV_copied_missing"); there {
				t.Fatal("apply made the missing copied bucket")
			}
			if config, _ := s.streamConfig(t, "KV_copied_held"); config.MaxBytes != 2<<20 {
				t.Fatalf("the copied bucket the hub holds keeps a byte limit of %d, want it raised to its row's %d", config.MaxBytes, 2<<20)
			}
			if _, there := s.streamConfig(t, "PLAIN"); !there {
				t.Fatal("apply stopped at the missing copied bucket and left PLAIN unmade")
			}
			want := []changeKey{{"KV_copied_held", "", "max_bytes"}, {"PLAIN", "", ""}}
			if keys := changeKeys(changes); !slices.Equal(keys, want) {
				t.Fatalf("apply returned the changes %v, want %v", keys, want)
			}
		})
	}
}

func reservedRow() topology.Store {
	return topology.Store{
		Stream: &nats.StreamConfig{
			Name: "RESERVED", Subjects: []string{"reserved.main.>", "reserved.lane.>"}, Retention: nats.LimitsPolicy,
			MaxBytes: 2 << 20, Discard: nats.DiscardNew, Storage: nats.FileStorage, Replicas: 1,
		},
		HeldSubjects: []string{"reserved.lane.>"},
		Consumers: []topology.Consumer{
			{Config: nats.ConsumerConfig{Durable: "first", AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second, FilterSubject: "reserved.main.>"}},
			{Config: nats.ConsumerConfig{Durable: "second", AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second, FilterSubject: "reserved.main.>"}},
		},
		Reserved: true,
	}
}

func refusedKeys(f found) []changeKey {
	var keys []changeKey
	for _, difference := range f.refused {
		keys = append(keys, changeKey{difference.Stream, difference.Consumer, difference.Field})
	}
	return keys
}

// Under the hold, Apply sends no create or update of a reserved row (topology.Store.Reserved) and
// names it in one held change. Where the hub lacks its stream it refuses the stream and each of its
// declared consumers as missing. Where the stream exists it makes each declared consumer the hub
// lacks, refuses every other difference of the stream and its consumers, a raise it would make
// without the hold included, and returns a missing keyed lane as owed, not refused. It applies
// every other row. Without the hold it applies the reserved row as any other. The breaks it
// catches are an update of a reserved row under the hold, a consumer it fails to make, and a
// missing lane refused.
func TestApplyHoldsAReservedRowAndMakesOnlyTheConsumersItsStreamLacks(t *testing.T) {
	t.Parallel()
	row, plain := reservedRow(), plainRow("PLAIN", 1<<20)
	stores := []topology.Store{row, plain}

	t.Run("its stream missing", func(t *testing.T) {
		t.Parallel()
		s := startServer(t, 1<<30)
		changes, err := reconcile.Apply(testwait.Context(t), s.api, stores, reconcile.Options{Hold: true})
		got := findingsOf(err)
		want := []changeKey{{"RESERVED", "", ""}, {"RESERVED", "first", ""}, {"RESERVED", "second", ""}}
		if keys := refusedKeys(got); !slices.Equal(keys, want) || len(got.missing)+len(got.rooms)+len(got.other) > 0 {
			t.Fatalf("apply returned %v, want the reserved stream and its consumers refused as missing", err)
		}
		if _, there := s.streamConfig(t, "RESERVED"); there {
			t.Fatal("apply made the reserved stream under the hold")
		}
		if !slices.Equal(changes, []reconcile.Change{{Stream: "RESERVED", Held: true}, {Stream: "PLAIN"}}) {
			t.Fatalf("apply returned the changes %v, want RESERVED held and PLAIN made", changes)
		}
	})

	t.Run("its stream behind its row", func(t *testing.T) {
		t.Parallel()
		s := startServer(t, 1<<30)
		behind := row.Config()
		behind.Subjects = []string{"reserved.main.>"}
		behind.MaxBytes = 1 << 20
		first := row.Consumers[0].Config
		first.AckWait = time.Minute
		s.make(t, behind, first)

		changes, err := reconcile.Apply(testwait.Context(t), s.api, stores, reconcile.Options{Hold: true})
		got := findingsOf(err)
		want := []changeKey{{"RESERVED", "", "max_bytes"}, {"RESERVED", "first", "ack_wait"}}
		if keys := refusedKeys(got); !slices.Equal(keys, want) || len(got.missing)+len(got.rooms)+len(got.other) > 0 {
			t.Fatalf("apply returned %v, want the raise of RESERVED's byte limit and first's ack wait refused", err)
		}
		if config, _ := s.streamConfig(t, "RESERVED"); config.MaxBytes != 1<<20 || !slices.Equal(config.Subjects, behind.Subjects) {
			t.Fatalf("under the hold RESERVED holds a byte limit of %d and the subjects %v, want both left as the hub held them", config.MaxBytes, config.Subjects)
		}
		if config, _ := s.consumerConfig(t, "RESERVED", "first"); config.AckWait != time.Minute {
			t.Fatalf("under the hold first's ack wait is %s, want it left at 1m", config.AckWait)
		}
		if _, there := s.consumerConfig(t, "RESERVED", "second"); !there {
			t.Fatal("under the hold apply did not make second, which the reserved stream lacks")
		}
		wantChanges := []changeKey{{"RESERVED", "", ""}, {"RESERVED", "", "subjects"}, {"RESERVED", "second", ""}, {"PLAIN", "", ""}}
		if keys := changeKeys(changes); !slices.Equal(keys, wantChanges) || !changes[0].Held || changes[1].Owed == "" || changes[1].To != `"reserved.lane.>"` {
			t.Fatalf("apply returned the changes %v, want RESERVED held, its lane owed, second made and PLAIN made", changes)
		}

		changes, err = reconcile.Apply(testwait.Context(t), s.api, stores, reconcile.Options{})
		if err != nil {
			t.Fatalf("apply without the hold: %v", err)
		}
		if config, _ := s.streamConfig(t, "RESERVED"); config.MaxBytes != 2<<20 {
			t.Fatalf("without the hold RESERVED holds a byte limit of %d, want it raised to %d", config.MaxBytes, 2<<20)
		}
		if config, _ := s.consumerConfig(t, "RESERVED", "first"); config.AckWait != 30*time.Second {
			t.Fatalf("without the hold first's ack wait is %s, want 30s", config.AckWait)
		}
		wantChanges = []changeKey{{"RESERVED", "", "max_bytes"}, {"RESERVED", "", "subjects"}, {"RESERVED", "first", "ack_wait"}}
		if keys := changeKeys(changes); !slices.Equal(keys, wantChanges) || changes[1].Owed == "" {
			t.Fatalf("apply without the hold returned %v, want the raise, the lane owed and the ack wait", changes)
		}
	})
}

// A stream update the hub refuses for want of file-store room (nats-server's checkAllLimits,
// error code 10047) is reported as a RoomRefusal naming the stream; none of that update applies,
// and Apply still makes the stream's missing declared consumers and goes on to the next store,
// under the hold and without it. The break it catches is an apply that ends at the refusal and
// leaves the consumers and the later stores unmade.
func TestApplyReportsAnUpdateTheHubHasNoRoomForAndGoesOn(t *testing.T) {
	t.Parallel()
	for _, hold := range []bool{false, true} {
		t.Run(fmt.Sprintf("hold %t", hold), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 64<<20)
			roomy := plainRow("ROOMY", 256<<20)
			roomy.Consumers = []topology.Consumer{{Config: nats.ConsumerConfig{Durable: "reader", AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second}}}
			next := plainRow("NEXT", 1<<20)
			made := roomy.Config()
			made.MaxBytes = 8 << 20
			s.make(t, made)

			changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{roomy, next}, reconcile.Options{Hold: hold})
			got := findingsOf(err)
			if !slices.Equal(got.rooms, []string{"ROOMY"}) || len(got.refused)+len(got.missing)+len(got.other) > 0 {
				t.Fatalf("apply returned %v, want ROOMY's update refused for want of room alone", err)
			}
			if config, _ := s.streamConfig(t, "ROOMY"); config.MaxBytes != 8<<20 {
				t.Fatalf("ROOMY holds a byte limit of %d after the refused update, want 8 MiB", config.MaxBytes)
			}
			if keys := changeKeys(changes); !slices.Equal(keys, []changeKey{{"ROOMY", "reader", ""}, {"NEXT", "", ""}}) {
				t.Fatalf("apply returned the changes %v, want ROOMY's reader and NEXT made", keys)
			}
		})
	}
}

type refusedCreate struct {
	reconcile.Requester
	stream, description string
}

func (r *refusedCreate) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if subject != "$JS.API.STREAM.CREATE."+r.stream {
		return r.Requester.RequestWithContext(ctx, subject, data)
	}
	return &nats.Msg{Data: fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_create_response","error":{"code":400,"err_code":10005,"description":%q}}`, r.description)}, nil
}

// A stream the hub refuses to make for want of file-store room (nats-server's checkAllLimits,
// error code 10047, or 10005 naming insufficient storage) is reported as a RoomRefusal that says
// it was not made; none of its consumers is made, and Apply goes on to the next store. The first
// creation of a reserved row does the same. The break it catches is an apply that ends at the
// refusal and leaves the later stores unmade. Any other refusal of a create, a 10005 that names
// no insufficient storage among them, still ends it.
func TestApplyReportsACreateTheHubHasNoRoomForAndGoesOn(t *testing.T) {
	t.Parallel()
	roomy := plainRow("ROOMY", 256<<20)
	roomy.Consumers = []topology.Consumer{{Config: nats.ConsumerConfig{Durable: "reader", AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second}}}
	small := roomy
	small.Stream = plainRow("ROOMY", 1<<20).Stream
	reserved := reservedRow()
	reserved.Stream.MaxBytes = 256 << 20
	for _, row := range []struct {
		name        string
		store       topology.Store
		description string
		options     reconcile.Options
		ends        bool
	}{
		{name: "10047", store: roomy},
		{name: "10047 under the hold", store: roomy, options: reconcile.Options{Hold: true}},
		{name: "10005 naming insufficient storage", store: small, description: "no suitable peers for placement, insufficient storage"},
		{name: "10047 at a first creation", store: reserved, options: reconcile.Options{Hold: true, BeforeCut: true}},
		{name: "10005 naming insufficient storage at a first creation", store: reservedRow(),
			description: "no suitable peers for placement, insufficient storage", options: reconcile.Options{Hold: true, BeforeCut: true}},
		{name: "10005 naming no storage", store: small, description: "no suitable peers for placement, peer offline", ends: true},
		{name: "10005 naming no storage at a first creation", store: reservedRow(),
			description: "no suitable peers for placement, peer offline", options: reconcile.Options{Hold: true, BeforeCut: true}, ends: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 64<<20)
			name := row.store.Name()
			var hub reconcile.Requester = s.api
			if row.description != "" {
				hub = &refusedCreate{Requester: s.api, stream: name, description: row.description}
			}
			changes, err := reconcile.Apply(testwait.Context(t), hub, []topology.Store{row.store, plainRow("NEXT", 1<<20)}, row.options)
			got := findingsOf(err)
			if _, there := s.streamConfig(t, name); there {
				t.Fatalf("the hub holds %s after it refused its create", name)
			}
			_, next := s.streamConfig(t, "NEXT")
			if row.ends {
				if len(got.other) != 1 || len(got.rooms)+len(got.refused)+len(got.missing) > 0 || next || len(changes) > 0 {
					t.Fatalf("apply returned the changes %v and %v and made NEXT %t, want the create's refusal alone and nothing made", changes, err, next)
				}
				return
			}
			if !slices.Equal(got.rooms, []string{name}) || len(got.refused)+len(got.missing)+len(got.other) > 0 {
				t.Fatalf("apply returned %v, want %s's create refused for want of room alone", err, name)
			}
			var room *reconcile.RoomRefusal
			if !errors.As(err, &room) || !room.Create || !strings.HasPrefix(room.Error(), "make stream "+name+": ") {
				t.Fatalf("the refusal reads %q, want it to say that %s was not made", err, name)
			}
			if keys := changeKeys(changes); !slices.Equal(keys, []changeKey{{"NEXT", "", ""}}) || !next {
				t.Fatalf("apply returned the changes %v and made NEXT %t, want NEXT made alone", keys, next)
			}
		})
	}
}

// A copied bucket an older buckets create made holds no byte limit and no topology stamps. Apply,
// with the hold and without it, sends the update that sets the stamps and keeps only the byte
// limit at the hub's value, refusing it as a lowering. The break it catches is an apply that sends
// no update where any field is refused, which would leave the stamps unset.
func applyStampsACopiedBucketAnOlderCreateMadeAndKeepsOnlyItsRefusedLimit(t *testing.T, h *hub) {
	row := rowNamed(t, "KV_"+topology.InterestBucket)
	for _, hold := range []bool{false, true} {
		older, _ := bus.CopiedBucketConfig(topology.InterestBucket, topology.Replicas)
		h.cluster.CreateKeyValue(t, h.api.(*nats.Conn), &older)
		changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: hold})
		got := findingsOf(err)
		want := []reconcile.Difference{{Stream: row.Name(), Field: "max_bytes", Declared: fmt.Sprint(row.Config().MaxBytes), Deployed: "-1"}}
		if !slices.Equal(got.refused, want) || len(got.rooms)+len(got.missing)+len(got.other) > 0 {
			t.Fatalf("hold %t: apply returned %v, want the byte limit refused alone", hold, err)
		}
		stamps := []changeKey{{row.Name(), "", "metadata.envoy.topology.inputs"}, {row.Name(), "", "metadata.envoy.topology.version"}}
		if keys := changeKeys(changes); !slices.Equal(keys, stamps) {
			t.Fatalf("hold %t: apply returned the changes %v, want the stamps set", hold, keys)
		}
		config := h.stream(t, row.Name())
		if config.MaxBytes != -1 || config.Metadata[topology.VersionMetadataKey] != "2" ||
			config.Metadata[topology.InputsMetadataKey] != topology.InputsDigest(topology.DefaultInputs()) {
			t.Fatalf("hold %t: after the apply the bucket holds a byte limit of %d and the metadata %v, want no limit and the stamps", hold, config.MaxBytes, config.Metadata)
		}
		h.deleteStream(t, row.Name())
		h.cluster.AwaitMetaApplied(t)
	}
}
