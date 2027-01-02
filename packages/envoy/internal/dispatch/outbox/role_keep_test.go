package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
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
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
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

// A role no session holds is not a destination that reaches nobody: Dispatch's outbox keeps the
// event on that role's kept lane, as the listener keeps a role message no live holder can take, so
// the session that claims the role next is handed it (cmd/listener/role_keep.go). The route counts
// as reached once the stream acknowledges that copy, and nothing crosses the role's topic or any
// agent subject. The copy is the envelope as its sender sent it, on its own role topic and under
// its own dedupe key, which is what the drain's forward to the next holder reads.
func TestARoleRouteToAnUnheldRoleIsKeptForTheRolesNextHolder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "kept-unclaimed"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.AgentTopicPrefix+">")
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the event of an unheld role was not published: attempt_count %d, publish_error %v", attempts, failure)
	}
	if _, _, destinations := eventState(t, rig.database, event.ID); !slices.Contains(destinations, subjectnamestest.RoleTopic(role)) {
		t.Fatalf("published_destinations %v, want the kept role route recorded reached", destinations)
	}
	kept := keptCopies(t, rig.client, role)
	if len(kept) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the one the outbox kept", role, len(kept))
	}
	key := fmt.Sprintf("dispatch-%d", event.ID)
	if kept[0].Topic != subjectnamestest.RoleTopic(role) || kept[0].DedupeKey != key || kept[0].EventID != key {
		t.Fatalf("the kept copy is topic %q dedupe key %q event id %q, want the envelope as its sender sent it under %q",
			kept[0].Topic, kept[0].DedupeKey, kept[0].EventID, key)
	}
	if copies := storedCopies(t, rig.client, contracts.AgentTopicPrefix+">"); copies != 0 {
		t.Fatalf("the stream holds %d agent-subject messages, want none: a kept copy reaches no session", copies)
	}
}

// A keep whose acknowledgement was lost leaves the event pending, and the retry keeps it under the
// same Nats-Msg-Id (bus.KeptMsgID, the dedupe key and the role), so the stream holds one copy of
// it while that copy has more than bus.KeptCopyMargin of its hour left: the role's next holder is
// handed the message once.
func TestAKeptRoleRouteRetriedAfterALostAcknowledgementIsKeptOnce(t *testing.T) {
	t.Parallel()
	const role = "kept-retried"
	for _, row := range []struct {
		name  string
		keyed bool
		held  string
	}{
		{name: "nothing holds the copy's id"},
		{name: "nothing holds the copy's keyed id", keyed: true},
		{name: "a copy without coordinates holds its keyed id", keyed: true, held: envoybustest.KeptRoleSubject(role)},
		{name: "a message on another subject holds its id", held: contracts.LegacyAgentSubject("ses_elsewhere")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			if row.keyed {
				rig.client = keyedClient(t, rig.url)
			}
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			held := uint64(0)
			if row.held != "" {
				held = holdKeptID(t, rig.client, row.held, keptItem(role, fmt.Sprint(event.ID)), row.keyed)
			}
			publisher := lostKeepAck(rig.client)
			outbox := holding(t, rig.publisherOn(publisher))

			outbox.scan(context.Background(), unfenced{})

			if publishedAt(t, rig.database, event.ID) != nil {
				t.Fatal("the event whose keep was never acknowledged was published")
			}
			attempts, failure, destinations := eventState(t, rig.database, event.ID)
			if attempts != 1 || failure == nil || !strings.Contains(*failure, `publish route "role:`+role+`"`) ||
				strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix) {
				t.Fatalf("attempt_count %d, publish_error %v, published_destinations %v: want the keep backed off and unrecorded",
					attempts, failure, destinations)
			}
			dueNow(t, rig.database, event.ID)

			outbox.scan(context.Background(), unfenced{})

			if publishedAt(t, rig.database, event.ID) == nil {
				_, failure, _ := eventState(t, rig.database, event.ID)
				t.Fatalf("the retry of the kept event did not publish it: publish_error %v", failure)
			}
			if got := publisher.keeps.Load(); got != 2 {
				t.Fatalf("the outbox made %d kept publishes, want the first and its retry", got)
			}
			lane := slices.DeleteFunc(keptLane(t, rig.client, role), func(stored envoybustest.StoredMessage) bool { return stored.Sequence <= held })
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies of the outbox's after the retry, want one", role, len(lane))
			}
			if _, after, known := envoybustest.ValidatedKeptAttempt(lane[0], envelopeOf(t, lane[0]), role); !known || after != held {
				t.Fatalf("the copy at %d follows %d (%t), want it to follow %d", lane[0].Sequence, after, known, held)
			}
		})
	}
}

