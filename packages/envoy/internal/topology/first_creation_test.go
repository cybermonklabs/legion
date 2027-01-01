package topology_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func owings(changes []reconcile.Change) map[changeKey]reconcile.Owing {
	owed := map[changeKey]reconcile.Owing{}
	for _, change := range changes {
		if change.Owing != 0 {
			owed[changeKey{change.Stream, change.Consumer, change.Field}] = change.Owing
		}
	}
	return owed
}

// Under the hold and MakeMissing, Apply makes a reserved row's absent stream: one create of the complete
// row, its keyed lanes left out and owed, then the row's declared consumers. The breaks it catches are a
// create short of its row and a declared consumer left unmade.
func applyMakesAReservedRowsAbsentStream(t *testing.T, h *hub) {
	stores := []topology.Store{rowNamed(t, topology.Stream)}
	changes, err := reconcile.Apply(testwait.Context(t), h.api, stores, reconcile.Options{Hold: true, MakeMissing: true})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	made := []changeKey{{topology.Stream, "", ""}, {topology.Stream, "fanout-log-0", ""}}
	for _, key := range made {
		if !slices.ContainsFunc(changes, func(c reconcile.Change) bool {
			return c.Owing == 0 && (changeKey{c.Stream, c.Consumer, c.Field}) == key
		}) {
			t.Fatalf("apply returned %v, which does not make %v", changes, key)
		}
	}
	wantOwed := map[changeKey]reconcile.Owing{{topology.Stream, "", "subjects"}: reconcile.OwedLane}
	if got := owings(changes); !maps.Equal(got, wantOwed) {
		t.Fatalf("apply owed %v, want %v", got, wantOwed)
	}
	differences, err := reconcile.Check(testwait.Context(t), h.api, stores, reconcile.Options{})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	for _, difference := range differences {
		if difference.Owed == "" {
			t.Fatalf("after the create Check finds %v, which is not owed", difference)
		}
	}
	if config, _ := (&single{admin: h.admin}).streamConfig(t, topology.Stream); config.Metadata[topology.StreamIDMetadataKey] == "" {
		t.Fatalf("ENVOY_NOTIFICATIONS was made with the metadata %v, which holds no stream identity", config.Metadata)
	}
}

// ENVOY_MAILBOXES' row is made at its starting byte limit and with its republish and its 2-minute window.
// Check then finds no difference. The break it catches is a republish Check cannot match.
func applyMakesTheMailboxStreamAtItsStartingLimit(t *testing.T, h *hub) {
	row := rowNamed(t, topology.MailboxStream)
	changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: true, MakeMissing: true})
	if err != nil || !slices.Equal(changes, []reconcile.Change{{Stream: topology.MailboxStream}, {Stream: topology.MailboxStream, Consumer: topology.CatchupOldMailDurable}}) {
		t.Fatalf("apply returned %v (%v), want ENVOY_MAILBOXES and its reader made", changes, err)
	}
	config, _ := (&single{admin: h.admin}).streamConfig(t, topology.MailboxStream)
	if config.RePublish == nil || config.RePublish.Source != "notifications.envoy.mailbox.session.>" || config.RePublish.Destination != "envoy.live.session.>" ||
		config.MaxBytes != 20_000_000_000 || config.Duplicates != 2*time.Minute {
		t.Fatalf("ENVOY_MAILBOXES was made as %+v, want its row's republish, 20,000,000,000 B and 2-minute window", config)
	}
	if differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{}); err != nil || len(differences) != 0 {
		t.Fatalf("after the create Check finds %v (%v), want nothing", differences, err)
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
	if _, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{row}, reconcile.Options{MakeMissing: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if differences, err := reconcile.Check(testwait.Context(t), s.api, []topology.Store{row}, reconcile.Options{}); err != nil || len(differences) != 0 {
		t.Fatalf("Check of a stream with its declared republish finds %v (%v), want nothing", differences, err)
	}
	other := row
	otherStream := *row.Stream
	otherStream.RePublish = &nats.RePublish{Source: "test.REPUBLISHED.session.>", Destination: "elsewhere.session.>"}
	other.Stream = &otherStream
	differences, err := reconcile.Check(testwait.Context(t), s.api, []topology.Store{other}, reconcile.Options{})
	if err != nil || len(differences) != 1 || differences[0].Field != "republish" || differences[0].Declared != `"test.REPUBLISHED.session.> to elsewhere.session.>"` {
		t.Fatalf("Check against another destination finds %v (%v), want one republish difference", differences, err)
	}
	changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{other}, reconcile.Options{MakeMissing: true})
	if err != nil || len(changes) != 1 || changes[0].Field != "republish" {
		t.Fatalf("apply toward another destination returned %v (%v), want the republish set", changes, err)
	}
	if config, _ := s.streamConfig(t, "REPUBLISHED"); config.RePublish == nil || config.RePublish.Destination != "elsewhere.session.>" {
		t.Fatalf("after the apply the stream republishes %+v, want to elsewhere.session.>", config.RePublish)
	}
}

