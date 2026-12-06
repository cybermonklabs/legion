package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheFillsProgressIsTheOwnersAlone (plan section 12, the row of the fill's progress): the
// record of the fill of INFRA-7591's copied projects, rule_project_fill, whose cursor can name a
// private issue's key, is the owner's alone. As dispatch_app, under each viewer below, a read of
// it answers no row, an insert is refused by the owner-only policy's with check, and an update and
// a delete change no row, while the cursor names a private issue's key; as the owner the same read
// answers every row, as the walk left it.
func TestTheFillsProgressIsTheOwnersAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// The store package's TestMain owns its migration templates and cannot import storetest
	// (which imports store). Use that harness, as the other store_test tests do, then run the
	// same copies-acting setup Open's template runs.
	database := store.OpenMigratedForTest(t)
	storetest.CopiesActing(t, database)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('HUSH', 'HUSH', 'owner@example.com', 'private')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('HUSH-1', 'HUSH', 1, 'HUSH-1', '{}', 'a')`,
		`update rule_project_fill set cursor = jsonb_build_object('key', jsonb_build_array('HUSH-1', 'blocks', 'HUSH-2')) where table_name = 'issue_links'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var rows int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from rule_project_fill`).Scan(&rows); err != nil || rows == 0 {
		t.Fatalf("the owner reads %d rows of rule_project_fill (%v), want one for each table of R1's class", rows, err)
	}
	request := storetest.Request(t, database)
	for _, viewer := range []struct {
		name   string
		viewer model.Viewer
	}{
		{"a member who sees the private project", model.Viewer{Person: "owner@example.com", Open: true, Sees: []string{"HUSH"}, AnyPrivate: true}},
		{"a full member who does not", model.Viewer{Person: "member@example.com", Open: true, AnyPrivate: true}},
		{"an open viewer while nothing is private", model.Viewer{Person: "reader@example.com", Open: true}},
		{"a person of no project", model.Viewer{Person: "outsider@example.com"}},
	} {
		viewed := store.WithViewer(ctx, viewer.viewer)
		var seen int64
		if err := request.Pool.QueryRow(viewed, `select count(*) from rule_project_fill`).Scan(&seen); err != nil {
			t.Fatalf("%s: read rule_project_fill as dispatch_app: %v", viewer.name, err)
		}
		if seen != 0 {
			t.Errorf("%s reads %d rows of rule_project_fill as dispatch_app, want none", viewer.name, seen)
		}
		_, err := request.Pool.Exec(viewed, `insert into rule_project_fill (table_name) values ('a_table_of_no_class')`)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("%s's insert into rule_project_fill as dispatch_app answered %v, want 42501 from the owner-only policy's with check", viewer.name, err)
		}
		for _, write := range []string{
			`update rule_project_fill set examined = examined + 1, cursor = '{}'`,
			`delete from rule_project_fill`,
		} {
			tag, err := request.Pool.Exec(viewed, write)
			if err != nil {
				t.Fatalf("%s: %s as dispatch_app: %v", viewer.name, write, err)
			}
			if tag.RowsAffected() != 0 {
				t.Errorf("%s's %q as dispatch_app changed %d rows of rule_project_fill, want none", viewer.name, write, tag.RowsAffected())
			}
		}
	}
	var after int64
	var key string
	if err := database.Pool.QueryRow(ctx, `select count(*), max(cursor -> 'key' ->> 0) filter (where table_name = 'issue_links') from rule_project_fill`).Scan(&after, &key); err != nil {
		t.Fatal(err)
	}
	if after != rows || key != "HUSH-1" {
		t.Errorf("the owner reads %d rows and issue_links' cursor at %q after dispatch_app's writes, want %d rows and the private issue's key HUSH-1 as before", after, key, rows)
	}
}