func TestAnEventKeptAgainAfterALostAnswerReachesTheNextHolderOnce(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-answer-lost", "ses_kept_answer_lost"
	subject := contracts.LegacyAgentSubject(holder)
	for _, row := range []struct {
		name              string
		later             time.Duration
		ended, gone, read bool
		copies            int
	}{
		{name: "after the first copy's hour", later: 61 * time.Minute, ended: true, copies: 2},
		{name: "after the first copy's hour, with that copy gone", later: 61 * time.Minute, ended: true, gone: true, copies: 1},
		{name: "ten minutes after the first keep", later: 10 * time.Minute, copies: 1},
		{name: "fifty minutes after the first keep, whose copy can end before the event's record", later: 50 * time.Minute, copies: 2},
		{name: "after the first copy's hour, in which the holder read that copy", later: 61 * time.Minute, read: true, copies: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			atService := rig.withIssueMessages(t, rig.deps())
			atService.RoleSender = sendsRoles(func(request rolesend.Request) rolesend.Answer {
				identity := envoybustest.KeptCopyIdentity{Key: request.Envelope.DedupeKey, Role: role, Attempt: 1}
				if err := awaitAnswer(ctx, rig.client.WindowUntil(nil).PublishStoredAsync(envoybustest.KeptRoleSubject(role), request.Envelope, identity.LogicalID(), &identity)); err != nil {
					t.Errorf("keep the event's first copy: %v", err)
				}
				return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
			})
			service := holding(t, atService)
			service.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 || publishedAt(t, rig.database, event.ID) != nil {
				t.Fatalf("after the lost answer role %s's kept lane holds %d copies and the event is published: %t, want one copy of an event still pending",
					role, len(lane), publishedAt(t, rig.database, event.ID) != nil)
			}
			if row.ended {
				expire(t, rig.client, role, lane[0])
				service.passKeptExpiries(ctx, unfenced{})
				if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
					t.Fatalf("the outbox recorded %+v for an event it has no record of sending, want nothing", rows)
				}
			}
			if row.ended || row.read {
				keptLanes{client: rig.client}.end(t, role, lane[0].Sequence, 0)
			}
			if row.gone {
				if err := rig.client.JS().DeleteMsg(testnatsstream.NotificationsStream, lane[0].Sequence); err != nil {
					t.Fatalf("remove the first copy from the stream: %v", err)
				}
			}
			if row.read {
				rig.claimRegisteredAt(t, role, holder, roleresolution.GoneHorizon+time.Minute)
				read := envelopeOf(t, lane[0])
				read.DedupeKey = contracts.RoleForwardDedupeKey(read, holder)
				if err := rig.client.PublishStoredAs(ctx, subject, read, envoybustest.ForwardMsgID(read.DedupeKey, subject)); err != nil {
					t.Fatalf("store the holder's forward of the first copy: %v", err)
				}
			}
			recv := rig.receiver(t, holder)

			moved, err := envoybustest.Connect([]string{rig.url}, envoybustest.WithWindowClock(clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(row.later) })))
			if err != nil {
				t.Fatalf("connect a client whose clock is %s later: %v", row.later, err)
			}
			t.Cleanup(func() { envoybustest.Close(t, moved) })
			claimed := make(chan error, 1)
			atListener := rig.withIssueMessages(t, rig.publisherOn(claimedUnderTheKeep(moved, func() {
				claimed <- rig.claimUnder(role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			})))
			listener := holding(t, atListener)
			dueNow(t, rig.database, event.ID)
			listener.scan(ctx, unfenced{})
			listener.passKeptExpiries(ctx, unfenced{})

			if err := testwait.Receive(t, "the claim made under the second keep", claimed); err != nil {
				t.Fatalf("claim the role under the second keep: %v", err)
			}
			if publishedAt(t, rig.database, event.ID) == nil {
				t.Fatal("the second keep left the event pending, want it published")
			}
			if lane := keptLane(t, rig.client, role); len(lane) != row.copies {
				t.Fatalf("the event counts as published and role %s's kept lane holds %d copies of it, want %d", role, len(lane), row.copies)
			}
			if got := handedNow(t, recv, "the second keep's copy"); got.DedupeKey != contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID) {
				t.Fatalf("the holder was handed %q, want the event under its own key", got.DedupeKey)
			}
			if copies := storedCopies(t, rig.client, subject); copies != 1 {
				t.Fatalf("the stream holds %d copies of the event for the holder, want one", copies)
			}
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
				t.Fatalf("T-1 holds the undelivered comments %+v, want none", comments)
			}
		})
	}
}

