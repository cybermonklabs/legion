package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func withRecipientAccess(deps Deps) Deps {
	deps.RecipientAccessRequired = access.RecipientAccessRequired
	deps.RecipientMayReadStored = access.RecipientMayReadStored
	return deps
}

func TestRecipientAuthorizationRequiresConfiguredPolicy(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"both", "required", "stored"} {
		t.Run(missing, func(t *testing.T) {
			deps := withRecipientAccess(Deps{Store: &store.Store{}})
			if missing != "stored" {
				deps.RecipientAccessRequired = nil
			}
			if missing != "required" {
				deps.RecipientMayReadStored = nil
			}
			item := contracts.Envelope{Source: "dispatch", EventID: "dispatch-1", SourceEventID: "1"}
			actor := model.Actor{Kind: "session", ID: "recipient"}
			if allowed, err := deps.RecipientMayReadEnvelope(t.Context(), nil, actor, item); allowed || err == nil {
				t.Fatalf("envelope with %s policy dependencies missing: allowed=%t err=%v, want false and an error", missing, allowed, err)
			}
			if allowed, err := recipientMayReceive(t.Context(), deps, item, actor.ID); allowed || err == nil {
				t.Fatalf("recipient with %s policy dependencies missing: allowed=%t err=%v, want false and an error", missing, allowed, err)
			}
		})
	}
}

func rigRecipientCredential(rig *roleRig) func(context.Context, string) (model.Actor, error) {
	return func(_ context.Context, sessionID string) (model.Actor, error) {
		unknown := model.Actor{Kind: "session", ID: sessionID}
		entry, err := rig.sessions.Get(sessionID)
		if errors.Is(err, natsgo.ErrKeyNotFound) {
			return unknown, nil
		}
		if err != nil {
			return unknown, err
		}
		credential, ok := entry.ReceivingCredential()
		if !ok || credential == nil {
			return unknown, nil
		}
		return access.RecipientActor(sessionID, credential.Person, credential.Projects, credential.Broker, credential.HeldTo), nil
	}
}

type recipientConsumer struct {
	rig     *roleRig
	name    string
	subject string
	sub     *natsgo.Subscription
}

func newRecipientConsumer(t *testing.T, rig *roleRig, recipient string) *recipientConsumer {
	t.Helper()
	consumer := &recipientConsumer{rig: rig, name: "recipient-proof-" + recipient, subject: contracts.LegacyAgentSubject(recipient)}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := rig.client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: consumer.name, FilterSubject: consumer.subject, AckPolicy: natsgo.AckExplicitPolicy,
	}, natsgo.Context(ctx)); err != nil {
		t.Fatalf("create %s's durable consumer: %v", recipient, err)
	}
	sub, err := rig.client.JS().PullSubscribe(consumer.subject, consumer.name, natsgo.Bind(bus.Stream, consumer.name))
	if err != nil {
		t.Fatalf("bind %s's durable consumer: %v", recipient, err)
	}
	consumer.sub = sub
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return consumer
}

func (c *recipientConsumer) take(t *testing.T, want int) []contracts.Envelope {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	info, err := c.rig.client.JS().ConsumerInfo(bus.Stream, c.name, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read %s's durable consumer: %v", c.subject, err)
	}
	if info.NumPending != uint64(want) || info.NumAckPending != 0 {
		t.Fatalf("%s's durable consumer has %d pending and %d unacknowledged copies, want %d pending and none unacknowledged",
			c.subject, info.NumPending, info.NumAckPending, want)
	}
	if want == 0 {
		return nil
	}
	messages, err := c.sub.Fetch(want, natsgo.Context(ctx))
	if err != nil || len(messages) != want {
		t.Fatalf("%s's durable consumer fetched %d copies, want %d: %v", c.subject, len(messages), want, err)
	}
	items := make([]contracts.Envelope, len(messages))
	for index, message := range messages {
		if message.Subject != c.subject {
			t.Fatalf("durable consumer received subject %s, want %s", message.Subject, c.subject)
		}
		if err := json.Unmarshal(message.Data, &items[index]); err != nil {
			t.Fatalf("decode %s's durable copy: %v", c.subject, err)
		}
		if err := message.AckSync(natsgo.Context(ctx)); err != nil {
			t.Fatalf("acknowledge %s's durable copy: %v", c.subject, err)
		}
	}
	return items
}

