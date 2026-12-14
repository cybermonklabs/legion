package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A handler's filter can conceal a table policy defect, so this drive reads each table directly.
func TestMergedContentTablesKeepTheirOwnersSight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openMigratedTestStore(t, latestVersion)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := system.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed merged content: %v", err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('bob@example.com', 'full'), ('carol@example.com', 'full')`)
	made := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	pub := seedRequestPoolProject(t, ctx, system, "PUB", model.ProjectPublic, "1", made)
	priv := seedRequestPoolProject(t, ctx, system, "PRIV", model.ProjectPrivate, "2", made)
	exec(`update projects set default_repo = case key when 'PUB' then 'acme/public' else 'acme/private' end`)
	exec(`insert into artifact_retirements (artifact_id) values ($1), ($2)`, pub, priv)
	exec(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1), ($2, now(), '{"kind":"user","id":"alice"}', 1)`, pub, priv)
	exec(`insert into merge_window_queues (repo, read_at, entries) values
		('acme/public', now(), '[{"number":1,"head":"public-head","position":1,"state":"QUEUED"}]'),
		('acme/private', now(), '[{"number":2,"head":"private-head","position":1,"state":"QUEUED"}]')`)
	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(request.Close)
	for _, table := range []struct{ name, statement string }{
		{"artifact_retirements", `select count(*) from artifact_retirements`},
		{"artifact_deletions", `select count(*) from artifact_deletions`},
		{"merge_window_queues", `select count(*) from merge_window_queues`},
	} {
		t.Run(table.name, func(t *testing.T) {
			if got := countRows(t, ctx, system.Pool, table.name); got != 2 {
				t.Fatalf("owner reads %d rows, want both controls", got)
			}
			for _, reader := range []struct {
				name   string
				viewer model.Viewer
				want   int
			}{
				{"full member without PRIV", model.Viewer{Person: "bob@example.com", Open: true, AnyPrivate: true, Sees: []string{"PUB"}}, 1},
				{"full member with PRIV", model.Viewer{Person: "carol@example.com", Open: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}, 2},
				{"limited member of PUB", model.Viewer{Person: "bob@example.com", Restricted: true, AnyPrivate: true, Sees: []string{"PUB"}}, 1},
			} {
				var got int
				if err := request.QueryRow(WithViewer(ctx, reader.viewer), table.statement).Scan(&got); err != nil {
					t.Fatalf("%s: %v", reader.name, err)
				}
				if got != reader.want {
					t.Errorf("%s reads %d rows, want %d", reader.name, got, reader.want)
				}
			}
		})
	}
	exec(`update projects set visibility = 'public' where key = 'PRIV'`)
	public := WithViewer(ctx, model.Viewer{Person: "bob@example.com", Open: true})
	for _, table := range []string{"artifact_retirements", "artifact_deletions", "merge_window_queues"} {
		if got := countRows(t, public, request, table); got != 2 {
			t.Errorf("all-public request reads %d rows of %s, want both", got, table)
		}
	}
}

func TestThePlanTaskIssueSchemaIsReadableUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	system := openMigratedTestStore(t, latestVersion)
	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(request.Close)
	const schemaStatement = `
		select to_jsonb(n)::text, coalesce((
			select jsonb_agg(to_jsonb(t) order by t.seq)::text
			from graph_tuples t where t.from_kind = n.kind and t.from_id = n.id
		), '[]')
		from graph_nodes n where n.kind = 'attribute' and n.id = 'plan_task/issue'`
	var wantNode, wantTuples string
	if err := system.Pool.QueryRow(ctx, schemaStatement).Scan(&wantNode, &wantTuples); err != nil {
		t.Fatalf("read the shared plan_task.issue schema as owner: %v", err)
	}
	if wantTuples == "[]" {
		t.Fatal("the owner's plan_task.issue schema has no tuples to compare")
	}
	// A viewer that is set (open, a person, a session, or one that sees a project) reads the shared
	// schema as its owner does; the viewer with none of those reads none of it (api/schema.go's
	// cataloguePool serves such a caller from the system store).
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
		hidden bool
	}{
		{"no viewer identity", model.Viewer{AnyPrivate: true}, true},
		{"limited member", model.Viewer{Person: "alice@example.com", Restricted: true, AnyPrivate: true}, false},
		{"open member", model.Viewer{Person: "bob@example.com", Open: true, AnyPrivate: true}, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			viewer := WithViewer(ctx, reader.viewer)
			var node, tuples string
			err := request.QueryRow(viewer, schemaStatement).Scan(&node, &tuples)
			if reader.hidden {
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Errorf("read the shared plan_task.issue schema = node %s, tuples %s, %v; want no row", node, tuples, err)
				}
				var visibleTuples int
				if err := request.QueryRow(viewer, `select count(*) from graph_tuples t
					where t.from_kind = 'attribute' and t.from_id = 'plan_task/issue'`).Scan(&visibleTuples); err != nil {
					t.Fatal(err)
				}
				if visibleTuples != 0 {
					t.Errorf("the request role read %d tuples of the plan_task.issue schema, want none", visibleTuples)
				}
				return
			}
			if err != nil {
				t.Fatalf("read the shared plan_task.issue schema: %v", err)
			}
			if node != wantNode || tuples != wantTuples {
				t.Errorf("request-role plan_task.issue schema differs from the owner's:\nnode: %s\nwant: %s\ntuples: %s\nwant: %s",
					node, wantNode, tuples, wantTuples)
			}
		})
	}
}
