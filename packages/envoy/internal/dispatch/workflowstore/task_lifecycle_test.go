package workflowstore

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTaskLifecycleSnapshot(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const issue, parent = "LEG-2", "LEG-1"
	seedIssues(t, db.Pool, "LEG", seededIssue{parent, "todo", nil}, seededIssue{issue, "todo", nil})
	person := model.Actor{Kind: "user", ID: "person"}
	controller := model.Actor{Kind: "session", ID: "controller"}
	session := model.Actor{Kind: "session", ID: "worker"}
	type event struct {
		kind    string
		actor   model.Actor
		payload map[string]any
	}
	move := func(actor model.Actor, role, status, parent string) event {
		return event{"issue.updated", actor, map[string]any{"status": status, "changed": []string{"status"}, "status_role": role, "parent": parent, "labels": []string{"legion"}}}
	}
	stamp := func(actor model.Actor, seq int64, remove bool) event {
		payload := map[string]any{"status": "todo", "todo_after_stop": seq}
		if remove {
			payload["legion_label_change"] = "removed"
		}
		return event{"issue.updated", actor, payload}
	}
	stop := move(person, "", "backlog", "")
	stop.payload["cause"] = map[string]any{"issue": parent, "reason": "park the work"}
	sessionStop := move(session, "", "backlog", "")
	personTodo := move(person, "", "todo", "")
	personTodo.payload["labels"] = []string{"LEGION"}
	unlabelledBacklog := move(person, "", "backlog", "")
	unlabelledBacklog.payload["labels"] = []string{}
	unlabelledTodo := move(person, "", "todo", "")
	unlabelledTodo.payload["labels"] = []string{}
	controllerTodo := move(controller, "controller", "todo", "")
	daemonTodo := move(daemon, "", "todo", "")
	linkedDaemonTodo := move(daemon, "", "todo", parent)
	childTodo := move(controller, "controller", "todo", parent)
	foreignTodo := move(controller, "controller", "todo", "OTHER-1")
	managerPark := move(session, "managing_parent", "backlog", parent)
	explicit := event{"issue.updated", person, map[string]any{"status": "backlog", "status_rights": true, "parent": parent}}
	sessionTodo := move(session, "", "todo", parent)
	ancestor := event{"issue.stopped", person, map[string]any{"by": parent, "by_seq": 14, "cause": "backlog"}}
	remove := event{"issue.updated", person, map[string]any{"status": "in_progress", "legion_label_change": "removed"}}
	add := event{"issue.updated", person, map[string]any{"status": "in_progress", "legion_label_change": "added", "labels": []string{"legion"}}}
	removeAtTodo := event{"issue.updated", person, map[string]any{"status": "todo", "legion_label_change": "removed"}}
	relabelAtBacklog := move(person, "", "backlog", "")
	relabelAtBacklog.payload["legion_label_change"] = "added"
	cancel := event{"issue.closed", person, map[string]any{"status": "done", "close": map[string]any{"disposition": "cancelled"}}}
	verified := event{"issue.closed", person, map[string]any{"status": "done", "parent": parent, "closed_at": "2026-01-01T00:00:00Z",
		"close": map[string]any{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"}}}
	linkedTodo := move(person, "", "todo", parent)
	linkedTodo.payload["changed"] = []string{"status", "closed_at"}
	for _, tc := range []struct {
		name                                string
		events                              []event
		last, held, holdSeq, resumed, proof int64
		clears                              int64
		unattributed                        int64
		by, cause, holder                   string
		sourceSeq                           int64
		hidden, explicit, unowned           bool
		bound                               bool
		resumeInView                        bool
		tree                                string
		close, todo                         int64
	}{
		{name: "no stop", events: []event{personTodo}},
		{name: "standing stop", events: []event{stop}, last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "person resumes a root", events: []event{stop, personTodo}, last: 1, resumed: 2, clears: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "controller Todo leaves a root stopped", events: []event{stop, controllerTodo}, last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "the daemon's Todo leaves a reference without clearing the root's hold", events: []event{stop, daemonTodo}, last: 1, held: 1, holdSeq: 1, unattributed: 2, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "the daemon's Todo of a plain-linked issue leaves the ancestor hold", events: []event{ancestor, linkedDaemonTodo},
			last: 1, held: 1, holdSeq: 1, by: parent, sourceSeq: 14, cause: "backlog"},
		{name: "verified close and Todo of a plain-linked root", events: []event{verified, linkedTodo}, close: 1, todo: 2},
		{name: "only the newest unattributed Todo is kept", events: []event{stop, daemonTodo, move(session, "", "in_progress", ""), daemonTodo}, last: 1, held: 1, holdSeq: 1, unattributed: 4, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "a later controller Todo supersedes a daemon Todo without lifting the hold",
			events: []event{stop, daemonTodo, move(session, "", "in_progress", ""), controllerTodo},
			last:   1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "later stop discards the unattributed Todo", events: []event{stop, daemonTodo, stop}, last: 3, held: 1, holdSeq: 3, by: issue, sourceSeq: 3, cause: "backlog"},
		{name: "person's Todo clears the unattributed Todo and the hold", events: []event{stop, daemonTodo, personTodo}, last: 1, resumed: 3, clears: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "another session's Todo leaves no reference", events: []event{stop, move(session, "", "todo", "")}, last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "controller resumes a child", events: []event{ancestor, childTodo}, tree: parent, bound: true, last: 1, resumed: 2, clears: 1, by: parent, sourceSeq: 14, cause: "backlog"},
		{name: "controller cannot resume a root with a same-project parent", events: []event{stop, childTodo}, tree: issue,
			last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "controller cannot resume a root with a foreign-project parent", events: []event{stop, foreignTodo}, tree: issue,
			last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "person hold survives a later parent stop", events: []event{stop, ancestor}, last: 2, held: 1, holdSeq: 2, holder: person.ID, by: parent, sourceSeq: 14, cause: "backlog"},
		{name: "person hold survives a later session stop", events: []event{stop, move(session, "", "in_progress", ""), sessionStop},
			last: 3, held: 1, holdSeq: 3, holder: person.ID, by: issue, sourceSeq: 3, cause: "backlog"},
		{name: "person resumes beneath hidden parent", events: []event{ancestor, personTodo}, last: 1, resumed: 2, clears: 1, cause: "backlog", hidden: true},
		{name: "label added leaves its removal standing", events: []event{remove, add}, last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "label_removed"},
		{name: "person Todo after relabel", events: []event{remove, add, personTodo}, last: 1, resumed: 3, clears: 1, by: issue, sourceSeq: 1, cause: "label_removed"},
		{name: "an unlabelled Backlog and Todo leave the original label stop standing",
			events: []event{remove, unlabelledBacklog, unlabelledTodo, add},
			last:   1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "label_removed"},
		{name: "a fresh stamped Todo clears the original stop after relabel",
			events: []event{remove, unlabelledBacklog, unlabelledTodo, add, stamp(person, 1, false)},
			last:   1, resumed: 5, proof: 1, clears: 1, by: issue, sourceSeq: 1, cause: "label_removed"},
		{name: "a fresh stamped Todo clears the Backlog stop that restores the label",
			events: []event{removeAtTodo, relabelAtBacklog, controllerTodo, stamp(person, 2, false)},
			last:   2, resumed: 4, proof: 2, clears: 2, resumeInView: true, by: issue, sourceSeq: 2, cause: "backlog"},
		{name: "two stops with a Todo between them", events: []event{stop, personTodo, stop}, last: 3, held: 3, holdSeq: 3, resumed: 2, clears: 1, by: issue, sourceSeq: 3, cause: "backlog"},
		{name: "same-status Todo without stamp", events: []event{stop, controllerTodo, {"issue.updated", person, map[string]any{"status": "todo"}}}, last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "person stamp for standing stop", events: []event{stop, controllerTodo, stamp(person, 1, false)}, last: 1, resumed: 3, proof: 1, clears: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "person stamp for older stop", events: []event{stop, personTodo, stop, controllerTodo, stamp(person, 1, false)}, last: 3, held: 3, holdSeq: 3, resumed: 2, clears: 1, by: issue, sourceSeq: 3, cause: "backlog"},
		{name: "a later notice raises the stamp requirement", events: []event{stop, ancestor, stamp(person, 1, false)}, last: 2, held: 1, holdSeq: 2, holder: person.ID, by: parent, sourceSeq: 14, cause: "backlog"},
		{name: "stamp and label removal", events: []event{stop, controllerTodo, stamp(person, 1, true)}, last: 3, held: 1, holdSeq: 3, holder: person.ID, by: issue, sourceSeq: 3, cause: "label_removed"},
		{name: "session stamp", events: []event{stop, controllerTodo, stamp(session, 1, false)}, last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "cancelled close", events: []event{cancel}, last: 1, held: 1, holdSeq: 1, by: issue, sourceSeq: 1, cause: "cancelled"},
		{name: "ancestor stop after a Todo", events: []event{stop, personTodo, ancestor}, last: 3, held: 3, holdSeq: 3, resumed: 2, clears: 1, by: parent, sourceSeq: 14, cause: "backlog"},
		{name: "person takes over a session's hold", events: []event{sessionStop, remove, ancestor}, last: 3, held: 2, holdSeq: 3, holder: person.ID, by: parent, sourceSeq: 14, cause: "backlog"},
		{name: "ancestor ends the session's ability to resume", events: []event{sessionStop, ancestor, move(session, "", "in_progress", ""), sessionStop, sessionTodo},
			bound: true, last: 4, held: 1, holdSeq: 4, by: issue, sourceSeq: 4, unowned: true, cause: "backlog"},
		{name: "managing parent parks a child without a hold", events: []event{managerPark}, bound: true, last: 1, by: issue, sourceSeq: 1, cause: "backlog"},
		{name: "explicit stop while parked", events: []event{managerPark, explicit}, bound: true, last: 2, held: 2, holdSeq: 2, by: issue, sourceSeq: 2, cause: "backlog", explicit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if tc.tree != "" {
				if _, err := tx.Exec(ctx, `insert into legion_observations (project, issue_key, field, value)
					values ('LEG', $1, 'tree', to_jsonb($2::text))`, issue, tc.tree); err != nil {
					t.Fatal(err)
				}
			}
			ids := []int64{0}
			for i, e := range tc.events {
				var id int64
				if err := tx.QueryRow(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
					values ($1, $2, $3, $4, $5, false) returning id`, issue, i+1, e.kind, e.actor, e.payload).Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			got, err := ReadTaskLifecycle(ctx, tx, issue, tc.bound, func(key string) bool { return key != parent || !tc.hidden })
			if err != nil {
				t.Fatal(err)
			}
			check := func(name string, e *report.TaskLifecycleEvent, seq int64) {
				t.Helper()
				if seq == 0 && e != nil || seq != 0 && (e == nil || e.Seq != seq || e.ID != ids[seq]) {
					t.Fatalf("%s = %+v, want sequence %d and ID %d", name, e, seq, ids[seq])
				}
			}
			check("last", got.Last, tc.last)
			check("holding", got.Holding, tc.held)
			check("resumed", got.Resumed, tc.resumed)
			if todo := got.UnattributedTodo; tc.unattributed == 0 && todo != nil ||
				tc.unattributed != 0 && (todo == nil || todo.Seq != tc.unattributed || todo.ID != ids[tc.unattributed]) {
				t.Fatalf("unattributed Todo = %+v, want sequence %d and ID %d", todo, tc.unattributed, ids[tc.unattributed])
			}
			if tc.close > 0 {
				fact := got.Readmission
				if fact == nil || !fact.CloseWasRoot || fact.Close == nil || fact.Close.ID != ids[tc.close] ||
					fact.CloseClear == nil || fact.CloseClear.ID != ids[tc.todo] || fact.Todo == nil || fact.Todo.ID != ids[tc.todo] {
					t.Fatalf("want root close %d and Todo %d, got %+v", ids[tc.close], ids[tc.todo], fact)
				}
			}
			if got.HoldSeq != tc.holdSeq || got.Last != nil && (got.Last.By != tc.by || got.Last.BySeq != tc.sourceSeq || got.Last.Cause != tc.cause) ||
				got.Resumed != nil && (got.Resumed.StopProof != tc.proof || got.Resumed.ClearsSeq != tc.clears) ||
				tc.hidden && (got.Last.Actor.ID != "" || got.Resumed.Actor.ID != person.ID || got.Resumed.By != "") {
				t.Fatalf("last = %+v, holding sequence = %d, resumed = %+v", got.Last, got.HoldSeq, got.Resumed)
			}
			if tc.resumeInView {
				var resumes bool
				err := tx.QueryRow(ctx, `select not stops_work from workflow_task_issue_lifecycle
					where issue_key = $1 and id = $2`, issue, ids[tc.resumed]).Scan(&resumes)
				if err != nil || !resumes {
					t.Fatalf("the launch view must also resume on event %d: resumes=%t, %v", ids[tc.resumed], resumes, err)
				}
			}
			if got.Resumed != nil && tc.events[tc.resumed-1].payload["labels"] != nil && !got.Resumed.Labeled {
				t.Fatalf("the resumed issue lost its Legion label: %+v", got.Resumed)
			}
			if tc.holder != "" && got.Holding.Actor.ID != tc.holder {
				t.Fatalf("the hold names the wrong actor: %+v, want %s", got.Holding, tc.holder)
			}
			if tc.unowned && got.Holding.Actor.ID != "" {
				t.Fatalf("a session can still clear the hold: %+v", got.Holding)
			}
			if got.Last != nil && got.Last.ExplicitStop != tc.explicit {
				t.Fatalf("the explicit-stop flag was %t, want %t", got.Last.ExplicitStop, tc.explicit)
			}
		})
	}
}
