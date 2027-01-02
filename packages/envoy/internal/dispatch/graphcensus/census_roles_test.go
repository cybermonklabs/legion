package graphcensus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

// censusRoleHolder is the session that holds every role this file's outbox resolves.
const censusRoleHolder = "ses_census_role_holder"

// censusRoles is the role claim store and the session reader of this file's outbox, standing in
// for Envoy's role and session buckets, which this package has none of: every role is claimed by
// censusRoleHolder, a live session that subscribed itself, so a role route is forwarded to it. It
// judges that session on the windows roles.Buckets judges one on (roles.Windows), at one moment of
// its own, which the windows' Now answers: the holder's record is stamped at that moment too, so
// the liveness the outbox reads and the stamp it judges stand on one clock, the stand-in's. Its
// users take that moment once from the wall clock as they build it (newCensusRoles), and no
// verdict compares it with another clock.
type censusRoles struct{ roleresolution.Windows }

// newCensusRoles is a censusRoles at the moment at: its windows judge its holder's record at that
// moment, and the record is stamped at it.
func newCensusRoles(at time.Time) censusRoles {
	return censusRoles{roleresolution.Windows{Now: func() time.Time { return at }}}
}

func (censusRoles) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: censusRoleHolder}, nil
}

func (holders censusRoles) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: holders.Now().UnixMilli()}, nil
}

func (censusRoles) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

// censusStream is the outbox's NATS client as a stream that acknowledges every send at once, and
// the window of each batch is that same stream: what this file reads is what the outbox records
// once its sends are answered, not the sends.
type censusStream struct{ envoybustest.NoBatches }

func (censusStream) WindowUntil(func() time.Time) envoybustest.Sender { return censusStream{} }

func (censusStream) Connected() bool { return true }

func (censusStream) ConnectionChanged() <-chan struct{} { return nil }

func (censusStream) PublishAsync(contracts.Envelope) <-chan error { return acknowledged() }

func (censusStream) PublishStoredAsync(string, contracts.Envelope, string, *envoybustest.KeptCopyIdentity) <-chan error {
	return acknowledged()
}

func (censusStream) Request(string, contracts.Envelope, envoybustest.RequestOptions) <-chan error {
	return acknowledged()
}

func (censusStream) AcknowledgedAt(<-chan error) time.Time { return time.Time{} }

func (censusStream) Probe(time.Duration) error { return nil }

func acknowledged() <-chan error {
	answer := make(chan error, 1)
	answer <- nil
	return answer
}

// addressingWrites writes the rows and events that address a role, each as the API's handler for
// it writes them, on a migrated database and this process's event broker. This package cannot run
// the API, so each write names the handler whose rows and event it writes.
type addressingWrites struct {
	database *store.Store
	broker   *events.Broker
}

func newAddressingWrites(t *testing.T) addressingWrites {
	t.Helper()
	writes := addressingWrites{database: storetest.Open(t), broker: events.NewBroker()}
	if _, err := writes.database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('CENS', 'Census', 'alice')`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	return writes
}

// write commits one write as the API's handler for it commits it: the rows rows writes and the
// event it answers, appended under the event's owner lock in the same transaction, and then the
// event handed to this process's broker, as the handler does after its commit (the server's
// publish), which wakes an outbox running on it.
func (w addressingWrites) write(t *testing.T, rows func(ctx context.Context, tx pgx.Tx) (model.Event, error)) model.Event {
	t.Helper()
	return w.writeCausing(t, rows, nil)
}

// writeCausing is write with what the event causes, queued in the same transaction right after
// the event with that event's id as its cause in hand, as a handler queues what its event caused
// right after it (graphstore.LatestEvent). A nil caused writes nothing more.
func (w addressingWrites) writeCausing(
	t *testing.T, rows func(ctx context.Context, tx pgx.Tx) (model.Event, error), caused func(b *store.WriteBatch, event int64) error,
) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	event, err := rows(ctx, tx)
	if err != nil {
		t.Fatalf("write the rows of a %s: %v", event.Type, err)
	}
	appended, err := w.broker.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append the %s event: %v", event.Type, err)
	}
	if caused != nil {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { return caused(b, appended.ID) }); err != nil {
			t.Fatalf("write what the %s event caused: %v", event.Type, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s: %v", event.Type, err)
	}
	w.broker.Publish(appended)
	return appended
}

// createIssue writes an issue as the API's createIssue does: the row, and the issue.created event
// whose payload is the issue it made, routed to no one.
func (w addressingWrites) createIssue(t *testing.T, key string, number int, rank string, by model.Actor) model.Event {
	t.Helper()
	return w.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		creator, err := json.Marshal(by)
		if err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CENS', $2, 'Routed and re-routed', $3, $4)
		`, key, number, creator, rank); err != nil {
			return model.Event{}, err
		}
		return model.Event{
			IssueKey: new(key), Type: "issue.created", Actor: by,
			Payload: model.IssueEventPayload{
				Issue:   model.Issue{Key: key, Title: "Routed and re-routed", Status: "todo"},
				Changed: []string{"title", "status"},
			},
		}, nil
	})
}

