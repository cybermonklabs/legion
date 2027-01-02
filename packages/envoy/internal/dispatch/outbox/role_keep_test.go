package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/testnatsstream"
)

// keptCopies is every copy the stream holds on role's kept lane, in the order the drain walks
// them: from the lane's first sequence on, one NextStoredMessage per copy, which is the read the
// listener's handover makes (cmd/listener/role_keep.go, walkKeptRole). The drain reads the lane
// by stream sequence and not by who wrote it, so a copy Dispatch's outbox kept is read here
// exactly as one the listener kept.
func keptCopies(t *testing.T, client *envoybustest.Client, role string) []contracts.Envelope {
	t.Helper()
	ctx := testwait.Context(t)
	var copies []contracts.Envelope
	for seq := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, envoybustest.KeptRoleSubject(role), seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return copies
		}
		if err != nil {
			t.Fatalf("read role %s's kept lane after %d: %v", role, seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode role %s's kept copy at %d: %v", role, stored.Sequence, err)
		}
		copies = append(copies, item)
		seq = stored.Sequence + 1
	}
}

// publisherOn is the rig's dependencies with publisher in the client's place, for a test that
// answers the outbox's sends itself.
func (r *roleRig) publisherOn(publisher Publisher) Deps {
	deps := r.deps()
	deps.Publisher = publisher
	return deps
}

// takenKeeps is a publisher whose first kept publishes are the test's own and whose every other
// send is the publisher's it wraps: the nth kept publish the outbox makes is handed to the nth
// taker, to make or to leave unmade, and that taker answers the outbox in its place, which is how
// one wrapper drives each of the ways a keep can go. A keep past the takers is made as the wrapped
// publisher makes it. keeps counts the kept publishes the outbox has made.
type takenKeeps struct {
	Publisher
	keeps  atomic.Int32
	takers []func(publish func() <-chan error) <-chan error
}

func (p *takenKeeps) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return takenKeepsWindow{Sender: p.Publisher.WindowUntil(deadline), publisher: p}
}

type takenKeepsWindow struct {
	envoybustest.Sender
	publisher *takenKeeps
}

func (w takenKeepsWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	publish := func() <-chan error { return w.Sender.PublishStoredAsync(subject, item, msgID, identity) }
	nth := int(w.publisher.keeps.Add(1))
	if nth > len(w.publisher.takers) {
		return publish()
	}
	return w.publisher.takers[nth-1](publish)
}

// lostKeepAck is a publisher whose first kept publish is made and then answered as a lost
// acknowledgement: the stream stores the copy and the outbox is told nothing came back, which is
// what a connection lost between the publish and its acknowledgement leaves behind
// (bus.ErrNotAcknowledged).
func lostKeepAck(publisher Publisher) *takenKeeps {
	return &takenKeeps{Publisher: publisher, takers: []func(func() <-chan error) <-chan error{
		func(publish func() <-chan error) <-chan error {
			// The publish is made and its answer dropped, as a lost connection drops it.
			answer := publish()
			go func() { <-answer }()
			return answered(fmt.Errorf("the acknowledgement of the kept copy was lost: %w", envoybustest.ErrNotAcknowledged))
		},
	}}
}

// failedKeep is a publisher whose first kept publish sends nothing and fails: the keep that failed
// left the stream holding nothing of the copy.
func failedKeep(publisher Publisher) *takenKeeps {
	return &takenKeeps{Publisher: publisher, takers: []func(func() <-chan error) <-chan error{
		func(func() <-chan error) <-chan error {
			return answered(fmt.Errorf("the kept copy was not stored: %w", envoybustest.ErrNotAcknowledged))
		},
	}}
}

// claimedUnderTheKeep is a publisher that runs the nth of claims before its nth kept publish, so
// each claim lands inside the window that keep's own race leaves open: after the batch resolved
// the role unheld and before the copy is on its lane (handOverKept). A batch whose keeps of one
// role sit on one chain makes them in turn, each after the handover behind the one before it, so
// a second claim named here is one that lands between two handovers.
func claimedUnderTheKeep(publisher Publisher, claims ...func()) *takenKeeps {
	takers := make([]func(func() <-chan error) <-chan error, 0, len(claims))
	for _, claim := range claims {
		takers = append(takers, func(publish func() <-chan error) <-chan error {
			claim()
			return publish()
		})
	}
	return &takenKeeps{Publisher: publisher, takers: takers}
}

// keptPublish is one stored publish a test publisher took, with the subject and the Nats-Msg-Id it
// was made under.
type keptPublish struct {
	subject string
	msgID   string
	item    contracts.Envelope
}