// A keep that failed stores nothing, so the event stays pending with its attempt counted and the
// role route unrecorded, and the outbox's own retry keeps it: nothing of the message is lost to a
// keep NATS did not take.
func TestAKeptRoleRouteWhoseKeepFailedStaysPendingAndIsKeptOnTheRetry(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "kept-failed"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.publisherOn(failedKeep(rig.client)))

	outbox.scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the event whose keep failed was published")
	}
	attempts, failure, destinations := eventState(t, rig.database, event.ID)
	if attempts != 1 || failure == nil || !strings.Contains(*failure, `publish route "role:`+role+`"`) ||
		strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix) {
		t.Fatalf("attempt_count %d, publish_error %v, published_destinations %v: want the failed keep backed off and unrecorded",
			attempts, failure, destinations)
	}
	if kept := keptCopies(t, rig.client, role); len(kept) != 0 {
		t.Fatalf("role %s's kept lane holds %d copies after a keep that failed, want none", role, len(kept))
	}
	dueNow(t, rig.database, event.ID)

	outbox.scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		_, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the retry after the failed keep did not publish the event: publish_error %v", failure)
	}
	if kept := keptCopies(t, rig.client, role); len(kept) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies after the retry, want the one the retry kept", role, len(kept))
	}
}

// A holder that is only unresponsive is the one no-holder case that is not kept: it keeps its
// claim and writes no new one, so a copy kept for it would wait for a claim that never comes,
// and the stream holds the forward for the session itself (dispatch://INFRA-392). The event
// stays pending with the error it had before the kept lane, and nothing is kept.
func TestARoleRouteToAnUnresponsiveHolderErrsWithNothingKept(t *testing.T) {
	t.Parallel()
	const role = "kept-unresponsive"
	database, broker, event := keptRoleEvent(t, "T-1", role)
	publisher := &keepRecorder{}
	claim := liveClaim(retainedHolder)
	claim.seenAgo = sessiontiming.LiveWindow + time.Minute
	deps := Deps{Store: database, Publisher: publisher, Broker: broker, RoleClaims: claim, Sessions: claim}

	holding(t, deps).scan(context.Background(), unfenced{})

	if publishedAt(t, database, event.ID) != nil {
		t.Fatal("the event of an unresponsive holder was published")
	}
	attempts, failure, _ := eventState(t, database, event.ID)
	if attempts != 1 || failure == nil || !strings.Contains(*failure, "has not heartbeated") {
		t.Fatalf("attempt_count %d, publish_error %v: want it backed off naming the unresponsive holder", attempts, failure)
	}
	if kept := publisher.keeps(); len(kept) != 0 {
		t.Fatalf("the outbox kept %d copies for an unresponsive holder, want none: %+v", len(kept), kept)
	}
}

// nativeHolder is a role's holder that no listener knows, whose presence was stored at stored, while the read
// service is back for a minute only.
type nativeHolder struct {
	dispatchenvoy.SessionsClient
	stored time.Time
}

func (h *nativeHolder) Present(_ context.Context, ids []string) (map[string]presence.SessionPresence, error) {
	return map[string]presence.SessionPresence{ids[0]: {SessionID: ids[0], Entries: []presence.PresenceEntry{
		{StoredAt: h.stored, Record: &native.Presence{SessionID: ids[0]}},
	}}}, nil
}

func (*nativeHolder) Read(_ context.Context, asked listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &listenerwire.ResolvedSession{
		SessionID: asked.SessionID, State: listenerwire.ResolvedUnknown,
	}}, nil
}

func (*nativeHolder) ReadServiceRecord(context.Context) (presence.ServiceRecord, error) {
	now := time.Now()
	return presence.ServiceRecord{Since: now.Add(-time.Minute), StoredAt: now, Revision: 1}, nil
}

// The role service would keep the event for the role's next holder, although this one can still be at work.
func TestAnEventWaitsForAHolderWhoseOldPresenceSaysNothing(t *testing.T) {
	t.Parallel()
	const role = "native-reviewer"
	database, broker, event := keptRoleEvent(t, "T-1", role)
	holder := &nativeHolder{stored: time.Now().Add(-30 * time.Minute)}
	served := &toldRoles{rest: rolesend.Answer{Outcome: rolesend.Delivered}}
	outbox := holding(t, Deps{
		Store: database, Publisher: &keepRecorder{}, Broker: broker, RoleClaims: liveClaim("ses_native_holder"), RoleSender: served,
		Sessions: dispatchenvoy.NewHolderSessions(holder, clock.Real(), slog.New(slog.DiscardHandler), dispatchenvoy.WithNativeFollowers(true)),
	})

	outbox.scan(t.Context(), unfenced{})

	if asked := served.requests(); len(asked) != 0 || publishedAt(t, database, event.ID) != nil {
		t.Fatalf("the role service got %+v while nothing says that the holder stopped, want the event to wait", asked)
	}
	if _, failure, _ := eventState(t, database, event.ID); failure == nil || !strings.Contains(*failure, dispatchenvoy.ErrAbsenceUnknown.Error()) {
		t.Errorf("the event waits for %q, want it to say %q", publishFailure(failure), dispatchenvoy.ErrAbsenceUnknown)
	}

	holder.stored = time.Now()
	dueNow(t, database, event.ID)
	outbox.scan(t.Context(), unfenced{})

	if asked := served.requests(); len(asked) != 1 || asked[0].Role != role || publishedAt(t, database, event.ID) == nil {
		t.Fatalf("the role service got %+v once the holder's presence was new, want the event for %s once", asked, role)
	}
}

