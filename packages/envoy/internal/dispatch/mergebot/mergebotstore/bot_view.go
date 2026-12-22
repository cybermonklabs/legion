package mergebotstore

import (
	"context"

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

// IssueRevisions records the newest relevant event, design gate change, readiness workflow tuple,
// and a digest of claimed open heads for each issue. A workflow tuple can name a pull request or
// change its acceptance without writing an issue event. The claim digest changes even when a
// claim is replaced or becomes unread without an event. Conversation and delivery do not affect
// readiness (revisionQuietEvents).
func (s *Store) IssueRevisions(ctx context.Context, repo string, issues []string) (map[string]string, error) {
	revisions := make(map[string]string, len(issues))
	if len(issues) == 0 {
		return revisions, nil
	}
	rows, err := s.pool.Query(ctx, `select i.key,
		coalesce((select max(e.seq) from events e where e.issue_key=i.key and not (e.type like any ($2::text[]))),0)::text || '/' ||
		coalesce((select max(c.id) from design_gate_changes c where c.issue=i.key),0)::text || '/' ||
		coalesce((select max(v.seq) from workflow_tuples p
			join workflow_nodes n on n.kind=p.from_kind and n.id=p.from_id
			join workflow_tuples v on v.from_kind=p.from_kind and v.from_id=p.from_id
			where p.to_kind='issue' and p.to_id=i.key and p.kind='part_of' and p.asserted
				and (p.from_kind='plan' or p.from_kind='step' and (
					n.attributes->>'role'='acceptance' or v.kind='pull_request' and v.to_kind='value' and v.asserted))),0)::text || '/' ||
		coalesce((select md5(string_agg(format('%s %s %s %s %L %s', h.number, h.head_sha, h.head_ref, h.in_repo, h.issue_key, h.unread), ';' order by h.number))
			from merge_bot_claimed_heads($3, i.key, array(select b.number from pull_request_heads b
				where lower(b.repo)=lower($3) and b.issue_key=i.key and b.state='open'), 0) h),'')
		from issues i where i.key=any($1::text[])`, issues, revisionQuietEvents, repo)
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

// revisionQuietEvents is the event types, as LIKE patterns, that IssueRevisions does not count:
// asks, comments, messages, threads, subscriptions, people's own state, handoffs, claims, role
// holders and deliveries of a role. None changes an issue's results, documents, plans, links,
// check states or design gate.
var revisionQuietEvents = []string{
	"ask.%", "comment.%", "message.%", "thread.%", "subscription.%", "user\\_%", "handoff.%",
	"decision.kept", "issue.claimed", "issue.released", "issue.role_holders_changed", "role.undelivered",
}
