<<<<<<< HEAD
package store

import "testing"

func TestProjectControllerStatusBackfillPreservesBindingsAndManualClears(t *testing.T) {
	t.Parallel()
	const version = 20261221121234
	ctx := t.Context()
	st := openMigratedTestStore(t, version-1)
	if _, err := st.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values
			('ACTIVE', 'Active controller', 'alice@d.example'),
			('CLEAR', 'Manually cleared controller', 'alice@d.example');
		insert into project_controllers (project_key, session, written_at, publication_revision, published_session) values
			('ACTIVE', 'old', now(), 2, 'old'),
			('CLEAR', null, now(), 3, 'cleared');
	`); err != nil {
		t.Fatalf("seed the old controller bindings: %v", err)
	}
	migrateThrough(t, st, version)
	requireBindings := func(project, wantActive, wantIntent string) {
		t.Helper()
		var active, intent string
		if err := st.Pool.QueryRow(ctx, `
			select coalesce(status_session, ''), coalesce(published_status_session, '')
			from project_controllers where project_key = $1
		`, project).Scan(&active, &intent); err != nil {
			t.Fatal(err)
		}
		if active != wantActive || intent != wantIntent {
			t.Fatalf("%s: status binding %q, last intent %q; want %q, %q", project, active, intent, wantActive, wantIntent)
		}
	}
	requireBindings("ACTIVE", "old", "old")
	requireBindings("CLEAR", "", "cleared")
}
||||||| 51a11bc9573c
=======
package store

import "testing"

func TestProjectControllerStatusBackfillPreservesBindingsAndManualClears(t *testing.T) {
	t.Parallel()
	const version = 20261221234500
	ctx := t.Context()
	st := openMigratedTestStore(t, version-1)
	if _, err := st.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values
			('ACTIVE', 'Active controller', 'alice@d.example'),
			('CLEAR', 'Manually cleared controller', 'alice@d.example');
		insert into project_controllers (project_key, session, written_at, publication_revision, published_session) values
			('ACTIVE', 'old', now(), 2, 'old'),
			('CLEAR', null, now(), 3, 'cleared');
	`); err != nil {
		t.Fatalf("seed the old controller bindings: %v", err)
	}
	migrateThrough(t, st, version)
	requireBindings := func(project, wantActive, wantIntent string) {
		t.Helper()
		var active, intent string
		if err := st.Pool.QueryRow(ctx, `
			select coalesce(status_session, ''), coalesce(published_status_session, '')
			from project_controllers where project_key = $1
		`, project).Scan(&active, &intent); err != nil {
			t.Fatal(err)
		}
		if active != wantActive || intent != wantIntent {
			t.Fatalf("%s: status binding %q, last intent %q; want %q, %q", project, active, intent, wantActive, wantIntent)
		}
	}
	requireBindings("ACTIVE", "old", "old")
	requireBindings("CLEAR", "", "cleared")
}
>>>>>>> 3cb3e25b5c220036f22fe68ba282f8caece6c965