// route routes an issue to a role as the API's patchIssue does: the row's route set, and the
// issue.updated event whose payload is the issue as the write left it, naming the route as what
// it changed.
func (w addressingWrites) route(t *testing.T, key, role string, by model.Actor) model.Event {
	t.Helper()
	route := "role:" + role
	return w.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if _, err := tx.Exec(ctx, `update issues set route = $2 where key = $1`, key, route); err != nil {
			return model.Event{}, err
		}
		return model.Event{
			IssueKey: new(key), Type: "issue.updated", Actor: by,
			Payload: model.IssueEventPayload{
				Issue:   model.Issue{Key: key, Title: "Routed and re-routed", Status: "todo", Route: &route},
				Changed: []string{"route"},
			},
		}, nil
	})
}

// targetMessage writes the moved post of a message aimed at a role: the comment with its mention of
// the role, the message.created event, and the first attempt, pending and naming no session yet.
func (w addressingWrites) targetMessage(t *testing.T, key, role string, by model.Actor) model.Event {
	t.Helper()
	return w.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		author, err := json.Marshal(by)
		if err != nil {
			return model.Event{}, err
		}
		target := "role:" + role
		message := model.Message{IssueKey: new(key), Author: by, Body: "For the role alone.", Target: &target}
		if err := tx.QueryRow(ctx, `
			insert into comments (issue_key, author, body, moved) values ($1, $2, $3, true)
			returning id::text, created_at
		`, message.IssueKey, author, message.Body).Scan(&message.ID, &message.CreatedAt); err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		`, message.ID, target); err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, state, requested_by)
			values ($1, $2, 1, 'steer', 'pending', $3)
		`, message.ID, target, author); err != nil {
			return model.Event{}, err
		}
		return model.Event{
			IssueKey: new(key), Type: "message.created", Actor: by,
			Payload: model.MessageEventPayload{Message: message},
		}, nil
	})
}

