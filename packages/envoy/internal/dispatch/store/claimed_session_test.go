package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestTheSessionTitleTriggerIsTheBodyGoRenders: events_session_title, the function a migrated
// database holds, is sessionTitleFunctionBody as it renders now, word for word (whitespace aside),
// so the test it asks of an event's session is ClaimedSessionHiddenSQL, the very text
// ClaimedSessionHidden asks in Go: a change of either that ships without a migration replacing
// the function fails here. It runs as its owner with search_path pinned to pg_catalog, public.
//
// The text answers as its comment says (claimedSessionRows), read as the owner, as both of its
// readers read it, under the viewer settings each row sets. And the trigger writes by it: a titled
// event of ses_hidden, tied to the private project HIDE, writes its title on the system pool, which
// sets no viewer; it writes none under an open viewer that does not see HIDE and names ses_hidden
// in no setting; and it writes it under a viewer whose session, the one a broker token proves, is
// ses_hidden.
//
// Control: the trigger's test dropped (the body of 20261202060310), and the body check names the
// difference while the viewer that does not see HIDE moves ses_hidden's title.
func TestTheSessionTitleTriggerIsTheBodyGoRenders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	var source string
	var definer bool
	var settings []string
	if err := store.Pool.QueryRow(ctx, `
		select prosrc, prosecdef, coalesce(proconfig, '{}') from pg_proc
		where proname = 'events_session_title' and pronamespace = 'public'::regnamespace`).Scan(&source, &definer, &settings); err != nil {
		t.Fatalf("read events_session_title: %v", err)
	}
	words := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	if held, rendered := words(source), words(sessionTitleFunctionBody()); held != rendered {
		t.Errorf("events_session_title's body differs from sessionTitleFunctionBody: a migration must replace the function\nheld:     %s\nrendered: %s", held, rendered)
	}
	if !definer || !slices.Equal(settings, []string{"search_path=pg_catalog, public"}) {
		t.Errorf("events_session_title runs as its owner %t and sets %v on each of its calls, want security definer with search_path=pg_catalog, public alone", definer, settings)
	}

	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OPEN', 'Open', 'alice@example.com'), ('HIDE', 'Hide', 'alice@example.com');
		update projects set visibility = 'private' where key = 'HIDE';
		insert into session_projects (session_id, project_key) values ('ses_hidden', 'HIDE'), ('ses_open', 'OPEN')`); err != nil {
		t.Fatalf("seed the projects and the sessions' pairs: %v", err)
	}
	for _, row := range claimedSessionRows() {
		t.Run(row.name, func(t *testing.T) {
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for name, value := range row.settings {
				if _, err := tx.Exec(ctx, `select set_config($1, $2, true)`, name, value); err != nil {
					t.Fatalf("set %s: %v", name, err)
				}
			}
			var hidden bool
			if err := tx.QueryRow(ctx, `select `+ClaimedSessionHiddenSQL("$1::text"), row.session).Scan(&hidden); err != nil {
				t.Fatalf("ask ClaimedSessionHiddenSQL of %s: %v", row.session, err)
			}
			if hidden != row.hidden {
				t.Errorf("ClaimedSessionHiddenSQL(%s) = %t under %v, want %t", row.session, hidden, row.settings, row.hidden)
			}
		})
	}

	openPrivate := map[string]string{"dispatch.viewer_open": "true", "dispatch.viewer_private": "true", "dispatch.viewer_sees": "OPEN"}
	proven := map[string]string{"dispatch.viewer_open": "true", "dispatch.viewer_private": "true", "dispatch.viewer_sees": "OPEN", "dispatch.viewer_session": "ses_hidden"}
	for index, row := range []struct {
		name     string
		settings map[string]string
		written  bool
	}{
		{"the_system_pool_which_sets_no_viewer", nil, true},
		{"an_open_viewer_that_does_not_see_HIDE_and_names_the_session_in_no_setting", openPrivate, false},
		{"a_viewer_whose_own_session_is_the_session", proven, true},
	} {
		t.Run("the_trigger_under_"+row.name, func(t *testing.T) {
			if _, err := store.Pool.Exec(ctx, `delete from session_titles where session_id = 'ses_hidden'`); err != nil {
				t.Fatalf("clear ses_hidden's title: %v", err)
			}
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for name, value := range row.settings {
				if _, err := tx.Exec(ctx, `select set_config($1, $2, true)`, name, value); err != nil {
					t.Fatalf("set %s: %v", name, err)
				}
			}
			if _, err := tx.Exec(ctx, `
				insert into events (project_key, seq, type, actor, payload, notify)
				values ('OPEN', $1, 'settings.repo_project.updated', '{"kind":"session","id":"ses_hidden","origin":{"session_title":"The hidden work"}}', '{}', false)
			`, index+1); err != nil {
				t.Fatalf("append a titled event of ses_hidden: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the event: %v", err)
			}
			var titled int
			if err := store.Pool.QueryRow(ctx, `select count(*) from session_titles where session_id = 'ses_hidden' and title = 'The hidden work'`).Scan(&titled); err != nil {
				t.Fatalf("read ses_hidden's title: %v", err)
			}
			if got := titled == 1; got != row.written {
				t.Errorf("a titled event of ses_hidden committed under %v wrote its title: %t, want %t", row.settings, got, row.written)
			}
		})
	}
}

// claimedSessionRow is one answer of ClaimedSessionHiddenSQL: the session it is asked of, under the
// viewer settings a transaction sets, and whether the session is hidden.
type claimedSessionRow struct {
	name     string
	settings map[string]string
	session  string
	hidden   bool
}

// claimedSessionRows are the answers of ClaimedSessionHiddenSQL over ses_hidden, tied to the
// private project HIDE, ses_open, tied to the public project OPEN, and ses_none, tied to no project.
func claimedSessionRows() []claimedSessionRow {
	open := map[string]string{"dispatch.viewer_open": "true", "dispatch.viewer_private": "true", "dispatch.viewer_sees": "OPEN"}
	with := func(base map[string]string, name, value string) map[string]string {
		settings := map[string]string{name: value}
		for key, held := range base {
			if key != name {
				settings[key] = held
			}
		}
		return settings
	}
	return []claimedSessionRow{
		{"a_transaction_with_no_viewer", nil, "ses_hidden", false},
		{"an_open_viewer_that_does_not_see_HIDE", open, "ses_hidden", true},
		{"an_open_viewer_and_a_session_tied_to_a_public_project", open, "ses_open", false},
		{"an_open_viewer_and_a_session_tied_to_no_project", open, "ses_none", false},
		{"an_open_viewer_whose_own_session_it_is", with(open, "dispatch.viewer_session", "ses_hidden"), "ses_hidden", false},
		{"an_open_viewer_of_another_session", with(open, "dispatch.viewer_session", "ses_other"), "ses_hidden", true},
		{"a_viewer_that_sees_HIDE", with(open, "dispatch.viewer_sees", "OPEN,HIDE"), "ses_hidden", false},
		{"an_open_viewer_while_no_project_is_private", with(open, "dispatch.viewer_private", "false"), "ses_hidden", false},
		{"a_limited_viewer_that_does_not_see_the_public_project", with(with(open, "dispatch.viewer_open", "false"), "dispatch.viewer_sees", ""), "ses_open", true},
	}
}
