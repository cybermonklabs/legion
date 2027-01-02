package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPublishedWriteIsCountedOnceAndFannedOutInOrder(t *testing.T) {
	t.Parallel()
	registry, broker := metrics.New(), NewBroker()
	t.Cleanup(broker.Count(registry, nil))
	stream, cancel := broker.Subscribe()
	defer cancel()

	broker.Publish(model.Event{ID: 1, Type: "comment.created"}, model.Event{ID: 2, Type: "comment.edited"}, model.Event{ID: 3, Type: "comment.created"})

	for want := int64(1); want <= 3; want++ {
		if got := testwait.Receive(t, "the next event of the write", stream); got.ID != want {
			t.Fatalf("the subscriber got event %d, want %d", got.ID, want)
		}
	}
	text := string(registry.Text(CommittedMetric))
	for _, sample := range []string{`{type="comment.created"} 2`, `{type="comment.edited"} 1`} {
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
		{name: "a person's filing of a document in a folder", event: model.Event{Type: "artifact.placed", Actor: person}, quiet: true},
		{name: "a person's new folder", event: model.Event{Type: "folder.created", Actor: person}, quiet: true},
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
			name:  "a check state marked quiet",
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
			quiet: false,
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
			want:  "ownerless comment event requires the session of a direct post",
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

func seedEventOwners(t testing.TB, database *store.Store) string {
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
		backends <- storetest.ConnOf(tx).PgConn().PID()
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

			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the second write: %v", err)
			}
			secondPID := storetest.ConnOf(tx).PgConn().PID()
			written := make(chan error, 1)
			var second model.Event
			go func() {
				defer tx.Rollback(context.Background())
				var err error
				if second, err = broker.Append(ctx, tx, owner.event); err != nil {
					written <- err
					return
				}
				written <- tx.Commit(ctx)
			}()
			if err, early := storetest.WaitForQueuedBehind(t, open, secondPID, written); early {
				t.Fatalf("the second write on the owner ended (%v) while the first was open; want it to wait for the first", err)
			}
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

func TestOwnerAppendsPreserveOrderedFailurePrefixes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := seedEventOwners(t, database)
	if _, err := database.Pool.Exec(ctx, `update artifacts set issue_key = 'PP-1' where id = $1`, artifactID); err != nil {
		t.Fatalf("link artifact: %v", err)
	}
	log := &statementLog{}
	traced := storetest.TracedStore(t, database, log)
	broker := NewBroker()
	issue := issueUpdated("PP-1")
	first := model.PlanRecorded.New(issue, issue.Actor, model.PlanRecordedEventPayload{})
	second := model.StepRecorded.New(issue, issue.Actor, model.StepRecordedEventPayload{})
	badJSON := model.IssueDeployed.New(issue, issue.Actor, model.IssueDeployedEventPayload{CompletedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)})
	missingBadJSON := badJSON
	missingBadJSON.IssueKey = new("PP-404")
	badOwner := first
	badOwner.ArtifactID = new(artifactID)
	missing := first
	missing.IssueKey = new("PP-404")
	badRow := first
	badRow.Payload = model.PlanRecordedEventPayload{Changed: []string{"\x00"}}
	undeclared := first
	undeclared.Type, undeclared.Payload = "deploy.recorded", map[string]any{"repo": "acme/widgets"}
	appends := map[string]func(*store.WriteBatch, []model.Event, func(model.Event)) error{
		"QueueAppend": func(batch *store.WriteBatch, events []model.Event, collect func(model.Event)) error {
			for _, event := range events {
				if err := broker.QueueAppend(batch, event, collect); err != nil {
					return err
				}
			}
			return nil
		},
		"Queue": func(batch *store.WriteBatch, events []model.Event, collect func(model.Event)) error {
			appender := broker.OwnerAppends(batch)
			for _, event := range events {
				if err := appender.Queue(event, collect); err != nil {
					return err
				}
			}
			return nil
		},
		"QueueRun": func(batch *store.WriteBatch, events []model.Event, collect func(model.Event)) error {
			return broker.OwnerAppends(batch).QueueRun(events, collect)
		},
	}
	for _, test := range []struct {
		name, wantError, state string
		events                 []model.Event
		callbacks              int
		noRows, noLocks        bool
	}{
		{name: "valid prefix before encoding error", events: []model.Event{first, second, badJSON}, callbacks: 2, wantError: "encode event payload"},
		{name: "valid prefix before a payload of another type than its event declares", events: []model.Event{first, second, undeclared}, callbacks: 2, wantError: "deploy.recorded payload must have its declared Go type"},
		{name: "valid prefix before invalid owner", events: []model.Event{first, second, badOwner}, callbacks: 2, wantError: "event requires at most one owner"},
		{name: "missing owner before invalid owner", events: []model.Event{missing, badOwner}, wantError: "lock issue for event", noRows: true},
		{name: "first encoding error queues no lock", events: []model.Event{badJSON}, wantError: "encode event payload", noLocks: true},
		{name: "encoding error before missing owner", events: []model.Event{missingBadJSON}, wantError: "encode event payload", noLocks: true},
		{name: "valid prefix before row database error", events: []model.Event{first, second, badRow}, callbacks: 2, wantError: "unsupported Unicode escape sequence", state: pgerrcode.UntranslatableCharacter},
		{name: "missing project", events: []model.Event{{ProjectKey: new("MISSING"), Type: "settings.spec_source.updated", Payload: model.SpecSourceEventPayload{}}}, wantError: "lock project for event", noRows: true},
		{name: "missing artifact", events: []model.Event{{ArtifactID: new("00000000-0000-4000-8000-000000000099"), Type: "artifact.renamed", Payload: model.ArtifactRenamedEventPayload{}}}, wantError: "lock unlinked artifact for event", noRows: true},
		{name: "linked artifact", events: []model.Event{{ArtifactID: new(artifactID), Type: "artifact.renamed", Payload: model.ArtifactRenamedEventPayload{}}}, wantError: "lock unlinked artifact for event", noRows: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var referenceError string
			var reference []model.Event
			for _, by := range []string{"QueueAppend", "Queue", "QueueRun"} {
				if by == "QueueRun" && test.state != "" {
					continue
				}
				tx, err := traced.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				since := log.mark()
				var written []model.Event
				err = store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
					return appends[by](batch, test.events, func(event model.Event) { written = append(written, event) })
				})
				if err == nil || !strings.Contains(err.Error(), test.wantError) ||
					(test.noRows && !errors.Is(err, pgx.ErrNoRows)) ||
					(test.state != "" && !store.ReadSQLState(err).Is(test.state)) {
					t.Fatalf("%s: error=%v, want %q (noRows=%t state=%s)", by, err, test.wantError, test.noRows, test.state)
				}
				if len(written) != test.callbacks {
					t.Fatalf("%s: callbacks=%d, want %d", by, len(written), test.callbacks)
				}
				if test.noLocks && (log.count(since, "pg_advisory_xact_lock") != 0 || log.count(since, "for no key update") != 0) {
					t.Fatalf("%s queued an owner lock before encoding succeeded", by)
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("rollback: %v", err)
				}
				for index := range written {
					if written[index].Type != test.events[index].Type || written[index].Seq != index+1 || written[index].Project != "PP" {
						t.Fatalf("%s: callback %d = %+v", by, index, written[index])
					}
					written[index].ID, written[index].CreatedAt = 0, time.Time{}
				}
				if by == "QueueAppend" {
					referenceError, reference = err.Error(), written
				} else if err.Error() != referenceError || !reflect.DeepEqual(written, reference) {
					t.Fatalf("%s differs from ordered QueueAppend: error=%v callbacks=%+v; want error=%s callbacks=%+v", by, err, written, referenceError, reference)
				}
			}
			var count, lastSeq int
			if err := database.Pool.QueryRow(ctx, `select (select count(*) from events), last_seq from issues where key = 'PP-1'`).Scan(&count, &lastSeq); err != nil {
				t.Fatalf("read rollback state: %v", err)
			}
			if count != 0 || lastSeq != 0 {
				t.Fatalf("failure left %d events and last_seq %d", count, lastSeq)
			}
		})
	}
}

