package asof_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachReaderOfAnIssueGetsItsLastActivityAtACut has issues of an open project whose newest event up to the cut names a
// child in a private one, which a reader of the open project alone does not see. When the issue last changed, and with
// which number, is the same for each reader, and so is what a filter or an order by it finds.
func TestEachReaderOfAnIssueGetsItsLastActivityAtACut(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.exec(`insert into projects (key, name, default_assignee, visibility) values
		('OPEN', 'Open', 'alice', 'public'), ('SHUT', 'Shut', 'alice', 'private')`)
	w.exec(`insert into issues (key, project_key, number, title, created_by, created_at, rank, parent_key) values
		('OPEN-1', 'OPEN', 1, 'Unchanged after the cut', '{"kind":"user","id":"alice"}', '2026-11-01 10:00:00+00', 'a', null),
		('OPEN-2', 'OPEN', 2, 'Changed after the cut', '{"kind":"user","id":"alice"}', '2026-11-01 10:00:00+00', 'b', null),
		('OPEN-3', 'OPEN', 3, 'Without a child', '{"kind":"user","id":"alice"}', '2026-11-01 10:00:00+00', 'c', null),
		('SHUT-1', 'SHUT', 1, 'A child', '{"kind":"user","id":"alice"}', '2026-11-01 11:00:00+00', 'd', 'OPEN-1'),
		('SHUT-2', 'SHUT', 2, 'Another child', '{"kind":"user","id":"alice"}', '2026-11-01 11:00:00+00', 'e', 'OPEN-2')`)
	w.exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select e.issue_key, e.seq, e.type, '{"kind":"user","id":"alice"}', e.payload::jsonb, false, e.created_at::timestamptz from (values
			('OPEN-1', 1, 'issue.created', '{"title":"Unchanged after the cut"}', '2026-11-01 10:00:00+00'),
			('OPEN-2', 1, 'issue.created', '{"title":"Changed after the cut"}', '2026-11-01 10:00:00+00'),
			('OPEN-3', 1, 'issue.created', '{"title":"Without a child"}', '2026-11-01 10:00:00+00'),
			('OPEN-1', 2, 'child.added', '{"child_key":"SHUT-1"}', '2026-11-01 11:00:00+00'),
			('OPEN-2', 2, 'child.added', '{"child_key":"SHUT-2"}', '2026-11-01 11:30:00+00'),
			('OPEN-2', 3, 'issue.updated', '{"title":"Changed after the cut"}', '2026-11-01 14:00:00+00')
		) e (issue_key, seq, type, payload, created_at)`)
	requests := storetest.RequestAsReleased(t, w.database).Pool
	cut := mustCut(t, "2026-11-01T12:00:00Z")

	reads := func(reader string, pool *store.Pool, viewer store.Viewer, named int) {
		t.Helper()
		ctx := asof.WithCut(store.WithViewer(t.Context(), viewer), cut)
		var events int
		if err := pool.QueryRow(ctx, `select count(*) from events where type = 'child.added'`).Scan(&events); err != nil || events != named {
			t.Fatalf("%s reads %d events that name a child, want %d: %v", reader, events, named, err)
		}
		for _, read := range []struct{ name, query, want string }{
			{"the last activity of each issue", `select string_agg(i.key || ' ' || to_char(i.updated_at at time zone 'UTC', 'HH24:MI') || ' ' || i.last_seq, ', ' order by i.key)
				from issues i where i.project_key = 'OPEN'`, "OPEN-1 11:00 2, OPEN-2 11:30 2, OPEN-3 10:00 1"},
			{"the issues that changed since 10:30", `select string_agg(i.key, ', ' order by i.key)
				from issues i where i.project_key = 'OPEN' and i.updated_at >= '2026-11-01 10:30:00+00'`, "OPEN-1, OPEN-2"},
			{"the issue that changed last", `select i.key from issues i where i.project_key = 'OPEN' order by i.updated_at desc limit 1`, "OPEN-2"},
		} {
			var got string
			if err := pool.QueryRow(ctx, read.query).Scan(&got); err != nil {
				t.Errorf("%s reads %s: %v", reader, read.name, err)
			} else if got != read.want {
				t.Errorf("%s reads %s as %q, want %q", reader, read.name, got, read.want)
			}
		}
	}
	everything := store.Viewer{Person: "alice", Sees: []string{"OPEN", "SHUT"}, Open: true}
	openAlone := store.Viewer{Person: "bob", Sees: []string{"OPEN"}, Open: true}
	reads("the tables' owner", w.database.Pool, everything, 2)
	reads("a member while row security is off", requests, openAlone, 2)
	storetest.TurnRowSecurityOn(t, w.database)
	reads("a member of both projects", requests, everything, 2)
	reads("a member of the open project alone", requests, openAlone, 0)
	reads("a limited member of the open project", requests, store.Viewer{Person: "carol", Sees: []string{"OPEN"}}, 0)
}
