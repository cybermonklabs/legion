package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ClaimedSessionHiddenSQL is the one test an owner section keyed on a session that the request
// only claims takes before it runs: whether the session sessionExpr names is a claimed session it
// hides from the request's viewer, which it is in the three cases below. It reads the viewer the
// transaction's settings carry (the readers of 20261128165628_row_security_functions), and it is
// read as the owner: by Go through ClaimedSessionHidden, inside the request's transaction, and by
// events_session_title, which runs as its owner, in the body sessionTitleFunctionBody renders.
// TestTheSessionTitleTriggerIsTheBodyGoRenders holds the function a migrated database holds to
// that body, so the two read this one text.
//
// A session is claimed where the request's credential did not prove it: a body actor under the
// shared token or a personal token. A broker-issued token's own session is the viewer's session
// (access.Resolve sets model.Viewer.Session from the credential's actor and from nothing a body
// names, and the request pool sends it as dispatch.viewer_session), and dispatch_session_visible
// already passes a viewer's own session, so a session that is the viewer's own is never hidden.
// The arms that answer false first, before any row is read:
//
//   - a transaction that carries no viewer settings at all, the server's own work on the system
//     pool (dispatch.viewer_open is set by every request transaction, to true or false, and by
//     nothing else), which runs as the owner and meets no policy;
//   - an open viewer of a deployment that holds no private project, which reads every row by the
//     policies' fast path (model.Viewer.ReadsEveryRow), so every open viewer reads and writes as
//     before while no project is private.
//
// Past those, a claimed session is hidden in three cases, each read from the tables the session
// rule reads and by the project rule every policy asks (dispatch_sees_project, over the viewer's
// sees):
//
//   - the deployment holds a private project and session_projects_filled has no row: until the
//     backfill writes it, a session's pairs may not yet name every project it acted in, and the
//     session rule hides every session but the viewer's own;
//   - one of its session_projects pairs names a project the viewer does not see;
//   - it has no pair, and its listener record (route_roster_session_projects.projects, under the
//     session's id) lists a project the viewer does not see.
//
// For a viewer that is not open, the second case also hides a session whose pairs name both a
// project the viewer sees and a public project the viewer does not see, failing safe where the
// session rule shows it because only an unseen private project hides it there. A session tied
// only to projects the viewer sees passes, and so does a session that nothing ties to a project:
// no pair, and no listener record or one that lists nothing. The session rule hides such a
// session from some viewers, but it carries no fact about a project the viewer does not see, so
// its owner sections run as for a session no row holds. It starts with the access package's
// marker and its own name (access.Marker), as PersonSeesProjectSQL does.
func ClaimedSessionHiddenSQL(sessionExpr string) string {
	return fmt.Sprintf(`/* project access: ClaimedSessionHiddenSQL */ coalesce(nullif(current_setting('dispatch.viewer_open', true), '') is not null
		and (%[1]s) is distinct from public.dispatch_viewer_session()
		and not (public.dispatch_viewer_open() and not public.dispatch_viewer_private())
		and ((public.dispatch_viewer_private() and not exists (
				select 1 from public.session_projects_filled
				offset 0))
			or exists (
				select 1 from public.session_projects tied
				where tied.session_id = (%[1]s) and not public.dispatch_sees_project(tied.project_key)
				offset 0)
			or (not exists (
					select 1 from public.session_projects acted
					where acted.session_id = (%[1]s)
					offset 0)
				and exists (
					select 1 from public.route_roster_session_projects listener
					cross join lateral jsonb_array_elements_text(case when jsonb_typeof(listener.projects->(%[1]s)) = 'array'
						then listener.projects->(%[1]s) else '[]'::jsonb end) as listed (project)
					where listener.id = true and not public.dispatch_sees_project(listed.project)
					offset 0))), false)`, sessionExpr)
}

// ClaimedSessionHidden reports whether actor, the actor a write's route accepted, is a session
// that ClaimedSessionHiddenSQL hides from the viewer of tx: a session the request only claims,
// tied to a project that viewer does not see, or whose ties cannot be known yet. An owner section
// keyed on that session asks it first; where it answers true, the section reads and writes none
// of that session's rows.
//
// An actor that is no session is never hidden, and neither is any actor of a transaction that
// AsOwner would not switch (switchesToOwner): a transaction of the owner, which carries no viewer,
// and one whose viewer reads every row, an open viewer while no project is private, which sends
// nothing. Every other transaction reads the test as the owner (AsOwner), in one statement: the
// session's pairs, its listener record and the fill's marker are rows its viewer need not see.
func ClaimedSessionHidden(ctx context.Context, tx pgx.Tx, actor model.Actor) (bool, error) {
	if actor.Kind != "session" || actor.ID == "" {
		return false, nil
	}
	switches, err := switchesToOwner(ctx, tx)
	if err != nil || !switches {
		return false, err
	}
	var hidden bool
	if err := AsOwner(ctx, tx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select `+ClaimedSessionHiddenSQL("$1::text"), actor.ID).Scan(&hidden)
	}); err != nil {
		return false, fmt.Errorf("store: test whether the session rule hides the write's session from its viewer by a tie: %w", err)
	}
	return hidden, nil
}

// sessionTitleFunctionBody is the body of events_session_title, the function of events'
// constraint trigger, deferred to the commit, which upserts the session_titles row of the session
// an event's actor names with the title that actor's origin carries, where that title is later
// than the stored one. It runs as its owner (security definer), as a session's own record of its
// own write. A claimed session that ClaimedSessionHiddenSQL hides from the request's viewer keeps
// its row as it is: the title is what that session already holds, which the request does not
// see, and the write it came with answers as a write of a session no row holds does.
// TestTheSessionTitleTriggerIsTheBodyGoRenders holds the migrated function to this text.
// It takes priority_members_lock_shared before the title row to keep the lock order of the issue-field triggers.
func sessionTitleFunctionBody() string {
	return `
begin
  perform public.priority_members_lock_shared();
  if ` + ClaimedSessionHiddenSQL(`new.actor->>'id'`) + ` then
    return null;
  end if;
  insert into public.session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
`
}
