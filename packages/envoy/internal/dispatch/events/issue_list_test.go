package events

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedIssueListOwners(t *testing.T, database *store.Store) {
	t.Helper()
	for _, sql := range []string{
		`insert into projects (key, name, default_assignee) values ('PP', 'Project', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank, priority)
		 values ('PP-1', 'PP', 1, 'Parent', '{"kind":"user","id":"alice"}', 'U', 1)`,
		`insert into issues (key, project_key, number, title, created_by, rank, parent_key, status, labels, assignee)
		 values ('PP-2', 'PP', 2, 'Child', '{"kind":"user","id":"alice"}', 'V', 'PP-1', 'todo', '{L,ui}', 'bob')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('PP-3', 'PP', 3, 'Root', '{"kind":"user","id":"alice"}', 'W')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("seed issue list owners: %v", err)
		}
	}
}

func issueList(status string, labels []string, assignee *string, priority string) *model.EventIssueList {
	list := &model.EventIssueList{Status: status, Labels: labels, Assignee: assignee}
	if priority != "" {
		list.ResolvedPriority = json.RawMessage(priority)
	}
	return list
}

type plannedEvent struct {
	name   string
	event  model.Event
	logins *Logins
}

func everyAppendPath() []plannedEvent {
	alice := model.Actor{Kind: "user", ID: "alice"}
	issue := model.NewIssueEventPayload(model.Issue{Key: "PP-2", Project: "PP"}, model.ReferenceChanges{})
	return []plannedEvent{
		{name: "comment", event: model.Event{IssueKey: new("PP-2"), Type: "comment.created", Actor: alice, Payload: map[string]any{}}},
		{name: "message with thread logins", event: model.Event{IssueKey: new("PP-2"), Type: "message.created", Actor: alice, Payload: model.MessageEventPayload{}}, logins: IssueLoginsOf("PP-2")},
		{name: "ask with opened event id", event: model.Event{IssueKey: new("PP-2"), Type: "ask.opened", Actor: alice, Payload: model.AskEventPayload{}}},
		{name: "issue update with owner seq", event: model.Event{IssueKey: new("PP-2"), Type: "issue.updated", Actor: alice, Payload: issue}},
		{name: "issue close with owner timestamp", event: model.Event{IssueKey: new("PP-2"), Type: "issue.closed", Actor: alice, Payload: issue}},
	}
}

func queueEvents(t *testing.T, tx pgx.Tx, broker *Broker, markPending bool, planned []plannedEvent) []model.Event {
	t.Helper()
	appended := make([]model.Event, len(planned))
	if err := store.RunWrite(t.Context(), tx, func(batch *store.WriteBatch) error {
		if markPending {
			batch.MarkResolvedPriorityPending()
		}
		for index, step := range planned {
			if err := broker.QueueAppendWithLogins(batch, step.event, step.logins, func(written model.Event) { appended[index] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append events: %v", err)
	}
	return appended
}

func inTransaction(t *testing.T, database *store.Store, broker *Broker, write string, markPending bool, planned []plannedEvent) []model.Event {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if write != "" {
		if _, err := tx.Exec(t.Context(), write); err != nil {
			t.Fatalf("write membership: %v", err)
		}
	}
	appended := queueEvents(t, tx, broker, markPending, planned)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return appended
}

func holdsIssueList(t *testing.T, database *store.Store, event model.Event, want *model.EventIssueList) {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(t.Context(), `select issue_list from events where id = $1`, event.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored model.Event
	if err := stored.ScanIssueList(raw); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(event.IssueList, want) || !reflect.DeepEqual(stored.IssueList, want) {
		t.Fatalf("event %d appended=%+v stored=%s, want %+v", event.ID, event.IssueList, raw, want)
	}
	var members map[string]json.RawMessage
	if raw != nil {
		if err := json.Unmarshal(raw, &members); err != nil {
			t.Fatal(err)
		}
	}
	_, hasPriority := members["resolved_priority"]
	wantPriority := want != nil && len(want.ResolvedPriority) != 0
	if hasPriority != wantPriority {
		t.Fatalf("event %d stored priority key presence = %t: %s", event.ID, hasPriority, raw)
	}
	var sqlHasPriority bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(issue_list ? 'resolved_priority', false) from events where id = $1`, event.ID).Scan(&sqlHasPriority); err != nil {
		t.Fatal(err)
	}
	if sqlHasPriority != wantPriority {
		t.Fatalf("event %d SQL (issue_list ? 'resolved_priority') = %t, want %t", event.ID, sqlHasPriority, wantPriority)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &envelope); err != nil {
		t.Fatal(err)
	}
	if _, carries := envelope["issue_list"]; carries != (want != nil) {
		t.Fatalf("unexpected issue_list presence: %s", encoded)
	}
}

