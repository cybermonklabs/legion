package topology_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type admission struct {
	stream   string
	captures []string
}

type admissions struct {
	mu     sync.Mutex
	asked  []admission
	answer func(stream string) error
}

func (a *admissions) admit(_ context.Context, stream string, captures []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, admission{stream, slices.Clone(captures)})
	if a.answer == nil {
		return nil
	}
	return a.answer(stream)
}

func (a *admissions) streams() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	streams := make([]string, len(a.asked))
	for i, asked := range a.asked {
		streams[i] = asked.stream
	}
	return streams
}

func owings(changes []reconcile.Change) map[changeKey]reconcile.Owing {
	owed := map[changeKey]reconcile.Owing{}
	for _, change := range changes {
		if change.Owing != 0 {
			owed[changeKey{change.Stream, change.Consumer, change.Field}] = change.Owing
		}
	}
	return owed
}

// Under the hold, on a stack that has not cut, Apply makes a reserved row's absent stream once
// Admit passes the captures its create adds: one create of the complete row, its create-only
// captures included and its keyed lanes left out, which a read back finds equal to the row, then
// the row's declared consumers. It owes the keyed lanes and the fast batches to the held update.
// ENVOY_NOTIFICATIONS' row takes a fixture max_msg_size in place of the one production's
// measurement owes. The breaks it catches are a first creation that skips Admit, a create short of
// its row and a declared consumer left unmade.
func applyMakesAReservedRowsAbsentStreamOnceAdmitted(t *testing.T, h *hub) {
	stores := []topology.Store{atFixtureMsgSize(rowNamed(t, topology.Stream))}
	var asked admissions
	changes, err := reconcile.Apply(testwait.Context(t), h.api, stores, reconcile.Options{Hold: true, BeforeCut: true, Admit: asked.admit})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := asked.streams(); !slices.Equal(got, []string{topology.Stream}) {
		t.Fatalf("Admit was asked for %v, want ENVOY_NOTIFICATIONS once", got)
	}
	captures := asked.asked[0].captures
	for _, want := range []string{"notifications.envoy.mark.owner.>", "notifications.envoy.ownerwake.>", "notifications.envoy.hold.barrier", "notifications.agent.>"} {
		if !slices.Contains(captures, want) {
			t.Fatalf("Admit was asked about ENVOY_NOTIFICATIONS' captures %v, which lack %s", captures, want)
		}
	}
	for _, lane := range []string{"notifications.envoy.brokerwake.>", "notifications.envoy.notice.>"} {
		if slices.Contains(captures, lane) {
			t.Fatalf("Admit was asked about ENVOY_NOTIFICATIONS' captures %v, which hold the keyed lane %s", captures, lane)
		}
	}
	made := []changeKey{{topology.Stream, "", ""}, {topology.Stream, topology.ClickHouseNotificationsDurable, ""}}
	for _, key := range made {
		if !slices.ContainsFunc(changes, func(c reconcile.Change) bool {
			return c.Owing == 0 && (changeKey{c.Stream, c.Consumer, c.Field}) == key
		}) {
			t.Fatalf("apply returned %v, which does not make %v", changes, key)
		}
	}
	wantOwed := map[changeKey]reconcile.Owing{
		{topology.Stream, "", "allow_batched"}: reconcile.OwedHeldUpdate,
		{topology.Stream, "", "subjects"}:      reconcile.OwedLane,
	}
	if got := owings(changes); len(got) != len(wantOwed) || got[changeKey{topology.Stream, "", "allow_batched"}] != reconcile.OwedHeldUpdate ||
		got[changeKey{topology.Stream, "", "subjects"}] != reconcile.OwedLane {
		t.Fatalf("apply owed %v, want %v", got, wantOwed)
	}
	differences, err := reconcile.Check(testwait.Context(t), h.api, stores)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	for _, difference := range differences {
		if difference.Owed == "" {
			t.Fatalf("after the first creation Check finds %v, which is not owed", difference)
		}
	}
	if config, _ := (&single{admin: h.admin}).streamConfig(t, topology.Stream); config.Metadata[topology.StreamIDMetadataKey] == "" {
		t.Fatalf("ENVOY_NOTIFICATIONS was made with the metadata %v, which holds no stream identity", config.Metadata)
	}
}

