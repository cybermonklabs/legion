package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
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
}

// TestEachReaderOfARecordedNameReadsBothForms holds each reader of a recorded name in the outbox to
// one reading of a session's subject, whether it was recorded in the old form, under its project or
// on Dispatch's form of the session's copy, and of a role's topic in the old form or under its
// project: the delivered graph, a batch's and a fallback copy's alike, points its delivered_to at the
// session and at the role's claim (a free-form role under a project being that project's own claim);
// a fallback copy waits behind the same earlier event, forwards to the same role's claim, and one of
// the session's old form holds back the event's own copy; an event recorded routed to
// a Legion role's topic, under another project's name too, was routed to the role, by its own record
// or by a fallback row; an event that reached any form of a session's destination sends it
// nothing again and owes it nothing; a delivery intent's lane is decided for the session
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
				pendingEvent: pendingEvent{event: model.Event{ID: 7, Type: "comment.created", Payload: map[string]any{"id": comment}}},
				outcome:      outcome{reached: []string{node.form}},
			}
			write := deliveredGraph([]*batchEvent{event}, nil, at)
			want := []graphstore.Tuple{deliveredTo(graphstore.KindComment, comment, node.kind, node.id, at, 7)}
			if !slices.Equal(write.tuples, want) {
				t.Errorf("a batch that reached %s states %+v, want %+v", node.form, write.tuples, want)
			}
		}
	})

	t.Run("a fallback copy's delivered graph", func(t *testing.T) {
		t.Parallel()
		for _, node := range nodes {
			write := fallbackDelivered([]fallbackRecord{{
				held: fallbackCopy{commentID: comment, destination: node.form, eventID: 7}, settled: true, published: true,
			}}, at)
			want := []graphstore.Tuple{deliveredTo(graphstore.KindComment, comment, node.kind, node.id, at, 7)}
			if !slices.Equal(write.tuples, want) {
				t.Errorf("a fallback copy published to %s states %+v, want %+v", node.form, write.tuples, want)
			}
		}
	})

	t.Run("a fallback copy waits behind the earlier event its session's key is owed by", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		earlier, comment, commentID := earlierEventAndComment(t, database, events.NewBroker())
		if _, err := database.Pool.Exec(ctx, `
			update events set owed_keys = array[$2], owed_seq = (select last_seq from issues where key = 'T-1')
			where id = $1
		`, earlier.ID, sessionForms[0]); err != nil {
			t.Fatalf("record the earlier event owing the session's key: %v", err)
		}
		for _, form := range sessionForms {
			held := fallbackCopy{commentID: commentID, destination: form, eventID: comment.ID, key: namedSession, kind: sessionMentions}
			decision, send, err := decideFallbackCopy(ctx, Deps{Store: database}, held, fallbackEvent{event: comment})
			if err != nil {
				t.Fatalf("decide the fallback copy of %s: %v", form, err)
			}
			if decision != fallbackWaitsForAnEarlierEvent || send.heldBy == nil || send.heldBy.EventID != earlier.ID {
				t.Errorf("a fallback copy of %s is decided %v behind %s, want it waiting behind event %d, which owes %s",
					form, decision, describeHolder(send.heldBy), earlier.ID, sessionForms[0])
			}
		}
	})

	t.Run("a fallback copy of a role topic forwards to the role's claim", func(t *testing.T) {
		t.Parallel()
		deps := Deps{RoleClaims: unclaimedRoles, Sessions: unclaimedRoles}
		for _, form := range legionForms {
			forward := fallbackRoleForward(context.Background(), deps, contracts.Envelope{Topic: form}, form)
			if forward == nil || forward.keptFor != namedLegion {
				t.Errorf("a fallback copy of %s forwards as %+v, want it kept for %s, the role's claim, which no session holds",
					form, forward, namedLegion)
			}
		}
	})

	t.Run("a fallback row of the session's old form holds back the event's own copy to the session", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		_, comment, _ := earlierEventAndComment(t, database, events.NewBroker())
		commentID := seedComment(t, database, "T-1", model.Actor{Kind: "user", ID: "alice"}, "Held for "+sessionForms[0], nil)
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)
		`, commentID, sessionForms[0], comment.ID, namedSession); err != nil {
			t.Fatalf("plant the fallback row of %s: %v", sessionForms[0], err)
		}
		deliveries, err := mentionDeliveriesOf(ctx, database.Pool, commentID)
		if err != nil {
			t.Fatal(err)
		}
		d := &destinations{seen: map[string]struct{}{}, mentions: deliveries}
		if hold := d.leftTo(d.mentions.holds(), namedSession, sessionForms[0], false); hold != copyLeftToTheMention {
			t.Errorf("with a fallback row of %s, the event's own copy to it is decided %v, want it left to the row", sessionForms[0], hold)
		}
		d.addSession(namedSession, "publish route", namedSession)
		if len(d.list) != 0 {
			t.Errorf("with a fallback row of %s, the event still sends %+v, want no second copy", sessionForms[0], d.list)
		}
	})

	t.Run("an event routed to any form of a role's topic was routed to the role", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		seedIssue(t, database, "T-1", nil)
		unrouted := appendEvent(t, database, events.NewBroker(), model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "To no role."},
		})
		for _, form := range legionForms {
			var published, fallback, edited int64
			comment := uuid.NewString()
			if err := database.Pool.QueryRow(ctx, `
				insert into events (type, actor, payload, notify, published_destinations, seq)
				values ('comment.created', '{"kind":"user","id":"alice"}', '{}', true, array[$1::text], 0) returning id
			`, form).Scan(&published); err != nil {
				t.Fatalf("plant the event routed to %s: %v", form, err)
			}
			if err := database.Pool.QueryRow(ctx, `
				insert into events (type, actor, payload, notify, published_destinations, seq)
				values ('comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), true, '{}', 0) returning id
			`, comment).Scan(&fallback); err != nil {
				t.Fatalf("plant the event of the fallback row of %s: %v", form, err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)
			`, comment, form, fallback, namedSession); err != nil {
				t.Fatalf("plant the fallback row of %s: %v", form, err)
			}
			if err := database.Pool.QueryRow(ctx, `
				insert into events (type, actor, payload, notify, published_destinations, seq)
				values ('comment.edited', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), true, '{}', 0) returning id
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
				update events set owed_keys = array[$2], owed_seq = (select last_seq from issues where key = 'T-1') where id = $1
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
	client *bus.Client
	reader *natsgo.Conn
}

func newStoredCopyRig(t *testing.T) storedCopyRig {
	t.Helper()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return storedCopyRig{client: client, reader: testnats.Connect(t, url)}
}

// TestAStoredCopyKeepsTheOldFormsIdAndOrder holds each copy the outbox stores on a session's subject
// to the publication id and the order key of the subject's old form, whichever form the copy names:
// the fallback pass stores a copy recorded on the old form or on Dispatch's form under the old form's
// id, and settles one to the session under a project or under NoProject unsent; a batch's send to
// any form is stored under the old form's id, every form of one session's destination goes on one
// chain, and what an event owes names the old form. An issue event keeps one copy under each form
// of the issue's name, each under its own name's id, so a subscriber of the project's issues
// receives it; and an event recorded under one of the two names alone, as a build before or after
// this one leaves it, sends the other and nothing on the recorded one.
func TestAStoredCopyKeepsTheOldFormsIdAndOrder(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}

	t.Run("the fallback pass stores each copy it sends under the old form's id and settles an address the stack refuses unsent", func(t *testing.T) {
		t.Parallel()
		rig := newStoredCopyRig(t)
		database := storetest.Open(t)
		broker := events.NewBroker()
		seedIssue(t, database, "T-1", nil)
		ctx := context.Background()
		forms := append(slices.Clone(sessionForms), contracts.AgentSubject(contracts.NoProject, namedSession))
		eventOf := map[string]int64{}
		commentOf := map[string]string{}
		for _, form := range forms {
			id := seedComment(t, database, "T-1", alice, "Kept for "+form, nil)
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: new("T-1"), Body: "Kept for " + form}},
			})
			eventOf[form], commentOf[form] = event.ID, id
			if _, err := database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, event.ID); err != nil {
				t.Fatalf("settle the comment's event: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)
			`, id, form, event.ID, namedSession); err != nil {
				t.Fatalf("plant the fallback row of %s: %v", form, err)
			}
		}
		stop := runOutbox(t, database, rig.client, broker)
		defer stop()
		waitFor(t, "the fallback pass to settle every row", func() bool {
			var settled int
			if err := database.Pool.QueryRow(ctx, `select count(*) from comment_fallback_copies where settled_at is not null`).Scan(&settled); err != nil {
				t.Fatalf("count the settled rows: %v", err)
			}
			return settled == len(forms)
		})
		var want []string
		for _, form := range forms {
			sent := form == sessionForms[0] || form == sessionForms[2]
			if row := readHeldCopy(t, database, commentOf[form], form); row.published != sent {
				t.Errorf("the fallback row of %s settled with published %t, want %t", form, row.published, sent)
			}
			if sent {
				want = append(want, bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", eventOf[form]), sessionForms[0]))
			} else if got := storedMsgIDs(t, rig.reader, form); len(got) != 0 {
				t.Errorf("the stream holds a fallback copy on %s, which the stack refuses, under %q", form, got)
			}
		}
		got := storedMsgIDs(t, rig.reader, sessionForms[0])
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("the stream holds the fallback copies of %s under %q, want %q", sessionForms[0], got, want)
		}
	})

	t.Run("a batch's send stores every form under the old form's id, on one chain", func(t *testing.T) {
		t.Parallel()
		rig := newStoredCopyRig(t)
		var batch []*batchEvent
		for index, form := range sessionForms {
			event := model.Event{ID: int64(51 + index), IssueKey: new("T-1"), Project: "TT", Type: "message.created", Actor: alice,
				Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "To " + form}, CreatedAt: time.Now()}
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
		sendChains(testwait.Context(t), Deps{}, unfenced{}, uuid.Nil, rig.client.WindowUntil(nil), chains, func(string) {})
		for index, form := range sessionForms {
			if send := batch[index].sends[0]; send.state != reached {
				t.Fatalf("the send to %s came to %v (%v), want it reached", form, send.state, send.err)
			}
			want := []string{bus.ForwardMsgID(batch[index].item.DedupeKey, sessionForms[0])}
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
			natsgo.BindStream(bus.Stream), natsgo.Durable("project-form-follower"),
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
			Payload: model.Message{ID: uuid.NewString(), IssueKey: new("TT-1"), Body: "To the issue's followers."},
		})
		stop := runOutbox(t, database, rig.client, broker)
		defer stop()
		waitFor(t, "the issue's event published", func() bool { return publishedAt(t, database, event.ID) != nil })
		key := fmt.Sprintf("dispatch-%d", event.ID)
		for _, subject := range []string{
			contracts.LegacyDispatchIssueSubject("TT-1", event.Type), contracts.DispatchIssueSubject("TT", "TT-1", event.Type),
		} {
			if got, want := storedMsgIDs(t, rig.reader, subject), []string{bus.ForwardMsgID(key, subject)}; !slices.Equal(got, want) {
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
					Payload: model.Message{ID: uuid.NewString(), IssueKey: new("TT-1"), Body: "To the issue's followers."},
				})
				if _, err := database.Pool.Exec(context.Background(), `
					update events set published_destinations = array[$2], attempt_count = 1 where id = $1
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
				if got, want := storedMsgIDs(t, rig.reader, row.owed), []string{bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", event.ID), row.owed)}; !slices.Equal(got, want) {
					t.Errorf("the stream holds the copy on %s under %q, want %q", row.owed, got, want)
				}
			})
		}
	})
}

// TestARefusedAddressKeepsItsOwnName holds an agent address the stack refuses to its own name where
// the outbox records it as refused, beside a valid session whose old form that address would
// otherwise read as: a follower TT.victim refused on an event's first attempt leaves the follower
// victim owed, so the retry sends victim its copy once; and an unsent fallback row of TT.victim holds
// back no copy of victim's, where a published one counts as victim's.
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
			Payload: model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "answered"},
		})
		publisher := &recordingPublisher{failTopic: twinTopic}
		outbox := holding(t, Deps{Store: database, Publisher: publisher, Broker: broker})
		outbox.scan(ctx, unfenced{})
		var recorded map[string]string
		if err := database.Pool.QueryRow(ctx, `select refused_destinations from events where id = $1`, event.ID).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		if recorded[refusedTopic] != invalidDirectSubject || publishedAt(t, database, event.ID) != nil {
			t.Fatalf("after the failed send to %s: refusals %v, published %v; want %s refused and the event pending",
				twinTopic, recorded, publishedAt(t, database, event.ID), refusedTopic)
		}
		publisher.setFailTopic("")
		if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = now() where id = $1`, event.ID); err != nil {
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

	for _, row := range []struct {
		name      string
		published bool
		wantTwin  int
		why       string
	}{
		{"a fallback row of a refused address holds back nothing of its twin's", false, 1, "the unsent row held it back"},
		{"a published fallback row of a refused address counts as its twin's reach", true, 0, "the published row did not count as its reach"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			askID := seedAsk(t, database, "T-1", alice, "Ship it?")
			seedFollower(t, database, askID, refused)
			seedFollower(t, database, askID, twin)
			commentID := seedComment(t, database, "T-1", alice, "Shipping.", nil)
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: commentID, IssueKey: new("T-1"), Body: "Shipping.", Author: alice, AskID: new(askID),
					Mentions: mentionOf(refused),
				}},
			})
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_fallback_copies (comment_id, destination, event_id, session_id, published, settled_at)
				values ($1, $2, $3, $4, $5, case when $5::boolean then now() end)
			`, commentID, refusedTopic, event.ID, refused, row.published); err != nil {
				t.Fatalf("plant the fallback row of %s: %v", refusedTopic, err)
			}
			publisher := &recordingPublisher{}
			deps := Deps{Store: database, Publisher: publisher, Broker: broker}
			holding(t, deps).scan(ctx, unfenced{})
			bareOutbox(deps, holdingProcess(t, database)).publishFallbackCopies(ctx, unfenced{})
			if publishedAt(t, database, event.ID) == nil {
				t.Fatal("the comment's event did not settle")
			}
			sent := publisher.all()
			if got := copiesTo(sent, twinTopic); got != row.wantTwin {
				t.Errorf("sent %s %d copies of the comment, want %d: %s of %s", twinTopic, got, row.wantTwin, row.why, refusedTopic)
			}
			if got := copiesTo(sent, refusedTopic); got != 0 {
				t.Errorf("sent %d copies to %s, which the stack refuses", got, refusedTopic)
			}
			if held := readHeldCopy(t, database, commentID, refusedTopic); !held.settled || held.published != row.published {
				t.Errorf("the row of %s is %+v, want it settled with published %t", refusedTopic, held, row.published)
			}
		})
	}
}
