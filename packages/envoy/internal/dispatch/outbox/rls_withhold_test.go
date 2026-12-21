package outbox

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/session"
)

const sightSession = "outbox-sight-session"

var sightAuthor = model.Actor{Kind: "user", ID: "alice"}

func sightExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("seed outbox sight: %v", err)
	}
}

func seedSightSession(t *testing.T, db *store.Store, sessionID, project string, listed []string, admitted bool) {
	t.Helper()
	const login = "outbox-sight@example.com"
	sightExec(t, db, `insert into people (email, member_kind) values ($1, 'full') on conflict do nothing`, login)
	sightExec(t, db, `insert into session_owners (session_id, login) values ($1, $2)`, sessionID, login)
	if project != "" || listed != nil {
		sightExec(t, db, `insert into agent_sessions (id, project_key, listed_projects, listed_at, listed_iat)
			values ($1, nullif($2, ''), coalesce($3::text[], '{}'), now(), now())`, sessionID, project, listed)
	}
	if admitted {
		sightExec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('TT', 'person', $1, '{"kind":"user","id":"alice"}')`, login)
	}
}

func outboxSightScan(t *testing.T, deps Deps) {
	t.Helper()
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan outbox: %v", err)
	}
}

func sightComment(t *testing.T, db *store.Store, broker *events.Broker) (string, model.Event) {
	t.Helper()
	id := seedComment(t, db, "T-1", sightAuthor, "Look here", nil)
	return id, appendEvent(t, db, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: sightAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: new("T-1"), Body: "Look here"}},
	})
}

func sightCopies(p *recordingPublisher, event model.Event, subject string) []contracts.Envelope {
	var copies []contracts.Envelope
	id := fmt.Sprint(event.ID)
	for _, item := range p.all() {
		if item.SourceEventID == id && item.Topic == subject {
			copies = append(copies, item)
		}
	}
	return copies
}

func TestOutboxAndRoutesWithholdFromHiddenSessions(t *testing.T) {
	for _, path := range []string{"route_session", "follower", "role_forward", "held_fallback", "held_role_fallback"} {
		t.Run(path, func(t *testing.T) {
			for _, arm := range []struct {
				name       string
				project    string
				list       []string
				personSees bool
				want       int
			}{
				{name: "visible", list: []string{"TT"}, personSees: true, want: 1},
				{name: "own_project_visible", project: "TT", personSees: true, want: 1},
				{name: "person_hidden", list: []string{"TT"}},
				{name: "credential_hidden", list: []string{}, personSees: true},
				{name: "missing_credential", personSees: true},
			} {
				t.Run(arm.name, func(t *testing.T) {
					ctx := t.Context()
					held := path == "held_fallback" || path == "held_role_fallback"
					db := storetest.Open(t)
					broker := events.NewBroker()
					publisher := &recordingPublisher{}
					deps := Deps{Store: db, Publisher: publisher, Broker: broker}
					sessionID := sightSession
					var route *string
					if path == "route_session" {
						route = new("session:" + sessionID)
					} else if path == "role_forward" || path == "held_role_fallback" {
						sessionID = roleHolder
						deps = withHeldRoles(deps)
						if !held {
							route = new("role:reviewer")
						}
					}
					seedIssue(t, db, "T-1", route)
					sightExec(t, db, `update projects set visibility = 'private' where key = 'TT'`)
					seedSightSession(t, db, sessionID, arm.project, arm.list, arm.personSees)
					subject := contracts.LegacyAgentSubject(sessionID)
					fallbackSession := sessionID
					if path == "role_forward" || path == "held_role_fallback" {
						subject = contracts.RoleTopicPrefix + "reviewer"
						fallbackSession = "previous-role-holder"
					}
					var event model.Event
					if path == "follower" {
						id := seedAsk(t, db, "T-1", model.Actor{Kind: "session", ID: sessionID}, "Ship?")
						event = appendEvent(t, db, broker, model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: sightAuthor,
							Payload: model.Ask{ID: id, IssueKey: new("T-1"), Question: "Ship?", State: "answered"}})
					} else {
						var id string
						id, event = sightComment(t, db, broker)
						if held {
							sightExec(t, db, `update events set published_at = now() where id = $1`, event.ID)
							sightExec(t, db, `insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)`, id, subject, event.ID, fallbackSession)
							holding(t, deps).publishFallbackCopies(ctx, unfenced{})
							row := readHeldCopy(t, db, id, subject)
							if !row.settled || row.published != (arm.want == 1) {
								t.Errorf("fallback settlement: settled=%t published=%t, want settled and published=%t", row.settled, row.published, arm.want == 1)
							}
						}
					}
					if !held {
						outboxSightScan(t, deps)
						var published bool
						if err := db.Pool.QueryRow(ctx, `select published_at is not null from events where id = $1`, event.ID).Scan(&published); err != nil || !published {
							t.Errorf("owner event settlement: published=%t, error=%v", published, err)
						}
						if got := len(sightCopies(publisher, event, "notifications.dispatch.issue.T-1."+event.Type)); got != 1 {
							t.Errorf("owner topic copies=%d, want 1", got)
						}
					}
					if got := len(sightCopies(publisher, event, subject)); got != arm.want {
						t.Errorf("session delivery count: %d, want %d on %s", got, arm.want, subject)
					}
				})
			}
		})
	}
}

func TestASharedSubjectCarriesAHiddenSessionsDeliveryAsAMissingOne(t *testing.T) {
	db := storetest.Open(t)
	seedIssue(t, db, "T-1", nil)
	sightExec(t, db, `insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'alice', 'private')`)
	sightExec(t, db, `insert into agent_sessions (id, project_key) values ('subject-hidden', 'PRIV'), ('subject-visible', 'TT')`)
	broker := events.NewBroker()
	publisher := &recordingPublisher{}
	for _, arm := range []struct{ session, wantState, wantDetail string }{
		{"subject-visible", `"state":"sent"`, `"session_id":"subject-visible"`},
		{"subject-hidden", `"state":"failed"`, `no live session subject-hidden`},
	} {
		t.Run(arm.session, func(t *testing.T) {
			id := seedComment(t, db, "T-1", sightAuthor, "Look here", nil)
			event := appendEvent(t, db, broker, model.Event{IssueKey: new("T-1"), Type: "comment.delivery", Actor: sightAuthor,
				Payload: model.CommentDeliveryEventPayload{CommentID: id, Target: "session:" + arm.session, SessionID: new(arm.session), Attempt: 1, Delivery: "btw", State: "sent"}})
			outboxSightScan(t, Deps{Store: db, Publisher: publisher, Broker: broker})
			for _, topic := range []string{"notifications.dispatch.issue.T-1.comment.delivery", "notifications.dispatch.issue.TT.T-1.comment.delivery"} {
				copies := sightCopies(publisher, event, topic)
				if len(copies) != 1 {
					t.Fatalf("shared topic %s got %d copies, want 1", topic, len(copies))
				}
				if payload := copies[0].Payload; !strings.Contains(payload, arm.wantState) || !strings.Contains(payload, arm.wantDetail) {
					t.Errorf("shared delivery shape: %s: want %s and %s", payload, arm.wantState, arm.wantDetail)
				}
			}
		})
	}
}

func TestSharedMessageReceiptUsesTheStoredDeliveryAttempt(t *testing.T) {
	db := storetest.Open(t)
	seedIssue(t, db, "T-1", nil)
	sightExec(t, db, `insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'alice', 'private')`)
	const hidden, title = "message-hidden", "Hidden session title"
	sightExec(t, db, `insert into agent_sessions (id, project_key) values ($1, 'PRIV')`, hidden)
	broker := events.NewBroker()
	publisher := &recordingPublisher{}
	id := seedMessage(t, db, "T-1", sightAuthor, "Look here", nil)
	target := "session:" + hidden
	sightExec(t, db, `update messages set target = $2 where id = $1`, id, target)
	for _, arm := range []struct {
		attempt int
		mark    *string
		state   string
	}{
		{attempt: 1, state: "queued"},
		{attempt: 2, mark: model.ConnectedOnlyColumn(true), state: "failed"},
	} {
		t.Run(arm.state, func(t *testing.T) {
			sightExec(t, db, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, connected_only)
				values ($1, $2, 'btw', $3, 'sent', '{"kind":"user","id":"alice"}', $4)`, id, arm.attempt, hidden, arm.mark)
			event := appendEvent(t, db, broker, model.Event{IssueKey: new("T-1"), Type: "message.delivery", Actor: sightAuthor,
				Payload: model.MessageDeliveryEventPayload{MessageID: id, Attempt: arm.attempt, Target: target,
					SessionID: hidden, Title: title, Delivery: "btw", State: "sent"}})
			outboxSightScan(t, Deps{Store: db, Publisher: publisher, Broker: broker})
			copies := sightCopies(publisher, event, "notifications.dispatch.issue.T-1.message.delivery")
			if len(copies) != 1 {
				t.Fatalf("shared message receipt count: %d, want 1", len(copies))
			}
			if payload := copies[0].Payload; !strings.Contains(payload, `"state":"`+arm.state+`"`) || strings.Contains(payload, title) {
				t.Errorf("shared message receipt attempt %d: %s, want %s without the hidden title", arm.attempt, payload, arm.state)
			}
		})
	}
}

