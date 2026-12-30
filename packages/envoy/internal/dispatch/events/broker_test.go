package events

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPublishDisconnectsOverflowedSubscriber(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	stream, cancel := broker.Subscribe()
	defer cancel()

	for sequence := 1; sequence <= 65; sequence++ {
		broker.Publish(model.Event{Seq: sequence})
	}
	if count := broker.SubscriberCount(); count != 0 {
		t.Fatalf("subscriber count after overflow = %d, want 0", count)
	}
	for sequence := 1; sequence <= 64; sequence++ {
		event, ok := <-stream
		if !ok || event.Seq != sequence {
			t.Fatalf("event %d = %#v (open=%t), want ordered buffered event", sequence, event, ok)
		}
	}
	if _, ok := <-stream; ok {
		t.Fatal("overflowed subscriber remained open")
	}
}

func TestAPublishedWriteIsCountedOnceAndFannedOutInOrder(t *testing.T) {
	t.Parallel()
	registry, broker := metrics.New(), NewBroker()
	broker.Count(registry)
	stream, cancel := broker.Subscribe()
	defer cancel()

	broker.Publish(model.Event{ID: 1, Type: "issue.created"}, model.Event{ID: 2, Type: "issue.updated"}, model.Event{ID: 3, Type: "issue.created"})

	for want := int64(1); want <= 3; want++ {
		if got := testwait.Receive(t, "the next event of the write", stream); got.ID != want {
			t.Fatalf("the subscriber got event %d, want %d", got.ID, want)
		}
	}
	text := string(registry.Text(CommittedMetric))
	for _, sample := range []string{`{type="issue.created"} 2`, `{type="issue.updated"} 1`} {
		if !strings.Contains(text, CommittedMetric+sample) {
			t.Errorf("the count of committed events lacks %s:\n%s", sample, text)
		}
	}
}

func TestAnchorRefreshEventsDoNotWakeAgents(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	for _, eventType := range []string{"comment.anchor_refreshed", "ask.anchor_refreshed"} {
		if broker.Notify(model.Event{Type: eventType, Actor: model.Actor{Kind: "user", ID: "alice"}}) {
			t.Fatalf("%s must not notify", eventType)
		}
	}
}

func scannedPayload(t *testing.T, kind, raw string) any {
	t.Helper()
	payload, err := model.DecodeEventPayload(kind, []byte(raw))
	if err != nil {
		t.Fatalf("decode %s: %v", kind, err)
	}
	return payload
}