// A subject that a stream captures and its row does not declare, and a deny of deletes or purges that the
// row does not declare, are a later release's, which somebody took back. Apply keeps and names each, under
// the hold too, and sets what else the row declares.
func TestApplyLeavesWhatANewerReleaseSet(t *testing.T) {
	t.Parallel()
	for _, hold := range []bool{false, true} {
		t.Run(fmt.Sprintf("hold %t", hold), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			row := reservedRow()
			row.HeldSubjects, row.Consumers = nil, nil
			deployed := row.Config()
			deployed.Subjects = append(deployed.Subjects, "newer.>")
			deployed.DenyDelete, deployed.DenyPurge, deployed.MaxBytes = true, true, 1<<20
			s.make(t, deployed)

			changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{row}, reconcile.Options{Hold: hold})
			newer := map[changeKey]reconcile.Owing{
				{"RESERVED", "", "deny_delete"}: reconcile.OwedNewerRelease,
				{"RESERVED", "", "deny_purge"}:  reconcile.OwedNewerRelease,
				{"RESERVED", "", "subjects"}:    reconcile.OwedNewerRelease,
			}
			if got := owings(changes); !maps.Equal(got, newer) {
				t.Fatalf("apply owed %v (%v), want %v", got, err, newer)
			}
			var wantRefused []changeKey
			wantLimit := row.Config().MaxBytes
			if hold {
				wantRefused, wantLimit = []changeKey{{"RESERVED", "", "max_bytes"}}, deployed.MaxBytes
			}
			if got := findingsOf(err); !slices.Equal(refusedKeys(got), wantRefused) || len(got.missing)+len(got.rooms)+len(got.other) > 0 {
				t.Fatalf("apply returned %v, want %v refused", err, wantRefused)
			}
			config, _ := s.streamConfig(t, "RESERVED")
			if !slices.Equal(config.Subjects, deployed.Subjects) || !config.DenyDelete || !config.DenyPurge || config.MaxBytes != wantLimit {
				t.Fatalf("after the apply RESERVED is %+v, want its subjects and denies kept and a byte limit of %d", config, wantLimit)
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

// A reserved stream another client makes between Apply's read and its create is never updated: the create refuses, since the stream exists with another configuration, and Apply
// holds the stream as one the hub holds, making its declared consumers and refusing the raise it
// would make without the hold. The break it catches is a create that writes over a stream it did not
// make.
func TestApplyNeverUpdatesAReservedStreamItsCreateFindsMade(t *testing.T) {
	t.Parallel()
	s := startServer(t, 1<<30)
	row := reservedRow()
	theirs := row.Config()
	theirs.Subjects = []string{"reserved.main.>"}
	theirs.MaxBytes = 1 << 20
	hub := &racingCreate{Requester: s.api, subject: "$JS.API.STREAM.CREATE.RESERVED", before: func() { s.make(t, theirs) }}
	changes, err := reconcile.Apply(testwait.Context(t), hub, []topology.Store{row}, reconcile.Options{Hold: true, MakeMissing: true})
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

// ENVOY_NOTIFICATIONS as Apply makes it takes the listener's own ensure of the stream, as
// a listener that owns the stream opens it, and Check then finds only owed fields: the row carries
// every subject a listener build carries and the settings its ensure sets, so the ensure changes
// nothing Check compares. The break it catches is a row a listener's start would change, such as
// one without a subject the listener carries.
func theListenersEnsureLeavesTheFirstCreatedNotificationStreamAsItsRow(t *testing.T, h *hub) {
	row := rowNamed(t, topology.Stream)
	if _, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: true, MakeMissing: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	listener, err := bus.ConnectOwningStream([]string{h.cluster.Servers[0].URL()}, bus.WithReplicas(row.Config().Replicas), bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("open the stream as a listener that owns it: %v", err)
	}
	listener.Close()
	differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	for _, difference := range differences {
		if difference.Owed == "" {
			t.Fatalf("after the listener's ensure Check finds %v, which is not owed", difference)
		}
	}
}
