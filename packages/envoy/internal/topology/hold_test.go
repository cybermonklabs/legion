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
	return startConfigured(t, storeLimit, "")
}

func startConfigured(t *testing.T, storeLimit int64, config string) *single {
	t.Helper()
	_, uri := testnats.StartConfig(t, fmt.Sprintf("jetstream { max_file_store: %d }\n%s", storeLimit, config), nil, true)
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
		var missing *reconcile.MissingStore
		switch {
		case errors.As(err, &refusal):
			f.refused = append(f.refused, refusal.Difference)
			f.reasons = append(f.reasons, refusal.Reason)
		case errors.As(err, &room):
			f.rooms = append(f.rooms, room.Stream)
		case errors.As(err, &missing):
			f.missing = append(f.missing, missing.Stream)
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

type sentRequests struct {
	reconcile.Requester
	subjects []string
}

func (s *sentRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	s.subjects = append(s.subjects, subject)
	return s.Requester.RequestWithContext(ctx, subject, data)
}

// A copied bucket or a reserved stream the hub lacks held writes nobody can bring back, so Apply makes
// it again, empty, only under MakeMissing, under the hold and without it. Otherwise it names it, sends
// no create of it, and still makes and raises every other row. A subject of the stream that waits
// changes nothing of that.
func TestApplyMakesAMissingCopiedBucketOrReservedStreamOnlyWhereItMay(t *testing.T) {
	t.Parallel()
	for _, options := range []reconcile.Options{{}, {Hold: true}, {MakeMissing: true}, {Hold: true, MakeMissing: true}} {
		t.Run(fmt.Sprintf("hold %t, make %t", options.Hold, options.MakeMissing), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			bucket, reserved, held, plain := copiedRow("copied_missing", 1<<20), reservedRow(), copiedRow("copied_held", 2<<20), plainRow("PLAIN", 1<<20)
			reserved.Stream.Subjects = append(reserved.Stream.Subjects, "reserved.waits.>")
			options.Withheld = withholds("reserved.waits.>")
			deployed := held.Config()
			deployed.MaxBytes = 1 << 20
			s.make(t, deployed)

			hub := &sentRequests{Requester: s.api}
			changes, err := reconcile.Apply(testwait.Context(t), hub, []topology.Store{bucket, reserved, held, plain}, options)
			got := findingsOf(err)
			var missing []string
			want := []changeKey{{"KV_copied_held", "", "max_bytes"}, {"PLAIN", "", ""}}
			if options.MakeMissing {
				want = slices.Concat([]changeKey{{"KV_copied_missing", "", ""}, {"RESERVED", "", ""}, {"RESERVED", "", "subjects"}, {"RESERVED", "", "subjects"}, {"RESERVED", "first", ""}, {"RESERVED", "second", ""}}, want)
			} else {
				missing = []string{"KV_copied_missing", "RESERVED"}
			}
			if !slices.Equal(got.missing, missing) || len(got.refused)+len(got.rooms)+len(got.other) > 0 {
				t.Fatalf("apply returned %v, want %v named missing and nothing else", err, missing)
			}
			if keys := changeKeys(changes); !slices.Equal(keys, want) {
				t.Fatalf("apply returned the changes %v, want %v", keys, want)
			}
			for _, stream := range []string{"KV_copied_missing", "RESERVED"} {
				if _, there := s.streamConfig(t, stream); there != options.MakeMissing {
					t.Errorf("after the apply the hub holds %s: %t, want %t", stream, there, options.MakeMissing)
				}
				if sent := slices.Contains(hub.subjects, "$JS.API.STREAM.CREATE."+stream); sent != options.MakeMissing {
					t.Errorf("apply sent a create of %s: %t, want %t", stream, sent, options.MakeMissing)
				}
			}
			if config, _ := s.streamConfig(t, "KV_copied_held"); config.MaxBytes != 2<<20 {
				t.Errorf("the copied bucket the hub holds has a byte limit of %d, want it raised to its row's %d", config.MaxBytes, 2<<20)
			}
			if _, there := s.streamConfig(t, "PLAIN"); !there {
				t.Error("apply stopped at a missing store and left PLAIN unmade")
			}
		})
	}
}

// Where a person restores the hub's stores before a run makes one again, Apply makes no missing store that
// stands in $G, and names each. It makes only what somebody has called lost for good, calls Making before
// each create, and Stands for each of those streams once it stands, before its consumers. A consumer that
// a standing stream lacks and a store that no hub has held are made as ever.
func TestApplyMakesAgainOnlyWhatIsCalledLost(t *testing.T) {
	t.Parallel()
	standing := func(store topology.Store) topology.Store {
		store.Global = true
		return store
	}
	read, lost, alike, reserved, fresh := standing(plainRow("READ", 1<<20)), standing(copiedRow("lost", 1<<20)), standing(plainRow("ALIKE", 1<<20)), standing(reservedRow()), plainRow("FRESH", 1<<20)
	read.Consumers = []topology.Consumer{{Config: nats.ConsumerConfig{Durable: "reader", AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second}}}
	reserved.HeldSubjects, reserved.Stream.Subjects = nil, []string{"reserved.main.>"}
	broken := errors.New("the record is gone")
	const madeLost, stoodLost, madeReserved, stoodReserved = "make stream KV_lost", "stands stream KV_lost", "make stream RESERVED", "stands stream RESERVED"
	for _, tc := range []struct {
		name    string
		called  []string
		fails   string
		calls   []string
		made    []changeKey
		missing []string
	}{
		{name: "nothing is called lost", made: []changeKey{{"READ", "reader", ""}, {"FRESH", "", ""}}, missing: []string{"KV_lost", "ALIKE", "RESERVED"}},
		{name: "a bucket and the reserved stream", called: []string{"KV_lost", "RESERVED"},
			calls: []string{madeLost, stoodLost, madeReserved, stoodReserved, "make consumer first on stream RESERVED", "make consumer second on stream RESERVED"},
			made:  []changeKey{{"READ", "reader", ""}, {"KV_lost", "", ""}, {"RESERVED", "", ""}, {"RESERVED", "first", ""}, {"RESERVED", "second", ""}, {"FRESH", "", ""}}, missing: []string{"ALIKE"}},
		{name: "a stream that stands", called: []string{"READ"}, calls: []string{"stands stream READ", "make consumer reader on stream READ"},
			made: []changeKey{{"READ", "reader", ""}, {"FRESH", "", ""}}, missing: []string{"KV_lost", "ALIKE", "RESERVED"}},
		{name: "Making fails", called: []string{"KV_lost", "RESERVED"}, fails: madeReserved, calls: []string{madeLost, stoodLost, madeReserved},
			made: []changeKey{{"READ", "reader", ""}, {"KV_lost", "", ""}}, missing: []string{"ALIKE"}},
		{name: "Stands fails", called: []string{"KV_lost", "RESERVED"}, fails: stoodLost, calls: []string{madeLost, stoodLost},
			made: []changeKey{{"READ", "reader", ""}, {"KV_lost", "", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			s.make(t, read.Config())
			var calls []string
			call := func(word, stream, consumer string) error {
				line := word + " " + describe(stream, consumer)
				calls = append(calls, line)
				_, there := s.streamConfig(t, stream)
				if consumer != "" {
					_, there = s.consumerConfig(t, stream, consumer)
				}
				if there != (word == "stands") {
					t.Errorf("at the call %q the hub holds it: %t", line, there)
				}
				if line == tc.fails {
					return broken
				}
				return nil
			}
			changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{read, lost, alike, reserved, fresh}, reconcile.Options{Restoring: true, Lost: &reconcile.Lost{
				Covers: func(stream, _ string) bool { return slices.Contains(tc.called, stream) },
				Making: func(_ context.Context, stream, consumer string) error { return call("make", stream, consumer) },
				Stands: func(_ context.Context, stream string) error { return call("stands", stream, "") },
			}})
			got := findingsOf(err)
			if keys := changeKeys(changes); !slices.Equal(keys, tc.made) {
				t.Fatalf("apply returned the changes %v (%v), want %v", keys, err, tc.made)
			}
			if !slices.Equal(got.missing, tc.missing) || errors.Is(err, broken) != (tc.fails != "") || len(got.refused)+len(got.rooms) > 0 || tc.fails == "" && len(got.other) > 0 {
				t.Fatalf("apply returned %v, want %v named missing", err, tc.missing)
			}
			if !slices.Equal(calls, tc.calls) {
				t.Fatalf("apply made the calls %q, want %q", calls, tc.calls)
			}
			for _, name := range tc.missing {
				if _, there := s.streamConfig(t, name); there {
					t.Errorf("apply made %s, which it named missing", name)
				}
			}
			if _, there := s.streamConfig(t, "RESERVED"); there != slices.Contains(calls, stoodReserved) {
				t.Errorf("after the calls %q the hub holds RESERVED: %t", calls, there)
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

// Under the hold, Apply sends no update of a reserved row (topology.Store.Reserved) whose stream the
// hub holds and names it in one held change. It makes each declared consumer the hub lacks, refuses every other difference of the stream and its consumers, a raise it would make
// without the hold included, and returns a missing keyed lane as owed, not refused. It applies
// every other row. Without the hold it applies the reserved row as any other. The breaks it
// catches are an update of a reserved row under the hold, a consumer it fails to make, and a
// missing lane refused.
func TestApplyHoldsAReservedRowAndMakesOnlyTheConsumersItsStreamLacks(t *testing.T) {
	t.Parallel()
	row, plain := reservedRow(), plainRow("PLAIN", 1<<20)
	stores := []topology.Store{row, plain}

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
		{name: "10047 at a first creation", store: reserved, options: reconcile.Options{Hold: true, MakeMissing: true}},
		{name: "10005 naming insufficient storage at a first creation", store: reservedRow(),
			description: "no suitable peers for placement, insufficient storage", options: reconcile.Options{Hold: true, MakeMissing: true}},
		{name: "10005 naming no storage", store: small, description: "no suitable peers for placement, peer offline", ends: true},
		{name: "10005 naming no storage at a first creation", store: reservedRow(),
			description: "no suitable peers for placement, peer offline", options: reconcile.Options{Hold: true, MakeMissing: true}, ends: true},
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

// A copied bucket an older buckets create made holds no byte limit and no topology stamps. Apply sets
// both in one update, under the hold and without it, since the empty bucket refuses when it is full.
func applyLimitsAndStampsACopiedBucketAnOlderCreateMade(t *testing.T, h *hub) {
	row := rowNamed(t, "KV_"+topology.InterestBucket)
	for _, hold := range []bool{false, true} {
		older, _ := bus.CopiedBucketConfig(topology.InterestBucket, topology.Replicas)
		h.cluster.CreateKeyValue(t, h.api.(*nats.Conn), &older)
		changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: hold})
		want := []changeKey{{row.Name(), "", "max_bytes"}, {row.Name(), "", "metadata.envoy.topology.inputs"}, {row.Name(), "", "metadata.envoy.topology.version"}}
		if keys := changeKeys(changes); err != nil || !slices.Equal(keys, want) {
			t.Fatalf("hold %t: apply returned the changes %v (%v), want the first byte limit and the stamps set", hold, changes, err)
		}
		config := h.stream(t, row.Name())
		if config.MaxBytes != row.Config().MaxBytes || config.Metadata[topology.VersionMetadataKey] != topology.Version ||
			config.Metadata[topology.InputsMetadataKey] != topology.InputsDigest(topology.DefaultInputs()) {
			t.Fatalf("hold %t: after the apply the bucket holds a byte limit of %d and the metadata %v, want the row's limit and the stamps", hold, config.MaxBytes, config.Metadata)
		}
		h.deleteStream(t, row.Name())
		h.cluster.AwaitMetaApplied(t)
	}
}
