package refs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPriorityReadKeepsHiddenAncestorValueAtItsHistoricalCut(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, visibility) values
			('RPO', 'Visible', 'alice@d.example', 'public'), ('RPH', 'Hidden', 'alice@d.example', 'private');
		insert into issues (key, project_key, number, title, parent_key, priority, created_by, rank) values
			('RPH-1', 'RPH', 1, 'Hidden source', null, 3, '{"kind":"user","id":"alice"}', 'a'),
			('RPH-2', 'RPH', 2, 'Hidden intermediary', 'RPH-1', null, '{"kind":"user","id":"alice"}', 'b'),
			('RPO-1', 'RPO', 1, 'Visible child', 'RPH-2', null, '{"kind":"user","id":"alice"}', 'a');
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('RPH-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"priority":1}', false, '2026-12-24 10:00:00+00'),
			('RPH-2', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"parent":"RPH-1"}', false, '2026-12-24 10:01:00+00'),
			('RPO-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"parent":"RPH-2"}', false, '2026-12-24 10:02:00+00'),
			('RPH-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"priority":3}', false, '2026-12-24 12:00:00+00')
	`); err != nil {
		t.Fatal(err)
	}
	cut := asof.WithCut(ctx, asof.CutAt(time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)))
	for _, read := range []struct {
		name     string
		ctx      context.Context
		projects string
		want     int
		source   string
	}{
		{"present hidden source", ctx, "RPO", 3, ""},
		{"historical hidden source", cut, "RPO", 1, ""},
		{"historical visible source", cut, "RPO,RPH", 1, "RPH-1"},
	} {
		t.Run(read.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', $1, true),
				set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_person', 'alice', true),
				set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`, read.projects); err != nil {
				t.Fatal(err)
			}
			statement := `with recursive subjects as (select 'RPO-1'::text as key), ` + IssuePriorityReadTerms(read.ctx, "subjects", "priority_resolved") + `
				select priority, coalesce(source, '') from priority_resolved where key = 'RPO-1'`
			if at, atCut := asof.CutFrom(read.ctx); atCut {
				statement, err = asof.Bind(statement, at)
				if err != nil {
					t.Fatal(err)
				}
			}
			var priority int
			var source string
			if err := tx.QueryRow(ctx, statement).Scan(&priority, &source); err != nil {
				t.Fatal(err)
			}
			if priority != read.want || source != read.source {
				t.Errorf("priority=%d source=%q, want %d from %q", priority, source, read.want, read.source)
			}
			if read.name == "historical hidden source" {
				var hidden int
				if err := tx.QueryRow(ctx, `select count(*) from public.dispatch_issue_priorities_at(array['RPH-1'], '2026-12-24 11:00:00+00')`).Scan(&hidden); err != nil {
					t.Fatal(err)
				}
				if hidden != 0 {
					t.Errorf("historical helper answered %d hidden subjects", hidden)
				}
			}
		})
	}
}