func TestQuietSeparatesAnAgentsActivityFromBookkeeping(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	agent := model.Actor{Kind: "session", ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7"}
	person := model.Actor{Kind: "user", ID: "alice"}
	type quietCase struct {
		name  string
		event model.Event
		quiet bool
	}
	storedProject := func(raw string) any {
		payload, err := model.DecodeEventPayload("project.updated", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	cases := []quietCase{
		{name: "an agent's comment", event: model.Event{Type: "comment.created", Actor: agent}, quiet: false},
		{name: "an agent's document", event: model.Event{Type: "artifact.created", Actor: agent}, quiet: false},
		{name: "an agent's ask", event: model.Event{Type: "ask.opened", Actor: agent}, quiet: false},
		{name: "an agent's issue update", event: model.Event{Type: "issue.updated", Actor: agent}, quiet: false},
		{name: "a person's comment", event: model.Event{Type: "comment.created", Actor: person}, quiet: false},
		{name: "a delivery receipt", event: model.Event{Type: "comment.delivery", Actor: agent}, quiet: true},
		{name: "a message receipt", event: model.Event{Type: "message.delivery", Actor: person}, quiet: true},
		{name: "a message withdrawn by a stop", event: model.Event{Type: "message.withdrawn", Actor: person}, quiet: true},
		{name: "an anchor refresh", event: model.Event{Type: "comment.anchor_refreshed", Actor: person}, quiet: true},
		{name: "per-viewer bookkeeping", event: model.Event{Type: "user_state.updated", Actor: person}, quiet: true},
		{name: "a priority's write", event: model.Event{Type: "priority.updated", Actor: person, Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityChanged}}, quiet: true},
		{name: "a late index's publication", event: model.Event{Type: "references.published", Actor: person}, quiet: true},
		{name: "the daemon's change of an issue's role holders", event: model.Event{Type: "issue.role_holders_changed", Actor: model.Actor{Kind: "session", ID: "legion-daemon:ACME"}}, quiet: true},
		{
			name: "a targeted message its session already had",
			event: model.Event{Type: "message.created", Actor: person, Payload: model.MessageEventPayload{
				Message: model.Message{
					ID:     "d7657c0d-71b9-43d5-8783-a5d98f7812e0",
					Target: new("5a660655-04ad-4ce0-8a9b-93dd03c412b7"),
				},
			}},
			quiet: true,
		},
		{
			name: "that targeted message as the outbox scanned it",
			event: model.Event{Type: "message.created", Actor: person, Payload: scannedPayload(t, "message.created",
				`{"id":"d7657c0d-71b9-43d5-8783-a5d98f7812e0","target":"5a660655-04ad-4ce0-8a9b-93dd03c412b7"}`)},
			quiet: true,
		},
		{
			name: "a message the outbox scanned that names no session",
			event: model.Event{Type: "message.created", Actor: person, Payload: scannedPayload(t, "message.created",
				`{"id":"d7657c0d-71b9-43d5-8783-a5d98f7812e0","target":null}`)},
			quiet: false,
		},
		{
			name: "an ask edit that only moved the version it names",
			event: model.Event{Type: "ask.edited", Actor: person, Payload: model.AskEditEventPayload{
				Ask:   model.Ask{ID: "ask-1"},
				Quiet: true,
			}},
			quiet: true,
		},
		{
			name:  "that ask edit as the outbox scanned it",
			event: model.Event{Type: "ask.edited", Actor: person, Payload: scannedPayload(t, "ask.edited", `{"id":"ask-1","quiet":true}`)},
			quiet: true,
		},
		{
			name:  "an unnamed version",
			event: model.ArtifactVersion.New(model.Event{}, agent, model.ArtifactVersionEventPayload{}),
			quiet: true,
		},
		{
			name:  "a named version",
			event: model.ArtifactVersion.New(model.Event{}, agent, model.ArtifactVersionEventPayload{Version: model.Version{Named: true}}),
			quiet: false,
		},
		{
			name:  "that named version as the outbox scanned it",
			event: model.Event{Type: "artifact.version", Actor: agent, Payload: scannedPayload(t, "artifact.version", `{"version":{"named":true}}`)},
			quiet: false,
		},
		{
			name:  "a named version whose payload does not decode",
			event: model.Event{Type: "artifact.version", Actor: agent, Payload: model.UndecodedEventPayload(`{"version":{"named":true,"number":"2"}}`)},
			quiet: false,
		},
		{
			name: "an issue update of a board move between equal neighbours",
			event: model.IssueUpdated.New(model.Event{}, person, model.IssueEventPayload{
				Changed: []string{"rank"}, Cause: &model.IssueEventCause{Kind: model.IssueEventCauseRank},
			}),
			quiet: true,
		},
		{
			name: "that board move as the outbox scanned it",
			event: model.Event{Type: "issue.updated", Actor: person, Payload: scannedPayload(t, "issue.updated",
				`{"changed":["rank"],"cause":{"kind":"rank"}}`)},
			quiet: true,
		},
		{
			name: "an issue update that names only its resolved priority and does not decode",
			event: model.Event{Type: "issue.updated", Actor: person, Payload: model.UndecodedEventPayload(
				`{"changed":["resolved_priority"],"priority":"high"}`)},
			quiet: false,
		},
		{
			name:  "a check state of the backlog",
			event: model.Event{Type: model.CheckStateChangedEventType, Actor: model.CheckStatesActor, Payload: model.CheckStateChangedEventPayload{Issue: "T-1", Quiet: true}},
			quiet: true,
		},
		{
			name:  "that check state as the outbox scanned it",
			event: model.Event{Type: model.CheckStateChangedEventType, Actor: model.CheckStatesActor, Payload: scannedPayload(t, model.CheckStateChangedEventType, `{"issue":"T-1","quiet":true}`)},
			quiet: true,
		},
		{
			name:  "a change of a check's state to no result, with no quiet mark",
			event: model.Event{Type: model.CheckStateChangedEventType, Actor: model.CheckStatesActor, Payload: model.CheckStateChangedEventPayload{Issue: "T-1", Check: new("k1"), State: new("no"), Reason: "no_result"}},
			quiet: false,
		},
		{
			name:  "that change as the outbox scanned it",
			event: model.Event{Type: model.CheckStateChangedEventType, Actor: model.CheckStatesActor, Payload: scannedPayload(t, model.CheckStateChangedEventType, `{"issue":"T-1","check":"k1","state":"no","reason":"no_result"}`)},
			quiet: false,
		},
		{
			name:  "an agent's change of a node whose payload does not decode",
			event: model.Event{Type: model.NodeChangedEventType, Actor: agent, Payload: model.UndecodedEventPayload(`{"nodes":7,"by_person":false}`)},
			quiet: false,
		},
		{
			name: "the committed project rank order",
			event: model.Event{Type: "project.updated", Actor: person, Payload: model.ProjectUpdatedEventPayload{
				Changed:   []string{model.ProjectRankOrderField},
				RankOrder: &model.ProjectRankOrder{Revision: 17, Keys: []string{"T-2", "T-1"}},
			}},
			quiet: true,
		},
		{
			name: "the committed project rank order decoded from the outbox",
			event: model.Event{Type: "project.updated", Actor: person, Payload: storedProject(
				`{"key":"T","changed":["rank_order"],"rank_order":{"revision":17,"keys":["T-2","T-1"]}}`)},
			quiet: true,
		},
		{
			name: "a stored rank order with a member that does not decode",
			event: model.Event{Type: "project.updated", Actor: person, Payload: model.UndecodedEventPayload(
				`{"key":7,"changed":["rank_order"],"rank_order":{"revision":17,"keys":["T-2","T-1"]}}`)},
			quiet: true,
		},
		{
			name:  "a person's write of a project's setting",
			event: model.Event{Type: "project.updated", Actor: person, Payload: model.ProjectUpdatedEventPayload{Project: model.Project{Key: "T"}}},
			quiet: false,
		},
		{
			name:  "a person changes a project field alongside its order",
			event: model.Event{Type: "project.updated", Actor: person, Payload: storedProject(`{"key":"T","changed":["name","rank_order"]}`)},
			quiet: false,
		},
	}
	for _, resolved := range []struct {
		changed []string
		quiet   bool
	}{
		{[]string{"resolved_priority"}, true},
		{[]string{"priority_from"}, true},
		{[]string{"resolved_priority", "priority_from"}, true},
		{[]string{"priority", "resolved_priority"}, false},
		{[]string{}, false},
		{nil, false},
	} {
		what := "an issue update with no changed"
		if resolved.changed != nil {
			what = fmt.Sprintf("an issue update whose changed is %q", resolved.changed)
		}
		typed := model.IssueEventPayload{Issue: model.Issue{Key: "T-2", ResolvedPriority: new(0), PriorityFrom: new("T-1")}, Changed: resolved.changed}
		stored, err := json.Marshal(typed)
		if err != nil {
			t.Fatal(err)
		}
		cases = append(cases,
			quietCase{name: what, event: model.IssueUpdated.New(model.Event{}, person, typed), quiet: resolved.quiet},
			quietCase{name: what + ", as the outbox scanned it", event: model.Event{Type: "issue.updated", Actor: person,
				Payload: scannedPayload(t, "issue.updated", string(stored))}, quiet: resolved.quiet},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Quiet(tc.event); got != tc.quiet {
				t.Fatalf("Quiet(%s by %s) = %t, want %t", tc.event.Type, tc.event.Actor.Kind, got, tc.quiet)
			}
			wantNotify := !tc.quiet && tc.event.Actor.Kind == "user"
			if got := broker.Notify(tc.event); got != wantNotify {
				t.Fatalf("Notify(%s by %s) = %t, want %t", tc.event.Type, tc.event.Actor.Kind, got, wantNotify)
			}
		})
	}
}

func TestAQuietAskResolutionWakesNobody(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	person := model.Actor{Kind: "user", ID: "alice"}
	resolution := &model.AskResolution{Kind: model.AskResolutionDocumentDeleted, Reason: "Withdrawn by the delete of design.md.", Actor: person}
	resolved := model.Ask{ID: "ask-1", State: "resolved", Resolution: resolution}
	for _, tc := range []struct {
		name    string
		payload any
		quiet   bool
	}{
		{name: "a closed ask's rewrite", payload: model.AskEventPayload{Ask: resolved, Quiet: true, ThreadLogins: []string{}}, quiet: true},
		{name: "that rewrite as the outbox scanned it", payload: scannedPayload(t, "ask.resolved", `{"id":"ask-1","state":"resolved","quiet":true,"thread_logins":[]}`), quiet: true},
		{name: "a person's close of an open ask", payload: model.AskEventPayload{Ask: resolved}, quiet: false},
		{name: "that close as the outbox scanned it", payload: scannedPayload(t, "ask.resolved", `{"id":"ask-1","state":"resolved"}`), quiet: false},
		{name: "a rewrite that did not decode", payload: model.UndecodedEventPayload(`{"id":7,"state":"resolved","quiet":true}`), quiet: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := model.Event{Type: "ask.resolved", Actor: person, Payload: tc.payload}
			if got := Quiet(event); got != tc.quiet {
				t.Fatalf("Quiet = %t, want %t", got, tc.quiet)
			}
			if got := broker.Notify(event); got == tc.quiet {
				t.Fatalf("Notify = %t, want %t", got, !tc.quiet)
			}
		})
	}
}

func TestAppendSequencesArtifactOwnedEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PP', 'Project', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PP-1', 'PP', 1, 'Issue', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('PP', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create unlinked artifact: %v", err)
	}
	broker := NewBroker()
	first := appendEvent(t, database, broker, model.Event{
		ArtifactID: new(artifactID),
		Type:       "comment.created",
		Actor:      model.Actor{Kind: "user", ID: "alice"},
		Payload:    model.CommentEventPayload{},
	})
	second := appendEvent(t, database, broker, model.Event{
		ArtifactID: new(artifactID),
		Type:       "comment.resolved",
		Actor:      model.Actor{Kind: "user", ID: "alice"},
		Payload:    model.CommentEventPayload{},
	})
	issueEvent := appendEvent(t, database, broker, model.Event{
		IssueKey: new("PP-1"),
		Type:     "issue.updated",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload:  model.IssueEventPayload{},
	})

	if first.Seq != 1 || second.Seq != 2 {
		t.Fatalf("artifact event sequences = (%d, %d), want (1, 2)", first.Seq, second.Seq)
	}
	if first.Project != "PP" || second.Project != "PP" {
		t.Fatalf("artifact event projects = (%q, %q), want PP", first.Project, second.Project)
	}
	if issueEvent.Seq != 1 || issueEvent.Project != "PP" {
		t.Fatalf("issue event = seq %d project %q, want seq 1 project PP", issueEvent.Seq, issueEvent.Project)
	}
	var lastSeq int
	if err := database.Pool.QueryRow(ctx, `select last_seq from artifacts where id = $1`, artifactID).Scan(&lastSeq); err != nil {
		t.Fatalf("read artifact sequence: %v", err)
	}
	if lastSeq != 2 {
		t.Errorf("artifact last_seq = %d, want 2", lastSeq)
	}
	var issueKey, eventArtifactID *string
	if err := database.Pool.QueryRow(ctx, `
		select issue_key, artifact_id::text from events where id = $1
	`, second.ID).Scan(&issueKey, &eventArtifactID); err != nil {
		t.Fatalf("read persisted artifact event: %v", err)
	}
	if issueKey != nil || eventArtifactID == nil || *eventArtifactID != artifactID {
		t.Errorf("persisted artifact event owner = issue %v artifact %v, want nil issue and %q artifact", issueKey, eventArtifactID, artifactID)
	}
}

