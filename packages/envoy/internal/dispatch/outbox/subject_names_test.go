package outbox

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	namedSession  = "session-named"
	namedLegion   = "legion-test-x-planner"
	namedFreeForm = "lead-reviewer"
)

var sessionForms = []string{
	contracts.LegacyAgentSubject(namedSession), contracts.AgentSubject("TEST", namedSession), native.DispatchAgentPrefix + "TEST." + namedSession,
}

var legionForms = []string{
	contracts.RoleTopicPrefix + namedLegion, contracts.RoleSubject("TEST", namedLegion), contracts.RoleSubject("OTHER", namedLegion),
	contracts.RoleSubject(contracts.NoProject, namedLegion),
}

// TestEachReaderOfARecordedNameReadsBothForms holds each reader of a recorded name in the outbox to
// one reading of a session's subject, whether it was recorded in the old form, under its project or
// on Dispatch's form of the session's copy, and of a role's topic in the old form or under its
// project: the delivered graph points its delivered_to at the session and at the role's claim (a
// free-form role under a project being that project's own claim); an event recorded routed to
// a Legion role's topic, under another project's name or none too, was routed to the role, by its own record
// or by a fallback row an older build left; a destination in one form was reached by a copy recorded
// in any other; an event that reached any form of a session's destination sends it
// nothing again and owes it nothing; the publish of an event whose write recorded no recipients
// writes the row of the session or the role for a copy an earlier batch recorded in any form, and
// none for an address that batch was refused at; a delivery intent's lane is decided for the session
// its subject names; and a copy behind an earlier event that owes a role's
// topic waits for the holder of the role that topic names.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	nodes := []struct{ form, kind, id string }{
		{sessionForms[0], graphstore.KindSession, namedSession},
		{sessionForms[1], graphstore.KindSession, namedSession},
		{sessionForms[2], graphstore.KindSession, namedSession},
		{contracts.RoleTopicPrefix + namedLegion, graphstore.KindRole, namedLegion},
		{contracts.RoleSubject("TEST", namedLegion), graphstore.KindRole, namedLegion},
		{contracts.RoleSubject("PRIV", namedFreeForm), graphstore.KindRole, "PRIV." + namedFreeForm},
	}
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	const comment = "0b6c7d2e-5a1f-4c3b-9d8e-7f6a5b4c3d2e"

	t.Run("the delivered graph", func(t *testing.T) {
		t.Parallel()
		for _, node := range nodes {
			event := &batchEvent{
				pendingEvent: pendingEvent{event: model.Event{ID: 7, Type: "comment.created", Payload: model.CommentEventPayload{Comment: model.Comment{ID: comment}}}},
				outcome:      outcome{reached: []string{node.form}},
			}
			write := deliveredGraph([]*batchEvent{event}, nil, at)
			want := []graphstore.Tuple{deliveredTo(graphstore.KindComment, comment, node.kind, node.id, at, 7)}
			if !slices.Equal(write.tuples, want) {
				t.Errorf("a batch that reached %s states %+v, want %+v", node.form, write.tuples, want)
			}
		}
	})

	t.Run("an event routed to any form of a role's topic was routed to the role", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		seedIssue(t, database, "T-1", nil)
		unrouted := appendEvent(t, database, events.NewBroker(), model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "To no role."}},
		})
		for _, form := range legionForms {
			var published, fallback, edited int64
			comment := uuid.NewString()
			if err := database.Pool.QueryRow(ctx, `
				with written as (
					insert into events (type, actor, payload, notify, seq)
					values ('comment.created', '{"kind":"user","id":"alice"}', '{}', true, 0)
					returning id
				), delivered as (
					insert into event_delivery_state (id, published_destinations) select id, array[$1::text] from written
				)
				select id from written
			`, form).Scan(&published); err != nil {
				t.Fatalf("plant the event routed to %s: %v", form, err)
			}
			if err := database.Pool.QueryRow(ctx, `
				with written as (
					insert into events (type, actor, payload, notify, seq)
					values ('comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), true, 0)
					returning id
				), delivered as (
					insert into event_delivery_state (id, published_destinations) select id, '{}' from written
				)
				select id from written
			`, comment).Scan(&fallback); err != nil {
				t.Fatalf("plant the event of the fallback row of %s: %v", form, err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)
			`, comment, form, fallback, namedSession); err != nil {
				t.Fatalf("plant the fallback row of %s: %v", form, err)
			}
			if err := database.Pool.QueryRow(ctx, `
				with written as (
					insert into events (type, actor, payload, notify, seq)
					values ('comment.edited', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), true, 0)
					returning id
				), delivered as (
					insert into event_delivery_state (id, published_destinations) select id, '{}' from written
				)
				select id from written
			`, comment).Scan(&edited); err != nil {
				t.Fatalf("plant the edit of the comment of the fallback row of %s: %v", form, err)
			}
			for _, id := range []int64{published, fallback} {
				routed, err := routedIn(ctx, database, id, namedLegion)
				if err != nil {
					t.Fatal(err)
				}
				if !routed {
					t.Errorf("event %d, recorded routed to %s, reads as not routed to the role %s", id, form, namedLegion)
				}
			}
			if routed, err := routedIn(ctx, database, edited, namedLegion); err != nil || routed {
				t.Errorf("the edit %d of a comment whose event %d alone was routed to %s reads as routed to %s (%v)", edited, fallback, form, namedLegion, err)
			}
		}
		if routed, err := routedIn(ctx, database, unrouted.ID, namedLegion); err != nil || routed {
			t.Errorf("control: event %d, routed to no role, reads as routed to %s (%v)", unrouted.ID, namedLegion, err)
		}
	})

	t.Run("a destination in one form was reached by a copy recorded in any other", func(t *testing.T) {
		t.Parallel()
		for _, forms := range [][]string{sessionForms, legionForms} {
			for _, bound := range forms {
				for _, recorded := range forms {
					if !reachedAddressee([]string{recorded}, destination{subject: bound}) {
						t.Errorf("a copy recorded on %s does not read as reaching the destination %s", recorded, bound)
					}
				}
			}
		}
		if reachedAddressee(legionForms, destination{subject: sessionForms[1]}) || reachedAddressee(sessionForms, destination{subject: legionForms[1]}) {
			t.Error("control: a role's copies read as reaching a session, or a session's as reaching a role")
		}
	})

	t.Run("an event that reached any form of a session's destination sends it nothing again", func(t *testing.T) {
		t.Parallel()
		for _, form := range sessionForms {
			pending := pendingEvent{event: model.Event{ID: 9, Type: "comment.created"}, owner: "T-1", due: true, destinations: []string{form}}
			event := &batchEvent{pendingEvent: pending, delivered: recordedSetOf(pending.destinations),
				destinationsOf: []destination{{subject: sessionForms[0]}}}
			if chains := planChains([]*batchEvent{event}); len(chains) != 0 {
				t.Errorf("an event that reached %s sends %s again on %d chains", form, sessionForms[0], len(chains))
			}
			if owed := owedKeys(event, nil, nil); len(owed) != 0 {
				t.Errorf("an event that reached %s owes %q", form, owed)
			}
		}
	})

	t.Run("the publish of an unmarked event writes the row of what an earlier batch reached", func(t *testing.T) {
		t.Parallel()
		session, role := "session:"+namedSession, "role:"+namedLegion
		for _, earlier := range []struct {
			name, route string
			published   []string
			refused     map[string]string
			rows        []string
		}{
			{"a session's copy in the old form", session, []string{sessionForms[0]}, map[string]string{}, []string{session}},
			{"a session's copy under its project", session, []string{sessionForms[1]}, map[string]string{}, []string{session}},
			{"a session's copy on Dispatch's form", session, []string{sessionForms[2]}, map[string]string{}, []string{session}},
			{"a Legion role's copy under its project", role, []string{contracts.RoleSubject("TEST", namedLegion)}, map[string]string{}, []string{role}},
			{"a session's address it was refused at", session, []string{}, map[string]string{sessionForms[0]: "refused"}, []string{}},
		} {
			t.Run(earlier.name, func(t *testing.T) {
				t.Parallel()
				database, publisher := storetest.Open(t), &recordingPublisher{}
				seedIssue(t, database, "T-1", &earlier.route)
				event := appendEvent(t, database, events.NewBroker(), model.Event{
					IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "Take the flaky test next."}}, Notify: true,
				})
				storetest.ForgetRecipients(t, database, event.ID)
				if _, err := database.Pool.Exec(t.Context(), `
					update event_delivery_state set published_destinations = $2, refused_destinations = $3 where id = $1
				`, event.ID, earlier.published, earlier.refused); err != nil {
					t.Fatalf("record the earlier batch: %v", err)
				}

				holding(t, withHeldRoles(Deps{Store: database, Publisher: publisher})).scan(t.Context(), unfenced{})

				var published bool
				var rows []string
				if err := database.Pool.QueryRow(t.Context(), `
					select published_at is not null,
					       (select coalesce(array_agg(r.addressee_kind || ':' || r.addressee), '{}') from event_recipients r where r.event_id = e.id)
					from event_delivery e where id = $1
				`, event.ID).Scan(&published, &rows); err != nil {
					t.Fatal(err)
				}
				if !published || !slices.Equal(rows, earlier.rows) {
					t.Errorf("the event is published %t with the rows %q, want it published with %q", published, rows, earlier.rows)
				}
				for _, item := range publisher.all() {
					if kind, id, named := nodeOfSubject(item.Topic); named {
						t.Errorf("the event sends %s %s a copy on %s, want none", kind, id, item.Topic)
					}
				}
			})
		}
	})

	t.Run("the delivery intents' copy rule reads the session every form of a lane's key names", func(t *testing.T) {
		t.Parallel()
		held := liveClaim(namedSession)
		deps := Deps{RoleClaims: held, Sessions: held}
		for _, form := range sessionForms {
			holds := sessionHoldsRole(deps, form)
			if holds == nil || !holds(context.Background(), namedLegion) {
				t.Errorf("the copy rule for a lane keyed %s does not read %s as the holder of %s", form, namedSession, namedLegion)
			}
		}
		if holds := sessionHoldsRole(deps, contracts.RoleTopicPrefix+namedLegion); holds != nil {
			t.Errorf("the copy rule for a lane keyed on a role's topic reads a session")
		}
	})

	t.Run("the copy rule asks who holds the role that every form of an owed role topic names", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		earlier, comment, _ := earlierEventAndComment(t, database, events.NewBroker())
		for _, owed := range nodes {
			if owed.kind != graphstore.KindRole {
				continue
			}
			if _, err := database.Pool.Exec(ctx, `
				update event_delivery_state set owed_keys = array[$2], owed_seq = (select last_seq from issues where key = 'T-1') where id = $1
			`, earlier.ID, owed.form); err != nil {
				t.Fatalf("record the earlier event owing %s: %v", owed.form, err)
			}
			var asked []string
			by, err := copyrule.Holder(ctx, database.Pool, comment.ID, contracts.LegacyAgentSubject(namedSession), func(_ context.Context, role string) bool {
				asked = append(asked, role)
				return role == owed.id
			})
			if err != nil {
				t.Fatalf("read the copy rule behind %s: %v", owed.form, err)
			}
			if by == nil || by.EventID != earlier.ID || !slices.Equal(asked, []string{owed.id}) {
				t.Errorf("behind an earlier event that owes %s, the copy waits behind %s after asking who holds %q, want event %d after asking for %q",
					owed.form, describeHolder(by), asked, earlier.ID, owed.id)
			}
		}
	})
}

func routedIn(ctx context.Context, database *store.Store, eventID int64, role string) (bool, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, routed, err := routedEventToRole(ctx, tx, eventID, role)
	return routed, err
}

type storedCopyRig struct {
	client *envoybustest.Client
	reader *natsgo.Conn
}

func newStoredCopyRig(t *testing.T) storedCopyRig {
	t.Helper()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return storedCopyRig{client: client, reader: testnats.Connect(t, url)}
}

// TestAStoredCopyKeepsTheOldFormsIdAndOrder holds each copy the outbox stores on a session's subject
// to the publication id and the order key of the subject's old form, whichever form the copy names:
// a batch's send to any form is stored under the old form's id, every form of one session's
// destination goes on one chain, and what an event owes names the old form. An issue event keeps
// one copy under each form of the issue's name, each under its own name's id, so a subscriber of
// the project's issues receives it; and an event recorded under one of the two names alone, as a
// build before or after this one leaves it, sends the other and nothing on the recorded one.
func TestAStoredCopyKeepsTheOldFormsIdAndOrder(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}

	t.Run("a batch's send stores every form under the old form's id, on one chain", func(t *testing.T) {
		t.Parallel()
		rig := newStoredCopyRig(t)
		var batch []*batchEvent
		for index, form := range sessionForms {
			event := model.Event{ID: int64(51 + index), IssueKey: new("T-1"), Project: "TT", Type: "message.created", Actor: alice,
				Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "To " + form}}, CreatedAt: time.Now()}
			item, err := envelope(event, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			batch = append(batch, &batchEvent{pendingEvent: pendingEvent{event: event, owner: "T-1", due: true}, item: item,
				delivered: recordedSet{}, destinationsOf: []destination{{subject: form}}})
		}
		chains := planChains(batch)
		if len(chains) != 1 {
			t.Errorf("the sends to every form of %s go on %d chains, want one holding them all", namedSession, len(chains))
		}
		for index, form := range sessionForms {
			if owed := owedKeys(batch[index], nil, nil); !slices.Equal(owed, sessionForms[:1]) {
				t.Errorf("an event bound for %s owes %q, want the old form %q", form, owed, sessionForms[0])
			}
		}
		sendChains(testwait.Context(t), Deps{}, unfenced{}, uuid.Nil, rig.client.WindowUntil(nil), chains, func([]string) {})
		for index, form := range sessionForms {
			if send := batch[index].sends[0]; send.state != reached {
				t.Fatalf("the send to %s came to %v (%v), want it reached", form, send.state, send.err)
			}
			want := []string{envoybustest.ForwardMsgID(batch[index].item.DedupeKey, sessionForms[0])}
			if got := storedMsgIDs(t, rig.reader, form); !slices.Equal(got, want) {
				t.Errorf("the stream holds the batch's copy to %s under %q, want %q", form, got, want)
			}
		}
	})

	t.Run("an issue event keeps a copy under each form of the issue's name", func(t *testing.T) {
		t.Parallel()
		rig := newStoredCopyRig(t)
		database := storetest.Open(t)
		broker := events.NewBroker()
		seedIssue(t, database, "TT-1", nil)
		js, err := rig.reader.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open the project's follower stream: %v", err)
		}
		follower, err := js.SubscribeSync(contracts.DispatchIssueTopicPrefix+"TT.>",
			natsgo.BindStream(testnatsstream.NotificationsStream), natsgo.Durable("project-form-follower"),
			natsgo.DeliverNew(), natsgo.ManualAck(), natsgo.AckExplicit())
		if err != nil {
			t.Fatalf("subscribe to the project's stored issues: %v", err)
		}
		t.Cleanup(func() {
			if err := follower.Unsubscribe(); err != nil {
				t.Errorf("unsubscribe the project's issue follower: %v", err)
			}
		})
		event := appendEvent(t, database, broker, model.Event{
			IssueKey: new("TT-1"), Type: "message.created", Actor: alice,
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("TT-1"), Body: "To the issue's followers."}},
		})
		stop := runOutbox(t, database, rig.client, broker)
		defer stop()
		waitFor(t, "the issue's event published", func() bool { return publishedAt(t, database, event.ID) != nil })
		key := fmt.Sprintf("dispatch-%d", event.ID)
		for _, subject := range []string{
			contracts.LegacyDispatchIssueSubject("TT-1", event.Type), contracts.DispatchIssueSubject("TT", "TT-1", event.Type),
		} {
			if got, want := storedMsgIDs(t, rig.reader, subject), []string{envoybustest.ForwardMsgID(key, subject)}; !slices.Equal(got, want) {
				t.Errorf("the stream holds the issue's copy on %s under %q, want %q", subject, got, want)
			}
		}
		received, err := follower.NextMsgWithContext(testwait.Context(t))
		if err != nil || received.Subject != contracts.DispatchIssueSubject("TT", "TT-1", event.Type) {
			t.Errorf("the subscriber of the project's issues received %v (%v), want the event's project-form copy", received, err)
		}
		if received != nil {
			if err := received.AckSync(natsgo.Context(testwait.Context(t))); err != nil {
				t.Errorf("acknowledge the project's stored issue event: %v", err)
			}
		}
	})

	t.Run("an issue event recorded under one form of the issue's name sends the other alone", func(t *testing.T) {
		t.Parallel()
		const eventType = "message.created"
		old, project := contracts.LegacyDispatchIssueSubject("TT-1", eventType), contracts.DispatchIssueSubject("TT", "TT-1", eventType)
		if destinationKey(old) != ownerTopicKey || destinationKey(project) != ownerTopicKey {
			t.Errorf("the issue's two names are ordered under %q and %q, want both under %q", destinationKey(old), destinationKey(project), ownerTopicKey)
		}
		for _, row := range []struct{ recorded, owed string }{{old, project}, {project, old}} {
			t.Run("recorded on "+row.recorded, func(t *testing.T) {
				t.Parallel()
				rig := newStoredCopyRig(t)
				database := storetest.Open(t)
				broker := events.NewBroker()
				seedIssue(t, database, "TT-1", nil)
				event := appendEvent(t, database, broker, model.Event{
					IssueKey: new("TT-1"), Type: eventType, Actor: alice,
					Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("TT-1"), Body: "To the issue's followers."}},
				})
				if _, err := database.Pool.Exec(context.Background(), `
					update event_delivery_state set published_destinations = array[$2], attempt_count = 1 where id = $1
				`, event.ID, row.recorded); err != nil {
					t.Fatalf("record the copy on %s reached alone: %v", row.recorded, err)
				}
				stop := runOutbox(t, database, rig.client, broker)
				defer stop()
				waitFor(t, "the issue's event published", func() bool { return publishedAt(t, database, event.ID) != nil })
				if reached, _ := publishedDestinations(t, database, event.ID); !slices.Equal(reached, []string{row.recorded, row.owed}) {
					t.Errorf("the event records %q reached, want %q", reached, []string{row.recorded, row.owed})
				}
				if got := storedMsgIDs(t, rig.reader, row.recorded); len(got) != 0 {
					t.Errorf("the stream holds %d copies on %s, which was reached before, want none", len(got), row.recorded)
				}
				if got, want := storedMsgIDs(t, rig.reader, row.owed), []string{envoybustest.ForwardMsgID(fmt.Sprintf("dispatch-%d", event.ID), row.owed)}; !slices.Equal(got, want) {
					t.Errorf("the stream holds the copy on %s under %q, want %q", row.owed, got, want)
				}
			})
		}
	})
}

type sentIDs struct {
	publishOnly
	mu  sync.Mutex
	ids []string
}

func (s *sentIDs) add(id string) <-chan error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = append(s.ids, id)
	return answered(nil)
}

func (s *sentIDs) PublishAsync(item contracts.Envelope) <-chan error {
	return s.add("published on " + item.Topic)
}

func (s *sentIDs) Request(_ string, _ contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	return s.add(opts.MsgID)
}

func (s *sentIDs) PublishStoredAsync(_ string, _ contracts.Envelope, msgID string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	return s.add(msgID)
}

func (s *sentIDs) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ids)
}

func TestARoleCopyKeepsItsIdAndPlaceAcrossTheTwoForms(t *testing.T) {
	t.Parallel()
	const mentionID = "0b6c7d2e-5a1f-4c3b-9d8e-7f6a5b4c3d2e:role:steer"
	holderTopic := contracts.LegacyAgentSubject(namedSession)
	for _, role := range []string{namedLegion, namedFreeForm} {
		old := contracts.RoleTopicPrefix + role
		keptID := envoybustest.KeptMsgID("dispatch-61", role)
		for _, row := range []struct {
			name      string
			forward   roleForward
			mentioned bool
			keys, ids []string
		}{
			{name: "to its holder", forward: roleForward{holder: namedSession}, keys: []string{holderTopic},
				ids: []string{envoybustest.ForwardMsgID(contracts.RoleForwardDedupePrefix+"dispatch-61", holderTopic)}},
			{name: "kept for its next holder", forward: roleForward{keptFor: role}, keys: []string{old}, ids: []string{keptID}},
			{name: "kept, with a mention of the role behind it", forward: roleForward{keptFor: role}, mentioned: true,
				keys: []string{old, old}, ids: []string{keptID, mentionID}},
		} {
			for _, topic := range []string{old, contracts.RoleSubject(contracts.RoleProject(role), role)} {
				t.Run(topic+" "+row.name, func(t *testing.T) {
					t.Parallel()
					event := model.Event{ID: 61, IssueKey: new("T-1"), Project: "TT", Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
						Payload: model.MessageEventPayload{Message: model.Message{ID: "0b6c7d2e-5a1f-4c3b-9d8e-7f6a5b4c3d61", IssueKey: new("T-1"), Body: "For the role."}}, CreatedAt: fixtureTime}
					item, err := envelope(event, "", nil)
					if err != nil {
						t.Fatal(err)
					}
					forward := row.forward
					forward.resolvedAt = time.Now()
					batch := []*batchEvent{{pendingEvent: pendingEvent{event: event, owner: "T-1", due: true}, item: item,
						delivered: recordedSet{}, destinationsOf: []destination{{subject: topic, role: role, forward: &forward}}}}
					if row.mentioned {
						batch = append(batch, &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: 62}, owner: "T-1", due: true},
							delivered: recordedSet{}, destinationsOf: []destination{{subject: intentSubject(mentionID),
								intent: &model.DeliveryIntent{ID: mentionID, Target: "role:" + role, Addressee: role, DedupeID: mentionID}}}})
					}
					var keys []string
					for _, sending := range batch {
						keys = append(keys, sending.destinationsOf[0].key())
						if owed := owedKeys(sending, nil, nil); !slices.Equal(owed, []string{old}) {
							t.Errorf("event %d owes %q, want the old form %q", sending.event.ID, owed, old)
						}
					}
					chains := planChains(batch)
					if !slices.Equal(keys, row.keys) || len(chains) != 1 {
						t.Fatalf("the copies are ordered under %q on %d chains, want %q on one", keys, len(chains), row.keys)
					}

					sender := &sentIDs{}
					relay := func(_ context.Context, intent model.DeliveryIntent, _ *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
						sender.add(intent.DedupeID)
						return model.IntentOutcome{Settled: true}, nil
					}
					sendChains(testwait.Context(t), Deps{Intents: relay}, unfenced{}, uuid.Nil, sender, chains, func([]string) {})
					if got := sender.sent(); !slices.Equal(got, row.ids) {
						t.Errorf("the copies went out under %q, want %q", got, row.ids)
					}
				})
			}
		}
	}
}

// TestARefusedAddressKeepsItsOwnName holds an agent address the stack refuses to its own name where
// the outbox records it as refused, beside a valid session whose old form that address would
// otherwise read as: a follower TT.victim refused on an event's first attempt leaves the follower
// victim owed, so the retry sends victim its copy once.
func TestARefusedAddressKeepsItsOwnName(t *testing.T) {
	t.Parallel()
	const refused, twin = "TT.victim", "victim"
	refusedTopic, twinTopic := contracts.LegacyAgentSubject(refused), contracts.LegacyAgentSubject(twin)
	alice := model.Actor{Kind: "user", ID: "alice"}
	copiesTo := func(items []contracts.Envelope, topic string) int {
		count := 0
		for _, item := range items {
			if item.Topic == topic {
				count++
			}
		}
		return count
	}

	t.Run("a refused follower leaves its twin owed on the event's retry", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		broker := events.NewBroker()
		seedIssue(t, database, "T-1", nil)
		askID := seedAsk(t, database, "T-1", alice, "Ship it?")
		seedFollower(t, database, askID, refused)
		seedFollower(t, database, askID, twin)
		event := appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
			Payload: answeredPayload(model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "answered"}),
		})
		publisher := &recordingPublisher{failTopic: twinTopic}
		outbox := holding(t, Deps{Store: database, Publisher: publisher, Broker: broker})
		outbox.scan(ctx, unfenced{})
		var recorded map[string]string
		if err := database.Pool.QueryRow(ctx, `select refused_destinations from event_delivery where id = $1`, event.ID).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		if recorded[refusedTopic] != invalidDirectSubject || publishedAt(t, database, event.ID) != nil {
			t.Fatalf("after the failed send to %s: refusals %v, published %v; want %s refused and the event pending",
				twinTopic, recorded, publishedAt(t, database, event.ID), refusedTopic)
		}
		publisher.setFailTopic("")
		if _, err := database.Pool.Exec(ctx, `update event_delivery_state set next_attempt_at = now() where id = $1`, event.ID); err != nil {
			t.Fatal(err)
		}
		outbox.scan(ctx, unfenced{})
		if publishedAt(t, database, event.ID) == nil {
			t.Fatal("the event did not settle on its retry")
		}
		if got := copiesTo(publisher.all(), twinTopic); got != 1 {
			t.Errorf("the retry sent %s %d copies, want one: the refusal of %s stood for it", twinTopic, got, refusedTopic)
		}
	})

	t.Run("a refused address leaves its twin's later copy behind the failed recipient read", func(t *testing.T) {
		t.Parallel()
		refusals := recordedSet{}
		refusals.add(refusedTopic)
		unread := &batchEvent{pendingEvent: pendingEvent{owner: "T-1", due: true}, incomplete: true, delivered: refusals}
		later := &batchEvent{pendingEvent: pendingEvent{owner: "T-1", due: true}, delivered: recordedSet{},
			destinationsOf: []destination{{subject: twinTopic}}}
		chains := planChains([]*batchEvent{unread, later})
		if len(chains) != 0 || len(later.held) != 1 || later.held[0].event != unread {
			t.Errorf("the later copy for %s goes on %d chains, held back by %d events; want it held behind the event whose recipient read failed, since that event had only %s refused",
				twinTopic, len(chains), len(later.held), refusedTopic)
		}
	})
}
