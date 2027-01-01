package mergebotstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// InFlightMembers is each member of repo's stagings that have not ended, at the head the staging
// took (mergebot.ViewStore), in number order.
func (s *Store) InFlightMembers(ctx context.Context, repo string) ([]mergewindow.HeadRef, error) {
	rows, err := s.pool.Query(ctx, `select distinct (m->>'number')::int, coalesce(m->>'head','')
		from merge_bot_stagings st, jsonb_array_elements(st.members) m
		where st.repo=$1 and st.ended_at is null order by 1,2`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []mergewindow.HeadRef
	for rows.Next() {
		var m mergewindow.HeadRef
		if err := rows.Scan(&m.Number, &m.Head); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

// IssueRevisions is, by issue key, "<newest event seq>/<newest design-gate change id>/<newest
// acceptance tuple seq>/<placement>/<gated steps>" of each issue Dispatch holds (mergebot.ViewStore):
// every write of an issue's results, documents, plans, links or check states appends one of its
// events, every change of its design gate a design_gate_changes row, and every write of its plan or
// of a run of one of its acceptance steps, which append no event (workflowstore.NoEvent) and decide
// its acceptance (api.GateReader.ResultsAt), a workflow_tuples row of that node, so the three move
// whenever what the bot reads of the issue may have. A step's first pull request tuple can also
// change which acceptance and design gate the bot reads, so the acceptance tuple part counts it.
// The event part leaves out the event types of conversation, delivery and people's state
// (revisionQuietEvents), the most frequent of an issue's events, none of which the bot's reads
// take: each one counted would have the window judge the repository again for nothing. A type not
// named there counts, so a new type moves the revision until it is named. The placement part is a
// digest of the open heads of repo that the gate places for the issue (merge_bot_claimed_heads, for
// no requested pull request, with the open heads whose row names the issue as the broader
// attribution's): each head's number, head, the branch the gate answers, whether it is in the
// repository, its current claim or none, and whether its claim is unread. A claim that names or
// stops naming the issue, goes stale or is read again, writes no event, and still moves it. The
// gated steps part is the steps the issue's project gates for it (inboxsql.IssueGateSteps), which
// decide the documents a task-form issue's design readiness needs
// (workflowstore.TaskDesignReady): a change of a project's steps appends an event of the project,
// not of its issues.
func (s *Store) IssueRevisions(ctx context.Context, repo string, issues []string) (map[string]string, error) {
	revisions := make(map[string]string, len(issues))
	if len(issues) == 0 {
		return revisions, nil
	}
	rows, err := s.pool.Query(ctx, `with requested as materialized (
		select key, parent_key, project_key from issues where key = any($1::text[])
	), candidates as materialized (
		select i.key, h.number
		from requested i join pull_request_heads h on h.issue_key = i.key
		where lower(h.repo) = lower($3) and h.state = 'open'
		union
		select i.key, c.number
		from requested i join merge_bot_pull_request_claims c on c.body_issue_key = i.key
		cross join lateral check_states_issue_repo(i.key) r
		where c.body_issue_key <> '' and lower(c.repo) = lower($3)
			and coalesce(not r.too_deep and lower(r.repo) = lower(c.repo), false)
		union
		select i.key, case when pg_input_is_valid(part[3], 'integer') then part[3]::integer end
		from requested i join issue_external_links l on l.issue_key = i.key
		cross join lateral regexp_match(lower(l.url), '^https://github[.]com/([^/]+)/([^/]+)/pull/([1-9][0-9]*)$') as parsed(part)
		where part[1] || '/' || part[2] = lower($3)
	), head_claims as materialized (
		select h.number, h.head_sha, h.head_ref, h.url,
			pull_request_head_in_repo(h.repo, h.number) as in_repo,
			merge_bot_claimed_issue(h) as issue_key,
			h.checked_at is null or exists (
				select from pull_request_link_reads l where l.repo = lower(h.repo) and l.number = h.number
			) as unread
		from (select distinct number from candidates) n
		join pull_request_heads h on h.number = n.number and lower(h.repo) = lower($3)
		where h.state = 'open'
	), head_placements as materialized (
		select h.number, h.issue_key, h.unread,
			format('%s %s %s %s %L %s', h.number, h.head_sha,
				case when h.in_repo then h.head_ref else '' end, h.in_repo, h.issue_key, h.unread) as placement
		from head_claims h
		where h.in_repo or h.number = 0 or merge_bot_linked_issue(h.url) is not null
	), placements as (
		select c.key, md5(string_agg(h.placement, ';' order by h.number)) as digest
		from candidates c join head_placements h on h.number = c.number
		where h.issue_key = c.key or h.unread or h.issue_key is null
		group by c.key
	)
	select i.key,
		coalesce((select max(e.seq) from events e where e.issue_key=i.key and not (e.type like any ($2::text[]))),0)::text || '/' ||
		coalesce((select max(c.id) from design_gate_changes c where c.issue=i.key),0)::text || '/' ||
		coalesce((select max(latest.seq) from workflow_tuples p
			join workflow_nodes n on n.kind=p.from_kind and n.id=p.from_id
			cross join lateral (
				select max(v.seq) as seq from workflow_tuples v
				where v.from_kind=p.from_kind and v.from_id=p.from_id and v.to_kind='value'
					and (p.from_kind='plan' or n.attributes->>'role'='acceptance' or v.kind='pull_request' and v.asserted)
				union all
				select max(v.seq) from workflow_tuples v
				where v.from_kind=p.from_kind and v.from_id=p.from_id and v.to_kind<>'value'
					and (p.from_kind='plan' or n.attributes->>'role'='acceptance')
			) latest
			where p.to_kind='issue' and p.to_id=i.key and p.kind='part_of' and p.asserted
				and p.from_kind in ('plan', 'step')),0)::text || '/' ||
		coalesce(p.digest, '') || '/' ||
		coalesce((select array_to_string(`+inboxsql.IssueGateSteps+`, ',') from projects p where p.key=i.project_key),'')
		from requested i left join placements p on p.key = i.key`, issues, revisionQuietEvents, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, revision string
		if err := rows.Scan(&key, &revision); err != nil {
			return nil, err
		}
		revisions[key] = revision
	}
	return revisions, rows.Err()
}

var revisionQuietEvents = []string{
	"result.recorded",
	"ask.%", "comment.%", "message.%", "thread.%", "subscription.%", "user\\_%", "handoff.%",
	"decision.kept", "issue.claimed", "issue.released", "issue.role_failed", "issue.role_holders_changed", "role.undelivered",
}
