package store

import (
	"fmt"
	"strings"
)

const agentListKeysHeader = `-- 20270101130200_agent_list_keys.up.sql: three look-ups for the lists of a person's agents.
-- Each runs as the tables' owner and gives only what the caller's policy admits. Nothing here locks a table.
--
-- dispatch_session_last_event_keys leaves out check_in.reminded, as the read of an agent's last activity does: a reminder
-- is no work of the agent that it names.
--
-- dispatch_direct_root_sessions and dispatch_direct_root_keys search comments_direct_roots, whose expressions are not
-- leakproof. The first gives the agents that a person wrote to, of those named or of all. It finds all of them in batches
-- of 64 posts that each start after the last agent of the one before, and so passes over the rest of a long conversation.
-- The second gives the person's first posts to the agents named.
`

const agentListKeysDownHeader = `-- Puts back dispatch_session_last_event_keys as 20261229080517 made it, and drops the other two. Run it only once no
-- process serves a build that calls them.
`

const directRootOfLogin = `t.direct_session_id is not null and t.reply_to is null
           and t.author->>'kind' = 'user' and lower(t.author->>'id') = login`

// RowSecurityAgentListKeysSQL renders the owner-run functions that the lists of a person's agents take their keys from.
func RowSecurityAgentListKeysSQL() (string, error) {
	lastEvents, err := sessionLastEventKeysAgain("\n         and t.type <> 'check_in.reminded'")
	if err != nil {
		return "", err
	}
	predicate, err := RowSecurityPredicate(RowSecurityClasses, "comments", "t", requestRowViewer.forFewRows())
	if err != nil {
		return "", err
	}
	root := directRootOfLogin + `
           and (not (select public.dispatch_request_role()) or (` + predicate + `))`
	batch := func(start string) string {
		return fmt.Sprintf(`(select array_agg(distinct batch.id order by batch.id) from (
        select t.direct_session_id as id
          from public.comments t
         where %s
           and %s
         order by t.direct_session_id
         limit 64) batch)`, root, start)
	}
	sessions := fmt.Sprintf(`  with recursive step as (
    select %s as agents
    union all
    select %s
      from step where step.agents is not null
  )
  select unnest(step.agents) from step
  union all
  select named.id
    from (select distinct s.id from unnest(session_ids) s(id)) named
   where exists (
        select from public.comments t
         where %s
           and t.direct_session_id = named.id
        offset 0)`, batch("session_ids is null"), batch("t.direct_session_id > step.agents[cardinality(step.agents)]"), root)
	keys := fmt.Sprintf(`  select t.id
    from public.comments t
   where %s
           and t.direct_session_id = any(session_ids)`, root)
	return agentListKeysHeader + lastEvents +
		requestReadSQL("dispatch_direct_root_sessions", "login text, session_ids text[]", "text, text[]", "table (direct_session_id text)", "", sessions) +
		requestReadSQL("dispatch_direct_root_keys", "login text, session_ids text[]", "text, text[]", "table (id uuid)", "", keys), nil
}

// RowSecurityAgentListKeysDownSQL puts back what stood before RowSecurityAgentListKeysSQL.
func RowSecurityAgentListKeysDownSQL() (string, error) {
	lastEvents, err := sessionLastEventKeysAgain("")
	return agentListKeysDownHeader + `drop function public.dispatch_direct_root_sessions(text, text[]);
drop function public.dispatch_direct_root_keys(text, text[]);
` + lastEvents, err
}

func sessionLastEventKeysAgain(leftOut string) (string, error) {
	sql, err := eventKeyFunctionsSQL(RowSecurityClasses, sessionLastEventKeys(leftOut))
	return strings.Replace(sql, "create function ", "create or replace function ", 1), err
}