func TestOwnerAppendsRollBackWithSurroundingWritesAndDoNotPublish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker := NewBroker()
	subscription, unsubscribe := broker.Subscribe()
	defer unsubscribe()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	written := []model.Event{}
	err = store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		batch.Queue("change title", `update issues set title = 'rolled back' where key = 'PP-1'`)
		event := issueUpdated("PP-1")
		appends := broker.OwnerAppends(batch)
		for range 2 {
			if err := appends.Queue(event, func(event model.Event) { written = append(written, event) }); err != nil {
				return err
			}
		}
		batch.Queue("refuse the transaction", `select 1 / 0`)
		return nil
	})
	if !store.ReadSQLState(err).Is(pgerrcode.DivisionByZero) || len(written) != 2 {
		t.Fatalf("write error=%v callbacks=%d, want division by zero after two callbacks", err, len(written))
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	var title string
	var lastSeq, count int
	if err := database.Pool.QueryRow(ctx, `
		select title, last_seq, (select count(*) from events) from issues where key = 'PP-1'
	`).Scan(&title, &lastSeq, &count); err != nil {
		t.Fatalf("read rolled back state: %v", err)
	}
	if title != "One" || lastSeq != 0 || count != 0 {
		t.Fatalf("rollback left title=%q last_seq=%d events=%d", title, lastSeq, count)
	}
	select {
	case event := <-subscription:
		t.Fatalf("uncommitted append published %+v", event)
	default:
	}
	after := appendEvent(t, database, broker, issueUpdated("PP-1"))
	if after.Seq != 1 {
		t.Fatalf("first committed sequence = %d, want 1", after.Seq)
	}
	if len(written) > 0 && after.ID <= written[len(written)-1].ID {
		t.Fatalf("committed id %d did not follow rolled back id %d", after.ID, written[len(written)-1].ID)
	}
}

