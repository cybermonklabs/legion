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
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
	if err := rig.database.Pool.QueryRow(t.Context(), `select published_destinations from event_delivery where id = $1 and published_at is not null`, event.ID).Scan(&recorded); err != nil {
		t.Fatalf("read what event %d records as reached: %v", event.ID, err)
	}
	return recorded
}

// TestEachCopyForASessionGoesWhereTheSwitchPlacesIt sends one event down each of the outbox's paths
// to a session: the batch's own copy, a role's forward, and the forward of a copy whose keep ended.
// The switch moves the copy and what the event records, and moves neither its message id nor, for a
// role, its topic, nor the addressee that the event's row names, whether the event's write recorded
// that row or the outbox did.
func TestEachCopyForASessionGoesWhereTheSwitchPlacesIt(t *testing.T) {
	t.Parallel()
	for _, path := range roomPaths() {
		if !path.toSession {
			continue
		}
		for _, set := range []struct {
			form     subjectnames.SessionCopyForm
			recorded bool
		}{{false, false}, {true, false}, {false, true}, {true, true}} {
			form := set.form
			t.Run(fmt.Sprintf("%s, the form %t, recorded at commit %t", path.name, form, set.recorded), func(t *testing.T) {
				t.Parallel()
				rig := newRoomRig(t, path, form)
				if set.recorded {
					rig.broker.RecordRecipients()
				}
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
				want := storetest.RecipientRow{Kind: model.RecipientKindSession, Addressee: s.holder, AtCommit: set.recorded}
				if !path.session {
					want.Kind, want.Addressee = model.RecipientKindRole, s.role
				}
				rows := storetest.ReadRecipientRows(t, rig.database, []int64{s.event.ID})[s.event.ID]
				if len(rows) != 1 || rows[0].Kind != want.Kind || rows[0].Addressee != want.Addressee || rows[0].AtCommit != want.AtCommit {
					t.Errorf("the event's recipient rows are %+v, want one that names %s %s, written at the commit %t", rows, want.Kind, want.Addressee, want.AtCommit)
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
		for _, set := range []struct {
			before   subjectnames.SessionCopyForm
			recorded bool
		}{{false, false}, {true, false}, {false, true}, {true, true}} {
			before := set.before
			t.Run(fmt.Sprintf("%s, the form %t before, recorded at commit %t", path.name, before, set.recorded), func(t *testing.T) {
				t.Parallel()
				rig := newRoomRig(t, path, !before)
				if set.recorded {
					rig.broker.RecordRecipients()
				}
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
	event, replyID := oweReply(t, rig, "asker", "router", "claimant")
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

func oweReply(t *testing.T, rig *roleRig, asker, route, claimant string) (model.Event, string) {
	t.Helper()
	seedIssue(t, rig.database, "T-1", new("session:"+route))
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: claimant})
	alice := model.Actor{Kind: "user", ID: "alice"}
	author, err := json.Marshal(alice)
	if err != nil {
		t.Fatalf("encode the reply's author: %v", err)
	}
	askID := seedAsk(t, rig.database, "T-1", model.Actor{Kind: "session", ID: asker}, "Which database backs the queue?")
	var replyID string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body, ask_id) values ('T-1', $1, 'Postgres.', $2) returning id::text
	`, author, askID).Scan(&replyID); err != nil {
		t.Fatalf("create the reply: %v", err)
	}
	return appendEvent(t, rig.database, rig.broker, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{
		Comment: model.Comment{ID: replyID, AskID: &askID, Body: "Postgres."},
	}}), replyID
}

func answersOf(t *testing.T, rig *roleRig, session string) []string {
	t.Helper()
	items, err := sessionanswers.List(t.Context(), rig.database.Pool, *model.ServerViewer, session, databaseNow(t, rig.database).Add(-72*time.Hour), false)
	if err != nil {
		t.Fatalf("read the answers of a session of %d bytes: %v", len(session), err)
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

// TestEachRecordedRecipientGetsOneCopyOnDispatchsFormAndListsTheItemOnce has both switches on: the
// write records the sessions, and the outbox sends each its copy on Dispatch's form.
func TestEachRecordedRecipientGetsOneCopyOnDispatchsFormAndListsTheItemOnce(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	rig.broker.RecordRecipients()
	event, replyID := oweReply(t, rig, "asker", "router", "claimant")
	sessions := []string{"router", "claimant", "asker"}
	addressees := func() []string {
		var named []string
		for _, row := range storetest.ReadRecipientRows(t, rig.database, []int64{event.ID})[event.ID] {
			if row.Kind != model.RecipientKindSession || !row.AtCommit {
				t.Errorf("the event has the row %+v, want only sessions that its write recorded", row)
			}
			named = append(named, row.Addressee)
		}
		return named
	}
	if got := addressees(); !slices.Equal(got, sessions) {
		t.Fatalf("the write recorded %q, want %q", got, sessions)
	}
	deps := rig.deps()
	deps.SessionCopyForm = true
	outbox := holding(t, deps)
	outbox.scan(context.Background(), unfenced{})
	outbox.scan(context.Background(), unfenced{})

	recorded := recordedOn(t, rig, event)
	for _, session := range sessions {
		agent, form := contracts.LegacyAgentSubject(session), dispatchForm(t, "TT", session)
		copies := copiesPerSubject(t, rig, session)
		if on := storedCopies(t, rig.client, form); on != 1 || copies[agent] != 0 || copies["notifications.dispatch.agent.*."+session] != 1 {
			t.Errorf("the stream holds %d copies on %s and %v in all, want one there alone", on, form, copies)
			continue
		}
		copied := newestStored(t, rig, form)
		if want := envoybustest.ForwardMsgID(copied.envelope.DedupeKey, agent); copied.msgID != want {
			t.Errorf("%s's copy has the message id %q, want %q, the one of its agent subject", session, copied.msgID, want)
		}
		if !slices.Contains(recorded, form) || slices.Contains(recorded, agent) {
			t.Errorf("the event records %q, want %s and not %s", recorded, form, agent)
		}
		if got := answersOf(t, rig, session); !slices.Equal(got, []string{replyID}) {
			t.Errorf("%s's answers list %q, want the person's reply %s once", session, got, replyID)
		}
	}
	if got := addressees(); !slices.Equal(got, sessions) {
		t.Errorf("the event's rows name %q after the send, want %q as its write recorded them", got, sessions)
	}
}

// TestARecordedSessionThatDispatchsFormCannotName has both switches on and an asker whose id the
// form cannot hold. An id of another shape keeps its agent subject, its row and its place in the
// answers. An id past Envoy's bound has no row, so it gets no copy under either name.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestARecordedSessionThatDispatchsFormCannotName(t *testing.T) {
	bound := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	const noForm, noRow = "a copy stays on the session's agent subject", "a session id is past Envoy's bound"
	for _, tc := range []struct {
		name, asker         string
		onForm, onAgent     uint64
		row                 bool
		formWarns, rowWarns int
	}{
		{name: "the longest id that the form holds", asker: bound, onForm: 1, row: true},
		{name: "an id one byte longer", asker: bound + "s", rowWarns: 1},
		{name: "a short id of another shape", asker: "ses~x", onAgent: 1, row: true, formWarns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			rig.broker.RecordRecipients()
			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			event, replyID := oweReply(t, rig, tc.asker, "router", "claimant")
			deps := rig.deps()
			deps.SessionCopyForm = true
			holding(t, deps).scan(context.Background(), unfenced{})

			recordedOn(t, rig, event)
			copies := copiesPerSubject(t, rig, tc.asker)
			if onForm, onAgent := copies["notifications.dispatch.agent.*."+tc.asker], copies[contracts.LegacyAgentSubject(tc.asker)]; onForm != tc.onForm || onAgent != tc.onAgent {
				t.Errorf("the stream holds %d copies on Dispatch's form and %d on the agent subject, want %d and %d", onForm, onAgent, tc.onForm, tc.onAgent)
			}
			named := slices.ContainsFunc(storetest.ReadRecipientRows(t, rig.database, []int64{event.ID})[event.ID], func(row storetest.RecipientRow) bool {
				return row.Kind == model.RecipientKindSession && row.Addressee == tc.asker
			})
			listed := slices.Equal(answersOf(t, rig, tc.asker), []string{replyID})
			if named != tc.row || listed != tc.row {
				t.Errorf("the asker has a row %t and its answers list the reply %t, want both %t", named, listed, tc.row)
			}
			if copies := storedCopies(t, rig.client, dispatchForm(t, "TT", "router")); copies != 1 {
				t.Errorf("the stream holds %d copies for the issue's route, want one", copies)
			}
			warned := map[string]int{}
			for _, record := range logged.Records() {
				for _, line := range []string{noForm, noRow} {
					if record.Level == slog.LevelWarn && strings.Contains(record.Message, line) {
						warned[line]++
					}
				}
			}
			if warned[noForm] != tc.formWarns || warned[noRow] != tc.rowWarns {
				t.Errorf("%d warnings say that the copy keeps its agent subject and %d that the id has no row, want %d and %d",
					warned[noForm], warned[noRow], tc.formWarns, tc.rowWarns)
			}
		})
	}
}