// ENVOY_MAILBOXES' row, at a fixture capacity in place of the counts its owners owe and at a fixture
// max_msg_size of its own, since the role service's growth term of it is owed too, so that
// ENVOY_NOTIFICATIONS' fixture value would not give it one, takes the same first creation once
// Admit passes its one capture: the stream is made with its republish, its per-message TTLs, its
// denied purge and its atomic batches, and Check then finds no difference. The table's own row,
// whose byte limit and max_msg_size wait for those inputs, is never made and never asked about:
// Apply owes it as unresolved. The breaks it catches are a first creation that skips Admit, a
// republish Check cannot match, and an unresolved reserved row made.
func applyMakesTheMailboxStreamOnceAdmittedAtAFixtureCapacity(t *testing.T, h *hub) {
	row := rowNamed(t, topology.MailboxStream)
	var asked admissions
	changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: true, BeforeCut: true, Admit: asked.admit})
	if err != nil || len(changes) != 1 || changes[0].Owing != reconcile.OwedUnresolved || len(asked.streams()) != 0 {
		t.Fatalf("apply of the unresolved row returned %v (%v), asking Admit for %v; want it owed as unresolved and Admit asked nothing", changes, err, asked.streams())
	}
	if _, there := (&single{admin: h.admin}).streamConfig(t, topology.MailboxStream); there {
		t.Fatal("apply made ENVOY_MAILBOXES while its byte limit waits")
	}
	fixture := atFixtureMsgSize(row)
	stream := *fixture.Stream
	stream.MaxBytes = 64 << 20
	fixture.Stream = &stream
	changes, err = reconcile.Apply(testwait.Context(t), h.api, []topology.Store{fixture}, reconcile.Options{Hold: true, BeforeCut: true, Admit: asked.admit})
	if err != nil || !slices.Equal(changes, []reconcile.Change{{Stream: topology.MailboxStream}}) {
		t.Fatalf("apply returned %v (%v), want ENVOY_MAILBOXES made", changes, err)
	}
	if len(asked.asked) != 1 || !slices.Equal(asked.asked[0].captures, []string{"notifications.envoy.mailbox.>"}) {
		t.Fatalf("Admit was asked %+v, want ENVOY_MAILBOXES' one capture once", asked.asked)
	}
	config, _ := (&single{admin: h.admin}).streamConfig(t, topology.MailboxStream)
	if config.RePublish == nil || config.RePublish.Source != "notifications.envoy.mailbox.session.>" || config.RePublish.Destination != "envoy.live.session.>" ||
		!config.AllowMsgTTL || !config.DenyPurge || config.Duplicates != 72*time.Hour {
		t.Fatalf("ENVOY_MAILBOXES was made as %+v, want its row's republish, per-message TTLs, denied purge and 72-hour window", config)
	}
	if differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{fixture}); err != nil || len(differences) != 0 {
		t.Fatalf("after the first creation Check finds %v (%v), want nothing", differences, err)
	}
}

// Check holds a stream's declared republish: one equal to the row's is no difference, and one of
// another destination, or none where the row declares one, is a republish difference that Apply
// sets to the row's. The break it catches is a republish compared as always undeclared.
func TestCheckComparesADeclaredRepublish(t *testing.T) {
	t.Parallel()
	s := startServer(t, 1<<30)
	row := plainRow("REPUBLISHED", 1<<20)
	row.Stream.RePublish = &nats.RePublish{Source: "test.REPUBLISHED.session.>", Destination: "live.session.>"}
	if _, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{row}, reconcile.Options{}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if differences, err := reconcile.Check(testwait.Context(t), s.api, []topology.Store{row}); err != nil || len(differences) != 0 {
		t.Fatalf("Check of a stream with its declared republish finds %v (%v), want nothing", differences, err)
	}
	other := row
	otherStream := *row.Stream
	otherStream.RePublish = &nats.RePublish{Source: "test.REPUBLISHED.session.>", Destination: "elsewhere.session.>"}
	other.Stream = &otherStream
	differences, err := reconcile.Check(testwait.Context(t), s.api, []topology.Store{other})
	if err != nil || len(differences) != 1 || differences[0].Field != "republish" || differences[0].Declared != `"test.REPUBLISHED.session.> to elsewhere.session.>"` {
		t.Fatalf("Check against another destination finds %v (%v), want one republish difference", differences, err)
	}
	changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{other}, reconcile.Options{})
	if err != nil || len(changes) != 1 || changes[0].Field != "republish" {
		t.Fatalf("apply toward another destination returned %v (%v), want the republish set", changes, err)
	}
	if config, _ := s.streamConfig(t, "REPUBLISHED"); config.RePublish == nil || config.RePublish.Destination != "elsewhere.session.>" {
		t.Fatalf("after the apply the stream republishes %+v, want to elsewhere.session.>", config.RePublish)
	}
}

