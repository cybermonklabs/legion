package store

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// readerMaskDefinition renders the view events_reader, in which the read login sees who wrote an event of a public
// project. It judges the agent of each event by itself: by the project that is stored for the agent, by the one on the
// event's actor, and by the one that a daemon's id names. The id is empty where one of these projects is private, and
// where no project is known; a key that no project has is no project. It reads events as the owner of both, so it states
// the login's own rule itself. A request may not use it: every new relation is granted to dispatch_app, and through this
// one it would read and delete events that its viewer may not see.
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
			when e.actor->>'kind'<>'session' and e.actor->>'id' not like '` + contracts.LegionDaemonSessionPrefix + `%' then e.actor->>'id'
			when (select bool_and(home.visibility='public') from public.projects home
				where home.key in (e.actor->>'project', (select ` + sessionKey + ` from public.agent_sessions session where session.id=e.actor->>'id'), substring(e.actor->>'id' from '^` + contracts.LegionDaemonSessionPrefix + `(.*)$')))
				then e.actor->>'id'
			else '' end) as actor,
		e.created_at,e.artifact_id,e.project_key
		from public.events e where ` + predicate + `;
do $requests$
declare
	request text;
begin
	foreach request in array array['` + RequestRole + `', 'dispatch_open'] loop
		if pg_catalog.to_regrole(request) is not null then
			execute format('revoke all on public.events_reader from %I', request);
		end if;
	end loop;
end
$requests$;
`, nil
}
