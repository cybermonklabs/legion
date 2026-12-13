package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestARequestWriteKeepsHiddenAncestorMembershipAndStoredFields exercises the real issue and event writes.
// The writer sees PUB but not its ancestor in PRIV. The owner still stores the full membership and
// fields, the rank among them.
func TestARequestWriteKeepsHiddenAncestorMembershipAndStoredFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openMigratedTestStore(t, latestVersion)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := system.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed the priority fields fixture: %v", err)
		}
	}
	made := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('carol@example.com', 'full')`)
	exec(`insert into projects (key, name, default_assignee, visibility)
		values ('PUB', 'Public', 'alice@example.com', 'public'), ('PRIV', 'Private', 'alice@example.com', 'private')`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by)
		values ('PUB-1', 'PUB', 1, 'Visible writer target', 'm', '{"kind":"user","id":"alice@example.com"}'),
		       ('PRIV-1', 'PRIV', 1, 'Hidden ancestor', 'm', '{"kind":"user","id":"alice@example.com"}')`)
	exec(`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', 'PRIV-1', 'advances', 'priority', 'fields-hidden-ancestor', now(), '{"kind":"user","id":"alice@example.com"}', 0, true)`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PUB-2', 'PUB', 2, 'Public child of a private ancestor', 'm', '{"kind":"user","id":"alice@example.com"}', 'PRIV-1')`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PUB-3', 'PUB', 3, 'Another public child of the private ancestor', 'm', '{"kind":"user","id":"alice@example.com"}', 'PRIV-1')`)
	exec(`update issues set parent_key = 'PUB-2' where key = 'PUB-1'`)

	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(request.Close)
	viewed := WithViewer(ctx, seesPublic)
	var role string
	var hidden, visible, members int
	if err := request.QueryRow(viewed, `select current_user::text,
		(select count(*) from issues where key = 'PRIV-1'),
		(select count(*) from issues where key = 'PUB-2'),
		(select count(*) from priority_members)`).Scan(&role, &hidden, &visible, &members); err != nil {
		t.Fatal(err)
	}
	if role != requestRole || hidden != 0 || visible != 1 || members != 0 {
		t.Fatalf("request role=%s hidden ancestor=%d visible child=%d stored members=%d, want dispatch_app, 0, 1, 0", role, hidden, visible, members)
	}

	closed := made.Add(10 * time.Minute)
	newest := made.Add(20 * time.Minute)
	tx, err := request.Begin(viewed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(viewed) }()
	if _, err := tx.Exec(viewed, `update issues
		set status = 'testing', claimed_by = '{"kind":"session","id":"fields-writer"}', claimed_at = $1, closed_at = $1
		where key = 'PUB-1'`, closed); err != nil {
		t.Fatalf("write the child's status, claim and close: %v", err)
	}
	if _, err := tx.Exec(viewed, `insert into events (issue_key, seq, type, actor, payload, created_at, notify)
		values ('PUB-1', 100, 'issue.updated', '{"kind":"user","id":"carol@example.com"}', '{}', $1, false)`, newest); err != nil {
		t.Fatalf("append the child's newest event: %v", err)
	}
	if _, err := tx.Exec(viewed, `update issues set last_seq = 100, last_event_at = $1, last_event_at_seq = 100 where key = 'PUB-1'`, newest); err != nil {
		t.Fatalf("write the child's newest-event pair: %v", err)
	}
	if _, err := tx.Exec(viewed, `update issues set rank = 'n' where key = 'PUB-1'`); err != nil {
		t.Fatalf("write the child's rank: %v", err)
	}
	if err := tx.Commit(viewed); err != nil {
		t.Fatalf("commit the request writes and their deferred triggers: %v", err)
	}

	var fieldsMatch bool
	var held string
	if err := system.Pool.QueryRow(ctx, `select
		(project_key, status, closed_at, claimed, last_seq, last_event_at, last_event_at_seq, rank, own, inherited)
			is not distinct from ('PUB'::text, 'testing'::text, $1::timestamptz, true, 100, $2::timestamptz, 100::bigint, 'n'::text, false, true),
		row_to_json(m)::text
		from priority_members m where priority_id = 'fields-hidden-ancestor' and issue_key = 'PUB-1'`, closed, newest).
		Scan(&fieldsMatch, &held); err != nil {
		t.Fatalf("read the child's member row as the owner: %v", err)
	}
	if !fieldsMatch {
		t.Errorf("the stored child has stale fields or lost hidden-ancestor membership: %s", held)
	}
	// An inserted descendant fires the recompute, whose climb must still read PRIV-1.
	if tag, err := request.Exec(viewed, `insert into issues (key, project_key, number, title, rank, created_by, parent_key)
		values ('PUB-4', 'PUB', 4, 'New public descendant', 'm', '{"kind":"user","id":"carol@example.com"}', 'PUB-3')`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("insert PUB-4 under PUB-3: %v, rows=%d, want 1", err, tag.RowsAffected())
	}
	var fullMembership int
	if err := system.Pool.QueryRow(ctx, `select count(*) from priority_members
		where priority_id = 'fields-hidden-ancestor' and issue_key in ('PRIV-1', 'PUB-1', 'PUB-2', 'PUB-3', 'PUB-4')`).Scan(&fullMembership); err != nil {
		t.Fatal(err)
	}
	if fullMembership != 5 {
		t.Errorf("the owner reads %d member rows, want the hidden ancestor and all four visible descendants", fullMembership)
	}
}

// priorityFieldWritersVersion is 20261206095646_row_security_priority_field_writers. It restores
// owner execution, with search_path pinned, to the functions the stored-fields and stored-order
// migrations replaced or made. It sorts after the stored order's index
// (priorityMembersOrderIndexVersion), since it restates the recompute 20261206095642 replaced.
const priorityFieldWritersVersion = 20261206095646

// TestThePriorityFieldsUpgradeKeepsFunctionSecurity compares the old release's catalog with the upgraded catalog.
// Lock-only helpers stay invoker. Projection writers run as the owner, with the bodies the
// stored-fields and stored-order migrations gave them.
func TestThePriorityFieldsUpgradeKeepsFunctionSecurity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := ruleProjectMigrations(t)
	migrations, err := pgmigrate.LoadBuilt(set.Base, "migrations")
	if err != nil {
		t.Fatalf("load the baseline's migration boundaries: %v", err)
	}
	admin := adminDatabaseURL(t)
	ladder := newTemplateLadder(func(*testing.T) []pgmigrate.Migration { return migrations })
	t.Cleanup(func() {
		if err := ladder.dropAll(admin); err != nil {
			t.Errorf("drop the priority security boundary templates: %v", err)
		}
	})
	openAt := func(version int) *Store {
		return openDatabaseCopy(t, admin, "dispatch_test_"+randomDatabaseSuffix(t), ladder.template(t, admin, version))
	}
	before := migrationBefore(t, priorityMembersTwinVersion)
	previous := openAt(before)
	// The old release ran neither the stored fields' migrations (priorityMembersTwinVersion to
	// inFlightIndexVersion) nor the stored order's and the restoration (priorityMembersOrderVersion
	// to priorityFieldWritersVersion). The two fill tables have no function. Include them so the
	// current role migration can revoke their grants.
	// Every function and function grant in this fixture is still the old release's.
	applied := func(version int) bool {
		switch {
		case version >= priorityMembersTwinVersion && version <= inFlightIndexVersion:
			return version == priorityMembersFieldsFillVersion
		case version >= priorityMembersOrderVersion && version <= priorityFieldWritersVersion:
			return version == priorityMembersOrderFillVersion
		}
		return true
	}
	for _, migration := range migrations {
		if migration.Version <= before || !applied(migration.Version) {
			continue
		}
		if err := previous.applyMigration(ctx, migrations, migration); err != nil {
			t.Fatalf("apply the old release's migration %s: %v", migration.Name, err)
		}
	}
	// The migration right before the restoration is the stored order's index, so this schema holds
	// every function the stored-fields and stored-order migrations left before the restoration.
	unrestored := openAt(migrationBefore(t, priorityFieldWritersVersion))
	restored := openAt(latestVersion)
	current := openMigratedTestStore(t, latestVersion)
	type catalogRow struct {
		present bool
		definer bool
		config  string
		acl     string
		body    string
	}
	read := func(t *testing.T, phase string, database *Store, name string) catalogRow {
		t.Helper()
		var row catalogRow
		if err := database.Pool.QueryRow(ctx, `select p.oid is not null, coalesce(p.prosecdef, false),
			coalesce(array_to_string(p.proconfig, ', '), ''), coalesce(p.proacl::text, '<default PUBLIC EXECUTE>'), coalesce(p.prosrc, '')
			from (select to_regproc('public.' || $1) as oid) named left join pg_proc p on p.oid = named.oid`, name).
			Scan(&row.present, &row.definer, &row.config, &row.acl, &row.body); err != nil {
			t.Fatalf("read %s's %s catalog: %v", name, phase, err)
		}
		t.Logf("%s: %s present=%t prosecdef=%t proconfig=%q proacl=%s", phase, name, row.present, row.definer, row.config, row.acl)
		return row
	}
	ownerRunSettings := strings.Join(reviewedOwnerRunSettings, ", ")
	for _, name := range []string{
		"priority_members_mark_exclusive", "priority_members_lock_shared", "priority_members_trigger_lock",
		"priority_members_recompute", "issues_priority_members_delete", "issues_priority_members_fields",
		"issues_priority_members_pair", "issues_priority_members_rank", "events_session_title",
	} {
		t.Run(name, func(t *testing.T) {
			reviewed, ok := reviewedFunctionSecurity[name]
			if !ok {
				t.Fatalf("%s has no entry in reviewedFunctionSecurity", name)
			}
			old := read(t, "before stored fields", previous, name)
			fields := read(t, "before restoration", unrestored, name)
			held := read(t, "final", current, name)
			restoration := read(t, "after restoration", restored, name)
			config := ""
			if reviewed.definer {
				config = ownerRunSettings
			}
			if !held.present || held.definer != reviewed.definer || held.config != config {
				t.Errorf("%s: present=%t prosecdef=%t proconfig=%q, want present, prosecdef=%t proconfig=%q", name, held.present, held.definer, held.config, reviewed.definer, config)
			}
			if old.present && (held.definer != old.definer || held.config != old.config || held.acl != old.acl) {
				t.Errorf("%s lost the old release's security attributes or grants", name)
			}
			if !restoration.present || restoration.definer != held.definer || restoration.config != held.config || restoration.acl != held.acl {
				t.Errorf("%s lost the restoration boundary's security attributes or grants", name)
			}
			if name != "events_session_title" && restoration.body != fields.body {
				t.Errorf("%s changed the fields migration's function body at restoration", name)
			}
			// The feature intentionally replaces priority_members_recompute to maintain
			// chain projects; every other stored-fields writer keeps its exact body on head.
			if name != "events_session_title" && name != "priority_members_recompute" && held.body != fields.body {
				t.Errorf("%s changed the fields migration's function body on head", name)
			}
		})
	}
}
