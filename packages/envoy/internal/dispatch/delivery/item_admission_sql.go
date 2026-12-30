package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func pullRequestItemDecisionQuery(observed, projects, everyProject, open, bound string) string {
	const namedUnseen = `coalesce((select n.unseen from named n where n.repo = c.repo), true)`
	return `with metadata as materialized (
		select coalesce((select array_agg(distinct i.project_key order by i.project_key)
				from unnest(c.issue_keys) k(key)
				join public.issues i on i.key = k.key), '{}'::text[]) as projects,
			` + observed + ` as observed
	), decision as materialized (
		select not (` + bound + `)
				or not (m.projects <@ coalesce((` + projects + `)::text[], '{}'::text[]))
				or (c.unread and not (` + everyProject + `))
				or (m.observed and not (` + open + `) and (not c.own_claimed or c.words_unread))
				or (m.observed and c.words_unread and not (` + everyProject + `) and ` + namedUnseen + `) as hidden,
			not m.observed and not (` + everyProject + `) and (exists (` + refs.GitHubItemLinkIssueKeysSQL("c.repo", "c.number") + `) or ` + namedUnseen + `) as unknown_kind,
			m.projects
		from metadata m
	)
	select d.hidden, not d.hidden and d.unknown_kind as unobserved_kind,
		case when d.hidden or d.unknown_kind then '{}'::text[]
			when c.unread then array(select key from unnest(array['*']::text[] || d.projects) k(key) order by key collate "C")
			else d.projects end as target_project_keys,
		not d.hidden and not d.unknown_kind as admitted
	from decision d`
}

func pullRequestItemNamedSQL(observed, projects string) string {
	return `named as materialized (
		select r.repo, public.pull_request_repository_named_unseen(r.repo, (` + projects + `)::text[]) as unseen
		from (select distinct c.repo from claims c where c.words_unread or not ` + observed + `) r
	)`
}

func pullRequestItemObserved(repo, number, heads, deliveries string) string {
	return `(exists (select from public.pull_request_items i where i.repo = ` + repo + ` and i.number = ` + number + `)
				or exists (select from ` + heads + ` h where lower(h.repo) = ` + repo + ` and h.number = ` + number + `)
				or exists (select from ` + deliveries + ` d where lower(d.repo) = ` + repo + ` and d.number = ` + number + `))`
}
