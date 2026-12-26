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

func issueStateAt(history, issue, cut string) string {
	return `select h.* from public.` + history + ` h
			where h.event_id = (
					select hx.event_id from public.` + history + ` hx
					where hx.issue_key = ` + issue + `.key and hx.kind in ` + issueStateList + `
						and hx.created_at <= ` + cut + `
					order by hx.event_seq desc limit 1)
			limit 1`
}

func issueClaimAt(column, issue, state, cut string) string {
	return `(select x.` + column + ` from (
			select ` + state + `.event_seq, ` + state + `.` + column + `
			union all
			(select h.event_seq, h.` + column + ` from public.issues_history h
				where h.issue_key = ` + issue + `.key and h.kind in ` + issueClaimList + `
					and h.created_at <= ` + cut + `
				order by h.event_seq desc limit 1)
		) x order by x.event_seq desc limit 1)`
}

func issueActivityAt(aggregate, cut string) string {
	return `(select ` + aggregate + ` from public.issues_history e
				where e.issue_key = i.key and e.kind not in ` + issueStateList + ` and e.created_at <= ` + cut + `)`
}

func issuesShadow(cut string) string {
	title := `coalesce(s.title, '')`
	return `select i.key as key,
		i.project_key as project_key,
		i.number as number,
		` + title + ` as title,
		coalesce(s.status, 'triage') as status,
		s.labels as labels,
		s.parent_key as parent_key,
		s.route as route,
		i.created_by as created_by,
		i.created_at as created_at,
		greatest(
			` + issueActivityAt("max(e.created_at)", cut) + `,
			(select max(e.created_at) from public.issues_history e
				where e.issue_key = i.key and e.kind in ` + issueStateList + ` and e.created_at <= ` + cut + `),
			s.updated_at) as updated_at,
		s.closed_at as closed_at,
		greatest(s.event_seq, ` + issueActivityAt("max(e.event_seq)", cut) + `) as last_seq,
		public.issue_search_vector(i.key, ` + title + `, (
			select ` + issuesShadowVersionText + ` from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= ` + cut + `
			order by v.number desc limit 1)) as search,
		(coalesce(s.rank, '') collate "C") as rank,
		s.priority as priority,
		s.assignee as assignee,
		` + issueClaimAt("claimed_by", "i", "s", cut) + ` as claimed_by,
		` + issueClaimAt("claimed_at", "i", "s", cut) + ` as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(` + title + `) as title_lexemes,
		s.repo as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		s.due_date as due_date
	from public.issues i
	cross join lateral (` + issueStateAt("issues_history", "i", cut) + `) s`
}

