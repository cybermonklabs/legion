package refs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPriorityReadKeepsAValueFromAboveAHiddenParent(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, visibility) values
			('RPO', 'Visible', 'alice@d.example', 'public'), ('RPH', 'Hidden', 'alice@d.example', 'private');
		insert into issues (key, project_key, number, title, parent_key, priority, created_by, rank) values
			('RPH-1', 'RPH', 1, 'Hidden source', null, 3, '{"kind":"user","id":"alice"}', 'a'),
			('RPH-2', 'RPH', 2, 'Hidden intermediary', 'RPH-1', null, '{"kind":"user","id":"alice"}', 'b'),
			('RPO-1', 'RPO', 1, 'Below two hidden issues', 'RPH-2', null, '{"kind":"user","id":"alice"}', 'a'),
			('RPO-2', 'RPO', 2, 'Visible source', null, 3, '{"kind":"user","id":"alice"}', 'b'),
			('RPH-3', 'RPH', 3, 'Hidden between', 'RPO-2', null, '{"kind":"user","id":"alice"}', 'c'),
			('RPO-3', 'RPO', 3, 'Below a hidden issue', 'RPH-3', null, '{"kind":"user","id":"alice"}', 'c');
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('RPH-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"priority":1}', false, '2026-12-24 10:00:00+00'),
			('RPO-2', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"priority":1}', false, '2026-12-24 10:00:00+00'),
			('RPH-2', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"parent":"RPH-1"}', false, '2026-12-24 10:01:00+00'),
			('RPH-3', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"parent":"RPO-2"}', false, '2026-12-24 10:01:00+00'),
			('RPO-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"parent":"RPH-2"}', false, '2026-12-24 10:02:00+00'),
			('RPO-3', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"parent":"RPH-3"}', false, '2026-12-24 10:02:00+00'),
			('RPH-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"priority":3}', false, '2026-12-24 12:00:00+00'),
			('RPO-2', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"priority":3}', false, '2026-12-24 12:00:00+00')
	`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	cut := asof.CutAt(time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC))
	statement := ReadPastHiddenParents(`with recursive subjects as (select $1::text as key), ` + IssuePriorityTerms + `
		select priority, coalesce(source, '') from priority_resolved where key = $1`)
	for _, read := range []struct {
		name, issue string
		sees        []string
		atCut       bool
		want        int
		source      string
	}{
		{"a hidden source", "RPO-1", []string{"RPO"}, false, 3, ""},
		{"a hidden source at a cut", "RPO-1", []string{"RPO"}, true, 1, ""},
		{"the same source where it is seen, at a cut", "RPO-1", []string{"RPO", "RPH"}, true, 1, "RPH-1"},
		{"a visible source above a hidden issue", "RPO-3", []string{"RPO"}, false, 3, "RPO-2"},
		{"a visible source above a hidden issue at a cut", "RPO-3", []string{"RPO"}, true, 1, "RPO-2"},
	} {
		t.Run(read.name, func(t *testing.T) {
			readCtx := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Sees: read.sees, Person: "reader@example.com"}), "GET /priority", []store.OwnerRule{store.OwnerReadsIssueInheritance})
			if read.atCut {
				readCtx = asof.WithCut(readCtx, cut)
			}
			var priority int
			var source string
			if err := request.Pool.QueryRow(readCtx, statement, read.issue).Scan(&priority, &source); err != nil {
				t.Fatal(err)
			}
			if priority != read.want || source != read.source {
				t.Errorf("%s reads priority %d from %q, want %d from %q", read.issue, priority, source, read.want, read.source)
			}
		})
	}
}

func TestThePriorityFunctionOfACutAnswersNoHiddenSubject(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, visibility) values ('RPH', 'Hidden', 'alice@d.example', 'private');
		insert into issues (key, project_key, number, title, priority, created_by, rank) values
			('RPH-1', 'RPH', 1, 'Hidden source', 1, '{"kind":"user","id":"alice"}', 'a');
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('RPH-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"priority":1}', false, '2026-12-24 10:00:00+00')`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	for _, read := range []struct {
		name string
		sees []string
		want int
	}{
		{"a reader who does not see it", nil, 0},
		{"a reader who sees it", []string{"RPH"}, 1},
	} {
		t.Run(read.name, func(t *testing.T) {
			viewer := store.WithViewer(ctx, store.Viewer{Sees: read.sees, Person: "reader@example.com", Open: true})
			var answered int
			if err := request.Pool.QueryRow(viewer, `select count(*) from public.dispatch_issue_priorities_at(array['RPH-1'], '2026-12-24 11:00:00+00')`).Scan(&answered); err != nil {
				t.Fatal(err)
			}
			if answered != read.want {
				t.Errorf("the function answered %d subjects, want %d", answered, read.want)
			}
		})
	}
}
