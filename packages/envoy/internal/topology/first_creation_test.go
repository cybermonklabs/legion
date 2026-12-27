package topology_test

import (
	"context"
	"errors"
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

// Under the hold, on a stack that has not cut, Apply makes a reserved row's absent stream where
// nothing withholds the captures its create adds: one create of the complete row, its create-only
// captures included and its keyed lanes left out, which a read back finds equal to the row, then
// the row's declared consumers. It owes the keyed lanes and the fast batches to the held update.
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
	for _, want := range []string{"notifications.envoy.mark.owner.>", "notifications.envoy.ownerwake.>", "notifications.envoy.hold.barrier", "notifications.agent.>"} {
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

// Both mailbox streams' rows, each at a fixture max_msg_size, take the same first creation on one
// hub where nothing withholds their captures, each asked about by its own: ENVOY_MAILBOXES is made
// with its message limit, its republish, its per-message TTLs and its 72-hour window,
// ENVOY_ROLE_MAILBOXES with none of them and with purges allowed, each with an identity of its own,
// and Check then finds no difference. Each stores its own mail: a role copy that expects its subject
// empty is stored once, a second is refused until a purge of its subject and sequence ends the
// first, and the purge leaves another role's copy stored. The table's own rows, whose max_msg_size
// waits for the source limit, are never made and never asked about: Apply owes them as unresolved.
// The breaks it catches are a first creation that asks nothing, two rows whose captures overlap, a
// republish Check cannot match, a denied purge, and an unresolved reserved row made.
func applyMakesTheTwoMailboxStreamsAtAFixtureMsgSize(t *testing.T, h *hub) {
	rows := []topology.Store{rowNamed(t, topology.MailboxStream), rowNamed(t, topology.RoleMailboxStream)}
	read := &single{admin: h.admin}
	var asked withholding
	options := reconcile.Options{Hold: true, BeforeCut: true, Withheld: asked.why}
	changes, err := reconcile.Apply(testwait.Context(t), h.api, rows, options)
	unresolved := map[changeKey]reconcile.Owing{{topology.MailboxStream, "", ""}: reconcile.OwedUnresolved, {topology.RoleMailboxStream, "", ""}: reconcile.OwedUnresolved}
	if err != nil || len(changes) != 2 || !maps.Equal(owings(changes), unresolved) || len(asked.asked) != 0 {
		t.Fatalf("apply of the unresolved rows returned %v (%v), asking Withheld about %v; want both owed as unresolved and Withheld asked nothing", changes, err, asked.asked)
	}
	for _, row := range rows {
		if _, there := read.streamConfig(t, row.Name()); there {
			t.Fatalf("apply made %s while a limit of it waits", row.Name())
		}
	}

	fixtures := []topology.Store{atFixtureMsgSize(rows[0]), atFixtureMsgSize(rows[1])}
	changes, err = reconcile.Apply(testwait.Context(t), h.api, fixtures, options)
	if err != nil || !slices.Equal(changes, []reconcile.Change{{Stream: topology.MailboxStream}, {Stream: topology.RoleMailboxStream}}) {
		t.Fatalf("apply returned %v (%v), want both mailbox streams made", changes, err)
	}
	captures := [][]string{
		{"notifications.envoy.mailbox.session.>", "notifications.envoy.mailbox.fence.>", "notifications.envoy.mailbox.hold.barrier"},
		{"notifications.envoy.mailbox.role.>"},
	}
	if !slices.EqualFunc(asked.asked, captures, slices.Equal[[]string]) {
		t.Fatalf("Withheld was asked about %v, want each mailbox stream's captures once, %v", asked.asked, captures)
	}
	session, _ := read.streamConfig(t, topology.MailboxStream)
	if session.RePublish == nil || session.RePublish.Source != "notifications.envoy.mailbox.session.>" || session.RePublish.Destination != "envoy.live.session.>" ||
		session.MaxMsgs != 4_000_000 || !session.AllowMsgTTL || session.DenyPurge || session.Duplicates != 72*time.Hour {
		t.Fatalf("ENVOY_MAILBOXES was made as %+v, want its row's 4,000,000 messages, republish, per-message TTLs, allowed purge and 72-hour window", session)
	}
	role, _ := read.streamConfig(t, topology.RoleMailboxStream)
	if role.RePublish != nil || role.AllowMsgTTL || role.DenyDelete || role.DenyPurge || role.MaxAge != 0 || role.Duplicates != 2*time.Minute {
		t.Fatalf("ENVOY_ROLE_MAILBOXES was made as %+v, want no republish, message TTL, denied delete or purge or age, and the server's 2-minute window", role)
	}
	sessionID, roleID := session.Metadata[topology.StreamIDMetadataKey], role.Metadata[topology.StreamIDMetadataKey]
	if !streamID.MatchString(sessionID) || !streamID.MatchString(roleID) || sessionID == roleID {
		t.Fatalf("the mailbox streams were made with the identities %q and %q, want a fresh one each", sessionID, roleID)
	}
	if differences, err := reconcile.Check(testwait.Context(t), h.api, fixtures, nil); err != nil || len(differences) != 0 {
		t.Fatalf("after the first creation Check finds %v (%v), want nothing", differences, err)
	}

	h.settle(t, fixtures)
	const (
		sessionCopy = "notifications.envoy.mailbox.session.ses_a.ctx_a"
		roleCopy    = "notifications.envoy.mailbox.role.INFRA.reviewer.c1"
		otherCopy   = "notifications.envoy.mailbox.role.INFRA.planner.c2"
	)
	publish := func(subject string) (*nats.PubAck, error) {
		return h.admin.Publish(subject, []byte("copy"), nats.ExpectLastSequencePerSubject(0), nats.Context(testwait.Context(t)))
	}
	stored := map[string]*nats.PubAck{}
	for subject, want := range map[string]string{sessionCopy: topology.MailboxStream, roleCopy: topology.RoleMailboxStream, otherCopy: topology.RoleMailboxStream} {
		ack, err := publish(subject)
		if err != nil || ack.Stream != want {
			t.Fatalf("the publish of %s returned %+v (%v), want it stored in %s", subject, ack, err, want)
		}
		stored[subject] = ack
	}
	var refused *nats.APIError
	if ack, err := publish(roleCopy); !errors.As(err, &refused) {
		t.Fatalf("a second copy on %s while the first is unread returned %+v (%v), want the server's refusal", roleCopy, ack, err)
	}
	purge := &nats.StreamPurgeRequest{Subject: roleCopy, Sequence: stored[roleCopy].Sequence + 1}
	if err := h.admin.PurgeStream(topology.RoleMailboxStream, purge, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("purge the role copy: %v", err)
	}
	if left := h.streamInfo(t, topology.RoleMailboxStream).State.Msgs; left != 1 {
		t.Fatalf("the purge of one of two role copies left %d messages, want the other copy alone", left)
	}
	if _, err := publish(roleCopy); err != nil {
		t.Fatalf("a copy on the purged subject: %v", err)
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

func withholds(subject string) reconcile.Withholding {
	return func(captures []string) string {
		if slices.Contains(captures, subject) {
			return withheldWhy
		}
		return ""
	}
}

// Where the captures of a row's absent stream are withheld, Apply makes nothing of that stream under
// the hold, after the cut and without the hold: it returns the stream owed with the reason, and each
// of its declared consumers owed as one only the topology Job makes, refuses neither, and makes the
// next row. Check, asked the same, reports them missing and owed. The breaks it catches are a
// withheld stream made, one refused as the hold and the cut refuse a reserved stream, and a Check
// that reports it as a plain difference.
func TestApplyOwesAWithheldRowsAbsentStream(t *testing.T) {
	t.Parallel()
	for _, options := range []reconcile.Options{{Hold: true, BeforeCut: true}, {Hold: true}, {}} {
		t.Run(fmt.Sprintf("hold %t before the cut %t", options.Hold, options.BeforeCut), func(t *testing.T) {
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
			differences, err := reconcile.Check(testwait.Context(t), s.api, stores, options.Withheld)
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

// A standing stream whose row adds a withheld capture is sent no update: Apply keeps its subjects
// and its lower byte limit, returns the subjects owed with the reason, whether an update or only a
// create carries the capture, and raises the next row. Without the hold the byte limit is owed too,
// since no update sets it; under the hold it is refused, as each other difference of a held row is.
// Check owes the subjects alone, so a limit that drifts is still reported. A row that adds a capture
// nothing withholds is updated, and one whose stream holds the withheld capture already is left as it
// is. The breaks it catches are a capture added by an update, a withheld row that hides another
// difference from Check, and an unchanged row owed.
func TestApplySendsNoUpdateOfAWithheldRow(t *testing.T) {
	t.Parallel()
	const kept, added = "test.WIDENED.kept.>", "test.WIDENED.added.>"
	for _, row := range []struct {
		name       string
		reserved   bool
		createOnly []string
	}{{"without the hold", false, nil}, {"under the hold", true, nil}, {"a create-only capture", false, []string{added}}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t, 1<<30)
			widened, plain := plainRow("WIDENED", 4<<20), plainRow("PLAIN", 2<<20)
			widened.Stream.Subjects, widened.Reserved, widened.CreateOnlySubjects = []string{kept, added}, row.reserved, row.createOnly
			for _, held := range []topology.Store{plainRow("WIDENED", 1<<20), plainRow("PLAIN", 1<<20)} {
				if held.Name() == "WIDENED" {
					held.Stream.Subjects = []string{kept}
				}
				if _, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{held}, reconcile.Options{}); err != nil {
					t.Fatalf("make %s: %v", held.Name(), err)
				}
			}
			stores := []topology.Store{widened, plain}
			changes, err := reconcile.Apply(testwait.Context(t), s.api, stores, reconcile.Options{Hold: true, Withheld: withholds(added)})
			wantOwed := map[changeKey]reconcile.Owing{{"WIDENED", "", "subjects"}: reconcile.OwedWithheld}
			var wantRefused []changeKey
			if row.reserved {
				wantRefused = []changeKey{{"WIDENED", "", "max_bytes"}}
			} else {
				wantOwed[changeKey{"WIDENED", "", "max_bytes"}] = reconcile.OwedWithheld
			}
			if got := owings(changes); !maps.Equal(got, wantOwed) {
				t.Fatalf("apply owed %v, want %v", got, wantOwed)
			}
			if got := findingsOf(err); !slices.Equal(refusedKeys(got), wantRefused) || len(got.missing)+len(got.rooms)+len(got.other) > 0 {
				t.Fatalf("apply returned %v, want %v refused", err, wantRefused)
			}
			if config, _ := s.streamConfig(t, "WIDENED"); !slices.Equal(config.Subjects, []string{kept}) || config.MaxBytes != 1<<20 {
				t.Fatalf("after the apply WIDENED captures %v within %d bytes, want it as the hub held it", config.Subjects, config.MaxBytes)
			}
			if config, _ := s.streamConfig(t, "PLAIN"); config.MaxBytes != 2<<20 {
				t.Fatalf("after the apply PLAIN holds %d bytes, want its row's", config.MaxBytes)
			}
			differences, err := reconcile.Check(testwait.Context(t), s.api, stores, withholds(added))
			if err != nil || len(differences) != 2 || differences[0].Field != "max_bytes" || differences[0].Owed != "" ||
				differences[1].Field != "subjects" || differences[1].Owing != reconcile.OwedWithheld || !strings.Contains(differences[1].Declared, added) {
				t.Fatalf("Check returned %v (%v), want the byte limit as a difference and the subjects owed", differences, err)
			}

			widened.Reserved, widened.CreateOnlySubjects = false, nil
			if changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{widened}, reconcile.Options{Withheld: withholds("test.WIDENED.other.>")}); err != nil || len(changes) != 2 {
				t.Fatalf("apply of a capture nothing withholds returned %v (%v), want the subjects and the byte limit set", changes, err)
			}
			if changes, err := reconcile.Apply(testwait.Context(t), s.api, []topology.Store{widened}, reconcile.Options{Withheld: withholds(added)}); err != nil || len(changes) != 0 {
				t.Fatalf("apply of a standing withheld capture returned %v (%v), want nothing", changes, err)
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