// A role token that nobody holds and no claim can take (roleresolution.Keepable) is skipped as it was before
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

func TestARoleTooLongToClaimIsServedWhileItsClaimStands(t *testing.T) {
	t.Parallel()
	role := strings.Repeat("r", 256)
	alice := model.Actor{Kind: "user", ID: "alice"}
	t.Run("its live holder takes the event", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		const holder = "ses_long_role_live"
		recv := rig.receiver(t, holder)
		rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
		event := rig.routedEvent(t, "T-1", role, alice)

		holding(t, rig.deps()).scan(context.Background(), unfenced{})

		if forward := handedNow(t, recv, "the event of a stored claim"); forward.SourceEventID != fmt.Sprint(event.ID) {
			t.Fatalf("the holder took %+v, want event %d", forward, event.ID)
		}
	})
	t.Run("a copy kept for its gone holder ends undelivered once the claim is freed", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newRoleRig(t)
		rig.claimRegisteredAt(t, role, "ses_long_role_gone", roleresolution.GoneHorizon+time.Minute)
		event := rig.routedEvent(t, "T-1", role, alice)
		outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
		outbox.scan(ctx, unfenced{})
		expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
		js, err := rig.conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		claims, err := js.KeyValue(envoybustest.RoleClaimBucket)
		if err != nil {
			t.Fatalf("open the role bucket: %v", err)
		}
		if err := claims.Delete(role); err != nil {
			t.Fatalf("free the claim: %v", err)
		}

		outbox.passKeptExpiries(ctx, unfenced{})

		if outcome := lastExpiry(t, rig.database, event.ID, role); outcome != expiryUndelivered {
			t.Fatalf("event %d's expiry is settled %q, want %s: its sender was told that it is kept", event.ID, outcome, expiryUndelivered)
		}
		if comments := undeliveredComments(t, rig.database); len(comments) != 1 || !strings.Contains(comments[0].body, "too long") {
			t.Fatalf("the outbox's comments are %+v, want one that says that the role's name is too long to claim", comments)
		}
		if lane := keptLane(t, rig.client, role); len(lane) != 1 {
			t.Fatalf("the role's kept lane holds %d copies, want no second keep", len(lane))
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

// A keep is one JetStream publish of the envelope on the role's kept lane, under the id every
// writer of that lane keeps this message under: the subject bus.KeptRoleSubject names and the id
// bus.KeptMsgID makes of the dedupe key and the role, which is what the listener's own keep
// publishes (cmd/listener/role_keep.go, keepRoleMessage). The two writers' copies of one message
// therefore carry one id, and the stream stores it once.
func TestAKeptRoleRouteIsPublishedOnTheRolesKeptLaneUnderTheKeptMsgID(t *testing.T) {
	t.Parallel()
	const role = "kept-named"
	database, broker, event := keptRoleEvent(t, "T-1", role)
	publisher := &keepRecorder{}
	deps := Deps{Store: database, Publisher: publisher, Broker: broker, RoleClaims: unclaimedRoles, Sessions: unclaimedRoles}

	holding(t, deps).scan(context.Background(), unfenced{})

	kept := publisher.keeps()
	if len(kept) != 1 {
		t.Fatalf("the outbox made %d kept publishes, want one: %+v", len(kept), kept)
	}
	key := fmt.Sprintf("dispatch-%d", event.ID)
	if kept[0].subject != envoybustest.KeptRoleSubject(role) || kept[0].msgID != envoybustest.KeptMsgID(key, role) {
		t.Fatalf("the keep went to %q under %q, want %q under %q",
			kept[0].subject, kept[0].msgID, envoybustest.KeptRoleSubject(role), envoybustest.KeptMsgID(key, role))
	}
	if kept[0].item.Topic != subjectnamestest.RoleTopic(role) || kept[0].item.DedupeKey != key {
		t.Fatalf("the kept envelope is topic %q dedupe key %q, want the message as its sender sent it under %q",
			kept[0].item.Topic, kept[0].item.DedupeKey, key)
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

// A role claimed while the keep was in flight is handed the kept copy by the keep itself, in the
// scan that kept it. The batch resolved the role unheld as it opened and published the keep at
// its end, so the claim landed between the two: that claim's own drain read the role's lane
// before the copy was on it and ended with nothing to hand over (cmd/listener/role_keep.go,
// drainKeptRole), and nothing walks that lane again until the listener's sweep, up to its
// interval later. Meanwhile the issue's next event resolves the holder live and is forwarded
// straight to its agent subject, so the holder would take event N + 1 before event N. The
// outbox's own handover closes that: it reads the claim again once the stream acknowledged the
// keep and forwards the copy itself (handOverKept).
//
// Nothing sweeps here - no listener runs in this test - so the keep's handover is the only way
// the copy can reach the holder, and the holder takes exactly one copy of it: the forward goes
// under the id the drain's own forward would carry, which is what collapses the two.
func TestACopyKeptForARoleClaimedUnderTheKeepReachesThatHolderBeforeTheIssuesNextEvent(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "kept-claimed-under-the-keep", "ses_claimed_under_the_keep"
	const key = "T-1"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	kept := rig.routedEvent(t, key, role, model.Actor{Kind: "user", ID: "alice"})
	registry := metrics.New()
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	})
	deps := rig.publisherOn(publisher)
	deps.clock = roleRigNow
	deps.SendTimes = NewSendTimes(registry)
	outbox := holding(t, deps)
	outbox.scan(context.Background(), unfenced{})

	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("the claim made under the keep: %v", err)
	}
	if publishedAt(t, rig.database, kept.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, kept.ID)
		t.Fatalf("the kept event was not published: attempt_count %d, publish_error %v", attempts, failure)
	}
	for _, want := range []string{sendRoleKept, sendRoleForward} {
		if count, _, _ := sendSeries(t, registry, want, "+Inf"); count != 1 {
			t.Fatalf("destination %s observed %v sends of the kept event, want 1", want, count)
		}
	}
	keptKey := fmt.Sprintf("dispatch-%d", kept.ID)
	handed := handedNow(t, recv, "the copy kept for a role claimed under the keep")
	if handed.EventID != keptKey || handed.DedupeKey != contracts.RoleForwardDedupePrefix+keptKey {
		t.Fatalf("the holder was handed event id %q under dedupe key %q, want the role forward of the kept %q",
			handed.EventID, handed.DedupeKey, keptKey)
	}
	// The handover's copy carries the time of the keep, as the drain's own forward of a copy
	// carries the stream's store time of it: every holder is reached through the stream, which keeps
	// whichever of the two reached its agent subject first, which is this one here.
	if handed.KeptAt == nil || *handed.KeptAt != fixtureTime.UnixMilli() {
		t.Fatalf("the holder was handed kept_at %v, want %d", handed.KeptAt, fixtureTime.UnixMilli())
	}
	if copies := keptCopies(t, rig.client, role); len(copies) != 1 || copies[0].EventID != keptKey || copies[0].KeptAt != nil {
		t.Fatalf("role %s's kept lane holds %d copies, want the one the outbox kept with no kept_at of its own: the lane stays the authority for a later holder, and the time is stamped on the forward", role, len(copies))
	}

	// The issue's next event, which resolves the holder live and is forwarded straight to its
	// agent subject: it is seeded and sent after the kept copy was handed over, which is what
	// the holder must receive in that order.
	next := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "3b2f1a8c-5d44-4e7a-9b61-2c8f0a6d1e52", IssueKey: new(key), Body: "the issue's next event"}},
	})
	outbox.scan(context.Background(), unfenced{})
	handedNext := handedNow(t, recv, "the issue's next event")

	nextKey := fmt.Sprintf("dispatch-%d", next.ID)
	if handedNext.EventID != nextKey {
		t.Fatalf("the holder was handed event id %q after the kept copy, want the issue's next event %q", handedNext.EventID, nextKey)
	}
	received := recv.received()
	if len(received) != 2 || received[0].EventID != keptKey || received[1].EventID != nextKey {
		t.Fatalf("the holder received %d forwards (%v), want the kept %s first and the issue's next event %s after it",
			len(received), eventIDs(received), keptKey, nextKey)
	}
	subject := contracts.LegacyAgentSubject(holder)
	stored := storedMsgIDs(t, rig.conn, subject)
	forwards := []string{
		envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+keptKey, subject),
		envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+nextKey, subject),
	}
	if !slices.Equal(stored, forwards) {
		t.Fatalf("the stream holds %v on %s, want the handover's copy of the kept event and the next event's forward, each under the id the drain's own forward of it would carry: %v",
			stored, subject, forwards)
	}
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

