package asof

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var issueStateTypes = []string{"issue.created", "issue.updated", "issue.closed"}

func IssueStateTypes() []string { return slices.Clone(issueStateTypes) }

var issueClaimTypes = []string{"issue.claimed", "issue.released"}

func IssueClaimTypes() []string { return slices.Clone(issueClaimTypes) }

var (
	issueStateList = sqlList(IssueStateTypes())
	issueClaimList = sqlList(IssueClaimTypes())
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

// IssueUnchangedAfter is a condition on the row issue of public.issues: that no write has touched the
// issue since the cut, so that a read at the cut may take a column from the row as it stands and
// build nothing. That holds for a column when each write of it raises updated_at to at least the
// time of the event that records it, and an issue is inserted with its issue.created event. It holds
// for title, for created_by and for the columns of IssueRowsAtCut, but for closed_at. Read closed_at,
// which can stand some seconds from the time in its event, and repo, which differs from its events on
// old issues, from the issues view. The task counts have no past value: a write of them raises no
// updated_at (docs.RecordTaskProgress), and the view gives today's.
func IssueUnchangedAfter(issue, cut string) string {
	return `(` + issue + `.updated_at <= ` + cut + `)`
}

// IssueThen joins, under the name issue, the columns of one issue as it stood at the cut to a from
// list that holds its row of public.issues under the name row. An issue that nobody touched since the
// cut (IssueUnchangedAfter) gives them from the row, and the issues view is not read for it.
func IssueThen(row, cut, issue string, columns ...string) string {
	now, then := make([]string, len(columns)), make([]string, len(columns))
	for index, column := range columns {
		now[index], then[index] = row+"."+column, "x."+column
	}
	return `
		cross join lateral (select ` + IssueUnchangedAfter(row, cut) + ` as unchanged offset 0) ` + issue + `_unchanged
		cross join lateral (
			select ` + strings.Join(now, ", ") + ` where ` + issue + `_unchanged.unchanged
			union all
			select ` + strings.Join(then, ", ") + ` from issues x where x.key = ` + row + `.key and not ` + issue + `_unchanged.unchanged
		) ` + issue
}

// IssueRowsAtCut selects every issue that existed at the cut, with the columns that a list filters
// and orders its issues by. An issue that nobody touched since the cut (IssueUnchangedAfter) gives
// them from its row as it stands, and only the others are built from their events, so a list
// builds the issues that changed and not its whole project.
//
// The others come from changed, a term of the statement that builds them (IssuesChangedAfter), under
// the names of the columns here. A list that reads its rows twice names one materialized term in
// both, and so builds each of them once.
//
// The row does not hold the time an issue closed as its event does, so closed_at reads the event of
// each closed issue, and open, which costs no such read, says only whether the issue was open.
//
// The statement around it goes through Bind, which gives issues and events as they stood at the
// cut.
func IssueRowsAtCut(cut, changed string) string {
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
				i.created_at, i.updated_at, i.open, i.closed_at
			from ` + changed + ` i
		)`
}

// IssuesChangedAfter is a condition on the row issue of the issues view at the cut: that a write has
// touched the issue since (IssueUnchangedAfter), so that a read at the cut builds it from its events.
func IssuesChangedAfter(issue, cut string) string {
	return issue + `.key in (select r.key from public.issues r where not ` + IssueUnchangedAfter("r", cut) + `)`
}

func IssueAtCut(key, cut string) string {
	return `(exists (select 1 from events state_event
                            where state_event.issue_key = ` + key + ` and state_event.type in ` + issueStateList + `)
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = ` + key + ` and ` + IssueUnchangedAfter("present_issue", cut) + `))`
}

func IssuesNamingParent(parent string) string {
	return `select e.issue_key from events e where e.type in ` + issueStateList + ` and e.payload->>'parent' = ` + parent
}

func IssuesNamingBlocker(target string) string {
	return `select e.issue_key from events e where e.type in ` + issueStateList +
		` and e.payload->'blocked_by' @> jsonb_build_array((` + target + `)::text)`
}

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
		and l.target_key = b.target_key`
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

func statedLinksShadow(cut string) string {
	components := `s.payload->'components'`
	return `select 'issue'::text as from_kind,
		i.key as from_id,
		held.kind,
		held.to_kind,
		held.to_id,
		l.seq,
		case when l.at <= ` + cut + ` then l.at else s.created_at end as at,
		l.project_key, l.target_project_key
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	cross join lateral (
		select 'needs'::text as kind, 'issue'::text as to_kind, needed.issue as to_id
		from jsonb_array_elements_text(` + jsonArray(`s.payload->'blocked_by'`) + `) as needed(issue)
		union
		select 'affects', 'component', i.project_key || '/' || affected.component
		from jsonb_array_elements_text(` + jsonArray(components+`->'ids'`) + ` || ` + jsonArray(components+`->'unknown'`) + `) as affected(component)
		where ` + components + `->>'mode' = 'explicit' and ` + components + `->>'inherited_from' is null
		union
		select 'has_address', 'url', address.link->>'url'
		from jsonb_array_elements(` + jsonArray(`s.payload->'external_links'`) + `) as address(link)
		where jsonb_typeof(address.link) = 'object' and address.link->>'url' is not null
	) held
	left join public.stated_links l on l.from_kind = 'issue' and l.from_id = i.key and l.kind = held.kind
		and l.to_kind = held.to_kind and l.to_id = held.to_id`
}