// keepRecorder is a test publisher with no NATS that takes every publish and records the kept
// publishes among them, so a test can hold what the outbox kept against what it should have.
type keepRecorder struct {
	publishOnly
	mu   sync.Mutex
	kept []keptPublish
}

func (p *keepRecorder) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *keepRecorder) PublishAsync(contracts.Envelope) <-chan error { return answered(nil) }

func (p *keepRecorder) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	p.mu.Lock()
	p.kept = append(p.kept, keptPublish{subject: subject, msgID: msgID, item: item})
	p.mu.Unlock()
	return answered(nil)
}

func (p *keepRecorder) keeps() []keptPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]keptPublish(nil), p.kept...)
}

// roleClaimStub is a role-claim store and session reader with one claim and no session at all,
// for a test that resolves a role without a NATS server: holder is the session the claim names,
// empty for a role no session claims. Every session read answers "no record", which this build
// judges session.Gone, so a claim this store names is always a lapsed one whose claim stands:
// no resolution releases one (dispatch://INFRA-392).
type roleClaimStub struct {
	holder string
	// seenAgo dates a record on the clock that judges it, when Holder reads it.
	// Zero means there is no session record.
	seenAgo time.Duration
	windows roleresolution.Windows
}

const retainedHolder = "ses_restored"

func liveClaim(holder string) roleClaimStub {
	return roleClaimStub{holder: holder, seenAgo: time.Millisecond, windows: roleresolution.Windows{Now: roleRigNow}}
}

// unclaimedRoles is the store in which no role is claimed.
var unclaimedRoles = roleClaimStub{}

func (s roleClaimStub) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: s.holder}, nil
}

func (s roleClaimStub) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	if s.seenAgo == 0 {
		return roleresolution.SessionEntry{}, natsgo.ErrKeyNotFound
	}
	return roleresolution.SessionEntry{MachineID: "test-machine", UpdatedAt: s.windows.Now().Add(-s.seenAgo).UnixMilli()}, nil
}

func (s roleClaimStub) EntryState(entry roleresolution.SessionEntry) listenerwire.SessionState {
	return s.windows.EntryState(entry)
}

func (roleClaimStub) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

func (roleClaimStub) TTL() time.Duration { return 5 * time.Minute }

// keptRoleEvent seeds an event of its own issue routed to role, for a test publisher with no NATS.
func keptRoleEvent(t *testing.T, key, role string) (*store.Store, *events.Broker, model.Event) {
	t.Helper()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:" + role
	seedIssue(t, database, key, &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f10", IssueKey: new(key), Body: "for the role"}},
	})
	return database, broker, event
}

// A role token that nobody holds and no claim can take (roles.Keepable) is skipped as it was before
// the kept lane: the route counts as reached, the batch sends nothing for it, and nothing is kept,
// since a copy kept under such a token waits for a claim that cannot be made and expires unread. An
// issue's route takes two such tokens (model.ParseRoute): one that begins with a hyphen, and one
// longer than a new claim takes. Envoy's role service can hold a claim of the second that the role
// bucket does not show, so there the service is asked.
func TestARoleTokenNoClaimCanNameIsSkippedWithNothingKept(t *testing.T) {
	t.Parallel()
	tooLong := strings.Repeat("r", 256)
	t.Run("at listener", func(t *testing.T) {
		t.Parallel()
		requireNothingKeptForNoRole(t, "-reviewer", nil)
	})
	t.Run("at listener, too long to claim", func(t *testing.T) {
		t.Parallel()
		requireNothingKeptForNoRole(t, tooLong, nil)
	})
	t.Run("at service", func(t *testing.T) {
		t.Parallel()
		// Stored settles the event, so that only the list of requests tells one from none.
		served := &toldRoles{rest: rolesend.Answer{Outcome: rolesend.Stored}}
		requireNothingKeptForNoRole(t, "-reviewer", served)
		if asked := served.requests(); len(asked) != 0 {
			t.Fatalf("the role service got %+v, want nothing for a role that no session can hold", asked)
		}
	})
	t.Run("at service, too long to claim", func(t *testing.T) {
		t.Parallel()
		database, broker, event := keptRoleEvent(t, "T-1", tooLong)
		served := &toldRoles{rest: rolesend.Answer{Outcome: rolesend.Delivered}}
		deps := Deps{Store: database, Publisher: &keepRecorder{}, Broker: broker, RoleClaims: unclaimedRoles, Sessions: unclaimedRoles, RoleSender: served}

		holding(t, deps).scan(context.Background(), unfenced{})

		if asked := served.requests(); len(asked) != 1 || asked[0].Role != tooLong {
			t.Fatalf("the role service got %d requests for event %d, want one for the role, whose holder it can know", len(asked), event.ID)
		}
	})
}