func TestAppendRejectsEventsWithoutAValidOwnerOrAgentTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PP', 'Project', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PP-1', 'PP', 1, 'Issue', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	var unlinkedID, linkedID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('PP', 'unlinked-md', 'unlinked.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&unlinkedID); err != nil {
		t.Fatalf("create unlinked artifact: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('PP-1', 'PP', 'linked-md', 'linked.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&linkedID); err != nil {
		t.Fatalf("create linked artifact: %v", err)
	}
	broker := NewBroker()
	for _, test := range []struct {
		name   string
		event  model.Event
		want   string
		queues bool
	}{
		{
			name:  "neither owner nor agent target",
			event: model.Event{Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.CommentEventPayload{}},
			want:  "ownerless event requires session target",
		},
		{
			name:  "priority type without the priority payload",
			event: model.Event{Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": "ship-the-daemon"}},
			want:  "ownerless event requires session target",
		},
		{
			name:  "priority payload under another type",
			event: model.Event{Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityChanged}},
			want:  "ownerless priority event requires type priority.updated and a priority id",
		},
		{
			name:  "priority payload naming no priority",
			event: model.Event{Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.PriorityEventPayload{Change: model.PriorityChanged}},
			want:  "ownerless priority event requires type priority.updated and a priority id",
		},
		{
			name:  "publication payload naming no document",
			event: model.Event{Type: "references.published", Payload: model.ReferencesPublishedEventPayload{Version: 1}},
			want:  "ownerless references event requires type references.published and an artifact id",
		},
		{
			name:  "publication payload under another type",
			event: model.Event{Type: "priority.updated", Payload: model.ReferencesPublishedEventPayload{ArtifactID: unlinkedID, Version: 1}},
			want:  "ownerless references event requires type references.published and an artifact id",
		},
		{
			name: "both owners",
			event: model.Event{
				IssueKey:   new("PP-1"),
				ArtifactID: new(unlinkedID),
				Type:       "comment.created",
				Actor:      model.Actor{Kind: "user", ID: "alice"},
				Payload:    model.CommentEventPayload{},
			},
			want: "at most one owner",
		},
		{
			name: "linked artifact",
			event: model.Event{
				ArtifactID: new(linkedID),
				Type:       "comment.created",
				Actor:      model.Actor{Kind: "user", ID: "alice"},
				Payload:    model.CommentEventPayload{},
			},
			want:   "lock unlinked artifact for event",
			queues: true,
		},
	} {
		t.Run(test.name+" queued primary acquisition", func(t *testing.T) {
			var batch store.WriteBatch
			err := broker.QueueLockOwners(&batch, "", test.event)
			if test.queues {
				if err != nil {
					t.Fatalf("queue a valid primary owner: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("queued owner error = %v, want %q", err, test.want)
			}
		})
		t.Run(test.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin event transaction: %v", err)
			}
			defer tx.Rollback(ctx)
			_, err = broker.Append(ctx, tx, test.event)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("append error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestAppendWritesAPriorityEventWithNoOwnerAndNoWake(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	log := &statementLog{}
	traced := storetest.TracedStore(t, database, log).Pool
	broker := NewBroker()
	alice := model.Actor{Kind: "user", ID: "alice"}
	planned := []model.Event{
		{Type: "priority.updated", Actor: alice, Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityCreated}},
		{Type: "priority.updated", Actor: alice, Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityChanged}},
		{Type: "priority.updated", Actor: alice, Payload: model.PriorityEventPayload{ID: "fix-the-rail", Change: model.PriorityDeleted}},
	}

	tx, err := traced.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	since := log.mark()
	appended := make([]model.Event, len(planned))
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for index, event := range planned {
			if err := broker.QueueAppend(b, event, func(written model.Event) { appended[index] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append priority events: %v", err)
	}
	if locks := log.count(since, "for no key update"); locks != 0 {
		t.Errorf("the append of priority events sent %d owner row locks, want none", locks)
	}
	if locks := log.count(since, "pg_advisory_xact_lock"); locks != 0 {
		t.Errorf("the append of priority events took %d owner locks, want none", locks)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	for index, event := range appended {
		if event.Seq != 0 || event.Notify || event.Project != "" {
			t.Errorf("priority event %d = seq %d notify %t project %q, want seq 0, no wake and no project",
				index, event.Seq, event.Notify, event.Project)
		}
		var issueKey, artifactID, projectKey *string
		var seq int
		var notify bool
		var payload model.PriorityEventPayload
		if err := database.Pool.QueryRow(ctx, `
			select issue_key, artifact_id::text, project_key, seq, notify, payload from events where id = $1
		`, event.ID).Scan(&issueKey, &artifactID, &projectKey, &seq, &notify, &payload); err != nil {
			t.Fatalf("read priority event %d's row: %v", index, err)
		}
		if issueKey != nil || artifactID != nil || projectKey != nil || seq != 0 || notify {
			t.Errorf("priority event %d's row = issue %v artifact %v project %v seq %d notify %t, want no owner, seq 0 and notify false",
				index, issueKey, artifactID, projectKey, seq, notify)
		}
		if payload != event.Payload {
			t.Errorf("priority event %d's row carries %+v, want %+v", index, payload, event.Payload)
		}
	}
}

func TestAppendWritesAReferencesPublishedEventWithNoOwner(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	log := &statementLog{}
	traced := storetest.TracedStore(t, database, log).Pool
	tx, err := traced.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	broker := NewBroker()
	payload := model.ReferencesPublishedEventPayload{
		ArtifactID: "00000000-0000-4000-8000-000000000001", Version: 3, VersionEventID: new(int64(42)),
	}
	since := log.mark()
	appended, err := broker.Append(t.Context(), tx, model.Event{
		Type: "references.published", Actor: model.Actor{Kind: "system", ID: "block-index"}, Payload: payload,
	})
	if err != nil {
		t.Fatalf("append publication: %v", err)
	}
	if appended.Seq != 0 || appended.Notify || appended.Project != "" ||
		appended.IssueKey != nil || appended.ArtifactID != nil || appended.ProjectKey != nil {
		t.Fatalf("publication has an owner or notifies: %+v", appended)
	}
	if log.count(since, "for no key update") != 0 || log.count(since, "pg_advisory_xact_lock") != 0 {
		t.Fatal("an ownerless publication took an owner lock")
	}
	if log.count(since, "pg_current_xact_id") == 0 {
		t.Fatal("publication drew an event id without taking its transaction id")
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var stored model.ReferencesPublishedEventPayload
	if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, appended.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.ArtifactID != payload.ArtifactID || stored.Version != payload.Version ||
		stored.VersionEventID == nil || *stored.VersionEventID != *payload.VersionEventID {
		t.Fatalf("stored publication = %+v, want %+v", stored, payload)
	}
}

func TestChildAndParentPatchesCompleteWithoutDeadlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seed := context.Background()
	if _, err := database.Pool.Exec(seed, `insert into projects (key, name, default_assignee) values ('PP', 'Project', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(seed, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values
			('PP-1', 'PP', 1, 'Parent', '{"kind":"user","id":"alice"}', 'U'),
			('PP-2', 'PP', 2, 'Child', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("seed parent and child: %v", err)
	}
	ctx := testwait.Context(t)
	broker := NewBroker()
	childEvent := model.Event{
		IssueKey: new("PP-2"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueEventPayload{},
	}
	childStatus := model.Event{
		IssueKey: new("PP-1"), Type: "child.status", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.ChildStatusEventPayload{},
	}
	parentEvent := model.Event{
		IssueKey: new("PP-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueEventPayload{},
	}
	childTx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin child patch: %v", err)
	}
	defer childTx.Rollback(context.Background())
	if err := broker.LockOwners(ctx, childTx, childEvent, childStatus); err != nil {
		t.Fatalf("lock child patch owners: %v", err)
	}

	parentStarted := make(chan struct{})
	parentDone := make(chan error, 1)
	go func() {
		parentTx, err := database.Pool.Begin(ctx)
		if err != nil {
			parentDone <- err
			return
		}
		defer parentTx.Rollback(context.Background())
		close(parentStarted)
		if err := broker.LockOwners(ctx, parentTx, parentEvent); err != nil {
			parentDone <- err
			return
		}
		if _, err := broker.Append(ctx, parentTx, parentEvent); err != nil {
			parentDone <- err
			return
		}
		parentDone <- parentTx.Commit(ctx)
	}()
	<-parentStarted

	if _, err := broker.Append(ctx, childTx, childEvent); err != nil {
		t.Fatalf("append child patch event: %v", err)
	}
	if _, err := broker.Append(ctx, childTx, childStatus); err != nil {
		t.Fatalf("append parent child.status event: %v", err)
	}
	if err := childTx.Commit(ctx); err != nil {
		t.Fatalf("commit child patch: %v", err)
	}
	select {
	case err := <-parentDone:
		if err != nil {
			t.Fatalf("complete parent patch: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("child and parent patches deadlocked")
	}
}

func appendEvent(t *testing.T, database *store.Store, broker *Broker, event model.Event) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin event transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	event, err = broker.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit event: %v", err)
	}
	return event
}

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m))
}

type statementLog struct {
	mu         sync.Mutex
	statements []string
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.statements = append(l.statements, data.SQL)
	return ctx
}

func (l *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *statementLog) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, queued := range data.Batch.QueuedQueries {
		l.statements = append(l.statements, queued.SQL)
	}
	return ctx
}

func (l *statementLog) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (l *statementLog) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (l *statementLog) count(since int, text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	count := 0
	for _, statement := range l.statements[since:] {
		if strings.Contains(statement, text) {
			count++
		}
	}
	return count
}

func (l *statementLog) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.statements)
}

func TestConcurrentAppendsKeepOwnerSequencesDense(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DD', 'Density', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DD-1', 'DD', 1, 'Issue', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed owners: %v", err)
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('DD', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create unlinked artifact: %v", err)
	}

	const writers = 12
	broker := NewBroker()
	for _, owner := range []struct {
		name     string
		event    func() model.Event
		match    string
		lastSeq  string
		ownerArg string
	}{
		{
			name: "project document",
			event: func() model.Event {
				return model.Event{ArtifactID: new(artifactID), Type: "comment.created",
					Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.CommentEventPayload{}}
			},
			match:    `artifact_id = $1::uuid`,
			lastSeq:  `select last_seq from artifacts where id = $1`,
			ownerArg: artifactID,
		},
		{
			name: "issue",
			event: func() model.Event {
				return model.Event{IssueKey: new("DD-1"), Type: "comment.created",
					Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.CommentEventPayload{}}
			},
			match:    `issue_key = $1`,
			lastSeq:  `select last_seq from issues where key = $1`,
			ownerArg: "DD-1",
		},
	} {
		t.Run(owner.name, func(t *testing.T) {
			appended := make(chan error, writers)
			for range writers {
				go func() {
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						appended <- err
						return
					}
					defer tx.Rollback(ctx)
					if _, err := broker.Append(ctx, tx, owner.event()); err != nil {
						appended <- err
						return
					}
					appended <- tx.Commit(ctx)
				}()
			}
			for range writers {
				if err := <-appended; err != nil {
					t.Fatalf("concurrent append: %v", err)
				}
			}
			var count, distinct, minSeq, maxSeq, lastSeq int
			if err := database.Pool.QueryRow(ctx, `
				select count(*), count(distinct seq), min(seq), max(seq)
				from events where type = 'comment.created' and `+owner.match, owner.ownerArg,
			).Scan(&count, &distinct, &minSeq, &maxSeq); err != nil {
				t.Fatalf("read appended sequences: %v", err)
			}
			if err := database.Pool.QueryRow(ctx, owner.lastSeq, owner.ownerArg).Scan(&lastSeq); err != nil {
				t.Fatalf("read owner last_seq: %v", err)
			}
			if count != writers || distinct != writers || minSeq != 1 || maxSeq != writers || lastSeq != writers {
				t.Fatalf(
					"%s sequences: count=%d distinct=%d min=%d max=%d last_seq=%d, want a dense 1..%d",
					owner.name, count, distinct, minSeq, maxSeq, lastSeq, writers,
				)
			}
		})
	}
}

func seedEventOwners(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('PP', 'Project', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values
			('PP-1', 'PP', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('PP-2', 'PP', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		t.Fatalf("seed project and issues: %v", err)
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('PP', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create unlinked artifact: %v", err)
	}
	return artifactID
}

func issueUpdated(key string) model.Event {
	return model.Event{
		IssueKey: new(key), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueEventPayload{},
	}
}

//nolint:paralleltest // the second write must commit within its 5 s deadline, and load could hold a correct write past it.
func TestAppendsOnDifferentIssuesDoNotWaitForEachOther(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker := NewBroker()

	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the open write: %v", err)
	}
	defer open.Rollback(context.Background())
	first, err := broker.Append(ctx, open, issueUpdated("PP-1"))
	if err != nil {
		t.Fatalf("append on PP-1: %v", err)
	}

	const writeDeadline = 5 * time.Second
	writeCtx, cancel := context.WithTimeout(ctx, writeDeadline)
	defer cancel()
	backends := make(chan uint32, 1)
	written := make(chan error, 1)
	var second model.Event
	go func() {
		tx, err := database.Pool.Begin(writeCtx)
		if err != nil {
			backends <- 0
			written <- err
			return
		}
		defer tx.Rollback(context.Background())
		backends <- tx.Conn().PgConn().PID()
		if second, err = broker.Append(writeCtx, tx, issueUpdated("PP-2")); err != nil {
			written <- err
			return
		}
		written <- tx.Commit(writeCtx)
	}()

	pid := <-backends
	answer, answered := storetest.WaitForQueuedBehind(t, open, pid, written)
	if !answered {
		t.Fatalf("backend %d, the append on PP-2, queued behind a lock PP-1's open write holds; "+
			"an append must wait for no lock of another owner's write", pid)
	}
	if answer != nil {
		t.Fatalf("append on PP-2 while PP-1's write is open: %v", answer)
	}
	var visible bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from events where id = $1)`, second.ID).Scan(&visible); err != nil {
		t.Fatalf("read PP-2's event: %v", err)
	}
	if !visible {
		t.Fatalf("PP-2's event %d is not visible after its commit", second.ID)
	}
	if second.ID <= first.ID {
		t.Fatalf("PP-2's event id %d is not above the open PP-1 event's %d", second.ID, first.ID)
	}
}

func TestAppendsOnOneOwnerCommitInIDOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := seedEventOwners(t, database)
	broker := NewBroker()
	actor := model.Actor{Kind: "user", ID: "alice"}
	for _, owner := range []struct {
		name  string
		event model.Event
	}{
		{name: "issue", event: issueUpdated("PP-1")},
		{name: "unlinked artifact", event: model.Event{
			ArtifactID: new(artifactID), Type: "comment.created", Actor: actor, Payload: model.CommentEventPayload{},
		}},
		{name: "project", event: model.Event{
			ProjectKey: new("PP"), Type: "project.updated", Actor: actor, Payload: model.ProjectUpdatedEventPayload{},
		}},
	} {
		t.Run(owner.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			open, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the first write: %v", err)
			}
			defer open.Rollback(context.Background())
			first, err := broker.Append(ctx, open, owner.event)
			if err != nil {
				t.Fatalf("first append: %v", err)
			}

			written := make(chan error, 1)
			var second model.Event
			go func() {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					written <- err
					return
				}
				defer tx.Rollback(context.Background())
				if second, err = broker.Append(ctx, tx, owner.event); err != nil {
					written <- err
					return
				}
				written <- tx.Commit(ctx)
			}()
			storetest.WaitForLockWaiters(t, open, 1)
			if err := open.Commit(ctx); err != nil {
				t.Fatalf("commit the first write: %v", err)
			}
			if err := <-written; err != nil {
				t.Fatalf("second append: %v", err)
			}
			if second.ID <= first.ID || second.Seq != first.Seq+1 {
				t.Fatalf("second write = id %d seq %d, first = id %d seq %d; want a higher id and the next seq",
					second.ID, second.Seq, first.ID, first.Seq)
			}
		})
	}
}

func TestEventIDSequenceCachesOneValue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var cache int64
	if err := database.Pool.QueryRow(context.Background(), `
		select seqcache from pg_sequence where seqrelid = pg_get_serial_sequence('events', 'id')::regclass
	`).Scan(&cache); err != nil {
		t.Fatalf("read events_id_seq's cache: %v", err)
	}
	if cache != 1 {
		t.Fatalf("events_id_seq caches %d values, want 1", cache)
	}
}

