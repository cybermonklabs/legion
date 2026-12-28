package topology_test

import (
	"context"
	"fmt"
	"maps"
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

type withholding struct {
	mu     sync.Mutex
	asked  [][]string
	answer func(captures []string) reconcile.Verdict
}

func (w *withholding) why(_ context.Context, captures []string) reconcile.Verdict {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, captures)
	if w.answer == nil {
		return reconcile.Verdict{}
	}
	return w.answer(captures)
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

// Under the hold, on a stack that has not cut, Apply makes a reserved row's absent stream where
// nothing withholds the captures its create adds: one create of the complete row, its keyed lanes
// left out, which a read back finds equal to the row, then the row's declared consumers. It owes the
// keyed lanes and the fast batches to the held update.
// ENVOY_NOTIFICATIONS' row takes a fixture max_msg_size in place of the one production's
// measurement owes. The breaks it catches are a first creation that asks nothing, a create short of
// its row and a declared consumer left unmade.
func applyMakesAReservedRowsAbsentStreamNothingWithholds(t *testing.T, h *hub) {
	stores := []topology.Store{atFixtureMsgSize(rowNamed(t, topology.Stream))}
	var asked withholding
	changes, err := reconcile.Apply(testwait.Context(t), h.api, stores, reconcile.Options{Hold: true, BeforeCut: true, Withheld: asked.why})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(asked.asked) != 1 {
		t.Fatalf("Withheld was asked about %v, want ENVOY_NOTIFICATIONS' captures once", asked.asked)
	}
	captures := asked.asked[0]
	for _, want := range []string{"notifications.envoy.hold.barrier", "notifications.agent.>"} {
		if !slices.Contains(captures, want) {
			t.Fatalf("Withheld was asked about ENVOY_NOTIFICATIONS' captures %v, which lack %s", captures, want)
		}
	}
	for _, lane := range []string{"notifications.envoy.brokerwake.>", "notifications.envoy.notice.>"} {
		if slices.Contains(captures, lane) {
			t.Fatalf("Withheld was asked about ENVOY_NOTIFICATIONS' captures %v, which hold the keyed lane %s", captures, lane)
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
	differences, err := reconcile.Check(testwait.Context(t), h.api, stores, nil)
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
// ENVOY_NOTIFICATIONS' fixture value would not give it one, takes the same first creation where
// nothing withholds its one capture: the stream is made with its republish, its per-message TTLs and
// its denied purge, and Check then finds no difference. The table's own row,
// whose byte limit and max_msg_size wait for those inputs, is never made and never asked about:
// Apply owes it as unresolved. The breaks it catches are a first creation that asks nothing, a
// republish Check cannot match, and an unresolved reserved row made.
func applyMakesTheMailboxStreamAtAFixtureCapacity(t *testing.T, h *hub) {
	row := rowNamed(t, topology.MailboxStream)
	var asked withholding
	changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: true, BeforeCut: true, Withheld: asked.why})
	if err != nil || len(changes) != 1 || changes[0].Owing != reconcile.OwedUnresolved || len(asked.asked) != 0 {
		t.Fatalf("apply of the unresolved row returned %v (%v), asking Withheld about %v; want it owed as unresolved and Withheld asked nothing", changes, err, asked.asked)
	}
	if _, there := (&single{admin: h.admin}).streamConfig(t, topology.MailboxStream); there {
		t.Fatal("apply made ENVOY_MAILBOXES while its byte limit waits")
	}
	fixture := atFixtureMsgSize(row)
	stream := *fixture.Stream
	stream.MaxBytes = 64 << 20
	fixture.Stream = &stream
	changes, err = reconcile.Apply(testwait.Context(t), h.api, []topology.Store{fixture}, reconcile.Options{Hold: true, BeforeCut: true, Withheld: asked.why})
	if err != nil || !slices.Equal(changes, []reconcile.Change{{Stream: topology.MailboxStream}}) {
		t.Fatalf("apply returned %v (%v), want ENVOY_MAILBOXES made", changes, err)
	}
	if len(asked.asked) != 1 || !slices.Equal(asked.asked[0], []string{"notifications.envoy.mailbox.>"}) {
		t.Fatalf("Withheld was asked about %v, want ENVOY_MAILBOXES' one capture once", asked.asked)
	}
	config, _ := (&single{admin: h.admin}).streamConfig(t, topology.MailboxStream)
	if config.RePublish == nil || config.RePublish.Source != "notifications.envoy.mailbox.session.>" || config.RePublish.Destination != "envoy.live.session.>" ||
		!config.AllowMsgTTL || !config.DenyPurge || config.Duplicates != 72*time.Hour {
		t.Fatalf("ENVOY_MAILBOXES was made as %+v, want its row's republish, per-message TTLs, denied purge and 72-hour window", config)
	}
	if differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{fixture}, nil); err != nil || len(differences) != 0 {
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
	if differences, err := reconcile.Check(testwait.Context(t), s.api, []topology.Store{row}, nil); err != nil || len(differences) != 0 {
		t.Fatalf("Check of a stream with its declared republish finds %v (%v), want nothing", differences, err)
	}
	other := row
	otherStream := *row.Stream
	otherStream.RePublish = &nats.RePublish{Source: "test.REPUBLISHED.session.>", Destination: "elsewhere.session.>"}
	other.Stream = &otherStream
	differences, err := reconcile.Check(testwait.Context(t), s.api, []topology.Store{other}, nil)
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
// reserved row's absent stream: it refuses the stream and each of its declared consumers, naming held provisioning, and makes every other row. The break it catches is
// a topology Job that makes a reserved stream on a stack that has cut.
func TestApplyMakesNoReservedStreamAfterTheCut(t *testing.T) {
	t.Parallel()
	for _, options := range []reconcile.Options{{Hold: true}, {}, {BeforeCut: true}} {
		t.Run(fmt.Sprintf("hold %t before the cut %t", options.Hold, options.BeforeCut), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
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
		})
	}
}

const withheldWhy = "the fixture withholds it"

func withholds(subject string, outcome reconcile.Outcome) reconcile.Withholding {
	return func(_ context.Context, captures []string) reconcile.Verdict {
		if slices.Contains(captures, subject) {
			return reconcile.Verdict{Outcome: outcome, Why: withheldWhy}
		}
		return reconcile.Verdict{}
	}
}

var withheldOutcomes = []struct {
	name    string
	outcome reconcile.Outcome
	owing   reconcile.Owing
}{
	{"owed", reconcile.CapturesOwed, reconcile.OwedWithheld},
	{"awaited", reconcile.CapturesAwaited, reconcile.OwedAwaited},
	{"refused", reconcile.CapturesRefused, 0},
}

// Where the captures of a row's absent stream are withheld, Apply makes nothing of that stream under
// the hold, after the cut and without the hold, and makes the next row. Owed and awaited captures
// return the stream owed with the reason, each by its own kind, and each of its declared consumers
// owed as one only the topology Job makes, and refuse neither. Refused captures return the stream as
// a refused enable with the reason where the run would have made it, and leave it to the rule of a
// reserved stream where the run makes none. Check, asked the same, reports them missing, and owed or
// refused. The breaks it catches are a withheld stream made, an owed one refused as the hold and the
// cut refuse a reserved stream, an awaited one no reader can tell from an owed one, a refused one
// that reads as owed, and a Check that reports any of them as a plain difference.
func TestApplyOwesAWithheldRowsAbsentStream(t *testing.T) {
	t.Parallel()
	for _, withheld := range withheldOutcomes {
		for _, options := range []reconcile.Options{{Hold: true, BeforeCut: true}, {Hold: true}, {}} {
			t.Run(fmt.Sprintf("%s, hold %t before the cut %t", withheld.name, options.Hold, options.BeforeCut), func(t *testing.T) {
				t.Parallel()
				s := startServer(t, 1<<30)
				stores := []topology.Store{reservedRow(), plainRow("PLAIN", 1<<20)}
				options.Withheld = withholds("reserved.main.>", withheld.outcome)
				unmade := changeKey{"RESERVED", "", ""}
				consumers := []reconcile.Change{
					{Stream: "RESERVED", Consumer: "first", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
					{Stream: "RESERVED", Consumer: "second", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
				}
				var want []reconcile.Change
				var wantRefused, wantEnables []changeKey
				missing := reconcile.Difference{Stream: "RESERVED"}
				switch {
				case withheld.outcome != reconcile.CapturesRefused:
					want = append([]reconcile.Change{{Stream: "RESERVED", Owed: withheldWhy, Owing: withheld.owing}}, consumers...)
					missing.Owed, missing.Owing = withheldWhy, withheld.owing
				case options.Hold && options.BeforeCut:
					want, wantRefused, wantEnables = consumers, []changeKey{unmade}, []changeKey{unmade}
					missing.Refused = withheldWhy
				default:
					if options.Hold {
						want = []reconcile.Change{{Stream: "RESERVED", Held: true}}
					}
					wantRefused = []changeKey{unmade, {"RESERVED", "first", ""}, {"RESERVED", "second", ""}}
					missing.Refused = withheldWhy
				}
				want = append(slices.Clone(want), reconcile.Change{Stream: "PLAIN"})

				changes, err := reconcile.Apply(testwait.Context(t), s.api, stores, options)
				got := findingsOf(err)
				if !slices.Equal(changes, want) || !slices.Equal(refusedKeys(got), wantRefused) || !slices.Equal(got.enables, wantEnables) ||
					len(got.missing)+len(got.rooms)+len(got.other) > 0 {
					t.Fatalf("apply returned %v (%v), want %v, with %v refused and %v of them as enables", changes, err, want, wantRefused, wantEnables)
				}
				if len(wantEnables) > 0 && got.reasons[0] != withheldWhy {
					t.Fatalf("the refused enable gives the reason %q, want %q", got.reasons[0], withheldWhy)
				}
				if _, there := s.streamConfig(t, "RESERVED"); there {
					t.Fatal("apply made the withheld stream")
				}
				differences, err := reconcile.Check(testwait.Context(t), s.api, stores, options.Withheld)
				wantMissing := []reconcile.Difference{
					missing,
					{Stream: "RESERVED", Consumer: "first", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
					{Stream: "RESERVED", Consumer: "second", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
				}
				if err != nil || !slices.Equal(differences, wantMissing) {
					t.Fatalf("Check returned %v (%v), want %v", differences, err, wantMissing)
				}
				if !strings.Contains(differences[0].String(), withheldWhy) {
					t.Fatalf("Check's line %q does not give the reason", differences[0])
				}
			})
		}
	}
}

// A standing stream whose row adds a withheld capture is sent no update: Apply keeps its subjects
// and its lower byte limit, returns the subjects withheld with the reason, and raises the next row.
// Without the hold the byte limit is withheld too, since no update sets it; under the hold it is
// refused, as each other difference of a held row is. Refused captures are a refused enable without
// the hold, and under it, where the run adds none, refused as any difference of a held row. Check
// withholds the subjects alone, so a limit that drifts is still reported. A row that adds a capture
// nothing withholds is updated, and one whose stream holds the withheld capture already is left as
// it is. The breaks it catches are a capture added by an update, a refused enable that a held run
// reports for a capture it never adds, a withheld row that hides another difference from Check, and
// an unchanged row withheld.
func TestApplySendsNoUpdateOfAWithheldRow(t *testing.T) {
	t.Parallel()
	const kept, added = "test.WIDENED.kept.>", "test.WIDENED.added.>"
	subjects, limit := changeKey{"WIDENED", "", "subjects"}, changeKey{"WIDENED", "", "max_bytes"}
	for _, withheld := range withheldOutcomes {
		for _, reserved := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a held row %t", withheld.name, reserved), func(t *testing.T) {
				t.Parallel()
				s := startServer(t, 1<<30)
				widened, plain := plainRow("WIDENED", 4<<20), plainRow("PLAIN", 2<<20)
				widened.Stream.Subjects, widened.Reserved = []string{kept, added}, reserved
				for _, held := range []topology.Store{plainRow("WIDENED", 1<<20), plainRow("PLAIN", 1<<20)} {
					if held.Name() == "WIDENED" {
						held.Stream.Subjects = []string{kept}
					}
					if _, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{held}, reconcile.Options{}); err != nil {
						t.Fatalf("make %s: %v", held.Name(), err)
					}
				}
				stores := []topology.Store{widened, plain}
				changes, err := reconcile.Apply(testwait.Context(t), s.api, stores, reconcile.Options{Hold: true, Withheld: withholds(added, withheld.outcome)})
				wantOwed := map[changeKey]reconcile.Owing{}
				var wantRefused, wantEnables []changeKey
				switch refused := withheld.outcome == reconcile.CapturesRefused; {
				case refused:
					wantRefused = []changeKey{limit, subjects}
					if !reserved {
						wantEnables = wantRefused
					}
				case reserved:
					wantOwed[subjects], wantRefused = withheld.owing, []changeKey{limit}
				default:
					wantOwed[subjects], wantOwed[limit] = withheld.owing, withheld.owing
				}
				if got := owings(changes); !maps.Equal(got, wantOwed) {
					t.Fatalf("apply owed %v, want %v", got, wantOwed)
				}
				got := findingsOf(err)
				if !sameKeySet(refusedKeys(got), wantRefused) || !sameKeySet(got.enables, wantEnables) || len(got.missing)+len(got.rooms)+len(got.other) > 0 {
					t.Fatalf("apply returned %v, want %v refused and %v of them as enables", err, wantRefused, wantEnables)
				}
				if config, _ := s.streamConfig(t, "WIDENED"); !slices.Equal(config.Subjects, []string{kept}) || config.MaxBytes != 1<<20 {
					t.Fatalf("after the apply WIDENED captures %v within %d bytes, want it as the hub held it", config.Subjects, config.MaxBytes)
				}
				if config, _ := s.streamConfig(t, "PLAIN"); config.MaxBytes != 2<<20 {
					t.Fatalf("after the apply PLAIN holds %d bytes, want its row's", config.MaxBytes)
				}
				differences, err := reconcile.Check(testwait.Context(t), s.api, stores, withholds(added, withheld.outcome))
				if err != nil || len(differences) != 2 || differences[0].Field != "max_bytes" || differences[0].Owed+differences[0].Refused != "" ||
					differences[1].Field != "subjects" || differences[1].Owing != withheld.owing || differences[1].Owed+differences[1].Refused != withheldWhy ||
					!strings.Contains(differences[1].Declared, added) {
					t.Fatalf("Check returned %v (%v), want the byte limit as a difference and the subjects withheld", differences, err)
				}

				widened.Reserved = false
				other := withholds("test.WIDENED.other.>", withheld.outcome)
				if changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{widened}, reconcile.Options{Withheld: other}); err != nil || len(changes) != 2 {
					t.Fatalf("apply of a capture nothing withholds returned %v (%v), want the subjects and the byte limit set", changes, err)
				}
				standing := withholds(added, withheld.outcome)
				if changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{widened}, reconcile.Options{Withheld: standing}); err != nil || len(changes) != 0 {
					t.Fatalf("apply of a standing withheld capture returned %v (%v), want nothing", changes, err)
				}
			})
		}
	}
}

func sameKeySet(a, b []changeKey) bool {
	set := func(keys []changeKey) map[changeKey]int {
		counts := map[changeKey]int{}
		for _, key := range keys {
			counts[key]++
		}
		return counts
	}
	return maps.Equal(set(a), set(b))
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
	differences, err := reconcile.Check(testwait.Context(t), h.api, []topology.Store{row}, nil)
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