func requireNothingKeptForNoRole(t *testing.T, role string, sender rolesend.Sender) {
	t.Helper()
	database, broker, event := keptRoleEvent(t, "T-1", role)
	publisher := &keepRecorder{}
	deps := Deps{Store: database, Publisher: publisher, Broker: broker, RoleClaims: unclaimedRoles, Sessions: unclaimedRoles, RoleSender: sender}
	instance := holding(t, deps).instance
	// The first batch has no role reader, so it reaches the issue's topic and leaves the role
	// route pending; the batch under test is the one whose only route left is that role, as
	// TestABatchWhoseOnlyRouteLeftIsAnUnclaimedRoleKeepsItForTheNextHolder reads its own.
	if _, err := scanBatch(context.Background(), Deps{Store: database, Publisher: publisher, Broker: broker}, unfenced{}, instance); err != nil {
		t.Fatalf("scan the first batch: %v", err)
	}
	dueNow(t, database, event.ID)

	batch, err := scanBatch(context.Background(), deps, unfenced{}, instance)
	if err != nil {
		t.Fatalf("scan the batch of the skipped role route: %v", err)
	}

	if publishedAt(t, database, event.ID) == nil {
		_, failure, _ := eventState(t, database, event.ID)
		t.Fatalf("the event of a role token no claim can name was not published: publish_error %v", failure)
	}
	if _, _, destinations := eventState(t, database, event.ID); !slices.Contains(destinations, subjectnamestest.RoleTopic(role)) {
		t.Fatalf("published_destinations %v, want the skipped role route recorded reached", destinations)
	}
	if batch.published != 1 || batch.sent != 0 {
		t.Fatalf("the batch = %+v, want it to publish the event with nothing sent", batch)
	}
	if kept := publisher.keeps(); len(kept) != 0 {
		t.Fatalf("the outbox kept %d copies under a role token no claim can name, want none: %+v", len(kept), kept)
	}
}

// claimUnder makes holder role's holder, registered with entry, as a session plugin's
// registration does, and reports what failed rather than failing the test: it is called on the
// goroutine the outbox publishes its keep on, where a t.Fatalf would end that goroutine alone.
// roleRig.claim is this call made from a test's own goroutine. An entry naming no machine is
// registered through test-machine, the listener the claim is made through, as every
// registration names the listener it came through.
func (r *roleRig) claimUnder(role, holder string, entry roleresolution.SessionEntry) error {
	if _, _, err := r.registry.SetRole(holder, "test-machine", role, false); err != nil {
		return fmt.Errorf("claim %s for %s: %w", role, holder, err)
	}
	entry.MachineID = cmp.Or(entry.MachineID, "test-machine")
	if err := r.sessions.Put(holder, entry); err != nil {
		return fmt.Errorf("register %s: %w", holder, err)
	}
	return nil
}

// handedNow is the forward a scan that has returned handed the holder, waited for until the test
// binary's deadline (testwait.Receive). The forward's send returns on the stream's acknowledgement
// (roleForward.forward, a request whose reply is the stream's PubAck), and the holder's own
// subscription is handed the same message on its own connection, which can arrive just after
// that acknowledgement on a busy machine. No listener runs in the tests that read it, so nothing
// but the scan's own forward can reach the holder, and the wait proves no more than that the
// scan sent it.
func handedNow(t *testing.T, recv *receiver, what string) contracts.Envelope {
	t.Helper()
	return testwait.Receive(t, what+": the holder takes the forward the scan sent", recv.arrived)
}

type endlessLane struct {
	KeptLaneReader
	subject string
	began   func()
}

func (l endlessLane) NextKeptMessage(ctx context.Context, subject string, after uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	if subject != l.subject {
		return l.KeptLaneReader.NextKeptMessage(ctx, subject, after, searched)
	}
	l.began()
	<-ctx.Done()
	return envoybustest.StoredMessage{}, searched, ctx.Err()
}

// eventIDs is the event id of each envelope, for a failure that reports what a holder received.
func eventIDs(received []contracts.Envelope) []string {
	ids := make([]string, 0, len(received))
	for _, item := range received {
		ids = append(ids, item.EventID)
	}
	return ids
}

// storedMsgIDs is the Nats-Msg-Id of every copy the stream holds on subject, in stream order. A
// forward's id is what collapses the copies of one message sent to one subject into the one the
// holder is delivered (bus.ForwardMsgID), so it says which message a stored copy is a forward of.
func storedMsgIDs(t *testing.T, conn *natsgo.Conn, subject string) []string {
	t.Helper()
	var ids []string
	for _, message := range streamMessages(t, conn) {
		if message.Subject == subject {
			ids = append(ids, message.Header.Get(natsgo.MsgIdHdr))
		}
	}
	return ids
}