func TestIssueListSnapshotCapturesTransactionalFields(t *testing.T) {
	t.Parallel()
	t.Run("transactional fields and all append paths", func(t *testing.T) {
		database := storetest.Open(t)
		seedIssueListOwners(t, database)
		broker := NewBroker()
		for _, assignee := range []string{"'carol'", "null"} {
			written := inTransaction(t, database, broker,
				`update issues set status = 'in_progress', labels = '{ready}', assignee = `+assignee+` where key = 'PP-2'`, false, everyAppendPath())
			var person *string
			if assignee != "null" {
				person = new("carol")
			}
			for _, event := range written {
				holdsIssueList(t, database, event, issueList("in_progress", []string{"ready"}, person, "1"))
			}
		}
		root := everyAppendPath()[:1]
		root[0].event.IssueKey = new("PP-3")
		holdsIssueList(t, database, inTransaction(t, database, broker, "", false, root)[0], issueList("triage", []string{}, nil, "null"))
	})
	t.Run("marked WriteBatch omits resolved_priority for events queued before and after marking", func(t *testing.T) {
		for name, write := range map[string]string{
			"parent priority":              `update issues set priority = 2 where key = 'PP-1'`,
			"own priority":                 `update issues set priority = 0, status = 'in_progress' where key = 'PP-2'`,
			"parent":                       `update issues set parent_key = null where key = 'PP-2'`,
			"marked batch with stored row": `select 1`,
		} {
			t.Run(name, func(t *testing.T) {
				database := storetest.Open(t)
				seedIssueListOwners(t, database)
				broker := NewBroker()
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if _, err := tx.Exec(t.Context(), write); err != nil {
					t.Fatal(err)
				}
				planned := everyAppendPath()
				appended := make([]model.Event, len(planned))
				var batch store.WriteBatch
				// Queue the first event BEFORE calling MarkResolvedPriorityPending on the batch,
				// then mark the batch, then queue the remaining events. Every event on the batch
				// must omit resolved_priority.
				if err := broker.QueueAppendWithLogins(&batch, planned[0].event, planned[0].logins, func(written model.Event) { appended[0] = written }); err != nil {
					t.Fatal(err)
				}
				batch.MarkResolvedPriorityPending()
				for index := 1; index < len(planned); index++ {
					step := planned[index]
					if err := broker.QueueAppendWithLogins(&batch, step.event, step.logins, func(written model.Event) { appended[index] = written }); err != nil {
						t.Fatal(err)
					}
				}
				if err := batch.Send(t.Context(), tx); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				status := "todo"
				if name == "own priority" {
					status = "in_progress"
				}
				for _, event := range appended {
					holdsIssueList(t, database, event, issueList(status, []string{"L", "ui"}, new("bob"), ""))
				}
				// Reusing the batch after Send starts unmarked and reads the stored row again.
				reusedTx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer reusedTx.Rollback(context.Background())
				var reused model.Event
				if err := broker.QueueAppend(&batch, planned[0].event, func(written model.Event) { reused = written }); err != nil {
					t.Fatal(err)
				}
				if err := batch.Send(t.Context(), reusedTx); err != nil {
					t.Fatal(err)
				}
				if err := reusedTx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				wantAfter := map[string]string{
					"parent priority":              "2",
					"own priority":                 "0",
					"parent":                       "null",
					"marked batch with stored row": "1",
				}[name]
				holdsIssueList(t, database, reused, issueList(status, []string{"L", "ui"}, new("bob"), wantAfter))
			})
		}
		t.Run("rollback of a marked transaction leaves no mark on a later unmarked transaction", func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueListOwners(t, database)
			broker := NewBroker()
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), `update issues set priority = 0 where key = 'PP-1'`); err != nil {
				t.Fatal(err)
			}
			_ = queueEvents(t, tx, broker, true, everyAppendPath()[:1])
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			after := inTransaction(t, database, broker, "", false, everyAppendPath()[:1])[0]
			holdsIssueList(t, database, after, issueList("todo", []string{"L", "ui"}, new("bob"), "1"))
		})
	})
	t.Run("new and unfilled stored rows", func(t *testing.T) {
		database := storetest.Open(t)
		seedIssueListOwners(t, database)
		broker := NewBroker()
		planned := everyAppendPath()[:1]
		planned[0].event.IssueKey = new("PP-4")
		created := inTransaction(t, database, broker, `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		 values ('PP-4', 'PP', 4, 'New', '{"kind":"user","id":"alice"}', 'X', 'PP-1')`, false, planned)[0]
		holdsIssueList(t, database, created, issueList("triage", []string{}, nil, ""))
		holdsIssueList(t, database, inTransaction(t, database, broker, "", false, planned)[0], issueList("triage", []string{}, nil, "1"))
		planned[0].event.IssueKey = new("PP-3")
		holdsIssueList(t, database, inTransaction(t, database, broker, `delete from issue_resolved where issue_key = 'PP-3'`, false, planned)[0], issueList("triage", []string{}, nil, ""))
	})
	t.Run("immutable snapshot after later membership edit", func(t *testing.T) {
		database := storetest.Open(t)
		seedIssueListOwners(t, database)
		broker := NewBroker()
		first := inTransaction(t, database, broker, "", false, everyAppendPath()[:1])[0]
		later := inTransaction(t, database, broker, `update issues set status = 'done', labels = '{}', assignee = null where key = 'PP-2'; update issues set priority = 3 where key = 'PP-1'`, true, everyAppendPath()[:1])[0]
		holdsIssueList(t, database, later, issueList("done", []string{}, nil, ""))
		holdsIssueList(t, database, inTransaction(t, database, broker, "", false, everyAppendPath()[:1])[0], issueList("done", []string{}, nil, "3"))
		holdsIssueList(t, database, first, issueList("todo", []string{"L", "ui"}, new("bob"), "1"))
	})
	t.Run("issue-less events omit the member", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := seedEventOwners(t, database)
		broker := NewBroker()
		for _, event := range []model.Event{
			{ArtifactID: new(artifactID), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{}},
			{ProjectKey: new("PP"), Type: "project.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{}},
			{Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityCreated}},
		} {
			holdsIssueList(t, database, appendEvent(t, database, broker, event), nil)
		}
	})
}
