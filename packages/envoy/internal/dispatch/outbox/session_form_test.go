package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sessionanswers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

func copiesPerSubject(t *testing.T, rig *roleRig, session string) map[string]uint64 {
	t.Helper()
	copies := map[string]uint64{}
	for _, subject := range []string{"notifications.agent." + session, "notifications.dispatch.agent.*." + session} {
		copies[subject] = storedCopies(t, rig.client, subject)
	}
	return copies
}

func recordedOn(t *testing.T, rig *roleRig, event model.Event) []string {
	t.Helper()
	var recorded []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select published_destinations from events where id = $1 and published_at is not null`, event.ID).Scan(&recorded); err != nil {
		t.Fatalf("read what event %d records as reached: %v", event.ID, err)
	}
	return recorded
}

// TestEachCopyForASessionGoesWhereTheSwitchPlacesIt sends one event down each of the outbox's paths
// to a session: the batch's own copy, a role's forward, and the forward of a copy whose keep ended.
// The switch moves the copy and what the event records, and moves neither its message id nor, for a
// role, its topic.
func TestEachCopyForASessionGoesWhereTheSwitchPlacesIt(t *testing.T) {
	t.Parallel()
	for _, path := range roomPaths() {
		if !path.toSession {
			continue
		}
		for _, form := range []subjectnames.SessionCopyForm{false, true} {
			t.Run(fmt.Sprintf("%s, the form %t", path.name, form), func(t *testing.T) {
				t.Parallel()
				rig := newRoomRig(t, path, form)
				s := rig.owe(t, 1, 100)
				path.send(t, s)

				agent := "notifications.agent." + s.holder
				subject, topic := agent, agent
				if form {
					subject, topic = "notifications.dispatch.agent.TT."+s.holder, "notifications.agent.TT."+s.holder
				}
				recorded := subject
				if !path.session {
					topic = subjectnamestest.RoleTopic(s.role)
					recorded = topic
				}
				copied := newestStored(t, rig.roleRig, subject)
				if copied.envelope.Topic != topic {
					t.Errorf("the copy's topic is %q, want %q", copied.envelope.Topic, topic)
				}
				if want := envoybustest.ForwardMsgID(copied.envelope.DedupeKey, agent); copied.msgID != want {
					t.Errorf("the copy's message id is %q, want %q, the one of its agent subject", copied.msgID, want)
				}
				if on, other := storedCopies(t, rig.client, subject), copiesPerSubject(t, rig.roleRig, s.holder); on != 1 || other[agent]+other["notifications.dispatch.agent.*."+s.holder] != 1 {
					t.Errorf("the stream holds %d copies on %s and %v in all, want one there alone", on, subject, other)
				}
				if got := recordedOn(t, rig.roleRig, s.event); !slices.Contains(got, recorded) {
					t.Errorf("the event records %q, want %q among them", got, recorded)
				}
			})
		}
	}
}

// TestACopyStoredBeforeTheSwitchTurnedIsNotStoredAgain has the stream hold an event's copy that the
// event does not record, as a process that ended between the two leaves it, and turns the switch
// before the event is sent again.
func TestACopyStoredBeforeTheSwitchTurnedIsNotStoredAgain(t *testing.T) {
	t.Parallel()
	for _, path := range roomPaths()[:2] {
		for _, before := range []subjectnames.SessionCopyForm{false, true} {
			t.Run(fmt.Sprintf("%s, the form %t before", path.name, before), func(t *testing.T) {
				t.Parallel()
				rig := newRoomRig(t, path, !before)
				s := rig.owe(t, 1, 100)
				item, err := envelope(s.event, "", nil)
				if err != nil {
					t.Fatalf("build the event's envelope: %v", err)
				}
				deps := rig.deps()
				deps.SessionCopyForm = before
				sender := rig.client.WindowUntil(nil)
				if path.session {
					placed, err := before.Place("TT", s.holder)
					if err != nil {
						t.Fatalf("place the first copy: %v", err)
					}
					item.Topic = placed.Topic
					err = <-publishCopy(sender, placed.Subject, item)
					if err != nil {
						t.Fatalf("store the first copy: %v", err)
					}
				} else {
					item.Topic = subjectnamestest.RoleTopic(s.role)
					first := &roleForward{project: "TT", holder: s.holder, resolvedAt: deps.now()}
					if err := <-first.forward(deps, sender, item); err != nil {
						t.Fatalf("store the first forward: %v", err)
					}
				}
				stored := copiesPerSubject(t, rig.roleRig, s.holder)

				path.send(t, s)

				if got := copiesPerSubject(t, rig.roleRig, s.holder); fmt.Sprint(got) != fmt.Sprint(stored) {
					t.Errorf("the stream holds %v after the event was sent again, want %v as before", got, stored)
				}
				recordedOn(t, rig.roleRig, s.event)
			})
		}
	}
}

func TestACopyIsNamedByItsDocumentsProject(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	document := seedDocument(t, rig.database, nil, "plan", alice)
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`); err != nil {
		t.Fatalf("create the document's project: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update artifacts set project_key = 'CORE' where id = $1`, document); err != nil {
		t.Fatalf("move the document to its project: %v", err)
	}
	request := unsubscribeEvent(model.SubscriptionRemoveRequested, alice)
	request.ArtifactID = new(document)
	event := appendEvent(t, rig.database, rig.broker, request)
	deps := rig.deps()
	deps.SessionCopyForm = true
	holding(t, deps).scan(context.Background(), unfenced{})

	const subject = "notifications.dispatch.agent.CORE.planner"
	if copies := storedCopies(t, rig.client, subject); copies != 1 {
		t.Errorf("the stream holds %d copies on %s, want one", copies, subject)
	}
	if got := recordedOn(t, rig, event); !slices.Contains(got, subject) {
		t.Errorf("the event records %q, want %q among them", got, subject)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestACopyForASessionThatTheFormCannotNameStaysOnItsAgentSubjectWithOneWarning(t *testing.T) {
	alice := model.Actor{Kind: "user", ID: "alice"}
	oweRequest := func(t *testing.T, rig *roleRig, session, topic string) model.Event {
		t.Helper()
		seedIssue(t, rig.database, "T-1", nil)
		return appendEvent(t, rig.database, rig.broker, model.SubscriptionRemoveRequested.New(model.Event{IssueKey: new("T-1")}, alice,
			model.SubscriptionRemovedEventPayload{SessionID: session, By: alice, Topics: []string{topic}}))
	}
	for _, tc := range []struct {
		name, session string
		owe           func(t *testing.T, rig *roleRig, session string) model.Event
	}{
		{"the event's own copy", "ses~x", func(t *testing.T, rig *roleRig, session string) model.Event {
			t.Helper()
			return oweRequest(t, rig, session, "notifications.dispatch.issue.T-1.>")
		}},
		{"a copy that is too large whole", "ses~x", func(t *testing.T, rig *roleRig, session string) model.Event {
			t.Helper()
			return oweRequest(t, rig, session, "notifications."+strings.Repeat("a", 1<<20))
		}},
		{"a role's forward", strings.Repeat("s", native.NativeSessionIDMaxBytes+1), func(t *testing.T, rig *roleRig, session string) model.Event {
			t.Helper()
			rig.claim(t, "reviewer", session, roleresolution.SessionEntry{SelfSubscribed: true})
			return rig.routedEvent(t, "T-1", "reviewer", alice)
		}},
		{"a role's forward that is too large whole", strings.Repeat("s", native.NativeSessionIDMaxBytes+1), func(t *testing.T, rig *roleRig, session string) model.Event {
			t.Helper()
			rig.claim(t, "reviewer", session, roleresolution.SessionEntry{SelfSubscribed: true})
			seedIssue(t, rig.database, "T-1", new("role:reviewer"))
			return appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: alice,
				Payload: model.MessageEventPayload{Message: model.Message{ID: "8f14e45f-ceea-467a-9c1e-000000000001", IssueKey: new("T-1"), Body: strings.Repeat("a", 1<<20)}},
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			event, agent := tc.owe(t, rig, tc.session), contracts.LegacyAgentSubject(tc.session)
			deps := rig.deps()
			deps.SessionCopyForm = true
			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)

			holding(t, deps).scan(context.Background(), unfenced{})

			if copies := storedCopies(t, rig.client, agent); copies != 1 {
				t.Errorf("the stream holds %d copies on %s, want one", copies, agent)
			}
			recordedOn(t, rig, event)
			warnings := 0
			for _, record := range logged.Records() {
				if record.Level != slog.LevelWarn {
					continue
				}
				named := map[string]string{}
				record.Attrs(func(attr slog.Attr) bool {
					named[attr.Key] = attr.Value.String()
					return true
				})
				if named["event_id"] == fmt.Sprintf("dispatch-%d", event.ID) && named["subject"] == agent && named["error"] != "" {
					warnings++
				}
			}
			if warnings != 1 {
				t.Errorf("the send wrote %d warnings that name the event and the subject, want one", warnings)
			}
		})
	}
}

// TestASessionsAnswersHoldACopyThatDispatchRecordedOnItsForm reads what the outbox itself recorded.
func TestASessionsAnswersHoldACopyThatDispatchRecordedOnItsForm(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	author, err := json.Marshal(alice)
	if err != nil {
		t.Fatalf("encode the reply's author: %v", err)
	}
	askID := seedAsk(t, rig.database, "T-1", model.Actor{Kind: "session", ID: "asker"}, "Which database backs the queue?")
	var replyID string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body, ask_id) values ('T-1', $1, 'Postgres.', $2) returning id::text
	`, author, askID).Scan(&replyID); err != nil {
		t.Fatalf("create the reply: %v", err)
	}
	event := appendEvent(t, rig.database, rig.broker, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{
		Comment: model.Comment{ID: replyID, AskID: &askID, Body: "Postgres."},
	}})
	deps := rig.deps()
	deps.SessionCopyForm = true
	holding(t, deps).scan(context.Background(), unfenced{})

	if got := recordedOn(t, rig, event); !slices.Contains(got, "notifications.dispatch.agent.TT.asker") {
		t.Fatalf("the reply's event records %q, want the asker's copy on Dispatch's form", got)
	}
	at := databaseNow(t, rig.database)
	for _, read := range []struct {
		name string
		ctx  context.Context
	}{
		{"at the present", t.Context()},
		{"at a cut", asof.WithCut(t.Context(), asof.CutAt(at))},
	} {
		items, err := sessionanswers.List(read.ctx, rig.database.Pool, *model.ServerViewer, "asker", at.Add(-72*time.Hour), false)
		if err != nil || len(items) != 1 || items[0].ID != replyID {
			t.Errorf("the asker's answers %s are %+v (%v), want the person's reply %s", read.name, items, err, replyID)
		}
	}
}