// After the cut, which the hold without BeforeCut stands for, and without the hold, Apply makes no
// reserved row's absent stream and asks Admit nothing: it refuses the stream and each of its
// declared consumers, naming held provisioning, and makes every other row. The break it catches is
// a topology Job that makes a reserved stream on a stack that has cut.
func TestApplyMakesNoReservedStreamAfterTheCut(t *testing.T) {
	t.Parallel()
	for _, options := range []reconcile.Options{{Hold: true}, {}, {BeforeCut: true}} {
		t.Run(fmt.Sprintf("hold %t before the cut %t", options.Hold, options.BeforeCut), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			var asked admissions
			options.Admit = asked.admit
			_, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{reservedRow(), plainRow("PLAIN", 1<<20)}, options)
			got := findingsOf(err)
			want := []changeKey{{"RESERVED", "", ""}, {"RESERVED", "first", ""}, {"RESERVED", "second", ""}}
			if keys := refusedKeys(got); !slices.Equal(keys, want) || len(got.missing)+len(got.rooms)+len(got.other) > 0 {
				t.Fatalf("apply returned %v, want the reserved stream and its consumers refused", err)
			}
			for _, reason := range got.reasons {
				if !strings.Contains(reason, "held provisioning") {
					t.Fatalf("apply refused the reserved stream for %q, which does not name held provisioning", reason)
				}
			}
			if _, there := s.streamConfig(t, "RESERVED"); there {
				t.Fatal("apply made the reserved stream after the cut")
			}
			if _, there := s.streamConfig(t, "PLAIN"); !there {
				t.Fatal("apply left PLAIN unmade")
			}
			if streams := asked.streams(); !slices.Equal(streams, []string{"PLAIN"}) {
				t.Fatalf("Admit was asked for %v, want PLAIN alone", streams)
			}
		})
	}
}

// Held provisioning makes a reserved row's absent stream once Admit passes its captures, and raises
// one the hub holds to its row. The breaks it catches are held provisioning that leaves the stream
// to a topology Job, one that skips Admit, and one that holds the stream it is there to change.
func TestHeldProvisioningMakesAReservedRowsAbsentStreamAndRaisesOneThere(t *testing.T) {
	t.Parallel()
	s := startServer(t, 1<<30)
	refused := errors.New("the fixture refuses it")
	asked := admissions{answer: func(string) error { return refused }}
	options := reconcile.Options{Provision: true, Admit: asked.admit}
	row := reservedRow()
	row.Consumers = nil
	if changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{row}, options); err == nil {
		t.Fatalf("apply made %v past Admit's refusal", changes)
	}
	if _, there := s.streamConfig(t, "RESERVED"); there {
		t.Fatal("apply made the reserved stream past Admit's refusal")
	}
	asked.answer = nil
	if _, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{row}, options); err != nil {
		t.Fatalf("held provisioning of the absent stream: %v", err)
	}
	if config, there := s.streamConfig(t, "RESERVED"); !there || config.MaxBytes != row.Stream.MaxBytes {
		t.Fatalf("held provisioning left RESERVED as %+v, there %t; want it made at its row", config, there)
	}
	stream := *row.Stream
	stream.MaxBytes *= 2
	row.Stream = &stream
	if _, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{row}, options); err != nil {
		t.Fatalf("held provisioning of the raise: %v", err)
	}
	if config, _ := s.streamConfig(t, "RESERVED"); config.MaxBytes != stream.MaxBytes {
		t.Fatalf("held provisioning left RESERVED's byte limit at %d, want %d", config.MaxBytes, stream.MaxBytes)
	}
}

