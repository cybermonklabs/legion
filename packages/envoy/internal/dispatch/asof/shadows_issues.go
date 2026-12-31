package asof

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// IssueRowsAtCut selects every issue that existed at the cut, with the columns that a list filters
// and orders its issues by. An issue that nobody touched since the cut (IssueUnchangedAfter) gives
// them from its row as it stands, and only the others are built from their events, so a list
// builds the issues that changed and not its whole project.
//
// The row can speak for the cut because an issue is inserted with its issue.created event, and
// because each write of these columns raises updated_at to at least the time of the event that
// records it. The time an issue closed is the exception: the row can hold it some seconds from the
// event's, so closed_at reads the event, and open, which costs no such read, says only whether the
// issue was open. A column that is not here can differ too, as repo does on old issues: read it from
// issues.
//
// The statement around it goes through Bind, which gives issues and events as they stood at the
// cut.
func IssueRowsAtCut(cut string) string {
	return `(
			select r.key, r.project_key, r.status, (r.rank collate "C") as rank, r.labels, r.priority, r.parent_key,
				r.created_at, r.updated_at, r.closed_at is null as open,
				case when r.closed_at is not null then (
					select (e.payload->>'closed_at')::timestamptz from events e
					where e.issue_key = r.key and e.type in ` + issueStateList + `
					order by e.seq desc limit 1) end as closed_at
			from public.issues r
			where ` + IssueUnchangedAfter("r", cut) + `
			union all
			select i.key, i.project_key, i.status, i.rank, i.labels, i.priority, i.parent_key,
				i.created_at, i.updated_at, i.closed_at is null, i.closed_at
			from issues i
			where i.key in (select r.key from public.issues r where not ` + IssueUnchangedAfter("r", cut) + `)
		)`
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

// issueLinksShadow takes the blockers from the issue's own event, which a reader of the issue sees whole. The policy on
// issue_links judges both ends of a link, so the shadow leaves out a blocker whose issue the reader may not see.
func issueLinksShadow(cut string) string {
	return `select i.key as issue_key,
		'blocked_by'::text as kind,
		b.target_key as target_key,
		case when l.created_at <= ` + cut + ` then l.created_at else s.created_at end as created_at,
		l.project_key, l.target_project_key, l.target_owner_required, l.target_parties,
		l.copied_project_keys, l.copied_owner_required, l.copied_parties
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements_text(` + jsonArray(`s.payload->'blocked_by'`) + `) as b(target_key)
	left join public.issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		and l.target_key = b.target_key
	where not (select public.dispatch_request_role()) or ` + store.FullMemberOfEveryProject + `
		or exists (select from public.issues blocker where blocker.key = b.target_key)`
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
		case when c.updated_at <= ` + cut + ` then c.created_at else s.created_at end as created_at,
		case when c.updated_at <= ` + cut + ` then c.updated_at else s.created_at end as updated_at,
		c.project_key
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	left join public.issue_components c on c.issue_key = i.key
	where jsonb_typeof(s.payload->'components') = 'object'
		and s.payload->'components'->>'mode' in ('explicit', 'none')
		and s.payload->'components'->>'inherited_from' is null`
}