// mentionRole writes a comment that mentions a role as the API's createCommentFor writes it: the
// row, the mention, its first attempt pinned to the session the role's lookup named and claimed
// by the sender, and the comment.created event naming the mention. It answers the comment's id
// and its event.
func (w addressingWrites) mentionRole(t *testing.T, key, role, reader string, by model.Actor) (string, model.Event) {
	t.Helper()
	target := "role:" + role
	var id string
	event := w.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		author, err := json.Marshal(by)
		if err != nil {
			return model.Event{}, err
		}
		comment := model.Comment{IssueKey: new(key), Author: by, Body: "@role:" + role + " a word for you."}
		if err := tx.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ($1, $2, $3)
			returning id::text, created_at
		`, comment.IssueKey, author, comment.Body).Scan(&comment.ID, &comment.CreatedAt); err != nil {
			return model.Event{}, err
		}
		id = comment.ID
		if _, err := tx.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, $2, 'steer', $3)
		`, comment.ID, target, reader); err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
			values ($1, $2, 1, 'steer', $3, 'pending', now())
		`, comment.ID, target, reader); err != nil {
			return model.Event{}, err
		}
		comment.Mentions = []model.Mention{{Target: target, Delivery: "steer", SessionID: new(reader)}}
		comment.Deliveries = []model.CommentDelivery{}
		return model.Event{
			IssueKey: new(key), Type: "comment.created", Actor: by,
			Payload: model.CommentEventPayload{Comment: comment},
		}, nil
	})
	return id, event
}

// settleMention settles a comment's first attempt at a role sent, as the relay's settle
// does: the row, naming the session it reached where the attempt named none yet, the
// comment.delivery receipt, and the session the attempt reached under that receipt, queued right
// after it (graphstore.QueueReached).
func (w addressingWrites) settleMention(t *testing.T, key, commentID, role, reader string, by model.Actor) model.Event {
	t.Helper()
	target := "role:" + role
	var attemptedAt time.Time
	return w.writeCausing(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if err := tx.QueryRow(ctx, `
			update comment_deliveries set state = $3, session_id = coalesce(session_id, $4)
			where comment_id = $1 and target = $2 and attempt = 1
			returning created_at
		`, commentID, target, model.DeliveryStateSent, reader).Scan(&attemptedAt); err != nil {
			return model.Event{}, err
		}
		return model.Event{
			IssueKey: new(key), Type: "comment.delivery", Actor: by,
			Payload: model.CommentDeliveryEventPayload{
				CommentID: commentID, Target: target, Attempt: 1, Delivery: "steer",
				SessionID: new(reader), State: model.DeliveryStateSent,
			},
		}, nil
	}, func(b *store.WriteBatch, receipt int64) error {
		return graphstore.QueueReached(b, model.DeliveryStateSent, reader, by, attemptedAt, receipt)
	})
}

// editAddingRoleMention edits a comment that mentions the role mentioned so that its body names
// the role added too, as the API's editCommentAs writes an edit that adds a mention
// (dispatch://INFRA-7343, plan v9, W3): the body, the added mention in mode steer naming no
// session, as a role target names none, its first attempt pending and claimed with no session, and
// the comment.edited event whose payload is the comment after the edit, listing its mentions, the
// added one among them. It leaves out what the census reads none of and the base has none of: the
// added mention's delivery intent (delivery_intents) and its comment_mentions.added_at, the table
// and the column of that issue's W2.
func (w addressingWrites) editAddingRoleMention(t *testing.T, key, commentID, mentioned, added, reader string, by model.Actor) model.Event {
	t.Helper()
	target := "role:" + added
	return w.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		comment := model.Comment{ID: commentID, IssueKey: new(key), Author: by, Body: "@role:" + mentioned + " and @role:" + added + " a word for you."}
		if err := tx.QueryRow(ctx, `
			update comments set body = $2, edited_at = now() where id = $1 returning created_at
		`, commentID, comment.Body).Scan(&comment.CreatedAt); err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		`, commentID, target); err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
			values ($1, $2, 1, 'steer', 'pending', now())
		`, commentID, target); err != nil {
			return model.Event{}, err
		}
		comment.Mentions = []model.Mention{
			{Target: "role:" + mentioned, Delivery: "steer", SessionID: new(reader)},
			{Target: target, Delivery: "steer"},
		}
		comment.Deliveries = []model.CommentDelivery{}
		return model.Event{
			IssueKey: new(key), Type: "comment.edited", Actor: by,
			Payload: model.CommentEventPayload{Comment: comment},
		}, nil
	})
}

// answerNamingRole answers an ask on issue key as the API's answerAsk writes the answer: the ask's
// row answered, and the ask.answered event recording the role its text names among the parties it
// names (model.AskAnsweredEventPayload.NamedTargets), whom the outbox sends the answer to.
func (w addressingWrites) answerNamingRole(t *testing.T, key, role string, by model.Actor) model.Event {
	t.Helper()
	return w.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		author, err := json.Marshal(by)
		if err != nil {
			return model.Event{}, err
		}
		text := "[@Reviewer](dispatch://role/" + role + ") please confirm the first region."
		answer := model.AskAnswer{User: by.ID, Selected: []string{}, Text: &text, At: time.Now().UTC()}
		encoded, err := json.Marshal(answer)
		if err != nil {
			return model.Event{}, err
		}
		ask := model.Ask{IssueKey: new(key), Author: by, Question: "Which region goes first?", State: "answered", Answer: &answer}
		if err := tx.QueryRow(ctx, `
			insert into asks (issue_key, author, question, state, answer) values ($1, $2, $3, 'answered', $4)
			returning id::text
		`, key, author, ask.Question, encoded).Scan(&ask.ID); err != nil {
			return model.Event{}, err
		}
		return model.Event{
			IssueKey: new(key), Type: "ask.answered", Actor: by,
			Payload: model.AskAnsweredEventPayload{
				AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, ""),
				NamedTargets:    []string{"role:" + role},
			},
		}, nil
	})
}

// roleCensusRig is addressingWrites with the real outbox running over its database and broker
// (outbox.New, Run), which writes what each event it publishes states about the people and agents
// of the store (the outbox's deliveredGraph).
type roleCensusRig struct {
	addressingWrites
	stop    func()
	commits *pgx.Conn
}

func newRoleCensusRig(t *testing.T) *roleCensusRig {
	t.Helper()
	writes := newAddressingWrites(t)
	commits := watchOutboxCommits(t, writes.database)
	holders := newCensusRoles(time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		outbox.New(outbox.Deps{
			Store: writes.database, Publisher: censusStream{}, Broker: writes.broker,
			Listen: writes.database.Pool.Listener, RoleClaims: holders, Sessions: holders,
		}).Run(ctx)
		close(done)
	}()
	rig := &roleCensusRig{addressingWrites: writes, commits: commits}
	stopped := false
	rig.stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		testwait.Receive(t, "the outbox to stop once its context ended", done)
	}
	t.Cleanup(rig.stop)
	return rig
}

// published waits until the outbox has published every event the log holds. The record that
// marks an event published is the statement that writes what the event states in the store
// (the outbox's recordBatch), so the store holds all of it then. The wait's reading is the count
// of events the outbox has not published yet.
func (rig *roleCensusRig) published(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		var unpublished int
		if err := rig.database.Pool.QueryRow(ctx,
			`select count(*) from event_delivery where published_at is null`).Scan(&unpublished); err != nil {
			t.Fatalf("count the events the outbox has not published: %v", err)
		}
		if unpublished == 0 {
			return
		}
		if _, err := rig.commits.WaitForNotification(ctx); err != nil {
			t.Fatalf("wait for the outbox to publish every event: %d still unpublished: %v", unpublished, err)
		}
	}
}

// PostgreSQL sends these notifications at commit. They wake the test to read
// the actual outbox result; an acknowledgement from censusStream is too early.
func watchOutboxCommits(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		create or replace function census_outbox_commit() returns trigger language plpgsql as $$
		begin
			perform pg_notify('census_outbox_commit', '');
			return null;
		end;
		$$;
		create or replace trigger census_outbox_commit after update of published_at on event_delivery_state
			for each statement execute function census_outbox_commit();
	`); err != nil {
		t.Fatalf("watch the outbox's database writes: %v", err)
	}
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open the outbox commit listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `listen census_outbox_commit`); err != nil {
		t.Fatalf("listen for outbox commits: %v", err)
	}
	return conn
}