func recipientRegistration(person, registration string, projects ...string) session.SessionEntry {
	return session.SessionEntry{
		MachineID:      "test-machine",
		AdmissionToken: registration,
		Delivery:       session.DeliveryConsumer,
		Receiving: &session.ReceivingCredential{
			Credential: listenerwire.SessionCredential{Person: person, Projects: projects, Broker: true},
			Settled:    true,
		},
	}
}

func requireRecipientEvent(t *testing.T, item contracts.Envelope, event model.Event, field, want string) json.RawMessage {
	t.Helper()
	key := fmt.Sprintf("dispatch-%d", event.ID)
	var frame struct {
		ID      int64           `json:"id"`
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
		t.Fatalf("decode delivered event: %v", err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(frame.Payload, &payload); err != nil {
		t.Fatalf("decode delivered event payload: %v", err)
	}
	var text string
	if err := json.Unmarshal(payload[field], &text); err != nil {
		t.Fatalf("decode delivered %s: %v", field, err)
	}
	if item.Source != "dispatch" || item.EventID != key || item.SourceEventID != fmt.Sprint(event.ID) ||
		frame.ID != event.ID || frame.Type != event.Type || text != want {
		t.Fatalf("durable copy = %+v, want %s event %s with %s %q", item, event.Type, key, field, want)
	}
	return frame.Payload
}

func TestOutboxAndRoutesWithholdFromHiddenSessions(t *testing.T) {
	for _, path := range []string{"route", "follower", "role", "fallback"} {
		t.Run(path, func(t *testing.T) {
			for _, held := range []struct {
				name                string
				visible, registered bool
			}{{"visible_true", true, true}, {"visible_false", false, true}, {"never_registered", false, false}} {
				visible := held.visible
				if path == "role" && !held.registered {
					// A role is claimed only by a registered session.
					continue
				}
				t.Run(held.name, func(t *testing.T) {
					rig := newRoleRig(t)
					const recipient = "recipient-current-registration"
					const role = "recipient-reviewer"
					durable := newRecipientConsumer(t, rig, recipient)
					var route *string
					if path == "route" {
						route = new("session:" + recipient)
					}
					if path == "role" {
						route = new("role:" + role)
					}
					seedIssue(t, rig.database, "T-1", route)
					for _, statement := range []string{
						`update projects set visibility = 'private' where key = 'TT'`,
						`insert into people(email, member_kind) values ('recipient@example.com', 'full')`,
						`insert into project_access(project_key, principal_kind, principal, added_by) values ('TT','person','recipient@example.com','{"kind":"user","id":"alice"}')`,
					} {
						if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
							t.Fatal(err)
						}
					}
					entry := recipientRegistration("recipient@example.com", "registration-at-enqueue", "TT")
					put := func(entry session.SessionEntry) {
						t.Helper()
						if !held.registered {
							return
						}
						if err := rig.sessions.Put(recipient, entry); err != nil {
							t.Fatal(err)
						}
					}
					if path == "role" {
						rig.claim(t, role, recipient, entry)
					} else {
						put(entry)
					}
					author := model.Actor{Kind: "user", ID: "alice"}
					comment := seedComment(t, rig.database, "T-1", author, "Private delivery", nil)
					event := model.Event{
						IssueKey: new("T-1"),
						Type:     "comment.created",
						Actor:    author,
						Payload:  model.CommentEventPayload{Comment: model.Comment{ID: comment, IssueKey: new("T-1"), Body: "Private delivery"}},
					}
					field, body := "body", "Private delivery"
					if path == "follower" {
						ask := seedAsk(t, rig.database, "T-1", model.Actor{Kind: "session", ID: recipient}, "Private question")
						event.Type, event.Payload = "ask.answered", model.Ask{ID: ask, IssueKey: new("T-1"), Question: "Private question", State: "answered"}
						field, body = "question", "Private question"
					}
					event = appendEvent(t, rig.database, rig.broker, event)
					entry = recipientRegistration("recipient@example.com", "replacement-registration")
					if visible {
						entry.Receiving.Credential.Projects = []string{"TT"}
					}
					put(entry)
					deps := rig.deps()
					deps.RecipientCredential = rigRecipientCredential(rig)
					box := holding(t, deps)
					if path == "fallback" {
						if _, err := rig.database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`, event.ID); err != nil {
							t.Fatal(err)
						}
						if _, err := rig.database.Pool.Exec(t.Context(), `insert into comment_fallback_copies(comment_id,destination,event_id,session_id) values ($1,$2,$3,$4)`, comment, contracts.LegacyAgentSubject(recipient), event.ID, recipient); err != nil {
							t.Fatal(err)
						}
						box.publishFallbackCopies(t.Context(), unfenced{})
					} else {
						box.scan(t.Context(), unfenced{})
					}
					want := 0
					if visible {
						want = 1
					}
					if copies := durable.take(t, want); visible {
						requireRecipientEvent(t, copies[0], event, field, body)
					}
					if path != "role" || visible {
						return
					}
					lane := keptLane(t, rig.client, role)
					if len(lane) != 1 || envelopeOf(t, lane[0]).SourceEventID != fmt.Sprint(event.ID) {
						t.Fatalf("ineligible role holder left kept copies %+v, want event %d retained", lane, event.ID)
					}
					expire(t, rig.client, role, lane[0])
					box.passKeptExpiries(t.Context(), unfenced{})
					durable.take(t, 0)
					lane = keptLane(t, rig.client, role)
					rows := expiryRows(t, rig.database, event.ID, role)
					if len(lane) != 2 || len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
						t.Fatalf("ineligible holder's expiry left lane %+v and rows %+v, want the copy kept again", lane, rows)
					}
					if err := rig.sessions.Put(recipient, recipientRegistration("recipient@example.com", "eligible-registration", "TT")); err != nil {
						t.Fatal(err)
					}
					expire(t, rig.client, role, lane[1])
					box.passKeptExpiries(t.Context(), unfenced{})
					copies := durable.take(t, 1)
					requireRecipientEvent(t, copies[0], event, field, body)
					if copies[0].Payload != envelopeOf(t, lane[1]).Payload {
						t.Fatalf("later eligible holder received a changed kept payload: %s", copies[0].Payload)
					}
					durable.take(t, 0)
				})
			}
		})
	}

	t.Run("revoked_before_retry_and_lookup_failure_holds", func(t *testing.T) {
		rig := newRoleRig(t)
		const recipient = "recipient-revoked-before-retry"
		durable := newRecipientConsumer(t, rig, recipient)
		seedIssue(t, rig.database, "T-1", new("session:"+recipient))
		for _, statement := range []string{
			`update projects set visibility = 'private' where key = 'TT'`,
			`insert into people(email, member_kind) values ('recipient@example.com', 'full')`,
			`insert into project_access(project_key, principal_kind, principal, added_by) values ('TT','person','recipient@example.com','{"kind":"user","id":"alice"}')`,
		} {
			if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := rig.sessions.Put(recipient, recipientRegistration("recipient@example.com", "registration-before-revocation", "TT")); err != nil {
			t.Fatal(err)
		}
		author := model.Actor{Kind: "user", ID: "alice"}
		comment := seedComment(t, rig.database, "T-1", author, "Retry delivery", nil)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"),
			Type:     "comment.created",
			Actor:    author,
			Payload:  model.CommentEventPayload{Comment: model.Comment{ID: comment, IssueKey: new("T-1"), Body: "Retry delivery"}},
		})
		lookupFails := true
		deps := rig.deps()
		deps.RecipientCredential = func(ctx context.Context, sessionID string) (model.Actor, error) {
			if lookupFails {
				return model.Actor{Kind: "session", ID: sessionID}, errors.New("listener unavailable")
			}
			return rigRecipientCredential(rig)(ctx, sessionID)
		}
		box := holding(t, deps)
		box.scan(t.Context(), unfenced{})
		var backedOff bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select published_at is null and attempt_count > 0 and publish_error is not null and next_attempt_at > now()
			from events where id = $1
		`, event.ID).Scan(&backedOff); err != nil || !backedOff {
			t.Fatalf("lookup failure did not retain and back off event %d: backed_off=%t err=%v", event.ID, backedOff, err)
		}
		durable.take(t, 0)
		if _, err := rig.database.Pool.Exec(t.Context(), `delete from project_access where project_key = 'TT' and principal = 'recipient@example.com'`); err != nil {
			t.Fatal(err)
		}
		lookupFails = false
		dueNow(t, rig.database, event.ID)
		box.scan(t.Context(), unfenced{})
		durable.take(t, 0)
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatalf("event %d stayed pending after confirmed withholding", event.ID)
		}
	})

	t.Run("kept_role_copy_waits_for_eligible_receiving_registration", func(t *testing.T) {
		rig := newRoleRig(t)
		const role = "kept-private-reviewer"
		const recipient = "unknown-session-private"
		durable := newRecipientConsumer(t, rig, recipient)
		seedIssue(t, rig.database, "T-1", new("role:"+role))
		for _, statement := range []string{
			`update projects set visibility = 'private' where key = 'TT'`,
			`insert into people(email, member_kind) values ('recipient@example.com', 'full')`,
			`insert into project_access(project_key, principal_kind, principal, added_by) values ('TT','person','recipient@example.com','{"kind":"user","id":"alice"}')`,
		} {
			if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		author := model.Actor{Kind: "user", ID: "alice"}
		ask := seedAsk(t, rig.database, "T-1", model.Actor{Kind: "session", ID: recipient}, "Keep private copy")
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"),
			Type:     "ask.answered",
			Actor:    author,
			Payload:  model.Ask{ID: ask, IssueKey: new("T-1"), Question: "Keep private copy", State: "answered"},
		})
		deps := rig.deps()
		deps.RecipientCredential = rigRecipientCredential(rig)
		box := holding(t, deps)
		box.scan(t.Context(), unfenced{})
		lane := keptLane(t, rig.client, role)
		if len(lane) != 1 || envelopeOf(t, lane[0]).SourceEventID != fmt.Sprint(event.ID) {
			t.Fatalf("kept lane copies = %+v, want private event %d retained", lane, event.ID)
		}
		item := envelopeOf(t, lane[0])
		handed := newKeptHandovers()
		handOver := func() {
			t.Helper()
			if err := handOverKeptCopy(t.Context(), box.deps, rig.client.WindowUntil(nil), role, item, lane[0].Time, handed); err != nil {
				t.Fatalf("hand over the durable kept copy: %v", err)
			}
		}
		handOver()
		durable.take(t, 0)
		rig.claim(t, role, recipient, session.SessionEntry{Delivery: session.DeliveryConsumer})
		handOver()
		durable.take(t, 0)
		if handed.handedTo(role, recipient) != 0 || len(keptCopies(t, rig.client, role)) != 1 {
			t.Fatal("an unknown receiving credential consumed the kept role copy")
		}
		if err := rig.sessions.Put(recipient, recipientRegistration("recipient@example.com", "eligible-registration", "TT")); err != nil {
			t.Fatal(err)
		}
		handOver()
		copies := durable.take(t, 1)
		requireRecipientEvent(t, copies[0], event, "question", "Keep private copy")
		if copies[0].Payload != item.Payload || copies[0].DedupeKey != contracts.RoleForwardDedupePrefix+item.DedupeKey ||
			handed.handedTo(role, recipient) != lane[0].Sequence {
			t.Fatalf("eligible holder received %+v, want the unchanged kept copy under its role-forward key", copies[0])
		}
		handOver()
		durable.take(t, 0)
	})

	t.Run("controller_feed_waits_without_keeping_for_ineligible_holder", func(t *testing.T) {
		rig := newRoleRig(t)
		durable := newRecipientConsumer(t, rig, feedHolder)
		seedIssue(t, rig.database, "T-1", nil)
		for _, statement := range []string{
			`update projects set visibility = 'private' where key = 'TT'`,
			`insert into people(email, member_kind) values ('recipient@example.com', 'full')`,
			`insert into project_access(project_key, principal_kind, principal, added_by) values ('TT','person','recipient@example.com','{"kind":"user","id":"alice"}')`,
		} {
			if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		rig.claim(t, feedRole, feedHolder, recipientRegistration("recipient@example.com", "registration-at-enqueue", "TT"))
		event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
		if err := rig.sessions.Put(feedHolder, recipientRegistration("recipient@example.com", "narrowed-registration")); err != nil {
			t.Fatal(err)
		}
		deps := rig.deps()
		deps.RecipientCredential = rigRecipientCredential(rig)
		box := holding(t, deps)
		box.scan(t.Context(), unfenced{})
		durable.take(t, 0)
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		if publishedAt(t, rig.database, event.ID) != nil || len(keptCopies(t, rig.client, feedRole)) != 0 ||
			attempts != 1 || !strings.Contains(publishFailure(failure), errControllerIneligible.Error()) ||
			strings.Contains(publishFailure(failure), errControllerVacant.Error()) {
			t.Fatalf("ineligible controller hold: published=%v kept=%d attempts=%d failure=%q, want pending with %q and not %q",
				publishedAt(t, rig.database, event.ID), len(keptCopies(t, rig.client, feedRole)), attempts, publishFailure(failure),
				errControllerIneligible.Error(), errControllerVacant.Error())
		}
		if err := rig.sessions.Put(feedHolder, recipientRegistration("recipient@example.com", "eligible-registration", "TT")); err != nil {
			t.Fatal(err)
		}
		dueNow(t, rig.database, event.ID)
		box.scan(t.Context(), unfenced{})
		copies := durable.take(t, 1)
		requireFeedFrame(t, copies[0], event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
	})

	t.Run("all_public_baseline_delivers_without_credential_lookup", func(t *testing.T) {
		rig := newRoleRig(t)
		const recipient = "public-session"
		durable := newRecipientConsumer(t, rig, recipient)
		seedIssue(t, rig.database, "T-1", new("session:"+recipient))
		author := model.Actor{Kind: "user", ID: "alice"}
		comment := seedComment(t, rig.database, "T-1", author, "Public delivery", nil)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"),
			Type:     "comment.created",
			Actor:    author,
			Payload:  model.CommentEventPayload{Comment: model.Comment{ID: comment, IssueKey: new("T-1"), Body: "Public delivery"}},
		})
		deps := rig.deps()
		deps.RecipientCredential = func(context.Context, string) (model.Actor, error) {
			t.Errorf("all-public deployment should not need a receiving-credential lookup")
			return model.Actor{}, errors.New("unexpected lookup")
		}
		box := holding(t, deps)
		box.scan(t.Context(), unfenced{})
		copies := durable.take(t, 1)
		requireRecipientEvent(t, copies[0], event, "body", "Public delivery")
	})
}

const hiddenSession = "ses_hidden"

var (
	outsideWriter = model.Actor{Kind: "user", ID: "bob@example.com"}
	insideWriter  = model.Actor{Kind: "user", ID: "dave@example.com"}
)

// newHiddenSessionRig places hiddenSession in the private project PRIV, which insideWriter sees and outsideWriter
// does not. The issue T-1 is public, routes to route, and the session may read it.
func newHiddenSessionRig(t *testing.T, route *string) (*roleRig, Deps) {
	t.Helper()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", route)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'alice', 'private')`,
		`insert into people (email, member_kind) values ('bob@example.com', 'full'), ('dave@example.com', 'full')`,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'dave@example.com', '{"kind":"user","id":"alice"}')`,
		`insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ('` + hiddenSession + `', 'dave@example.com', 'PRIV', true, array['PRIV'])`,
	} {
		if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := rig.sessions.Put(hiddenSession, recipientRegistration(insideWriter.ID, "registration", "TT", "PRIV")); err != nil {
		t.Fatal(err)
	}
	deps := rig.deps()
	deps.RecipientCredential = rigRecipientCredential(rig)
	return rig, deps
}

const namingQuestion = "Which build ships?"

func appendNamingAnswer(t *testing.T, rig *roleRig, asker, writer model.Actor, named string) model.Event {
	t.Helper()
	ask := seedAsk(t, rig.database, "T-1", asker, namingQuestion)
	return appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: writer,
		Payload: model.AskAnsweredEventPayload{
			AskEventPayload: model.NewAskEventPayload(model.Ask{
				ID: ask, IssueKey: new("T-1"), Question: namingQuestion, State: "answered",
			}, model.ReferenceChanges{}, ""),
			NamedTargets: []string{"session:" + named},
		},
	})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnAnswerIsJudgedForTheSessionThatItsTextNames(t *testing.T) {
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	rig, deps := newHiddenSessionRig(t, nil)
	durable := newRecipientConsumer(t, rig, hiddenSession)
	box := holding(t, deps)
	tokenOf := func(name, revoked string, projects ...string) model.Actor {
		t.Helper()
		var id string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			insert into agent_tokens (owner, name, token_hash, prefix, projects, revoked_at)
			values ($1, $2, convert_to($2, 'UTF8'), 'test', $3, nullif($4, '')::timestamptz) returning id::text
		`, insideWriter.ID, name, projects, revoked).Scan(&id); err != nil {
			t.Fatalf("mint %s: %v", name, err)
		}
		writer := insideWriter
		writer.Act = &model.ActorAct{TokenID: id, TokenName: name}
		return writer
	}
	person, named := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: hiddenSession}
	const unseen = "its writer may not see the session"
	check := func(t *testing.T, asker, writer model.Actor, reason string) {
		t.Helper()
		event := appendNamingAnswer(t, rig, asker, writer, hiddenSession)
		box.scan(t.Context(), unfenced{})
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatalf("the outbox is not done with the answer %d", event.ID)
		}
		want := 1
		if reason != "" {
			want = 0
		}
		for _, item := range durable.take(t, want) {
			requireRecipientEvent(t, item, event, "question", namingQuestion)
		}
		lines := logged.Lines(fmt.Sprintf("event_id=%d ", event.ID))
		if said := strings.Contains(lines, "reason="); said != (reason != "") || !strings.Contains(lines, reason) {
			t.Errorf("the log says of the answer:\n%s\nwant the reason %q", lines, reason)
		}
	}
	for _, row := range []struct {
		name          string
		asker, writer model.Actor
		reason        string
	}{
		{"a person who may not see it", person, outsideWriter, unseen},
		{"a person who sees it", person, insideWriter, ""},
		{"a token that lists its project", person, tokenOf("both", "", "TT", "PRIV"), ""},
		{"a token that does not list its project", person, tokenOf("one", "", "TT"), unseen},
		{"a token revoked since", person, tokenOf("revoked", "2026-12-27T00:00:00Z", "TT", "PRIV"), "the token that wrote it is revoked or gone"},
		{"a person who may not see it, to its own question", named, outsideWriter, ""},
	} {
		t.Run(row.name, func(t *testing.T) { check(t, row.asker, row.writer, row.reason) })
	}
	t.Run("a person who sees it, on a question that it may not read", func(t *testing.T) {
		for _, statement := range []string{
			`insert into project_access (project_key, principal_kind, principal, added_by) values ('TT', 'person', 'dave@example.com', '{"kind":"user","id":"alice"}')`,
			`update projects set visibility = 'private' where key = 'TT'`,
		} {
			if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := rig.sessions.Put(hiddenSession, recipientRegistration(insideWriter.ID, "narrowed-registration", "PRIV")); err != nil {
			t.Fatal(err)
		}
		check(t, person, insideWriter, "the session may not read it")
	})
}