func TestAMessageWithdrawnKeepsItsOwnerAndWakesNobody(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	event := model.Event{
		Type: "message.withdrawn", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageWithdrawnEventPayload{MessageID: "a-message", Attempt: 2,
			SessionID: "stopped", Target: "session:recipient", TurnID: "turn"},
	}
	for _, owner := range []struct {
		issue *string
		key   string
	}{
		{nil, "agent:recipient"},
		{new("TEST-1"), issueOwnerPrefix + "TEST-1"},
	} {
		event.IssueKey = owner.issue
		key, err := eventOwnerKey(event)
		if err != nil || key != owner.key || !Quiet(event) || broker.Notify(event) {
			t.Fatalf("owner = %q (%v), quiet = %t, notify = %t; want %q and no wake", key, err, Quiet(event), broker.Notify(event), owner.key)
		}
	}
}

func TestSubscriptionRemovedReportIsStoredPublishedAndPlainRequestIsNot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TT-1', 'TT', 1, 'Unsubscribe publication', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}

	broker := NewBroker()
	issue := "TT-1"
	appendOne := func(actor model.Actor, payload model.SubscriptionRemovedEventPayload) model.Event {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		written, err := broker.Append(ctx, tx, model.SubscriptionRemoved.New(model.Event{IssueKey: &issue}, actor, payload))
		if err != nil {
			t.Fatalf("append event: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit event: %v", err)
		}
		return written
	}

	user := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: "s1"}
	topics := []string{"notifications.dispatch.issue.TT-1.>"}
	plain := appendOne(user, model.SubscriptionRemovedEventPayload{SessionID: "s1", By: user, Topics: topics})
	withRequestID := appendOne(user, model.SubscriptionRemovedEventPayload{SessionID: "s1", By: user, Topics: topics, RequestEventID: plain.ID})
	notReported := appendOne(session, model.SubscriptionRemovedEventPayload{SessionID: "s1", By: session, Topics: topics, RequestEventID: plain.ID})
	report := appendOne(session, model.SubscriptionRemovedEventPayload{SessionID: "s1", By: session, Topics: topics, RequestEventID: plain.ID, Reported: true})

	pending := func(id int64) bool {
		t.Helper()
		var isPending bool
		if err := database.Pool.QueryRow(ctx, `
			select published_at is null and (payload ->> 'pending') is distinct from 'true'
			from events where id = $1
		`, id).Scan(&isPending); err != nil {
			t.Fatalf("read published_at for event %d: %v", id, err)
		}
		return isPending
	}
	if pending(report.ID) {
		t.Fatalf("report event %d is pending for the outbox, want published_at set in the insert", report.ID)
	}
	for _, id := range []int64{plain.ID, withRequestID.ID, notReported.ID} {
		if !pending(id) {
			t.Fatalf("non-report subscription.removed event %d has published_at set, want pending for the outbox", id)
		}
	}
	for raw, want := range map[string]bool{
		`{"session_id":"s1","reported":true}`:  true,
		`{"session_id":"s1","reported":false}`: false,
		`{"session_id":"s1"}`:                  false,
		`{"session_id":7,"reported":true}`:     false,
	} {
		if got := ReachesNobody("subscription.removed", []byte(raw)); got != want {
			t.Errorf("a subscription.removed of %s reaches nobody: %t, want %t", raw, got, want)
		}
	}
}
