package store

import (
	"fmt"
	"strings"
)

// readerFollowersSQL renders dispatch_follower_shown, which says whether the read login may know that an agent follows a
// question. An agent that writes a question, or a comment on it, follows the question from that moment, and an agent can
// make itself a follower. So the follow tells who wrote the entry, also where events_reader leaves the writer empty:
// where the agent wrote with the credential of a project that is not public. The login may read no writer, so the function runs as its owner. The login can call it for
// any agent and question too, so it says no for an agent that never followed, and for a question outside every public
// project: a no then tells nothing about a writer, and a yes nothing about a hidden question.
func readerFollowersSQL() string {
	const function = "public.dispatch_follower_shown(p_ask text, p_agent text)"
	return "create or replace function " + function + ` returns boolean
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
declare
	asked uuid := case when pg_input_is_valid(p_ask, 'uuid') then p_ask::uuid end;
begin
	return (exists (select from public.ask_followers follower where follower.ask_id = asked and follower.session_id = p_agent)
			or exists (select from public.graph_tuples follow where follow.from_kind = 'ask' and follow.from_id = p_ask
				and follow.kind = 'followed_by' and follow.to_kind = 'session' and follow.to_id = p_agent))
		and exists (select from public.asks ask join public.projects home on home.key = ask.project_key
			where ask.id = asked and home.visibility = 'public')
		and not exists (select from (
				select ask.author, ask.writer_project from public.asks ask where ask.id = asked
				union all select comment.author, comment.writer_project from public.comments comment where comment.ask_id = asked
				union all select follow.who, null from public.graph_tuples follow where follow.from_kind = 'ask' and follow.from_id = p_ask
					and follow.kind = 'followed_by' and follow.to_kind = 'session' and follow.to_id = p_agent
			) written join public.projects home on home.key in (written.author ->> 'project', written.writer_project)
			where written.author ->> 'id' = p_agent and home.visibility <> 'public');
end $$;
` + readerFunctionGrants("public.dispatch_follower_shown(text, text)")
}

// readerFunctionGrants closes owner-run functions to everybody but the read login and the dump login. The dump login may
// call them because an older grants Job can leave it the limited role, and Postgres asks for that right even where the
// policy lets it through.
func readerFunctionGrants(functions ...string) string {
	all := strings.Join(functions, ", ")
	var sql strings.Builder
	fmt.Fprintf(&sql, "revoke all on function %s from public;\ndo $grants$ begin\n", all)
	for _, login := range []string{readRole, readDumpRole} {
		fmt.Fprintf(&sql, "\tif pg_catalog.to_regrole('%[1]s') is not null then\n\t\tgrant execute on function %[2]s to %[1]s;\n\tend if;\n", login, all)
	}
	sql.WriteString("end $grants$;\n")
	return sql.String()
}

// readerFollowerPredicate leaves out each follow that dispatch_follower_shown does not let the login know: the row of the
// follower, and the link of the graph that says the same.
func readerFollowerPredicate(name string, column func(string) string) string {
	switch name {
	case "ask_followers":
		return " and public.dispatch_follower_shown(" + column("ask_id") + "::text, " + column("session_id") + ")"
	case "graph_tuples":
		return " and (" + column("kind") + " <> 'followed_by' or " + column("from_kind") + " <> 'ask' or public.dispatch_follower_shown(" + column("from_id") + ", " + column("to_id") + "))"
	}
	return ""
}
