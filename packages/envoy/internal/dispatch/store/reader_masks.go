package store

import (
	"fmt"

	"github.com/jackc/pgx/v5"
)

// readerMaskDefinition renders the view events_reader, in which the read login sees who wrote an event of a public
// project, and an empty id for a session that is not in one. It reads events as the owner of both, so it states the
// login's own rule itself. A request may not use it: every new relation is granted to dispatch_app, and through this one
// it would read and delete events that its viewer may not see.
func readerMaskDefinition(classes RowSecurityList) (string, error) {
	session, ok := classes["agent_sessions"]
	if !ok || session.View || session.Unkeyed || session.Class != RowSecurityOwned {
		return "", fmt.Errorf("read login: immutable agent_sessions project metadata is unavailable")
	}
	predicate, err := readerPredicate(classes, "events", "e")
	if err != nil {
		return "", err
	}
	sessionKey := pgx.Identifier{"session", session.KeyColumn()}.Sanitize()
	return `create view public.events_reader with (security_barrier=true, security_invoker=false) as
		select e.id,e.issue_key,e.seq,e.type,
		pg_catalog.jsonb_build_object('kind',e.actor->>'kind','id',case
			when e.actor->>'kind'='session' and not exists (
				select 1 from public.agent_sessions session join public.projects session_project
				on session_project.key=` + sessionKey + ` and session_project.visibility='public'
				where session.id=e.actor->>'id') then ''
			else e.actor->>'id' end) as actor,
		e.created_at,e.artifact_id,e.project_key
		from public.events e where ` + predicate + `;
revoke all on public.events_reader from dispatch_app;
`, nil
}
