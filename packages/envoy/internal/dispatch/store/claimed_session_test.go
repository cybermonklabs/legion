package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheSessionTitleTriggerIsTheBodyGoRenders: events_session_title, the function a migrated
// database holds, is sessionTitleFunctionBody as it renders now, word for word (whitespace aside),
// so the test it asks of an event's session is ClaimedSessionHiddenSQL, the very text
// ClaimedSessionHidden asks in Go: a change of either that ships without a migration replacing
// the function fails here. It runs as its owner with search_path pinned to pg_catalog, public.
//
// The text answers as its comment says (claimedSessionRows), read as the owner, as both of its
// readers read it, under the viewer settings each row sets, in a deployment whose
// session_projects_filled holds its row. And the trigger writes by it: a titled event of
// ses_hidden, tied to the private project HIDE, writes its title on the system pool, which sets no
// viewer; it writes none under an open viewer that does not see HIDE and names ses_hidden in no
// setting; and it writes it under a viewer whose session, the one a broker token proves, is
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
		insert into session_projects (session_id, project_key) values ('ses_hidden', 'HIDE'), ('ses_open', 'OPEN');
		insert into session_projects_filled default values`); err != nil {
		t.Fatalf("seed the projects, the sessions' pairs and the fill's marker: %v", err)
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
// private project HIDE, ses_open, tied to the public project OPEN, and ses_none, tied to no project,
// in a deployment whose session_projects_filled holds its row.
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

// TestTheClaimedSessionGateHidesWhatTheSessionRuleHidesByATie: as dispatch_app, under the viewer
// of bob's personal token (a full member) and lena's personal token (a limited member whose list
// names OPEN alone), each a credential that proves no session of its own so every session a
// request names in its body is one it only claims, ClaimedSessionHidden hides each session the
// session rule (dispatch_session_visible) hides by a tie to a project the viewer does not see, or
// while that tie cannot be known, and passes each other session. The matrix crosses
// session_projects_filled without its row and with it, and no project private and HIDE private,
// over these sessions: ses_pair_open, whose pair names the public project OPEN; ses_pair_hide,
// whose pair names HIDE; ses_pair_open_other, whose pairs name OPEN and the public project OTHER
// that lena does not see; ses_listed_none, ses_listed_open and ses_listed_hide, which have no pair
// and whose listener record lists nothing, OPEN alone and HIDE; ses_unlisted, which has no pair
// and no listener record; and ses_pair_hide as the viewer's own session (dispatch.viewer_session,
// which only a broker-issued token proves). Each row states what the policy answers and what the
// gate answers, and the gate answers not the policy in every row but the expected differences
// (untied rows, the limited member's mixed seen-and-unseen-public pair, and a listener record that
// names only a seen project while no project is private), whose reasons are written beside them.
//
// Control: the gate on pairs alone (ClaimedSessionHiddenSQL without its marker and listener arms)
// fails these rows, each a session the rule hides. Under bob's viewer, with HIDE private, it passes
// every session but ses_pair_hide while the marker is absent, and ses_listed_hide while the marker
// is present. Under lena's viewer it passes ses_listed_hide in every phase but the one where the
// marker is absent and HIDE is private, and in that phase it passes every session but
// ses_pair_hide and ses_pair_open_other, whose pair in OTHER, a project she does not see, it hides.
func TestTheClaimedSessionGateHidesWhatTheSessionRuleHidesByATie(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	request, err := OpenRequestPool(ctx, store.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	t.Cleanup(request.Close)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values
			('OPEN', 'Open', 'alice@example.com'),
			('OTHER', 'Other', 'alice@example.com'),
			('HIDE', 'Hide', 'alice@example.com');
		insert into session_projects (session_id, project_key) values
			('ses_pair_open', 'OPEN'),
			('ses_pair_hide', 'HIDE'),
			('ses_pair_open_other', 'OPEN'),
			('ses_pair_open_other', 'OTHER');
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_listed_none","projects":[]},{"session_id":"ses_listed_open","projects":["OPEN"]},{"session_id":"ses_listed_hide","projects":["HIDE"]}]',
			now(), now() + interval '1 hour')`); err != nil {
		t.Fatalf("seed the projects, the sessions' pairs and the listener record: %v", err)
	}

	// untied, unseenPublicPair and listedWhilePublic are the reasons a row's gate answer differs
	// from not dispatch_session_visible.
	const (
		untied            = "an untied session carries no fact about a project the viewer does not see, so its owner sections run as for a session no row holds: the gate passes it while the policy hides it"
		unseenPublicPair  = "a pair in a project she does not see is a tie the gate hides; the session rule shows the session to her, since only an unseen private project hides it from a viewer that is not open"
		listedWhilePublic = "with no project private the session rule does not read the listener record for a viewer that is not open; the session has no pair and its record lists only a project she sees, so nothing ties it to an unseen project and the gate passes it"
	)
	type row struct {
		session         string
		own             bool
		visible, hidden bool
		why             string
	}
	for _, phase := range []struct {
		name            string
		limited         bool
		filled, private bool
		rows            []row
	}{
		{"the_marker_absent_and_no_project_private", false, false, false, []row{
			{session: "ses_pair_open", visible: true},
			{session: "ses_pair_hide", visible: true},
			{session: "ses_pair_open_other", visible: true},
			{session: "ses_listed_none", visible: true},
			{session: "ses_listed_open", visible: true},
			{session: "ses_listed_hide", visible: true},
			{session: "ses_unlisted", visible: true},
			{session: "ses_pair_hide", own: true, visible: true},
		}},
		{"the_marker_present_and_no_project_private", false, true, false, []row{
			{session: "ses_pair_open", visible: true},
			{session: "ses_pair_hide", visible: true},
			{session: "ses_pair_open_other", visible: true},
			{session: "ses_listed_none", visible: true},
			{session: "ses_listed_open", visible: true},
			{session: "ses_listed_hide", visible: true},
			{session: "ses_unlisted", visible: true},
			{session: "ses_pair_hide", own: true, visible: true},
		}},
		{"the_marker_absent_and_HIDE_private", false, false, true, []row{
			{session: "ses_pair_open", hidden: true},
			{session: "ses_pair_hide", hidden: true},
			{session: "ses_pair_open_other", hidden: true},
			{session: "ses_listed_none", hidden: true},
			{session: "ses_listed_open", hidden: true},
			{session: "ses_listed_hide", hidden: true},
			{session: "ses_unlisted", hidden: true},
			{session: "ses_pair_hide", own: true, visible: true},
		}},
		{"the_marker_present_and_HIDE_private", false, true, true, []row{
			{session: "ses_pair_open", visible: true},
			{session: "ses_pair_hide", hidden: true},
			{session: "ses_pair_open_other", visible: true},
			{session: "ses_listed_none", visible: true},
			{session: "ses_listed_open", visible: true},
			{session: "ses_listed_hide", hidden: true},
			{session: "ses_unlisted", why: untied},
			{session: "ses_pair_hide", own: true, visible: true},
		}},
		{"limited_member/the_marker_absent_and_no_project_private", true, false, false, []row{
			{session: "ses_pair_open", visible: true},
			{session: "ses_pair_hide", hidden: true},
			{session: "ses_pair_open_other", visible: true, hidden: true, why: unseenPublicPair},
			{session: "ses_listed_none", why: untied},
			{session: "ses_listed_open", why: listedWhilePublic},
			{session: "ses_listed_hide", hidden: true},
			{session: "ses_unlisted", why: untied},
			{session: "ses_pair_hide", own: true, visible: true},
		}},
		{"limited_member/the_marker_present_and_no_project_private", true, true, false, []row{
			{session: "ses_pair_open", visible: true},
			{session: "ses_pair_hide", hidden: true},
			{session: "ses_pair_open_other", visible: true, hidden: true, why: unseenPublicPair},
			{session: "ses_listed_none", why: untied},
			{session: "ses_listed_open", why: listedWhilePublic},
			{session: "ses_listed_hide", hidden: true},
			{session: "ses_unlisted", why: untied},
			{session: "ses_pair_hide", own: true, visible: true},
		}},
		{"limited_member/the_marker_absent_and_HIDE_private", true, false, true, []row{
			{session: "ses_pair_open", hidden: true},
			{session: "ses_pair_hide", hidden: true},
			{session: "ses_pair_open_other", hidden: true},
			{session: "ses_listed_none", hidden: true},
			{session: "ses_listed_open", hidden: true},
			{session: "ses_listed_hide", hidden: true},
			{session: "ses_unlisted", hidden: true},
			{session: "ses_pair_hide", own: true, visible: true},
		}},
		{"limited_member/the_marker_present_and_HIDE_private", true, true, true, []row{
			{session: "ses_pair_open", visible: true},
			{session: "ses_pair_hide", hidden: true},
			{session: "ses_pair_open_other", visible: true, hidden: true, why: unseenPublicPair},
			{session: "ses_listed_none", why: untied},
			{session: "ses_listed_open", visible: true},
			{session: "ses_listed_hide", hidden: true},
			{session: "ses_unlisted", why: untied},
			{session: "ses_pair_hide", own: true, visible: true},
		}},
	} {
		visibility, marker := "public", `delete from session_projects_filled`
		viewer := model.Viewer{Person: "bob@example.com", Open: true, Sees: []string{"HIDE", "OPEN", "OTHER"}}
		if phase.limited {
			viewer = model.Viewer{Person: "lena@example.com", Restricted: true, Sees: []string{"OPEN"}}
		}
		if phase.filled {
			marker = `insert into session_projects_filled default values`
		}
		if phase.private {
			visibility, viewer.AnyPrivate = "private", true
			if !phase.limited {
				viewer.Sees = []string{"OPEN", "OTHER"}
			}
		}
		if _, err := store.Pool.Exec(ctx, `delete from session_projects_filled`); err != nil {
			t.Fatalf("%s: empty session_projects_filled: %v", phase.name, err)
		}
		if _, err := store.Pool.Exec(ctx, marker); err != nil {
			t.Fatalf("%s: set the fill's marker: %v", phase.name, err)
		}
		if _, err := store.Pool.Exec(ctx, `update projects set visibility = $1 where key = 'HIDE'`, visibility); err != nil {
			t.Fatalf("%s: make HIDE %s: %v", phase.name, visibility, err)
		}
		for _, row := range phase.rows {
			name := phase.name + "/" + row.session
			if row.own {
				name += "_as_the_viewers_own"
			}
			t.Run(name, func(t *testing.T) {
				if row.hidden == row.visible && row.why == "" {
					t.Fatalf("the row says the gate hides %t where the policy admits %t, and gives no reason", row.hidden, row.visible)
				}
				asked := viewer
				if row.own {
					asked.Session = row.session
				}
				viewerCtx := WithViewer(ctx, asked)
				tx, err := request.Begin(viewerCtx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				var role string
				var visible bool
				if err := tx.QueryRow(viewerCtx, `select current_user::text, dispatch_session_visible($1)`, row.session).Scan(&role, &visible); err != nil {
					t.Fatalf("ask dispatch_session_visible of %s: %v", row.session, err)
				}
				if role != RequestRole {
					t.Fatalf("the request pool's transaction runs as %q, want %s", role, RequestRole)
				}
				hidden, err := ClaimedSessionHidden(viewerCtx, tx, model.Actor{Kind: "session", ID: row.session})
				if err != nil {
					t.Fatalf("ask ClaimedSessionHidden of %s: %v", row.session, err)
				}
				if visible != row.visible {
					t.Errorf("dispatch_session_visible(%s) = %t under %+v, want %t", row.session, visible, asked, row.visible)
				}
				if hidden != row.hidden {
					t.Errorf("ClaimedSessionHidden(%s) = %t where dispatch_session_visible answers %t under %+v, want %t", row.session, hidden, visible, asked, row.hidden)
				}
			})
		}
	}
}