func issuesPayloadShadow(cut string) string {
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
			` + issueEventActivityAt("max(e.created_at)", cut) + `,
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type in ` + issueStateList + ` and e.created_at <= ` + cut + `),
			(s.payload->>'updated_at')::timestamptz) as updated_at,
		(s.payload->>'closed_at')::timestamptz as closed_at,
		greatest(s.seq, ` + issueEventActivityAt("max(e.seq)", cut) + `) as last_seq,
		public.issue_search_vector(i.key, ` + title + `, (
			select ` + issuesShadowVersionText + ` from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= ` + cut + `
			order by v.number desc limit 1)) as search,
		(coalesce(s.payload->>'rank', '') collate "C") as rank,
		(s.payload->>'priority')::smallint as priority,
		s.payload->>'assignee' as assignee,
		` + issueEventClaimAt("i", "s", cut) + `->'actor' as claimed_by,
		(` + issueEventClaimAt("i", "s", cut) + `->>'at')::timestamptz as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(` + title + `) as title_lexemes,
		s.payload->>'repo' as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		(s.payload->>'due_date')::date as due_date
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s`
}

func deliveryRankIssueRevisionsShadow(cut string) string {
	return `select i.key as issue_key,
		(s.payload->>'rank_revision')::bigint as revision
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s
	where (s.payload->>'rank_revision')::bigint > 0`
}

func issueEventStateAt(issue, cut string) string {
	return `select e.seq, e.created_at, e.payload from public.events e
			where e.issue_key = ` + issue + `.key and e.type in ` + issueStateList + `
				and e.seq = (
					select sx.seq from public.events sx
					where sx.issue_key = ` + issue + `.key and sx.type in ` + issueStateList + `
						and sx.created_at <= ` + cut + `
					order by sx.seq desc limit 1)
			limit 1`
}

func issueEventClaimAt(issue, state, cut string) string {
	return `(select ` + jsonValue("x.claim") + ` from (
			select ` + state + `.seq, ` + state + `.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = ` + issue + `.key and e.type in ` + issueClaimList + `
					and e.created_at <= ` + cut + `
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)`
}

func issueEventActivityAt(aggregate, cut string) string {
	return `(select ` + aggregate + ` from public.events e
				where e.issue_key = i.key and e.type not in ` + issueStateList + ` and e.created_at <= ` + cut + `)`
}

func IssueUnchangedAfter(issue, cut string) string {
	return `(` + issue + `.updated_at <= ` + cut + `)`
}

// IssueAtCut is the SQL test that a read at the cut cut (a timestamptz literal) holds the issue
// whose key the text expression key gives, where that read takes the issue's present row while
// IssueUnchangedAfter holds of it and the issues shadow's row where it does not, as api's
// searchAsOfIssueThen does: a whole-issue event of the issue is at or before the cut, or the
// issue's present row is unchanged after the cut. It is false for a key that names no issue, a
// null key included. The test names key twice, so key is an expression that is cheap to read
// again, such as a column or a member of a jsonb value; the second time is inside the read of the
// present row, aliased present_issue as api's reads of a present issue row are, so key names no
// alias present_issue of the statement around it.
//
// The first half is the shadow's own rule. issuesShadow holds an issue of public.issues where
// issueStateAt, the read of the issue's newest event of issueStateTypes at or before the cut in
// issues_history, gives a row, and that read gives one exactly where such an event exists, since
// the history holds a row of each of them. This test reads the events themselves, and names the
// same types, so that the planner can read it from the partial index events_issue_state, whose
// predicate names them, by the issue's key, testing created_at, which the index includes, on the
// index's entries. It names events bare, so in a statement bound to a cut it reads the events
// shadow, the events at or before the cut, which tests created_at as issueStateAt does: it is for a
// statement at a cut alone. The shadow reads the present row beside its history row, and this half
// needs no such read: events.issue_key references issues(key) (0001_init), so the present row
// exists wherever such an event does. The second half is the present row's read: it holds at each
// cut at or after the row's updated_at, of a row with a whole-issue event or without one
// (IssueUnchangedAfter names the writers that leave a row with none). So the test holds exactly
// where searchAsOfIssueThen gives the issue a row. The first half comes first because it holds for
// every issue that a route created before the cut, so such an issue costs one probe of
// events_issue_state and no read of its row.
func IssueAtCut(key, cut string) string {
	return `(exists (select 1 from events state_event
                            where state_event.issue_key = ` + key + ` and state_event.type in ` + issueStateList + `)
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = ` + key + ` and ` + IssueUnchangedAfter("present_issue", cut) + `))`
}

// IssuesNamingParent is the select of the key of each issue that a whole-issue event names under
// parent, the payload's parent: one row for each such event, so an issue that several of them
// name reads once for each. parent is a SQL expression, such as $1 or a column of the statement
// around it (i.key, s.key). It names events bare, so in a statement bound to a cut it reads the
// events shadow, the events at or before the cut, and the planner reads it from
// events_issue_parent (migration 20261205233000), keyed by the parent and by created_at at or
// before the cut. It is for a statement at a cut alone: a present read by parent_key keeps the
// table's own index, issues_parent_key.
//
// At a cut parent_key is a value the issues shadow takes from a payload, and PostgreSQL pushes no
// filter on it into the shadow, a NOT MATERIALIZED member (Shadows), so a read by parent_key
// builds the state of every issue to keep the few under the parent. A reader takes each candidate
// key from this select once, through a distinct (api's issueCandidates), and the shadow then
// builds the state of those issues alone; api's issueChildrenStatementAtCut and
// issueProgressLateralAtCut read it.
//
// The issues it names are a superset of the issues whose state at the cut has that parent. That
// state is the issues_history row of the issue's newest whole-issue event at or before the cut
// (issueStateAt), whose parent_key the history's trigger and fill copy from that event's
// payload->>'parent', the expression this select tests, so that event names the parent here. An
// issue moved away from the parent before the cut is named too, by its earlier events, so a reader
// keeps its own filter on parent_key beside this one, and that filter decides the answer.
func IssuesNamingParent(parent string) string {
	return `select e.issue_key from events e where e.type in ` + issueStateList + ` and e.payload->>'parent' = ` + parent
}

// IssuesNamingBlocker is the select of the key of each issue that a whole-issue event names as
// blocked by target, an element of the payload's blocked_by array: one row for each such event,
// so an issue that several of them name reads once for each. target is a SQL expression, such as
// $1, which the select casts to text. It names events bare, so in a statement bound to a cut it
// reads the events shadow, and the planner reads it from the GIN index events_issue_blocked_by
// (migration 20261205233001) by the containment test. Its type test is the index's whole
// predicate, so it tests the payload by containment alone, and a bitmap heap scan's recheck of
// each match reads the payload once: a test of the payload that the predicate needed repeated here
// would be rechecked as well, and would read a payload out of its row once more for each match
// (the migration's header gives the measurement). A GIN index has no order by time, so that read
// takes every whole-issue event that names target and drops those after the cut by created_at. It
// is for a statement at a cut alone: a present read by target_key keeps the table's own index,
// issue_links_target.
//
// At a cut target_key is a value the issue_links shadow takes from a payload, and PostgreSQL
// pushes no filter on it into the shadow, so a read by target_key builds the state of every
// issue to keep the few that name the target. A reader takes each candidate key from this select
// once, through a distinct (api's issueCandidates), and the shadow then builds the state of those
// issues alone; api's issueBlocksStatementAtCut reads it.
//
// The issues it names are a superset of the issues whose links at the cut name target. The
// shadow's targets are the text elements of the blocked_by array in the payload of the issue's
// newest whole-issue event at or before the cut, as issue_links_history keeps them
// (issueLinksShadow), and model.Issue.BlockedBy writes each element as a JSON string, so for each
// target that array holds the string target, and so contains the one-string array this select
// tests it with. An issue that dropped target before the cut is named too, by its earlier events,
// so a reader keeps its own filter on target_key beside this one, and that filter decides the
// answer.
func IssuesNamingBlocker(target string) string {
	return `select e.issue_key from events e where e.type in ` + issueStateList +
		` and e.payload->'blocked_by' @> jsonb_build_array((` + target + `)::text)`
}

func issueLinksShadow(cut string) string {
	return `select i.key as issue_key,
		'blocked_by'::text as kind,
		b.target_key as target_key,
		coalesce(l.created_at, s.created_at) as created_at
	from public.issues i
	cross join lateral (` + issueStateAt("issue_links_history", "i", cut) + `) s
	cross join lateral unnest(s.target_keys) with ordinality as b(target_key, position)
	left join public.issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		and l.target_key = b.target_key and l.created_at <= ` + cut
}

func issueLinksPayloadShadow(cut string) string {
	return `select i.key as issue_key,
		'blocked_by'::text as kind,
		b.target_key as target_key,
		coalesce(l.created_at, s.created_at) as created_at
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements_text(` + jsonArray(`s.payload->'blocked_by'`) + `) as b(target_key)
	left join public.issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		and l.target_key = b.target_key and l.created_at <= ` + cut
}

func issueExternalLinksShadow(cut string) string {
	return `select i.key as issue_key,
		x.url as url,
		coalesce(nullif(x.kind, ''), 'url') as kind
	from public.issues i
	cross join lateral (` + issueStateAt("issue_external_links_history", "i", cut) + `) s
	cross join lateral unnest(s.urls, s.kinds) with ordinality as x(url, kind, position)
	where x.url is not null`
}

func issueExternalLinksPayloadShadow(cut string) string {
	return `select i.key as issue_key,
		x.link->>'url' as url,
		coalesce(nullif(x.link->>'kind', ''), 'url') as kind
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements(` + jsonArray(`s.payload->'external_links'`) + `) as x(link)
	where jsonb_typeof(x.link) = 'object' and x.link->>'url' is not null`
}

func issueComponentsShadow(cut string) string {
	return `select i.key as issue_key,
		s.mode as mode,
		s.reason as reason,
		coalesce(c.created_at, s.created_at) as created_at,
		coalesce(c.updated_at, s.created_at) as updated_at
	from public.issues i
	cross join lateral (` + issueStateAt("issue_components_history", "i", cut) + `) s
	left join public.issue_components c on c.issue_key = i.key and c.updated_at <= ` + cut + `
	where s.mode in ('explicit', 'none')
		and s.inherited_from is null`
}

func issueComponentsPayloadShadow(cut string) string {
	return `select i.key as issue_key,
		s.payload->'components'->>'mode' as mode,
		s.payload->'components'->>'reason' as reason,
		coalesce(c.created_at, s.created_at) as created_at,
		coalesce(c.updated_at, s.created_at) as updated_at
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s
	left join public.issue_components c on c.issue_key = i.key and c.updated_at <= ` + cut + `
	where jsonb_typeof(s.payload->'components') = 'object'
		and s.payload->'components'->>'mode' in ('explicit', 'none')
		and s.payload->'components'->>'inherited_from' is null`
}
