package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func openRankRequestStores(t *testing.T) (system, requests *store.Pool) {
	t.Helper()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'Changed', '{"kind":"user","id":"alice"}', 'a'),
			('PUB-2', 'PUB', 2, 'Never changed', '{"kind":"user","id":"alice"}', 'b'),
			('PRIV-1', 'PRIV', 1, 'Hidden', '{"kind":"user","id":"alice"}', 'c');
		insert into delivery_rank_issue_revisions (issue_key, revision) values ('PUB-1', 41), ('PRIV-1', 97);
		insert into delivery_rank_project_revisions (project_key, revision) values ('PUB', 43), ('PRIV', 99);
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('PUB-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"rank_revision":7}', false, '2026-12-25 10:00:00+00'),
			('PUB-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"rank_revision":11}', false, '2026-12-25 12:00:00+00');
		alter table delivery_rank_issue_revisions enable row level security;
		alter table delivery_rank_project_revisions enable row level security`); err != nil {
		t.Fatalf("store revisions that no request may read from their tables: %v", err)
	}
	storetest.TurnRowSecurityOn(t, database)
	past, err := store.Open(t.Context(), database.Pool.Config().ConnString(), store.WithDecorator(asof.Decorate))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, past.Pool.Close)
	requests, err = store.OpenRequestPoolForTest(t.Context(), past.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return past.Pool, requests
}

func TestARankRevisionIsReadForTheReaderOfTheStatement(t *testing.T) {
	t.Parallel()
	system, requests := openRankRequestStores(t)
	issue := `select coalesce(string_agg(asked.key || ':' || asked.revision, ' ' order by asked.place), '') from (
		select named.key, named.place, ` + store.IssueRankRevisionOf("named.key") + ` as revision
		from unnest(array['PUB-1', 'PUB-2', 'PRIV-1']) with ordinality named (key, place)) asked`
	listed := `with subjects as (select unnest(array['PUB-1', 'PUB-2', 'PRIV-1']) as key)
		select coalesce(string_agg(asked.key || ':' || asked.revision, ' ' order by asked.place), '') from (
			select named.key, named.place, ` + store.IssueRankRevisionColumn("named.key") + ` as revision
			from (select key, row_number() over () as place from subjects) named` + store.IssueRankRevisionJoin("named.key", "subjects") + `) asked`
	project := `select coalesce(string_agg(asked.key || ':' || asked.revision, ' ' order by asked.key desc), '') from (
		select named.key, ` + store.ProjectRankRevisionOf("named.key") + ` as revision
		from unnest(array['PUB', 'PRIV']) named (key)) asked`
	member := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true})
	insider := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{"PRIV", "PUB"}, Open: true})
	for _, reader := range []struct {
		name             string
		pool             *store.Pool
		ctx              context.Context
		issues, projects string
	}{
		{"a member off the private project", requests, member, "PUB-1:41 PUB-2:0", "PUB:43"},
		{"a member of the private project", requests, insider, "PUB-1:41 PUB-2:0 PRIV-1:97", "PUB:43 PRIV:99"},
		{"the server's own work", requests, store.WithSystemWork(t.Context()), "PUB-1:41 PUB-2:0 PRIV-1:97", "PUB:43 PRIV:99"},
		{"the system pool", system, t.Context(), "PUB-1:41 PUB-2:0 PRIV-1:97", "PUB:43 PRIV:99"},
	} {
		for _, read := range []struct{ name, query, want string }{
			{"one issue at a time", issue, reader.issues}, {"a list of issues", listed, reader.issues}, {"projects", project, reader.projects},
		} {
			var got string
			if err := reader.pool.QueryRow(reader.ctx, read.query).Scan(&got); err != nil {
				t.Errorf("%s reads %s: %v", reader.name, read.name, err)
			} else if got != read.want {
				t.Errorf("%s reads %s as %q, want %q", reader.name, read.name, got, read.want)
			}
		}
	}
}

func TestARankRevisionAtACutIsTheOneOfThatTime(t *testing.T) {
	t.Parallel()
	system, requests := openRankRequestStores(t)
	cut := asof.CutAt(time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC))
	member := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true})
	read := `select ` + store.IssueRankRevisionOf("i.key") + ` from issues i where i.key = 'PUB-1'`
	listed := `with subjects as (select key from issues where key = 'PUB-1')
		select ` + store.IssueRankRevisionColumn("i.key") + ` from subjects i` + store.IssueRankRevisionJoin("i.key", "subjects")
	for _, reader := range []struct {
		name string
		pool *store.Pool
		ctx  context.Context
	}{{"a request", requests, member}, {"the system pool", system, t.Context()}} {
		for form, query := range map[string]string{"one issue": read, "a list": listed} {
			var past, present int64
			if err := reader.pool.QueryRow(asof.WithCut(reader.ctx, cut), query).Scan(&past); err != nil {
				t.Errorf("%s reads %s at the cut: %v", reader.name, form, err)
			}
			if err := reader.pool.QueryRow(reader.ctx, query).Scan(&present); err != nil {
				t.Errorf("%s reads %s now: %v", reader.name, form, err)
			}
			if past != 7 || present != 41 {
				t.Errorf("%s reads %s as %d at the cut and %d now, want 7 and 41", reader.name, form, past, present)
			}
		}
	}
}
