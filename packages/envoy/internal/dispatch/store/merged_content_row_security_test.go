package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Each new content table must hide its own rows without a handler's filter.
// Red controls: disable row security on artifact_retirements or merge_window_queues,
// respectively. Only that table's restricted-reader case must then expose PRIV.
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
	for _, table := range []string{"artifact_retirements", "merge_window_queues"} {
		if got := countRows(t, public, request, table); got != 2 {
			t.Errorf("all-public request reads %d rows of %s, want both", got, table)
		}
	}
}