func TestARoleWhoseReadsNeverEndLeavesNoOtherRolesCopyBehind(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const endless, role, holder, key = "kept-reads-never-end", "kept-beside-endless-reads", "ses_kept_beside_endless_reads", "T-2"
	alice := model.Actor{Kind: "user", ID: "alice"}
	recv := rig.receiver(t, holder)
	rig.routedEvent(t, "T-1", endless, alice)
	kept := rig.routedEvent(t, key, role, alice)
	ctx, claims, bounded := testwait.Context(t), make(chan error, 2), make(chan struct{})
	clk := clocktest.New(time.Time{})
	deps := rig.publisherOn(&takenKeeps{Publisher: rig.client, takers: []func(func() <-chan error) <-chan error{
		func(publish func() <-chan error) <-chan error {
			claims <- rig.claimUnder(endless, "ses_kept_reads_never_end", roleresolution.SessionEntry{SelfSubscribed: true})
			return publish()
		},
		func(publish func() <-chan error) <-chan error {
			claims <- rig.claimUnder(role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			stored, acknowledged := publish(), make(chan error, 1)
			go func() {
				select {
				case <-bounded:
					acknowledged <- <-stored
				case <-ctx.Done():
					acknowledged <- ctx.Err()
				}
			}()
			return acknowledged
		},
	}})
	deps.Clock = clk
	deps.KeptLanes = endlessLane{KeptLaneReader: rig.client, subject: envoybustest.KeptRoleSubject(endless), began: sync.OnceFunc(func() {
		clk.Advance(probeTimeout)
		close(bounded)
	})}
	outbox := holding(t, deps)

	outbox.scan(context.Background(), unfenced{})

	for range 2 {
		if err := testwait.Receive(t, "the claims made under the two keeps", claims); err != nil {
			t.Fatalf("a claim made under a keep: %v", err)
		}
	}
	want := []string{fmt.Sprintf("dispatch-%d", kept.ID)}
	if got := eventIDs(recv.receivedNow(t, rig.client)); !slices.Equal(got, want) {
		t.Errorf("the batch that kept %v for role %s handed its holder %v: the reads of role %s took its time", want, role, got, endless)
	}
	next := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: "0f6d3a52-91c7-4b0e-a8d4-5e27c1b9f360", IssueKey: new(key), Body: "the issue's next event"}},
	})
	outbox.scan(context.Background(), unfenced{})
	want = append(want, fmt.Sprintf("dispatch-%d", next.ID))
	if got := eventIDs(recv.receivedNow(t, rig.client)); !slices.Equal(got, want) {
		t.Errorf("the holder of role %s received %v, want the kept event once and the issue's next one after it: %v", role, got, want)
	}
}

