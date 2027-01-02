package refs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAPriorityStaysPastAHiddenParent reads the priority of issues that stand below a hidden project's issues, in the role of
// requests, now and at a past time when the priority was another one. The source is named only where the reader sees it.
func TestAPriorityStaysPastAHiddenParent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values
			('RPO', 'Visible', 'alice@d.example'), ('RPH', 'Hidden', 'alice@d.example');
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
		{"a hidden source at a past time", "RPO-1", []string{"RPO"}, true, 1, ""},
		{"the same source where it is seen, at a past time", "RPO-1", []string{"RPO", "RPH"}, true, 1, "RPH-1"},
		{"a visible source above a hidden issue", "RPO-3", []string{"RPO"}, false, 3, "RPO-2"},
		{"a visible source above a hidden issue at a past time", "RPO-3", []string{"RPO"}, true, 1, "RPO-2"},
	} {
		t.Run(read.name, func(t *testing.T) {
			readCtx := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Sees: read.sees, Person: "reader@example.com"}),
				"GET /priority", []ownerrule.Rule{store.OwnerReadsIssueInheritance})
			sent := statement
			if read.atCut {
				bound, err := asof.Bind(statement, cut)
				if err != nil {
					t.Fatal(err)
				}
				sent = bound
			}
			var priority int
			var source string
			if err := request.Pool.QueryRow(readCtx, sent, read.issue).Scan(&priority, &source); err != nil {
				t.Fatal(err)
			}
			if priority != read.want || source != read.source {
				t.Errorf("%s reads priority %d from %q, want %d from %q", read.issue, priority, source, read.want, read.source)
			}
		})
	}
}

func TestAStatementThatResolvesNoPriorityIsRefused(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("a statement without IssuePriorityTerms was taken, and it would read on without the priorities above hidden parents")
		}
	}()
	ReadPastHiddenParents(`select 1`)
}