// Where Admit refuses the captures of a reserved row's first creation, or answers that its
// admission waits, Apply makes nothing of that store: it returns the stream owed with Admit's
// words, refused or waiting, and each of its declared consumers owed as one only the topology Job
// makes, refuses the absent stream as the hold refuses each reserved store it leaves absent, and
// goes on to the next row. The break it catches is a first creation that goes ahead past Admit.
func TestApplyOwesAReservedStreamAdmitDoesNotPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer error
		owing  reconcile.Owing
	}{
		{"refused", errors.New("the fixture refuses it"), reconcile.OwedAdmissionRefused},
		{"waiting", fmt.Errorf("the fixture waits: %w", reconcile.ErrAdmissionWaits), reconcile.OwedAdmissionWaits},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			asked := admissions{answer: func(stream string) error {
				if stream == "RESERVED" {
					return row.answer
				}
				return nil
			}}
			changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{reservedRow(), plainRow("PLAIN", 1<<20)},
				reconcile.Options{Hold: true, BeforeCut: true, Admit: asked.admit})
			got := findingsOf(err)
			if keys := refusedKeys(got); !slices.Equal(keys, []changeKey{{"RESERVED", "", ""}}) || len(got.missing)+len(got.rooms)+len(got.other) > 0 ||
				!strings.Contains(got.reasons[0], "first creation waits for the deny read") {
				t.Fatalf("apply returned %v, want the absent reserved stream refused alone", err)
			}
			want := []reconcile.Change{
				{Stream: "RESERVED", Owed: row.answer.Error(), Owing: row.owing},
				{Stream: "RESERVED", Consumer: "first", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
				{Stream: "RESERVED", Consumer: "second", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
				{Stream: "PLAIN"},
			}
			if !slices.Equal(changes, want) {
				t.Fatalf("apply returned the changes %v, want %v", changes, want)
			}
			if _, there := s.streamConfig(t, "RESERVED"); there {
				t.Fatal("apply made the reserved stream past Admit")
			}
		})
	}
}

type racingCreate struct {
	reconcile.Requester
	subject string
	once    sync.Once
	before  func()
}

func (r *racingCreate) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if subject == r.subject {
		r.once.Do(r.before)
	}
	return r.Requester.RequestWithContext(ctx, subject, data)
}

// A reserved stream another client makes between the first creation's read and its create is
// never updated: the create refuses, since the stream exists with another configuration, and Apply
// holds the stream as one the hub holds, making its declared consumers and refusing the raise it
// would make without the hold. The break it catches is a first creation that writes over a stream
// it did not make.
func TestApplyNeverUpdatesAReservedStreamItsFirstCreationFindsMade(t *testing.T) {
	t.Parallel()
	s := startServer(t, 1<<30)
	row := reservedRow()
	theirs := row.Config()
	theirs.Subjects = []string{"reserved.main.>"}
	theirs.MaxBytes = 1 << 20
	hub := &racingCreate{Requester: s.api, subject: "$JS.API.STREAM.CREATE.RESERVED", before: func() { s.make(t, theirs) }}
	changes, err := reconcile.Apply(testwait.Context(t), hub, []topology.Store{row}, reconcile.Options{Hold: true, BeforeCut: true})
	got := findingsOf(err)
	if keys := refusedKeys(got); !slices.Equal(keys, []changeKey{{"RESERVED", "", "max_bytes"}}) || len(got.missing)+len(got.rooms)+len(got.other) > 0 {
		t.Fatalf("apply returned %v, want the raise of RESERVED's byte limit refused alone", err)
	}
	if config, _ := s.streamConfig(t, "RESERVED"); config.MaxBytes != 1<<20 || !slices.Equal(config.Subjects, theirs.Subjects) {
		t.Fatalf("RESERVED holds a byte limit of %d and the subjects %v, want both as the other client made them", config.MaxBytes, config.Subjects)
	}
	for _, durable := range []string{"first", "second"} {
		if _, there := s.consumerConfig(t, "RESERVED", durable); !there {
			t.Fatalf("apply did not make %s on the stream it found made", durable)
		}
	}
	if keys := changeKeys(changes); !slices.Equal(keys, []changeKey{{"RESERVED", "", ""}, {"RESERVED", "", "subjects"}, {"RESERVED", "first", ""}, {"RESERVED", "second", ""}}) || !changes[0].Held {
		t.Fatalf("apply returned the changes %v, want RESERVED held, its lane owed and both consumers made", changes)
	}
}