// A copy kept for a role whose lane already holds older copies is not handed over: the holder
// that claimed the role under the keep takes a lane strictly in order from its cursor, and only
// the role's own drain hands it over (cmd/listener/role_keep.go, walkKeptRole). A handover of the
// copy just kept would overtake the copies before it - it is made a few round trips after the
// claim, while that claim's drain is still on its first reads - and since a role token names one
// tree role of one issue, those are this issue's own earlier events: the holder would see its
// later event first. The copies waiting there are also why nothing is lost by leaving this one:
// the claim's drain finds them and this one behind them and sends the lot, without waiting for
// the listener's sweep.
//
// Nothing drains the lane here - no listener runs in this test - so what the handover left is
// read on the lane itself: both copies in the order a drain hands them over, the earlier first,
// and nothing taken by the holder or stored on its agent subject.
func TestACopyKeptForARoleClaimedUnderTheKeepWaitsBehindTheCopiesOnItsLane(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "kept-behind-older-copies", "ses_claimed_behind_older_copies"
	const key = "T-1"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	earlier := rig.routedEvent(t, key, role, model.Actor{Kind: "user", ID: "alice"})

	// The issue's earlier event is kept while the role is unheld and stays on the lane: no
	// claim lands in this scan, so its keep hands nothing over and no drain walks the lane.
	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, earlier.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, earlier.ID)
		t.Fatalf("the earlier event was not kept: attempt_count %d, publish_error %v", attempts, failure)
	}
	later := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "6c1d9f20-7a83-4f15-8de4-19b70c3a5e88", IssueKey: new(key), Body: "the issue's later event"}},
	})
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	})

	holding(t, rig.publisherOn(publisher)).scan(context.Background(), unfenced{})

	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("the claim made under the keep: %v", err)
	}
	if publishedAt(t, rig.database, later.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, later.ID)
		t.Fatalf("the later event was not kept: attempt_count %d, publish_error %v", attempts, failure)
	}
	earlierKey, laterKey := fmt.Sprintf("dispatch-%d", earlier.ID), fmt.Sprintf("dispatch-%d", later.ID)
	if taken := recv.receivedNow(t, rig.client); len(taken) != 0 {
		t.Fatalf("the holder was handed %v in the scan that kept %s, want nothing: %s reaches it first, and only the drain of the role's lane hands either over",
			eventIDs(taken), laterKey, earlierKey)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 0 {
		t.Fatalf("the stream holds %d copies on %s, want none: nothing was forwarded to the holder", copies, contracts.LegacyAgentSubject(holder))
	}
	kept := keptCopies(t, rig.client, role)
	if len(kept) != 2 || kept[0].EventID != earlierKey || kept[1].EventID != laterKey {
		t.Fatalf("role %s's kept lane holds %v, want %s before %s: the order the role's drain hands the issue's events to the holder in",
			role, eventIDs(kept), earlierKey, laterKey)
	}
}

