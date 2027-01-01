package topology_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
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
	answer func(captures []string) string
}

func (w *withholding) why(captures []string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, captures)
	if w.answer == nil {
		return ""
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

// Under the hold and MakeMissing, Apply makes a reserved row's absent stream where nothing withholds the
// captures its create adds: one create of the complete row, its keyed lanes left out and owed, then the
// row's declared consumers. The breaks it catches are a create that asks nothing, one short of its row
// and a declared consumer left unmade.
func applyMakesAReservedRowsAbsentStreamNothingWithholds(t *testing.T, h *hub) {
	stores := []topology.Store{rowNamed(t, topology.Stream)}
	var asked withholding
	changes, err := reconcile.Apply(testwait.Context(t), h.api, stores, reconcile.Options{Hold: true, MakeMissing: true, Withheld: asked.why})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(asked.asked) != 1 {
		t.Fatalf("Withheld was asked about %v, want ENVOY_NOTIFICATIONS' captures once", asked.asked)
	}
	captures := asked.asked[0]
	for _, want := range []string{"notifications.envoy.agentinput.cut", "notifications.agent.>"} {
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

// ENVOY_MAILBOXES' row is made where nothing withholds its capture, at its starting byte limit and
// with its republish and its 2-minute window. Check then finds no difference. The breaks it catches are
// a create that asks nothing and a republish Check cannot match.
func applyMakesTheMailboxStreamAtItsStartingLimit(t *testing.T, h *hub) {
	row := rowNamed(t, topology.MailboxStream)
	var asked withholding
	changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{Hold: true, MakeMissing: true, Withheld: asked.why})
	if err != nil || !slices.Equal(changes, []reconcile.Change{{Stream: topology.MailboxStream}, {Stream: topology.MailboxStream, Consumer: topology.CatchupOldMailDurable}}) {
		t.Fatalf("apply returned %v (%v), want ENVOY_MAILBOXES and its reader made", changes, err)
	}
	if captures := []string{"notifications.envoy.mailbox.session.>"}; len(asked.asked) != 1 || !slices.Equal(asked.asked[0], captures) {
		t.Fatalf("Withheld was asked about %v, want ENVOY_MAILBOXES' captures %v once", asked.asked, captures)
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
	if _, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{row}, reconcile.Options{}); err != nil {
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
	changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{other}, reconcile.Options{})
	if err != nil || len(changes) != 1 || changes[0].Field != "republish" {
		t.Fatalf("apply toward another destination returned %v (%v), want the republish set", changes, err)
	}
	if config, _ := s.streamConfig(t, "REPUBLISHED"); config.RePublish == nil || config.RePublish.Destination != "elsewhere.session.>" {
		t.Fatalf("after the apply the stream republishes %+v, want to elsewhere.session.>", config.RePublish)
	}
}

const withheldWhy = "the fixture withholds it"

func withholds(subject string) reconcile.Withholding {
	return func(captures []string) string {
		if slices.Contains(captures, subject) {
			return withheldWhy
		}
		return ""
	}
}

// Where each capture of a row's absent stream is withheld, Apply makes nothing of that stream,
// whatever the hold and MakeMissing say: it returns the stream owed with the reason, and each of its
// declared consumers owed as one only the topology Job makes, refuses neither, and makes the next row.
// Check, asked the same, reports them missing and owed. The breaks it catches are a withheld stream
// made, one named missing as a reserved stream nothing withholds is, and a Check that reports it as a
// plain difference.
func TestApplyOwesAWithheldRowsAbsentStream(t *testing.T) {
	t.Parallel()
	for _, options := range []reconcile.Options{{Hold: true, MakeMissing: true}, {MakeMissing: true}, {Hold: true}, {}} {
		t.Run(fmt.Sprintf("hold %t, make %t", options.Hold, options.MakeMissing), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			stores := []topology.Store{reservedRow(), plainRow("PLAIN", 1<<20)}
			options.Withheld = withholds("reserved.main.>")
			changes, err := reconcile.Apply(testwait.Context(t), s.api, stores, options)
			want := []reconcile.Change{
				{Stream: "RESERVED", Owed: withheldWhy, Owing: reconcile.OwedWithheld},
				{Stream: "RESERVED", Consumer: "first", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
				{Stream: "RESERVED", Consumer: "second", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
				{Stream: "PLAIN"},
			}
			if err != nil || !slices.Equal(changes, want) {
				t.Fatalf("apply returned %v (%v), want %v and nothing refused", changes, err, want)
			}
			if _, there := s.streamConfig(t, "RESERVED"); there {
				t.Fatal("apply made the withheld stream")
			}
			differences, err := reconcile.Check(testwait.Context(t), s.api, stores, reconcile.Options{Withheld: options.Withheld})
			wantMissing := []reconcile.Difference{
				{Stream: "RESERVED", Owed: withheldWhy, Owing: reconcile.OwedWithheld},
				{Stream: "RESERVED", Consumer: "first", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
				{Stream: "RESERVED", Consumer: "second", Owed: reconcile.ConsumerOfUnmadeStream, Owing: reconcile.OwedStoreUnmade},
			}
			if err != nil || !slices.Equal(differences, wantMissing) {
				t.Fatalf("Check returned %v (%v), want %v", differences, err, wantMissing)
			}
		})
	}
}

func owedCapture(stream, subject string) reconcile.Change {
	return reconcile.Change{Stream: stream, Field: "subjects", From: "absent", To: strconv.Quote(subject), Owed: withheldWhy, Owing: reconcile.OwedWithheld}
}

func owedDifference(change reconcile.Change) reconcile.Difference {
	return reconcile.Difference{Stream: change.Stream, Field: change.Field, Declared: change.To, Deployed: change.From, Owed: change.Owed, Owing: change.Owing}
}

// A subject that waits holds back no other setting of its stream: Apply leaves the subject out, returns it
// owed with the reason, and raises the stream's byte limit. Under the hold it refuses the raise of a
// reserved row, as each other difference of one. Check owes the subject alone, so a limit that drifts is
// still reported. A later run adds the subject once nothing withholds it, and a stream that captures it
// already keeps it.
func TestApplyLeavesOutACaptureThatWaitsAndSetsTheRest(t *testing.T) {
	t.Parallel()
	const kept, added = "test.WIDENED.kept.>", "test.WIDENED.added.>"
	raised := func(stream, to string) reconcile.Change {
		return reconcile.Change{Stream: stream, Field: "max_bytes", From: "1048576", To: to}
	}
	for _, reserved := range []bool{false, true} {
		t.Run(fmt.Sprintf("reserved %t", reserved), func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			widened, plain := plainRow("WIDENED", 4<<20), plainRow("PLAIN", 2<<20)
			widened.Stream.Subjects, widened.Reserved = []string{kept, added}, reserved
			for _, row := range []topology.Store{widened, plain} {
				held := row.Config()
				held.Subjects, held.MaxBytes = held.Subjects[:1], 1<<20
				s.make(t, held)
			}
			stores, waits := []topology.Store{widened, plain}, owedCapture("WIDENED", added)
			changes, err := reconcile.Apply(testwait.Context(t), s.api, stores, reconcile.Options{Hold: true, Withheld: withholds(added)})
			want, wantLimit := []reconcile.Change{raised("WIDENED", "4194304"), waits, raised("PLAIN", "2097152")}, int64(4<<20)
			var wantRefused []changeKey
			if reserved {
				want[0], wantLimit = reconcile.Change{Stream: "WIDENED", Held: true}, 1<<20
				wantRefused = []changeKey{{"WIDENED", "", "max_bytes"}}
			}
			if !slices.Equal(changes, want) {
				t.Fatalf("apply returned the changes %v, want %v", changes, want)
			}
			if got := findingsOf(err); !slices.Equal(refusedKeys(got), wantRefused) || len(got.missing)+len(got.rooms)+len(got.other) > 0 {
				t.Fatalf("apply returned %v, want %v refused", err, wantRefused)
			}
			if config, _ := s.streamConfig(t, "WIDENED"); !slices.Equal(config.Subjects, []string{kept}) || config.MaxBytes != wantLimit {
				t.Fatalf("after the apply WIDENED captures %v within %d bytes, want %s alone within %d", config.Subjects, config.MaxBytes, kept, wantLimit)
			}
			differences, err := reconcile.Check(testwait.Context(t), s.api, stores, reconcile.Options{Withheld: withholds(added)})
			wantFound := []reconcile.Difference{owedDifference(waits)}
			if reserved {
				wantFound = slices.Insert(wantFound, 0, reconcile.Difference{Stream: "WIDENED", Field: "max_bytes", Declared: "4194304", Deployed: "1048576"})
			}
			if err != nil || !slices.Equal(differences, wantFound) {
				t.Fatalf("Check returned %v (%v), want %v", differences, err, wantFound)
			}

			widened.Reserved = false
			changes, err = reconcile.Apply(testwait.Context(t), s.api, []topology.Store{widened}, reconcile.Options{Withheld: withholds("test.WIDENED.other.>")})
			if config, _ := s.streamConfig(t, "WIDENED"); err != nil || len(owings(changes)) > 0 || !sameSet(config.Subjects, []string{kept, added}) || config.MaxBytes != 4<<20 {
				t.Fatalf("apply of a capture nothing withholds returned %v (%v) and left %v within %d bytes, want the row's", changes, err, config.Subjects, config.MaxBytes)
			}
			if changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{widened}, reconcile.Options{Withheld: withholds(added)}); err != nil || len(changes) != 0 {
				t.Fatalf("apply of a standing withheld capture returned %v (%v), want nothing", changes, err)
			}
		})
	}
}

// A stream that the hub lacks is made at once with each subject that waits for nothing, and its consumers
// with it, so it stores messages before the others may come. Each subject that waits is owed, and a later
// run adds it in place.
func TestApplyMakesAStreamWithoutTheCapturesThatWait(t *testing.T) {
	t.Parallel()
	const now, later = "test.PART.now.>", "test.PART.later.>"
	s := startServer(t, 1<<30)
	row := plainRow("PART", 1<<20)
	row.Stream.Subjects = []string{later, now}
	row.Consumers = []topology.Consumer{{Config: nats.ConsumerConfig{Durable: "reader", AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second, FilterSubjects: []string{later, now}}}}
	stores, waits := []topology.Store{row}, owedCapture("PART", later)
	withheld := reconcile.Options{Withheld: withholds(later)}
	publish := func(subject string) {
		t.Helper()
		if _, err := s.admin.Publish(subject, nil, nats.Context(testwait.Context(t))); err != nil {
			t.Fatalf("publish on %s: %v, want it stored", subject, err)
		}
	}

	changes, err := reconcile.Apply(testwait.Context(t), s.api, stores, withheld)
	if want := []reconcile.Change{{Stream: "PART"}, waits, {Stream: "PART", Consumer: "reader"}}; err != nil || !slices.Equal(changes, want) {
		t.Fatalf("apply returned %v (%v), want %v", changes, err, want)
	}
	if config, _ := s.streamConfig(t, "PART"); !slices.Equal(config.Subjects, []string{now}) {
		t.Fatalf("PART was made with the subjects %v, want %s alone", config.Subjects, now)
	}
	publish("test.PART.now.one")
	if differences, err := reconcile.Check(testwait.Context(t), s.api, stores, withheld); err != nil || !slices.Equal(differences, []reconcile.Difference{owedDifference(waits)}) {
		t.Fatalf("Check returned %v (%v), want the subject that waits owed alone", differences, err)
	}

	changes, err = reconcile.Apply(testwait.Context(t), s.api, stores, reconcile.Options{})
	if keys := changeKeys(changes); err != nil || !slices.Equal(keys, []changeKey{{"PART", "", "subjects"}}) || changes[0].Owed != "" {
		t.Fatalf("the later apply returned %v (%v), want the subject added", changes, err)
	}
	publish("test.PART.later.one")
	if state := s.state(t, "PART"); state.Msgs != 2 {
		t.Fatalf("after the later apply PART holds %d messages, want one on each subject", state.Msgs)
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

// AddedCaptures reads, without a write, the subjects Apply would add under the same options:
// every subject of a stream it would make, the keyed lanes left out, and each declared subject an
// existing stream lacks; nothing for a reserved stream it holds, a store it names missing or an
// unresolved one. The breaks it catches are a read that misses a stream the run makes, or one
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
		{reconcile.Options{Hold: true, MakeMissing: true}, []reconcile.Capture{
			{Stream: "PLAIN", Subjects: []string{"test.PLAIN.>"}},
			{Stream: "RESERVED", Subjects: []string{"reserved.main.>"}},
			{Stream: "BEHIND", Subjects: []string{"test.BEHIND.two.>"}},
			{Stream: "KV_copied_missing", Subjects: []string{"$KV.copied_missing.>"}},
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
