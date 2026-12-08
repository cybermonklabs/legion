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

// issueList is the member a test wants: priority "" and ancestors nil where the insert leaves
// each out, parent nil for a root, which the insert stores as a known null (model.KnownParent,
// since it writes the member on every event), and ancestors []string{} for a root's known empty
// chain.
func issueList(status string, labels []string, assignee, parent *string, priority string, ancestors []string) *model.EventIssueList {
	list := &model.EventIssueList{Status: status, Labels: labels, Assignee: assignee, Parent: model.KnownParent(parent), Ancestors: ancestors}
	if priority != "" {
		list.ResolvedPriority = json.RawMessage(priority)
	}
	return list
}

// rootChain is the stored chain of a root: known, and empty.
var rootChain = []string{}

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

// commentAndIssueEventOf is everyAppendPath's comment and issue.updated, owned by key.
func commentAndIssueEventOf(key string) []plannedEvent {
	alice := model.Actor{Kind: "user", ID: "alice"}
	issue := model.NewIssueEventPayload(model.Issue{Key: key, Project: "PP"}, model.ReferenceChanges{})
	return []plannedEvent{
		{name: "comment", event: model.Event{IssueKey: new(key), Type: "comment.created", Actor: alice, Payload: map[string]any{}}},
		{name: "issue update with owner seq", event: model.Event{IssueKey: new(key), Type: "issue.updated", Actor: alice, Payload: issue}},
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

// holdsIssueList fails the test unless event, as appended and as stored, carries want, and its
// stored JSON holds each member want holds and no other: parent on every member, and
// resolved_priority and ancestors only where want knows them, so a null stands in for no absence.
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
		appended, _ := json.Marshal(event.IssueList)
		wanted, _ := json.Marshal(want)
		t.Fatalf("event %d appended=%s stored=%s, want %s", event.ID, appended, raw, wanted)
	}
	var members map[string]json.RawMessage
	if raw != nil {
		if err := json.Unmarshal(raw, &members); err != nil {
			t.Fatal(err)
		}
	}
	for _, member := range []struct {
		key  string
		want bool
	}{
		{"parent", want != nil},
		{"resolved_priority", want != nil && len(want.ResolvedPriority) != 0},
		{"ancestors", want != nil && want.Ancestors != nil},
	} {
		if _, has := members[member.key]; has != member.want {
			t.Fatalf("event %d stored %s key presence = %t, want %t: %s", event.ID, member.key, has, member.want, raw)
		}
		var sqlHas bool
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(issue_list ? $2, false) from events where id = $1`, event.ID, member.key).Scan(&sqlHas); err != nil {
			t.Fatal(err)
		}
		if sqlHas != member.want {
			t.Fatalf("event %d SQL (issue_list ? '%s') = %t, want %t", event.ID, member.key, sqlHas, member.want)
		}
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

// TestIssueListSnapshotCapturesTransactionalFields holds the issue_list every append stores
// (issueListColumn) to the issue's fields as the event's own transaction left them, on every
// append path: its status, labels, assignee and parent from its row, and its resolved priority and
// its ancestors, nearest first, from its stored row of issue_resolved, each left out where the
// insert cannot know it (a marked batch, no stored row, or for ancestors a stored null), and each
// event keeping what it was written with after later edits, a reparent of an intermediate among
// them.
//
// Negative controls: an issueListColumn that reads no ancestors from issue_resolved fails the first
// row with `event N appended={...,"resolved_priority":1} stored={...}, want {...,"ancestors":["PP-1"]}`; one that
// reads them on a marked batch fails the marked rows with `stored ancestors key presence = true,
// want false`; one that writes a stored null ancestors as [] fails the null-column row; and a
// parent read from the issue as it stood before the transaction (or none) fails the reparent rows.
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
				holdsIssueList(t, database, event, issueList("in_progress", []string{"ready"}, person, new("PP-1"), "1", []string{"PP-1"}))
			}
		}
		root := everyAppendPath()[:1]
		root[0].event.IssueKey = new("PP-3")
		holdsIssueList(t, database, inTransaction(t, database, broker, "", false, root)[0], issueList("triage", []string{}, nil, nil, "null", rootChain))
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
				// must omit resolved_priority and ancestors.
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
				// The parent is the row's as the transaction left it, so the reparent's events
				// carry the parent it wrote, none.
				parent := new("PP-1")
				if name == "parent" {
					parent = nil
				}
				for _, event := range appended {
					holdsIssueList(t, database, event, issueList(status, []string{"L", "ui"}, new("bob"), parent, "", nil))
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
				chainAfter := []string{"PP-1"}
				if name == "parent" {
					chainAfter = rootChain
				}
				holdsIssueList(t, database, reused, issueList(status, []string{"L", "ui"}, new("bob"), parent, wantAfter, chainAfter))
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
			holdsIssueList(t, database, after, issueList("todo", []string{"L", "ui"}, new("bob"), new("PP-1"), "1", []string{"PP-1"}))
		})
	})
	t.Run("new and unfilled stored rows", func(t *testing.T) {
		database := storetest.Open(t)
		seedIssueListOwners(t, database)
		broker := NewBroker()
		planned := commentAndIssueEventOf("PP-4")
		created := inTransaction(t, database, broker, `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		 values ('PP-4', 'PP', 4, 'New', '{"kind":"user","id":"alice"}', 'X', 'PP-1')`, false, planned)
		for _, event := range created {
			holdsIssueList(t, database, event, issueList("triage", []string{}, nil, new("PP-1"), "", nil))
		}
		for _, event := range inTransaction(t, database, broker, "", false, planned) {
			holdsIssueList(t, database, event, issueList("triage", []string{}, nil, new("PP-1"), "1", []string{"PP-1"}))
		}
		for _, event := range inTransaction(t, database, broker, `delete from issue_resolved where issue_key = 'PP-3'`, false, commentAndIssueEventOf("PP-3")) {
			holdsIssueList(t, database, event, issueList("triage", []string{}, nil, nil, "", nil))
		}
		// A stored row whose chain is null, as a row stored before
		// 20261208100000_issue_resolved_ancestors holds it until the ancestry fill reaches it,
		// gives its priority and leaves the ancestors out: unknown, not an empty chain.
		for _, event := range inTransaction(t, database, broker, `update issue_resolved set ancestors = null where issue_key = 'PP-2'`, false, commentAndIssueEventOf("PP-2")) {
			holdsIssueList(t, database, event, issueList("todo", []string{"L", "ui"}, new("bob"), new("PP-1"), "1", nil))
		}
	})
	t.Run("immutable snapshot after later membership edit", func(t *testing.T) {
		database := storetest.Open(t)
		seedIssueListOwners(t, database)
		broker := NewBroker()
		first := inTransaction(t, database, broker, "", false, everyAppendPath()[:1])[0]
		later := inTransaction(t, database, broker, `update issues set status = 'done', labels = '{}', assignee = null, parent_key = 'PP-3' where key = 'PP-2'; update issues set priority = 3 where key = 'PP-3'`, true, everyAppendPath()[:1])[0]
		holdsIssueList(t, database, later, issueList("done", []string{}, nil, new("PP-3"), "", nil))
		holdsIssueList(t, database, inTransaction(t, database, broker, "", false, everyAppendPath()[:1])[0], issueList("done", []string{}, nil, new("PP-3"), "3", []string{"PP-3"}))
		holdsIssueList(t, database, first, issueList("todo", []string{"L", "ui"}, new("bob"), new("PP-1"), "1", []string{"PP-1"}))
	})
	t.Run("a chain nearest first, which a reparent of an intermediate moves for its subtree", func(t *testing.T) {
		database := storetest.Open(t)
		seedIssueListOwners(t, database)
		broker := NewBroker()
		if _, err := database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		 values ('PP-5', 'PP', 5, 'Grandchild', '{"kind":"user","id":"alice"}', 'Y', 'PP-2')`); err != nil {
			t.Fatalf("seed the grandchild: %v", err)
		}
		before := inTransaction(t, database, broker, "", false, commentAndIssueEventOf("PP-5"))
		for _, event := range before {
			holdsIssueList(t, database, event, issueList("triage", []string{}, nil, new("PP-2"), "1", []string{"PP-2", "PP-1"}))
		}
		// PP-2's reparent under PP-3 recomputes PP-2's subtree at its commit (issue_resolved's
		// update trigger), so PP-5's next event reads the moved chain, and its earlier events keep
		// the one they were written with.
		if _, err := database.Pool.Exec(t.Context(), `update issues set parent_key = 'PP-3' where key = 'PP-2'`); err != nil {
			t.Fatalf("reparent PP-2 under PP-3: %v", err)
		}
		for _, event := range inTransaction(t, database, broker, "", false, commentAndIssueEventOf("PP-5")) {
			holdsIssueList(t, database, event, issueList("triage", []string{}, nil, new("PP-2"), "null", []string{"PP-2", "PP-3"}))
		}
		for _, event := range before {
			holdsIssueList(t, database, event, issueList("triage", []string{}, nil, new("PP-2"), "1", []string{"PP-2", "PP-1"}))
		}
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
