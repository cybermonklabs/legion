package asof

import "github.com/sjawhar/envoy/internal/dispatch/model"

// OpenAsksOfIssues selects, by issue_key, how many asks of the issues that the select issues gives were open at the cut, as
// total. It takes the events of all of these asks from one call of dispatch_ask_state_event_keys: a row policy keeps a
// condition on an event's payload out of the indexes of events, and the function searches them as their owner. Each ask is
// then looked up by its issue and each event by its id (offset 0), however many the planner expects.
func OpenAsksOfIssues(issues, cut string) string {
	return `with asked as materialized (
			select named.key as issue_key, a.id::text as id
			from (` + issues + `) named(key)
			cross join lateral (select one.id from public.asks one where one.issue_key = named.key offset 0) a
		)
		select asked.issue_key, count(*) as total
		from asked
		join (
			select distinct on (e.ask_id) e.ask_id, e.state
			from public.dispatch_ask_state_event_keys(array(select id from asked)) own
			cross join lateral (
				select one.id, one.payload->>'id' as ask_id, coalesce(one.payload->>'state', 'open') as state
				from public.events one where one.id = own.id and one.created_at <= ` + cut + ` offset 0
			) e
			order by e.ask_id, e.id desc
		) newest on newest.ask_id = asked.id
		where ` + model.AskRowOpenOf(`newest`) + `
		group by asked.issue_key`
}

// IssuesNamingParents selects each issue, as candidate_key, that an event up to the cut puts below an issue of the select
// parents, as parent_key. It is IssuesNamingParent for many parents at once, through dispatch_issue_parent_event_keys
// (OpenAsksOfIssues says why).
func IssuesNamingParents(parents, cut string) string {
	return `select distinct e.parent_key, e.candidate_key
			from public.dispatch_issue_parent_event_keys(array(` + parents + `), ` + cut + `) named
			cross join lateral (
				select one.payload->>'parent' as parent_key, one.issue_key as candidate_key
				from public.events one where one.id = named.id offset 0
			) e`
}