func TestBusCopiesNameOnlyIssuesTheirReaderSees(t *testing.T) {
	db := storetest.Open(t)
	seedIssue(t, db, "T-1", new("session:"+sightSession))
	sightExec(t, db, `insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'alice', 'private')`)
	sightExec(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'PRIV', 1, 'Private parent', '{"kind":"user","id":"alice"}', 'V')`)
	// The issue's text key deliberately does not identify its project.
	sightExec(t, db, `insert into agent_sessions (id, project_key, listed_projects) values ($1, 'TT', '{PRIV}')`, sightSession)
	broker := events.NewBroker()
	event := appendEvent(t, db, broker, model.Event{IssueKey: new("T-1"), Type: "issue.updated", Actor: sightAuthor,
		Payload: map[string]any{"key": "T-1", "parent": "T-2", "blocked_by": []string{"T-1", "T-2"}}})
	publisher := &recordingPublisher{}
	outboxSightScan(t, Deps{Store: db, Publisher: publisher, Broker: broker})
	topic := sightCopies(publisher, event, "notifications.dispatch.issue.T-1.issue.updated")
	if len(topic) != 1 {
		t.Fatalf("shared reference copy count: %d, want 1", len(topic))
	}
	if got := topic[0].Payload; strings.Contains(got, `"T-2"`) || !strings.Contains(got, `"blocked_by":["T-1"]`) {
		t.Errorf("shared issue reference scope: %s", got)
	}
	own := sightCopies(publisher, event, contracts.LegacyAgentSubject(sightSession))
	if len(own) != 1 {
		t.Fatalf("visible issue reference copy count: %d, want 1", len(own))
	}
	if got := own[0].Payload; !strings.Contains(got, `"parent":"T-2"`) || strings.Contains(got, `"withheld"`) {
		t.Errorf("visible issue reference control: %s", got)
	}
}

func TestPublicRoleWithholdsFromALimitedHolderWithoutAccess(t *testing.T) {
	for _, admitted := range []bool{true, false} {
		t.Run(fmt.Sprintf("admitted_%t", admitted), func(t *testing.T) {
			db := storetest.Open(t)
			seedIssue(t, db, "T-1", new("role:reviewer"))
			seedSightSession(t, db, roleHolder, "", []string{}, admitted)
			sightExec(t, db, `update people set member_kind = 'restricted' where email = 'outbox-sight@example.com'`)
			broker := events.NewBroker()
			_, event := sightComment(t, db, broker)
			publisher := &recordingPublisher{}
			outboxSightScan(t, withHeldRoles(Deps{Store: db, Publisher: publisher, Broker: broker}))
			want := 0
			if admitted {
				want = 1
			}
			if got := len(sightCopies(publisher, event, contracts.RoleTopicPrefix+"reviewer")); got != want {
				t.Errorf("public limited holder delivery count: %d, want %d", got, want)
			}
		})
	}
}

func sightStoredCount(t *testing.T, client *bus.Client, subject string) int {
	t.Helper()
	count, sequence := 0, uint64(1)
	for {
		item, err := client.NextStoredMessage(t.Context(), subject, sequence)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return count
		}
		if err != nil {
			t.Fatalf("read stored copies on %s: %v", subject, err)
		}
		count++
		sequence = item.Sequence + 1
	}
}

func TestPrivateRoleWaitsForAHolderWhoseSightCanBeJudged(t *testing.T) {
	const role = "test-sight-role"
	for _, arm := range []struct {
		name    string
		visible bool
	}{
		{name: "visible_holder", visible: true},
		{name: "other_project_holder"},
	} {
		t.Run(arm.name, func(t *testing.T) {
			rig := newRoleRig(t)
			event := rig.routedEvent(t, "T-1", role, sightAuthor)
			sightExec(t, rig.database, `update projects set visibility = 'private' where key = 'TT'`)
			sightExec(t, rig.database, `insert into projects (key, name, default_assignee) values ('OTHER', 'Other', 'alice')`)
			project := "OTHER"
			if arm.visible {
				project = "TT"
			}
			seedSightSession(t, rig.database, sightSession, project, nil, true)

			outboxSightScan(t, rig.deps())
			if count := len(keptLane(t, rig.client, role)); count != 0 {
				t.Errorf("unjudged shared keep count: %d, want 0", count)
			}
			attempts, failure, _ := eventState(t, rig.database, event.ID)
			if attempts != 1 || failure == nil {
				t.Errorf("unclaimed private route settled before a holder could be judged")
			}

			recv := rig.receiver(t, sightSession)
			rig.claim(t, role, sightSession, session.SessionEntry{SelfSubscribed: true})
			dueNow(t, rig.database, event.ID)
			outboxSightScan(t, rig.deps())
			if arm.visible {
				if got := handedNow(t, recv, "the visible holder's retry"); got.SourceEventID != fmt.Sprint(event.ID) {
					t.Errorf("visible holder got event %s, want %d", got.SourceEventID, event.ID)
				}
			} else if got := sightStoredCount(t, rig.client, contracts.LegacyAgentSubject(sightSession)); got != 0 {
				t.Errorf("ineligible new holder got %d copies, want 0", got)
			}
		})
	}
}

func TestLegacyKeptCopyExpiryUsesCurrentHolderSight(t *testing.T) {
	const role = "test-sight-expiry"
	for _, visible := range []bool{true, false} {
		t.Run(fmt.Sprintf("visible_%t", visible), func(t *testing.T) {
			rig := newRoleRig(t)
			event := rig.routedEvent(t, "T-1", role, sightAuthor)
			outbox := holding(t, rig.deps())
			outbox.scan(t.Context(), unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("legacy public keep count: %d, want 1", len(lane))
			}
			sightExec(t, rig.database, `update projects set visibility = 'private' where key = 'TT'`)
			seedSightSession(t, rig.database, sightSession, "", []string{"TT"}, visible)
			rig.claim(t, role, sightSession, session.SessionEntry{SelfSubscribed: true})
			expire(t, rig.client, role, lane[0])
			outbox.passKeptExpiries(t.Context(), unfenced{})

			wantCount, wantOutcome := 0, "skipped"
			if visible {
				wantCount, wantOutcome = 1, "forwarded"
			}
			if got := sightStoredCount(t, rig.client, contracts.LegacyAgentSubject(sightSession)); got != wantCount {
				t.Errorf("expiry replay delivery count: %d, want %d", got, wantCount)
			}
			rows := expiryRows(t, rig.database, event.ID, role)
			if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != wantOutcome {
				t.Errorf("expiry replay outcome: %+v, want one settled %s", rows, wantOutcome)
			}
		})
	}
}

func TestLegacyKeepHandoverUsesCurrentHolderSight(t *testing.T) {
	const role = "test-sight-handover"
	for _, visible := range []bool{true, false} {
		t.Run(fmt.Sprintf("visible_%t", visible), func(t *testing.T) {
			rig := newRoleRig(t)
			rig.routedEvent(t, "T-1", role, sightAuthor)
			deps := rig.deps()
			outboxSightScan(t, deps)
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("legacy handover source count: %d, want 1", len(lane))
			}
			sightExec(t, rig.database, `update projects set visibility = 'private' where key = 'TT'`)
			seedSightSession(t, rig.database, sightSession, "", []string{"TT"}, visible)
			rig.claim(t, role, sightSession, session.SessionEntry{SelfSubscribed: true})
			item := envelopeOf(t, lane[0])
			if err := handOverKeptCopy(t.Context(), deps, rig.client.WindowUntil(nil), role, item, lane[0].Time, newKeptHandovers()); err != nil {
				t.Fatal(err)
			}
			want := 0
			if visible {
				want = 1
			}
			if got := sightStoredCount(t, rig.client, contracts.LegacyAgentSubject(sightSession)); got != want {
				t.Errorf("handover delivery count: %d, want %d", got, want)
			}
		})
	}
}

func TestWriteRecipientsWithholdHiddenSession(t *testing.T) {
	for _, visible := range []bool{true, false} {
		t.Run(fmt.Sprintf("visible_%t", visible), func(t *testing.T) {
			db := storetest.Open(t)
			seedIssue(t, db, "T-1", new("session:"+sightSession))
			sightExec(t, db, `update projects set visibility = 'private' where key = 'TT'`)
			seedSightSession(t, db, sightSession, "", []string{"TT"}, visible)
			_, event := sightComment(t, db, events.NewBroker())
			destinations, err := SelectWriteDestinations(t.Context(), Deps{Store: db}, []int64{event.ID})
			if err != nil || len(destinations) != 1 {
				t.Fatalf("write destination rows: %v, %v", destinations, err)
			}
			items := destinations[0].Items
			if visible {
				if len(items) != 1 || items[0].ID != sightSession {
					t.Errorf("write audience visible control: %v", items)
				}
			} else if len(items) != 0 {
				t.Errorf("hidden write audience: %v, want no recipients", items)
			}
		})
	}
}