// The store census holds the people and agents of the store to every role a row addresses now and
// every role an event of the log ever addressed (R19), and the outbox writes a role's node and its
// page for every role an event it publishes addresses. A node is history and never goes, so this
// drives the six ways a role is addressed through the writes that address it, and requires the
// census to read zero differences over the roles and pages they named, and each of those roles
// and pages to stand in the store.
//
//   - An issue routed to a role, published, then re-routed to another and published again: the
//     measured case of CORE-12, where the census read the first role as a live node no row
//     projects, because it read the issue's current route alone and the issue names only the
//     second now. The issue's two issue.updated events name both.
//   - A moved post whose message was targeted at a role, which reaches no route: its
//     comment_deliveries.target names the role, and so does its message.created event, from which
//     the outbox writes its node.
//   - A comment's @role: mention on an issue routed to another role: comment_deliveries.target
//     names the role, and so does the comment.created event's mention.
//   - A route an agent's session sets, whose event wakes nobody (events.Broker.Notify), so the
//     outbox routes nothing to it: issues.route names the role, and so does the event.
//   - An answer whose text names a role: the outbox sends the answer to it and so writes its node,
//     and the ask.answered event's named_targets names the role.
//   - A role mention an edit adds (dispatch://INFRA-7343, plan v9, W3's edit and its shapes
//     table): comment_deliveries.target names the role, as the edit opens the added mention's
//     attempt, and of the events only the edit's comment.edited does, whose payload lists the
//     comment's mentions after the edit. So the outbox writes the role's node and its page from
//     that event, and the census's row side (addressedRoles) reads the role off it once no row
//     names the role.
//
// The rows and events are written as the API's handlers write them (addressingWrites), since this
// package cannot run the API; the events are published by the real outbox (outbox.New, Run). A
// comment's own node is written as the block index tick writes it (writeCommentNodes), so that the
// census's comment kind agrees as well.
func TestTheRoleCensusReadsEveryRoleTheLogEverAddressed(t *testing.T) {
	t.Parallel()
	const (
		routedFirst = "census-route-first"
		routedNow   = "census-route-now"
		messaged    = "census-message-target"
		mentioned   = "census-comment-mention"
		agentRouted = "census-agent-route"
		answered    = "census-answer-named"
		editAdded   = "census-edit-added"
		// reader is the session the comment's mentions of its roles were sent to.
		reader = "ses_census_mention_reader"
	)
	rig := newRoleCensusRig(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	agent := model.Actor{Kind: "session", ID: "ses_census_routing_agent"}

	// The measured case: routed, published, re-routed, published again.
	rig.createIssue(t, "CENS-1", 1, "U", alice)
	rig.route(t, "CENS-1", routedFirst, alice)
	rig.published(t)
	rig.route(t, "CENS-1", routedNow, alice)
	rig.published(t)

	rig.targetMessage(t, "CENS-1", messaged, alice)
	commentID, _ := rig.mentionRole(t, "CENS-1", mentioned, reader, alice)
	rig.settleMention(t, "CENS-1", commentID, mentioned, reader, alice)
	edited := rig.editAddingRoleMention(t, "CENS-1", commentID, mentioned, editAdded, reader, alice)
	rig.settleMention(t, "CENS-1", commentID, editAdded, reader, alice)
	rig.answerNamingRole(t, "CENS-1", answered, alice)

	// A route an agent's session sets on an issue of its own.
	rig.createIssue(t, "CENS-2", 2, "V", alice)
	if routed := rig.route(t, "CENS-2", agentRouted, agent); routed.Notify {
		t.Fatalf("an agent's route change notifies, so the outbox would route it; the case needs one it does not")
	}
	rig.published(t)
	rig.stop()
	requireRoleCausedBy(t, rig.database, editAdded, edited.ID)
	requireTheLogAddresses(t, rig.database, editAdded)

	writeCommentNodes(t, rig.database)
	requireRoleHistoryOnly(t, rig.database.Pool, routedFirst)
	requireRoleHistoryOnly(t, rig.database.Pool, answered)
	requireTheRoleCensusAgrees(t, rig.database, routedFirst, routedNow, messaged, mentioned, agentRouted, answered, editAdded)
}

func TestTheRoleCensusNamesEveryRoleAndPageWithNoNode(t *testing.T) {
	t.Parallel()
	const (
		routedFirst = "census-unwritten-route-first"
		routedNow   = "census-unwritten-route-now"
		messaged    = "census-unwritten-message-target"
		mentioned   = "census-unwritten-comment-mention"
		rowOnly     = "census-unwritten-row-only"
	)
	writes := newAddressingWrites(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	writes.route(t, "CENS-1", routedFirst, alice)
	writes.route(t, "CENS-1", routedNow, alice)
	writes.targetMessage(t, "CENS-1", messaged, alice)
	writes.mentionRole(t, "CENS-1", mentioned, "ses_census_unwritten_reader", alice)
	if _, err := writes.database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ('CENS-2', 'CENS', 2, 'Routed by a row alone', $1, '{"kind":"user","id":"alice"}', 'V')
	`, "role:"+rowOnly); err != nil {
		t.Fatalf("write the issue routed by a row alone: %v", err)
	}
	requireRoleHistoryOnly(t, writes.database.Pool, routedFirst)

	report := storeCensusOf(t, writes.database)
	named := map[string]string{}
	for _, kind := range []string{graphstore.KindRole, graphstore.KindPage} {
		for _, difference := range censusKind(t, report, kind).ReportedRows {
			named[difference.At] = difference.Cause
		}
	}
	for _, role := range []string{routedFirst, routedNow, messaged, mentioned, rowOnly} {
		for _, at := range []string{"role " + role, "page " + graphstore.RolePageID(role)} {
			if cause := named[at]; cause != "the row names a node the store does not hold" {
				t.Errorf("the census reads %s as %q, want a row with no node", at, cause)
			}
		}
	}
}

// requireRoleCausedBy fails unless the store holds role's node and its page live, with the page
// part_of the role now, and the role's node caused by cause: the outbox wrote them from the
// comment.edited event cause, the one event that names the role.
func requireRoleCausedBy(t *testing.T, database *store.Store, role string, cause int64) {
	t.Helper()
	held, found, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindRole, role,
		graphstore.AllowUnknownAttributes)
	if err != nil {
		t.Fatalf("read node %s %s: %v", graphstore.KindRole, role, err)
	}
	if !found || held.SourceEvent != cause {
		t.Fatalf("the store holds the node of role %s %t, caused by event %d, want the outbox's, caused by event %d: "+
			"the comment.edited that added the role's mention names it, and the outbox's addressedRoles reads that payload's mentions",
			role, found, held.SourceEvent, cause)
	}
	requireRoleAndPage(t, database, role)
}

// requireTheLogAddresses fails unless the census's role row side (addressedRoles) names role with
// its deliveries taken away, so that only an event of the log names it. It rolls the deletion back.
func requireTheLogAddresses(t *testing.T, database *store.Store, role string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of role %s: %v", role, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from comment_deliveries where target = $1`, "role:"+role); err != nil {
		t.Fatalf("take the deliveries to role %s away: %v", role, err)
	}
	requireRoleHistoryOnly(t, tx, role)
	var named bool
	if err := tx.QueryRow(ctx, `select $1 in (`+addressedRoles+`)`, role).Scan(&named); err != nil {
		t.Fatalf("read the census's row of role %s: %v", role, err)
	}
	if !named {
		t.Fatalf("the census's role row side leaves out role %s, want it: the comment.edited that added the role's mention addressed it, "+
			"and addressedRoles reads that payload's mentions", role)
	}
}

// requireRoleHistoryOnly fails unless no row of the store names role now, so that only the event
// log addresses it.
func requireRoleHistoryOnly(t *testing.T, q store.Queryer, role string) {
	t.Helper()
	var namedNow int
	if err := q.QueryRow(context.Background(), `
		select (select count(*) from issues where route = $1)
		     + (select count(*) from comment_deliveries where target = $1)
	`, "role:"+role).Scan(&namedNow); err != nil {
		t.Fatalf("count the rows naming role %s: %v", role, err)
	}
	if namedNow != 0 {
		t.Fatalf("%d row(s) still name role %s, so the case would not read history", namedNow, role)
	}
}

// requireTheRoleCensusAgrees takes the store census and fails unless it reads no difference over
// any kind, and reads exactly one role row and one page row, each with its live node, per role of
// addressed. Each of those roles must hold its node and its page live, with the page part_of the
// role now.
//
// The fixture seeds no block, so the census as a whole refuses on the kinds it checked no row of
// (StoreReport.Refused); what this holds it to is the two kinds the fixture is about, each of
// which checked rows and read no difference.
func requireTheRoleCensusAgrees(t *testing.T, database *store.Store, addressed ...string) {
	t.Helper()
	if len(addressed) == 0 {
		t.Fatalf("no role is addressed, so the role census would compare nothing")
	}
	report := storeCensusOf(t, database)
	for _, kind := range report.Kinds {
		t.Logf("kind=%s rows=%d nodes=%d row differences=%d node differences=%d",
			kind.Kind, kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences)
		for _, difference := range append(append([]Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("the census reads a difference of kind %s at %s: %s", kind.Kind, difference.At, difference.Cause)
		}
	}
	if report.Differences() != 0 {
		t.Fatalf("the census read %d difference(s), want none", report.Differences())
	}
	for _, name := range []string{graphstore.KindRole, graphstore.KindPage} {
		if kind := censusKind(t, report, name); kind.Rows != int64(len(addressed)) || kind.Nodes != int64(len(addressed)) {
			t.Fatalf("the census read %d rows and %d live nodes of kind %s, want %d of each: one per role addressed",
				kind.Rows, kind.Nodes, name, len(addressed))
		}
	}
	for _, role := range addressed {
		requireRoleAndPage(t, database, role)
	}
}

// requireRoleAndPage fails unless the store holds role's node and its page live, with the page
// part_of the role now, and answers the role's node.
func requireRoleAndPage(t *testing.T, database *store.Store, role string) graphstore.Node {
	t.Helper()
	ctx := context.Background()
	page := graphstore.RolePageID(role)
	var roleNode graphstore.Node
	for _, node := range []struct{ kind, id string }{{graphstore.KindRole, role}, {graphstore.KindPage, page}} {
		held, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, node.kind, node.id)
		if err != nil {
			t.Fatalf("read node %s %s: %v", node.kind, node.id, err)
		}
		if !found || held.State != graphstore.StateLive {
			t.Fatalf("the store holds node %s %s %t in state %q, want it live", node.kind, node.id, found, held.State)
		}
		if node.kind == graphstore.KindRole {
			roleNode = held
		}
	}
	parts, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindPage, page, []string{graphstore.TuplePartOf})
	if err != nil {
		t.Fatalf("read what the page %s is part of: %v", page, err)
	}
	if len(parts) != 1 || parts[0].ToKind != graphstore.KindRole || parts[0].ToID != role {
		t.Fatalf("the page %s is part of %+v now, want the role %s alone", page, parts, role)
	}
	return roleNode
}