func TestAnAnswerThatNamesAnUnknownSessionWaitsWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig, deps := newHiddenSessionRig(t, nil)
	const unknown = "ses_unknown"
	event := appendNamingAnswer(t, rig, model.Actor{Kind: "user", ID: "alice"}, outsideWriter, unknown)
	holding(t, deps).scan(t.Context(), unfenced{})
	// The session registers only now, and its consumer reads its subject from the stream's first message.
	copies := newRecipientConsumer(t, rig, unknown).take(t, 1)
	requireRecipientEvent(t, copies[0], event, "question", namingQuestion)
}

func TestAHiddenSessionThatACommentNamesGetsItOnceAsAFollower(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, target, state, intent string
	}{
		{"its id", "session:" + hiddenSession, model.DeliveryStateFailed, model.IntentFailed},
		{"a role that keeps the mention from it", "role:reviewer", model.DeliveryStateQueued, model.IntentQueued},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, deps := newHiddenSessionRig(t, new("session:"+hiddenSession))
			durable := newRecipientConsumer(t, rig, hiddenSession)
			const body = "Please look at this."
			comment := seedComment(t, rig.database, "T-1", outsideWriter, body, nil)
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: outsideWriter,
				Payload: map[string]any{"id": comment, "issue_key": "T-1", "body": body,
					"mentions": []any{map[string]any{"target": row.target, "delivery": "steer", "session_id": nil}}},
			})
			for _, seed := range []struct {
				statement string
				args      []any
			}{
				{`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, []any{comment, row.target}},
				{`insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at) values ($1, $2, 1, 'steer', $3, now())`,
					[]any{comment, row.target, row.state}},
				{`insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, dedupe_id, state, settled_at)
					values ('comment', $1, $2, 1, $3, 'issue:T-1', 1, 'somebody', 'mention', 'steer', $4, $5, now())`,
					[]any{comment, row.target, event.ID, model.CommentMentionIdempotencyKey(comment, row.target, "steer"), row.intent}},
			} {
				if _, err := rig.database.Pool.Exec(t.Context(), seed.statement, seed.args...); err != nil {
					t.Fatal(err)
				}
			}
			box := holding(t, deps)
			box.scan(t.Context(), unfenced{})
			box.scan(t.Context(), unfenced{})
			for _, item := range durable.take(t, 1) {
				requireRecipientEvent(t, item, event, "body", body)
			}
		})
	}
}

func TestSessionTransportOwnThreadReplyReachesLimitedParty(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const role, recipient = "no-project-own-thread", "ses_party"
	durable := newRecipientConsumer(t, rig, recipient)
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into people(email, member_kind) values ('limited@example.com', 'restricted'), ('other@example.com', 'restricted');
		insert into session_history_complete (complete_from) values (now() - interval '1 minute')
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into agent_sessions (id, person) values ($1, 'limited@example.com')`, recipient); err != nil {
		t.Fatal(err)
	}
	var rootID, replyID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target)
		values ('{"kind":"user","id":"limited@example.com"}', 'Own direct thread', $1) returning id::text
	`, "session:"+recipient).Scan(&rootID); err != nil {
		t.Fatal(err)
	}
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target, in_reply_to, replies_to_quote)
		values ('{"kind":"user","id":"limited@example.com"}', 'Reply in own direct thread', $1, $2, 'Own direct thread')
		returning id::text
	`, "session:"+recipient, rootID).Scan(&replyID); err != nil {
		t.Fatal(err)
	}
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		Type: "message.created", Actor: model.Actor{Kind: "user", ID: "limited@example.com"},
		Payload: model.MessageEventPayload{
			Message:   model.Message{ID: replyID, Body: "Reply in own direct thread", Target: new("session:" + recipient), InReplyTo: &rootID},
			ReplyBody: "Own direct thread",
		},
	})
	payload, err := json.Marshal(struct {
		Event model.Event `json:"event"`
	}{Event: event})
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(payload)
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "Reply in own direct thread", Payload: &encoded, InReplyTo: rootID},
		contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+replyID)
	item.SourceEventID = bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: replyID})
	stored := keepCopy(t, rig, role, item)
	item = envelopeOf(t, stored)
	rig.claim(t, role, recipient, recipientRegistration("other@example.com", "nonparty-registration"))
	deps := rig.deps()
	deps.RecipientCredential = rigRecipientCredential(rig)
	handed := newKeptHandovers()
	handOver := func() {
		t.Helper()
		if err := handOverKeptCopy(ctx, deps, rig.client.WindowUntil(nil), role, item, stored.Time, handed); err != nil {
			t.Fatalf("hand over the no-project reply: %v", err)
		}
	}
	handOver()
	durable.take(t, 0)
	if handed.handedTo(role, recipient) != 0 || len(keptCopies(t, rig.client, role)) != 1 {
		t.Fatal("a nonparty receiving credential consumed the no-project reply")
	}
	if err := rig.sessions.Put(recipient, recipientRegistration("limited@example.com", "party-registration")); err != nil {
		t.Fatal(err)
	}
	handOver()
	copies := durable.take(t, 1)
	var frame struct {
		Event struct {
			ID      int64                     `json:"id"`
			Type    string                    `json:"type"`
			Payload model.MessageEventPayload `json:"payload"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(copies[0].Payload), &frame); err != nil {
		t.Fatal(err)
	}
	if copies[0].Payload != encoded || copies[0].SourceEventID != item.SourceEventID || copies[0].InReplyTo != rootID ||
		frame.Event.ID != event.ID || frame.Event.Type != "message.created" || frame.Event.Payload.ID != replyID ||
		frame.Event.Payload.IssueKey != nil || frame.Event.Payload.Body != "Reply in own direct thread" ||
		frame.Event.Payload.Target == nil || *frame.Event.Payload.Target != "session:"+recipient ||
		frame.Event.Payload.ReplyBody != "Own direct thread" || handed.handedTo(role, recipient) != stored.Sequence {
		t.Fatalf("limited party received %+v, want the unchanged durable no-project reply and its own thread preview", copies[0])
	}
	handOver()
	durable.take(t, 0)
}

func TestSessionTransportQuotingReplyDeliveryHidesPrivateSource(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const outsider, member = "ses_pub", "ses_both"
	outsideDurable := newRecipientConsumer(t, rig, outsider)
	memberDurable := newRecipientConsumer(t, rig, member)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private')`,
		`insert into people (email, member_kind) values ('limited@example.com', 'full'), ('member@example.com', 'full')`,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'member@example.com', '{"kind":"user","id":"alice"}')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank) values ('PUB-1', 'PUB', 1, 'Public issue', 'session:ses_pub', '{"kind":"user","id":"alice"}', 'U'), ('PRIV-1', 'PRIV', 1, 'Private issue', null, '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	privateRoot := seedMessage(t, rig.database, "PRIV-1", model.Actor{Kind: "session", ID: member}, "Secret quoted source", nil)
	var replyID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, in_reply_to, replies_to_quote)
		values ('PUB-1', '{"kind":"user","id":"alice"}', 'Public reply quoting secret', $1, 'Secret quoted source')
		returning id::text
	`, privateRoot).Scan(&replyID); err != nil {
		t.Fatal(err)
	}
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("PUB-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{
			Message:   model.Message{ID: replyID, IssueKey: new("PUB-1"), Body: "Public reply quoting secret", InReplyTo: &privateRoot},
			ReplyBody: "Secret quoted source",
		},
	})
	for _, receiving := range []struct {
		session string
		entry   session.SessionEntry
	}{
		{outsider, recipientRegistration("limited@example.com", "public-registration", "PUB")},
		{member, recipientRegistration("member@example.com", "both-projects-registration", "PUB", "PRIV")},
	} {
		if err := rig.sessions.Put(receiving.session, receiving.entry); err != nil {
			t.Fatal(err)
		}
	}
	deps := rig.deps()
	deps.RecipientCredential = rigRecipientCredential(rig)
	box := holding(t, deps)
	box.scan(ctx, unfenced{})
	outsideDurable.take(t, 0)
	copies := memberDurable.take(t, 1)
	raw := requireRecipientEvent(t, copies[0], event, "body", "Public reply quoting secret")
	var payload model.MessageEventPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if copies[0].InReplyTo != privateRoot || payload.ID != replyID || payload.ReplyBody != "Secret quoted source" ||
		payload.InReplyTo == nil || *payload.InReplyTo != privateRoot {
		t.Fatalf("eligible member received %+v, want the quoted private source unchanged in the durable reply", copies[0])
	}
}

func TestRecipientAuthorizationKeepsCommentIdentityWithoutPayload(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into projects(key, name, default_assignee, visibility) values ('EXPIRY', 'Expiry', 'alice', 'private');
		insert into issues(key, project_key, number, title, created_by, rank)
			values ('EXPIRY-1', 'EXPIRY', 1, 'Stored comment', '{"kind":"user","id":"alice"}', 'U');
		insert into people(email, member_kind) values ('recipient@example.com', 'full'), ('stranger@example.com', 'full');
		insert into project_access(project_key, principal_kind, principal, added_by)
			values ('EXPIRY', 'person', 'recipient@example.com', '{"kind":"user","id":"alice"}');
		insert into agent_sessions(id, person, project_key, placed_by_broker, target_project_keys)
			values ('expiry-comment-reader', 'recipient@example.com', 'EXPIRY', true, array['EXPIRY'])
	`); err != nil {
		t.Fatal(err)
	}
	comment := seedComment(t, rig.database, "EXPIRY-1", model.Actor{Kind: "system", ID: "dispatch"}, "Stored comment", nil)
	item := contracts.Envelope{Source: "dispatch", EventID: "targeted-comment", Topic: contracts.LegacyAgentSubject("expiry-comment-reader"),
		SourceEventID: bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment})}
	deps := rig.deps()
	recipient := access.RecipientActor("expiry-comment-reader", "recipient@example.com", []string{"EXPIRY"}, true, "")
	stranger := access.RecipientActor("expiry-comment-reader", "stranger@example.com", []string{"EXPIRY"}, true, "")
	for _, row := range []struct {
		name  string
		actor model.Actor
		want  bool
	}{
		{"readable stored comment", recipient, true},
		{"a project listed without a current grant", stranger, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			allowed, err := deps.RecipientMayReadEnvelope(ctx, rig.database.Pool, row.actor, item)
			if err != nil || allowed != row.want {
				t.Fatalf("payload-free stored comment: allowed=%t (%v), want %t", allowed, err, row.want)
			}
		})
	}
	if _, err := rig.database.Pool.Exec(ctx, `delete from project_access where project_key = 'EXPIRY' and principal = 'recipient@example.com'`); err != nil {
		t.Fatal(err)
	}
	if allowed, err := deps.RecipientMayReadEnvelope(ctx, rig.database.Pool, recipient, item); err != nil || allowed {
		t.Fatalf("comment after grant revocation: allowed=%t (%v), want false", allowed, err)
	}
}