func TestACopyKeptForARoleClaimedUnderTheKeepWaitsBehindACallersCopyUnderItsKey(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "kept-behind-a-callers-copy", "ses_claimed_behind_a_callers_copy"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	kept := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	keptKey := fmt.Sprintf("dispatch-%d", kept.ID)
	caller := contracts.Envelope{
		EventID: "caller-copy-under-" + keptKey, Topic: contracts.RoleTopicPrefix + role, Source: "agent",
		DedupeKey: keptKey, IssuedAt: fixtureTime.UnixMilli(), PayloadSummary: "a caller's publish under Dispatch's key",
	}
	if _, err := rig.client.PublishStoredAckKeptFor(testwait.Context(t), envoybustest.KeptRoleSubject(role), caller,
		envoybustest.KeptMsgID(envoybustest.MsgIDKey(caller).String(), role), envoybustest.Keep{}); err != nil {
		t.Fatalf("keep the caller's copy under %s on role %s's lane: %v", keptKey, role, err)
	}
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	})
	holding(t, rig.publisherOn(publisher)).scan(context.Background(), unfenced{})

	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("the claim made under the keep: %v", err)
	}
	if publishedAt(t, rig.database, kept.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, kept.ID)
		t.Fatalf("the kept event was not published: attempt_count %d, publish_error %v", attempts, failure)
	}
	if taken := recv.receivedNow(t, rig.client); len(taken) != 0 {
		t.Fatalf("the holder was handed %v, want nothing: the caller's copy under %s leads the lane, and only the role's drain hands either over", eventIDs(taken), keptKey)
	}
	copies := keptCopies(t, rig.client, role)
	if len(copies) != 2 || copies[0].EventID != caller.EventID || copies[1].EventID != keptKey {
		t.Fatalf("role %s's kept lane holds %v, want the caller's copy before Dispatch's %s", role, eventIDs(copies), keptKey)
	}
}

// Two events of one issue kept in one batch, with the role claimed under the first of the two
// keeps, both reach that holder in that scan and in their own order. A keep is keyed on the
// role's topic, no holder being known when the batch planned its chains, so the keeps of one role
// sit on one chain and are sent in turn, and the handover behind each of them is what carries its
// copy to the session that claimed the role meanwhile (handOverKept).
//
// The first handover forwards its copy and writes no cursor - the lane and its cursor stay the
// listener's - so that copy is still the first on the lane past the cursor when the second keep
// lands. What tells the second handover that the copy in front of it is one this batch has
// already delivered is the batch's own record of its handovers (keptHandovers), read beside the
// cursor: without it the second copy declines, no drain follows (the claimant's own drain read
// the lane before either copy was on it and ended), and the holder takes the issue's later events
// straight from the batches after this one while this copy waits for the listener's sweep.
//
// Nothing sweeps and nothing drains here - no listener runs in this test - so the two handovers
// are the only way either copy can reach the holder.
func TestTwoCopiesKeptForOneRoleClaimedUnderTheFirstKeepReachTheHolderInOrder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "kept-twice-under-one-claim", "ses_claimed_under_the_first_keep"
	const key = "T-1"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	first := rig.routedEvent(t, key, role, model.Actor{Kind: "user", ID: "alice"})
	second := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "b7d3c6a1-0f52-4a39-8e77-9c4215db60fa", IssueKey: new(key), Body: "the issue's second event"}},
	})
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	})

	holding(t, rig.publisherOn(publisher)).scan(context.Background(), unfenced{})

	if err := testwait.Receive(t, "the claim made under the first keep", claimed); err != nil {
		t.Fatalf("the claim made under the first keep: %v", err)
	}
	firstKey, secondKey := fmt.Sprintf("dispatch-%d", first.ID), fmt.Sprintf("dispatch-%d", second.ID)
	for _, event := range []struct {
		id  int64
		key string
	}{{first.ID, firstKey}, {second.ID, secondKey}} {
		if publishedAt(t, rig.database, event.id) == nil {
			attempts, failure, _ := eventState(t, rig.database, event.id)
			t.Fatalf("%s was not published: attempt_count %d, publish_error %v", event.key, attempts, failure)
		}
	}
	received := recv.receivedNow(t, rig.client)
	if len(received) != 2 || received[0].EventID != firstKey || received[1].EventID != secondKey {
		t.Fatalf("the holder received %d forwards (%v) in the scan that kept both copies, want %s and then %s: the second copy is the one the batch's own handover record frees",
			len(received), eventIDs(received), firstKey, secondKey)
	}
	// Both copies stay on the lane, each with no kept_at of its own: the cursor and the drain
	// remain the authority for a holder that claims later, which is why the record of what this
	// batch handed over is the batch's and not the lane's.
	if copies := keptCopies(t, rig.client, role); len(copies) != 2 || copies[0].EventID != firstKey || copies[1].EventID != secondKey {
		t.Fatalf("role %s's kept lane holds %v, want %s before %s, both left where the drain would read them",
			role, eventIDs(copies), firstKey, secondKey)
	}
	subject := contracts.LegacyAgentSubject(holder)
	stored := storedMsgIDs(t, rig.conn, subject)
	forwards := []string{
		envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+firstKey, subject),
		envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+secondKey, subject),
	}
	if !slices.Equal(stored, forwards) {
		t.Fatalf("the stream holds %v on %s, want both handovers under the ids the drain's own forwards of them would carry: %v",
			stored, subject, forwards)
	}
}