func TestOwnerAppendsSerializeWithSingleAppendsOnTheirOwner(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := seedEventOwners(t, database)
	broker := NewBroker()
	for _, owner := range []struct {
		name  string
		event model.Event
	}{
		{"issue", issueUpdated("PP-1")},
		{"artifact", model.Event{ArtifactID: new(artifactID), Type: "comment.anchor_refreshed", Payload: model.CommentEventPayload{}}},
		{"project", model.Event{ProjectKey: new("PP"), Type: "settings.spec_source.updated", Payload: model.SpecSourceEventPayload{}}},
	} {
		t.Run(owner.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			open, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin first writer: %v", err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			planned := []model.Event{owner.event, owner.event, owner.event}
			var first []model.Event
			if err := store.RunWrite(ctx, open, func(batch *store.WriteBatch) error {
				appends := broker.OwnerAppends(batch)
				for _, event := range planned {
					if err := appends.Queue(event, func(event model.Event) { first = append(first, event) }); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("append owner run: %v", err)
			}
			done := make(chan error, 1)
			var second model.Event
			go func() {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				if second, err = broker.Append(ctx, tx, owner.event); err != nil {
					done <- err
					return
				}
				done <- tx.Commit(ctx)
			}()
			storetest.WaitForLockWaiters(t, open, 1)
			if err := open.Commit(ctx); err != nil {
				t.Fatalf("commit owner run: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatalf("single append: %v", err)
			}
			if len(first) != 3 {
				t.Fatalf("returned %d events, want three", len(first))
			}
			for index, event := range first {
				if event.Seq != index+1 || (index > 0 && event.ID <= first[index-1].ID) {
					t.Fatalf("owner-run event %d = id %d seq %d", index, event.ID, event.Seq)
				}
			}
			if second.Seq != 4 || second.ID <= first[2].ID {
				t.Fatalf("single event = id %d seq %d, want seq 4 after id %d", second.ID, second.Seq, first[2].ID)
			}
		})
	}
}

func TestOwnerAppendsKeepMixedOwnerLockSafety(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	ctx := testwait.Context(t)
	broker := NewBroker()
	forward := []model.Event{issueUpdated("PP-1"), issueUpdated("PP-2"), issueUpdated("PP-1")}
	reverse := []model.Event{issueUpdated("PP-2"), issueUpdated("PP-1"), issueUpdated("PP-2")}
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin first writer: %v", err)
	}
	defer func() { _ = open.Rollback(context.Background()) }()
	if err := broker.LockOwners(ctx, open, forward...); err != nil {
		t.Fatalf("prelock first writer: %v", err)
	}
	if _, err := broker.Append(ctx, open, issueUpdated("PP-1")); err != nil {
		t.Fatalf("append before mixed owners: %v", err)
	}
	done := make(chan error, 1)
	var second []model.Event
	go func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := broker.LockOwners(ctx, tx, reverse...); err != nil {
			done <- err
			return
		}
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			appends := broker.OwnerAppends(batch)
			for _, event := range reverse {
				if err := appends.Queue(event, func(event model.Event) { second = append(second, event) }); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			done <- err
			return
		}
		done <- tx.Commit(ctx)
	}()
	storetest.WaitForLockWaiters(t, open, 1)
	var first []model.Event
	if err := store.RunWrite(ctx, open, func(batch *store.WriteBatch) error {
		appends := broker.OwnerAppends(batch)
		for _, event := range forward {
			if err := appends.Queue(event, func(event model.Event) { first = append(first, event) }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append mixed owners: %v", err)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit first writer: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("complete reversed writer: %v", err)
	}
	wantSeq := []int{2, 1, 3, 2, 4, 3}
	combined := append(first, second...)
	if len(combined) != len(wantSeq) {
		t.Fatalf("returned %d events, want six", len(combined))
	}
	for index, event := range combined {
		if event.Seq != wantSeq[index] || (index > 0 && event.ID <= combined[index-1].ID) {
			t.Fatalf("event %d = id %d seq %d, want seq %d in increasing id order", index, event.ID, event.Seq, wantSeq[index])
		}
	}
}

func TestOwnerRunsWriteWhatOneAppendAtATimeWrites(t *testing.T) {
	t.Parallel()
	type written struct {
		events, owners, appended []string
	}
	write := func(t *testing.T, run bool) written {
		t.Helper()
		ctx := context.Background()
		database := storetest.Open(t)
		artifactID := seedEventOwners(t, database)
		artifact := model.Event{ArtifactID: new(artifactID), Actor: model.Actor{Kind: "user", ID: "alice"}}
		project := model.Event{ProjectKey: new("PP"), Actor: model.Actor{Kind: "agent", ID: "bot"}}
		carrier, withdrawn := issueUpdated("PP-1"), issueUpdated("PP-2")
		withdrawn = model.MessageWithdrawn.New(withdrawn, withdrawn.Actor, model.MessageWithdrawnEventPayload{})
		events := []model.Event{
			model.PlanRecorded.New(carrier, carrier.Actor, model.PlanRecordedEventPayload{Changed: []string{"first"}}),
			model.HandoffRecorded.New(carrier, carrier.Actor, model.HandoffRecordedEventPayload{Phase: "second"}),
			model.StepRecorded.New(carrier, carrier.Actor, model.StepRecordedEventPayload{Changed: []string{"third"}}),
			model.ArtifactRenamed.New(artifact, artifact.Actor, model.ArtifactRenamedEventPayload{PreviousName: "fourth"}),
			model.ArtifactRemoved.New(artifact, artifact.Actor, model.ArtifactRemovalEventPayload{Artifact: model.Artifact{Name: "fifth"}}),
			carrier, model.IssueDeployed.New(carrier, carrier.Actor, model.IssueDeployedEventPayload{Repo: "sixth"}),
			withdrawn, model.HandoffRecorded.New(withdrawn, withdrawn.Actor, model.HandoffRecordedEventPayload{Phase: "seventh"}), withdrawn,
			model.SpecSourceUpdated.New(project, project.Actor, model.SpecSourceEventPayload{Deleted: true}),
			model.ProjectDefaultAssigneeUpdated.New(project, project.Actor, model.ProjectDefaultAssigneeEventPayload{Assignee: "eighth"}),
		}
		var before int64
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
			t.Fatalf("read the newest event: %v", err)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var appended []model.Event
		sink := func(event model.Event) { appended = append(appended, event) }
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			appends := NewBroker().OwnerAppends(batch)
			if run {
				return appends.QueueRun(events, sink)
			}
			for _, event := range events {
				if err := appends.Queue(event, sink); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		rows, err := database.Pool.Query(ctx, `
			select id, created_at, concat_ws(' ', coalesce(issue_key, '-'), artifact_id is not null, coalesce(project_key, '-'),
				seq, type, actor, payload, notify, published_at is not null)
			from event_delivery where id > $1 order by id
		`, before)
		if err != nil {
			t.Fatalf("read events: %v", err)
		}
		var got written
		var ids []int64
		var created []time.Time
		for rows.Next() {
			var id int64
			var at time.Time
			var row string
			if err := rows.Scan(&id, &at, &row); err != nil {
				t.Fatalf("scan event: %v", err)
			}
			ids, created, got.events = append(ids, id), append(created, at), append(got.events, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read events: %v", err)
		}
		if len(appended) != len(ids) {
			t.Fatalf("%d callbacks for %d stored events", len(appended), len(ids))
		}
		for index, event := range appended {
			if event.ID != ids[index] || !event.CreatedAt.Equal(created[index]) {
				t.Fatalf("callback %d = id %d at %s, want the stored id %d at %s", index, event.ID, event.CreatedAt, ids[index], created[index])
			}
			got.appended = append(got.appended, fmt.Sprintf("%s %d %s %t", event.Type, event.Seq, event.Project, event.Notify))
		}
		owners, err := database.Pool.Query(ctx, `
			select concat_ws(' ', i.key, i.last_seq, i.last_event_at_seq,
				i.last_event_at = (select e.created_at from events e where e.issue_key = i.key order by e.seq desc limit 1),
				i.updated_at >= i.last_event_at,
				l.last_event_id = (select max(e.id) from events e where e.issue_key = i.key))
			from issues i left join issue_last_event l on l.key = i.key
			union all select 'artifact ' || last_seq from artifacts
			union all select 'project ' || key || ' ' || last_seq from projects
			order by 1
		`)
		if err != nil {
			t.Fatalf("read owners: %v", err)
		}
		for owners.Next() {
			var row string
			if err := owners.Scan(&row); err != nil {
				t.Fatalf("scan owner: %v", err)
			}
			got.owners = append(got.owners, row)
		}
		if err := owners.Err(); err != nil {
			t.Fatalf("read owners: %v", err)
		}
		return got
	}
	one, runs := write(t, false), write(t, true)
	if !reflect.DeepEqual(runs, one) {
		t.Fatalf("runs wrote\n%s\nwant what one append at a time writes\n%s", strings.Join(slices.Concat(runs.events, runs.owners, runs.appended), "\n"), strings.Join(slices.Concat(one.events, one.owners, one.appended), "\n"))
	}
}

func TestAnEventStoresWhoCausedItBesideItsAuthor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	service := model.Actor{Kind: "system", ID: "service"}
	carrier := issueUpdated("PP-1")
	events := []model.Event{
		model.IssueDeployed.New(carrier, service, model.IssueDeployedEventPayload{Repo: "first"}),
		model.IssueDeployed.New(carrier, service.After(model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "alice"}), model.IssueDeployedEventPayload{Repo: "second"}),
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			appends, ignore := NewBroker().OwnerAppends(batch), func(model.Event) {}
			for _, event := range events {
				if err := appends.Queue(event, ignore); err != nil {
					return err
				}
			}
			return appends.QueueRun(events, ignore)
		})
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select concat_ws(' ', payload->>'repo', actor, coalesce(caused_by::text, 'nobody')) from events where issue_key = 'PP-1' order by id`)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	each := []string{`first {"id": "service", "kind": "system"} nobody`, `second {"id": "service", "kind": "system"} {alice,bob}`}
	if want := slices.Concat(each, each); !slices.Equal(stored, want) {
		t.Errorf("the events are stored as %q, want %q", stored, want)
	}
}

func TestOwnerAppendsReuseOnlyTheirOwnBatchLocksAndProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OTHER', 'Other project', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('OTHER-1', 'OTHER', 1, 'Other issue', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed second project: %v", err)
	}
	log := &statementLog{}
	traced := storetest.TracedStore(t, database, log)
	broker := NewBroker()
	tx, err := traced.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	planned := []model.Event{
		issueUpdated("PP-1"), issueUpdated("PP-1"), issueUpdated("OTHER-1"),
		issueUpdated("PP-1"), issueUpdated("OTHER-1"),
	}
	if err := broker.LockOwners(ctx, tx, planned...); err != nil {
		t.Fatalf("prelock owners: %v", err)
	}
	var written []model.Event
	collect := func(event model.Event) { written = append(written, event) }
	since := log.mark()
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		appends := broker.OwnerAppends(batch)
		for _, event := range planned {
			if err := appends.Queue(event, collect); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append owner run: %v", err)
	}
	if reads, locks := log.count(since, "for no key update"), log.count(since, "pg_advisory_xact_lock"); reads != 2 || locks != 2 {
		t.Fatalf("owner run sent %d row reads and %d advisory locks, want one of each for each of two owners", reads, locks)
	}
	since = log.mark()
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		appends := broker.OwnerAppends(batch)
		return appends.Queue(issueUpdated("PP-1"), collect)
	}); err != nil {
		t.Fatalf("append in another batch: %v", err)
	}
	if reads, locks := log.count(since, "for no key update"), log.count(since, "pg_advisory_xact_lock"); reads != 1 || locks != 1 {
		t.Fatalf("new batch sent %d row reads and %d advisory locks, want a fresh owner lock and read", reads, locks)
	}
	since = log.mark()
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for range 2 {
			if err := broker.QueueAppend(batch, issueUpdated("PP-1"), collect); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append ordinary events: %v", err)
	}
	if reads, locks := log.count(since, "for no key update"), log.count(since, "pg_advisory_xact_lock"); reads != 2 || locks != 2 {
		t.Fatalf("ordinary QueueAppend sent %d row reads and %d advisory locks, want two of each", reads, locks)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	wantSeq := []int{1, 2, 1, 3, 2, 4, 5, 6}
	wantProject := []string{"PP", "PP", "OTHER", "PP", "OTHER", "PP", "PP", "PP"}
	if len(written) != len(wantSeq) {
		t.Fatalf("returned %d events, want %d", len(written), len(wantSeq))
	}
	for index, event := range written {
		if event.Seq != wantSeq[index] || event.Project != wantProject[index] {
			t.Fatalf("event %d seq=%d project=%s, want seq=%d project=%s", index, event.Seq, event.Project, wantSeq[index], wantProject[index])
		}
		if index > 0 && event.ID <= written[index-1].ID {
			t.Fatalf("event %d id=%d does not follow id=%d", index, event.ID, written[index-1].ID)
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
			from event_delivery where id = $1
		`, id).Scan(&isPending); err != nil {
			t.Fatalf("read published_at for event %d: %v", id, err)
		}
		return isPending
	}
	if pending(report.ID) {
		t.Fatalf("report event %d is pending for the outbox, want it stored as published", report.ID)
	}
	for _, id := range []int64{plain.ID, withRequestID.ID, notReported.ID} {
		if !pending(id) {
			t.Fatalf("non-report subscription.removed event %d has published_at set, want pending for the outbox", id)
		}
	}
	for _, row := range []struct {
		payload any
		want    bool
	}{
		{scannedPayload(t, "subscription.removed", `{"session_id":"s1","reported":true}`), true},
		{scannedPayload(t, "subscription.removed", `{"session_id":"s1","reported":false}`), false},
		{scannedPayload(t, "subscription.removed", `{"session_id":"s1"}`), false},
		{model.UndecodedEventPayload(`{"session_id":7,"reported":true}`), false},
	} {
		if got := ReachesNobody(model.Event{Type: "subscription.removed", Payload: row.payload}); got != row.want {
			t.Errorf("a subscription.removed of %+v reaches nobody: %t, want %t", row.payload, got, row.want)
		}
	}
}