// ENVOY_NOTIFICATIONS made by its first creation, at a fixture max_msg_size, takes the listener's
// own ensure of the stream, as a listener that owns the stream opens it, and Check then finds only
// owed fields: the row carries every subject a listener build carries and the settings its ensure
// sets, so the ensure changes nothing Check compares. The break it catches is a row a listener's
// start would change, such as one without a subject the listener carries.
func theListenersEnsureLeavesTheFirstCreatedNotificationStreamAsItsRow(t *testing.T, h *hub) {
	row := atFixtureMsgSize(rowNamed(t, topology.Stream))
	if _, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: true, BeforeCut: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	listener, err := bus.ConnectOwningStream([]string{h.cluster.Servers[0].URL()}, bus.WithReplicas(row.Config().Replicas), bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("open the stream as a listener that owns it: %v", err)
	}
	listener.Close()
	differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	for _, difference := range differences {
		if difference.Owed == "" {
			t.Fatalf("after the listener's ensure Check finds %v, which is not owed", difference)
		}
	}
}

// AddedCaptures reads, without a write, the subjects Apply would add under the same options:
// every subject of a stream it would make, the keyed lanes left out, and each declared subject an
// existing stream lacks; nothing for a reserved stream it holds or does not make, a copied bucket or
// an unresolved store. The breaks it catches are a read that misses a stream the run makes, or one
// that names a capture the run does not add.
func TestAddedCapturesNamesWhatApplyWouldCapture(t *testing.T) {
	t.Parallel()
	s := startServer(t, 1<<30)
	behind := plainRow("BEHIND", 1<<20)
	behind.Stream.Subjects = []string{"test.BEHIND.one.>", "test.BEHIND.two.>"}
	deployed := behind.Config()
	deployed.Subjects = []string{"test.BEHIND.one.>"}
	s.make(t, deployed)
	heldRow := reservedRow()
	heldRow.Stream.Name, heldRow.Stream.Subjects, heldRow.HeldSubjects = "HELD", []string{"held.main.>", "held.more.>"}, nil
	heldRow.Consumers = nil
	heldDeployed := heldRow.Config()
	heldDeployed.Subjects = []string{"held.main.>"}
	s.make(t, heldDeployed)
	unresolved := plainRow("UNRESOLVED", 0)
	stores := []topology.Store{plainRow("PLAIN", 1<<20), reservedRow(), behind, heldRow, copiedRow("copied_missing", 1<<20), unresolved}
	for _, row := range []struct {
		options reconcile.Options
		want    []reconcile.Capture
	}{
		{reconcile.Options{Hold: true, BeforeCut: true}, []reconcile.Capture{
			{Stream: "PLAIN", Subjects: []string{"test.PLAIN.>"}},
			{Stream: "RESERVED", Subjects: []string{"reserved.main.>"}},
			{Stream: "BEHIND", Subjects: []string{"test.BEHIND.two.>"}},
		}},
		{reconcile.Options{Hold: true}, []reconcile.Capture{
			{Stream: "PLAIN", Subjects: []string{"test.PLAIN.>"}},
			{Stream: "BEHIND", Subjects: []string{"test.BEHIND.two.>"}},
		}},
		{reconcile.Options{}, []reconcile.Capture{
			{Stream: "PLAIN", Subjects: []string{"test.PLAIN.>"}},
			{Stream: "BEHIND", Subjects: []string{"test.BEHIND.two.>"}},
			{Stream: "HELD", Subjects: []string{"held.more.>"}},
		}},
		{reconcile.Options{Provision: true}, []reconcile.Capture{
			{Stream: "PLAIN", Subjects: []string{"test.PLAIN.>"}},
			{Stream: "RESERVED", Subjects: []string{"reserved.main.>"}},
			{Stream: "BEHIND", Subjects: []string{"test.BEHIND.two.>"}},
			{Stream: "HELD", Subjects: []string{"held.more.>"}},
		}},
	} {
		added, err := reconcile.AddedCaptures(testwait.Context(t), s.api, stores, row.options)
		if err != nil {
			t.Fatalf("read the added captures under %+v: %v", row.options, err)
		}
		if !slices.EqualFunc(added, row.want, func(a, b reconcile.Capture) bool { return a.Stream == b.Stream && slices.Equal(a.Subjects, b.Subjects) }) {
			t.Fatalf("under %+v the added captures are %v, want %v", row.options, added, row.want)
		}
	}
	for _, name := range []string{"PLAIN", "RESERVED", "KV_copied_missing", "UNRESOLVED"} {
		if _, there := s.streamConfig(t, name); there {
			t.Fatalf("reading the added captures made %s", name)
		}
	}
	if config, _ := s.streamConfig(t, "BEHIND"); !slices.Equal(config.Subjects, deployed.Subjects) {
		t.Fatalf("reading the added captures left BEHIND with the subjects %v, want %v", config.Subjects, deployed.Subjects)
	}
}
