package asof

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var issueStateTypes = []string{"issue.created", "issue.updated", "issue.closed"}

func IssueStateTypes() []string { return slices.Clone(issueStateTypes) }

var issueClaimTypes = []string{"issue.claimed", "issue.released"}

func IssueClaimTypes() []string { return slices.Clone(issueClaimTypes) }

var (
	issueStateList = sqlList(issueStateTypes)
	issueClaimList = sqlList(issueClaimTypes)
)

func IssueStateList() string { return issueStateList }

var issuesShadowVersionText = versions.TextOf("v")

func issueStateAt(issue, cut string) string {
	return `select e.seq, e.created_at, e.payload from public.events e
			where e.issue_key = ` + issue + `.key and e.type in ` + issueStateList + `
				and e.seq = (
					select sx.seq from public.events sx
					where sx.issue_key = ` + issue + `.key and sx.type in ` + issueStateList + `
						and sx.created_at <= ` + cut + `
					order by sx.seq desc limit 1)
			limit 1`
}

func issueClaimAt(issue, state, cut string) string {
	return `(select ` + jsonValue("x.claim") + ` from (
			select ` + state + `.seq, ` + state + `.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = ` + issue + `.key and e.type in ` + issueClaimList + `
					and e.created_at <= ` + cut + `
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)`
}

// IssueReachAt is the select of the two things that send a person's words on an issue to a session, as they were at cut: the
// issue's route, and the actor that had claimed it. issue is a relation whose column key is the issue's key. An issue older
// than the event log has no state event, and its claim then stands in the events of its claims alone.
func IssueReachAt(issue, cut string) string {
	return `select state.payload->>'route' as route, ` + issueClaimAt(issue, "state", cut) + `->'actor' as claimant
		from (
			select coalesce(newest.seq, 0) as seq, newest.payload
			from (select 1) one
			left join lateral (` + issueStateAt(issue, cut) + `) newest on true
		) state`
}

func issueActivityAt(aggregate, cut string) string {
	return `(select ` + aggregate + ` from public.events e
				where e.issue_key = i.key and e.type not in ` + issueStateList + ` and e.created_at <= ` + cut + `)`
}

func issuesShadow(cut string) string {
	title := `coalesce(s.payload->>'title', '')`
	return `select i.key as key,
		i.project_key as project_key,
		i.number as number,
		` + title + ` as title,
		coalesce(s.payload->>'status', 'triage') as status,
		` + textArray(`s.payload->'labels'`) + ` as labels,
		s.payload->>'parent' as parent_key,
		s.payload->>'route' as route,
		i.created_by as created_by,
		i.created_at as created_at,
		greatest(
			` + issueActivityAt("max(e.created_at)", cut) + `,
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type in ` + issueStateList + ` and e.created_at <= ` + cut + `),
			(s.payload->>'updated_at')::timestamptz) as updated_at,
		(s.payload->>'closed_at')::timestamptz as closed_at,
		greatest(s.seq, ` + issueActivityAt("max(e.seq)", cut) + `) as last_seq,
		public.issue_search_vector(i.key, ` + title + `, (
			select ` + issuesShadowVersionText + ` from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= ` + cut + `
			order by v.number desc limit 1)) as search,
		(coalesce(s.payload->>'rank', '') collate "C") as rank,
		(s.payload->>'priority')::smallint as priority,
		s.payload->>'assignee' as assignee,
		` + issueClaimAt("i", "s", cut) + `->'actor' as claimed_by,
		(` + issueClaimAt("i", "s", cut) + `->>'at')::timestamptz as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(` + title + `) as title_lexemes,
		s.payload->>'repo' as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		(s.payload->>'due_date')::date as due_date
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s`
}

func deliveryRankIssueRevisionsShadow(cut string) string {
	return `select i.key as issue_key,
		(s.payload->>'rank_revision')::bigint as revision
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	where (s.payload->>'rank_revision')::bigint > 0`
}

func IssueUnchangedAfter(issue, cut string) string {
	return `(` + issue + `.updated_at <= ` + cut + `)`
}

func IssueAtCut(key, cut string) string {
	return `(exists (select 1 from events state_event
                            where state_event.issue_key = ` + key + ` and state_event.type in ` + issueStateList + `)
                    or exists (select 1 from ` + PresentIssueOf(key) + `
                                where ` + IssueUnchangedAfter("present_issue", cut) + `))`
}

// PresentIssueOf joins the present row of the issue that key names, as present_issue. It computes key
// before the join: under the policy on issues, a comparison with an expression may search no index.
func PresentIssueOf(key string) string {
	return `(select ` + key + ` as key offset 0) asked_issue join public.issues present_issue on present_issue.key = asked_issue.key`
}

func IssuesNamingParent(parent string) string {
	return `select e.issue_key from events e where e.id = any(array(select found.id
			from public.dispatch_issue_parent_event_keys(array[(` + parent + `)::text], ` + Through + `) found))`
}

func IssuesNamingBlocker(target string) string {
	return `select e.issue_key from events e where e.id = any(array(select found.id
			from public.dispatch_issue_blocker_event_keys((` + target + `)::text, ` + Through + `) found))`
}

func issueLinksShadow(cut string) string {
	return `select i.key as issue_key,
		'blocked_by'::text as kind,
		b.target_key as target_key,
		coalesce(l.created_at, s.created_at) as created_at,
		current_keys.project_key, current_keys.target_project_key,
		current_keys.target_owner_required, current_keys.target_parties,
		current_keys.copied_project_keys, current_keys.copied_owner_required, current_keys.copied_parties
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements_text(` + jsonArray(`s.payload->'blocked_by'`) + `) as b(target_key)
	left join public.issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		and l.target_key = b.target_key and l.created_at <= ` + cut + `
	left join public.issue_links current_keys on current_keys.issue_key = i.key
		and current_keys.kind = 'blocked_by' and current_keys.target_key = b.target_key`
}

func issueExternalLinksShadow(cut string) string {
	return `select i.key as issue_key,
		x.link->>'url' as url,
		coalesce(nullif(x.link->>'kind', ''), 'url') as kind,
		current_keys.project_key
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements(` + jsonArray(`s.payload->'external_links'`) + `) as x(link)
	left join public.issue_external_links current_keys on current_keys.issue_key = i.key
		and current_keys.url = x.link->>'url'
	where jsonb_typeof(x.link) = 'object' and x.link->>'url' is not null`
}

func issueComponentsShadow(cut string) string {
	return `select i.key as issue_key,
		s.payload->'components'->>'mode' as mode,
		s.payload->'components'->>'reason' as reason,
		coalesce(c.created_at, s.created_at) as created_at,
		coalesce(c.updated_at, s.created_at) as updated_at,
		current_keys.project_key
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	left join public.issue_components c on c.issue_key = i.key and c.updated_at <= ` + cut + `
	left join public.issue_components current_keys on current_keys.issue_key = i.key
	where jsonb_typeof(s.payload->'components') = 'object'
		and s.payload->'components'->>'mode' in ('explicit', 'none')
		and s.payload->'components'->>'inherited_from' is null`
}