// Two events of one issue kept in one batch, with the role claimed by one session under the
// first keep and by another under the second: the second copy is left where it is, because the
// holder that claims the role now was handed none of the copies in front of it. The batch's
// record of its own handovers is what the second handover would otherwise read the lane from
// past (keptHandovers), and it stands for "this holder already has everything up to here", which
// the session that claimed the role meanwhile does not. Forwarding the second copy to it would
// hand it the issue's later event while the earlier one is still on the lane for its own drain
// to send.
//
// The claims land where the batch leaves room for them: the keeps of one role sit on one chain
// and are sent in turn, each after the handover behind the one before it, so a claim made under
// the second keep is one that landed after the first copy had reached the first holder.
//
// Nothing drains the lane here - no listener runs in this test - so what the second handover
// left is read on the lane itself: both copies in the order a drain hands them over, and nothing
// taken by the holder that claimed the role second.
func TestASecondCopyKeptForARoleIsNotHandedToAHolderTheFirstDidNotReach(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "kept-twice-across-two-claims"
	const firstHolder, secondHolder = "ses_claimed_under_the_first_keep", "ses_claimed_under_the_second_keep"
	const key = "T-1"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	toFirstHolder := rig.receiver(t, firstHolder)
	toSecondHolder := rig.receiver(t, secondHolder)
	first := rig.routedEvent(t, key, role, model.Actor{Kind: "user", ID: "alice"})
	second := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "d41f8a93-2b6e-4c18-9f05-7ae3061b24cd", IssueKey: new(key), Body: "the issue's second event"}},
	})
	claimed := make(chan error, 2)
	publisher := claimedUnderTheKeep(rig.client,
		func() {
			claimed <- rig.claimUnder(role, firstHolder, roleresolution.SessionEntry{SelfSubscribed: true})
		},
		func() {
			claimed <- rig.claimUnder(role, secondHolder, roleresolution.SessionEntry{SelfSubscribed: true})
		})

	holding(t, rig.publisherOn(publisher)).scan(context.Background(), unfenced{})

	for range 2 {
		if err := testwait.Receive(t, "a claim made under one of the keeps", claimed); err != nil {
			t.Fatalf("a claim made under one of the keeps: %v", err)
		}
	}
	firstKey, secondKey := fmt.Sprintf("dispatch-%d", first.ID), fmt.Sprintf("dispatch-%d", second.ID)
	for _, event := range []struct {
		id  int64
		key string
	}{{first.ID, firstKey}, {second.ID, secondKey}} {
		if publishedAt(t, rig.database, event.id) == nil {
			attempts, failure, _ := eventState(t, rig.database, event.id)
			t.Fatalf("%s was not published: attempt_count %d, publish_error %v", event.key, attempts, failure)
		}
	}
	if taken := toFirstHolder.receivedNow(t, rig.client); len(taken) != 1 || taken[0].EventID != firstKey {
		t.Fatalf("the session that claimed the role under the first keep received %v, want %s alone: the handover behind that keep is the one that reached it",
			eventIDs(taken), firstKey)
	}
	if taken := toSecondHolder.receivedNow(t, rig.client); len(taken) != 0 {
		t.Fatalf("the session that claimed the role under the second keep received %v, want nothing: %s is still on the lane in front of %s for its own drain to send",
			eventIDs(taken), firstKey, secondKey)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(secondHolder)); copies != 0 {
		t.Fatalf("the stream holds %d copies on %s, want none: nothing was forwarded to the holder that claimed the role second",
			copies, contracts.LegacyAgentSubject(secondHolder))
	}
	if copies := keptCopies(t, rig.client, role); len(copies) != 2 || copies[0].EventID != firstKey || copies[1].EventID != secondKey {
		t.Fatalf("role %s's kept lane holds %v, want %s before %s: the order the role's own drain hands the issue's events to the holder that claimed it last",
			role, eventIDs(copies), firstKey, secondKey)
	}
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
