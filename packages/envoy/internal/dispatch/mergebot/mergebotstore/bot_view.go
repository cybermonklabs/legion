package mergebotstore

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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

// IssueRevisions is, by issue key, "<newest event seq>/<newest acceptance tuple seq>/<placement>/
// <approved>" of each issue Dispatch holds (mergebot.ViewStore): every write of an issue's
// results, documents, plans, links or check states appends one of its events, and every write of
// its plan or of a run of one of its acceptance steps, which append no event
// (workflowstore.NoEvent) and decide its acceptance (api.GateReader.ResultsAt), a workflow_tuples
// row of that node, so the parts move whenever what the bot reads of the issue may have. A step's
// first pull request tuple can also change which acceptance and design readiness the bot reads,
// so the acceptance tuple part counts it. The event part leaves out the event types of
// conversation, delivery and people's state (revisionQuietEvents), the most frequent of an issue's
// events, none of which the bot's reads take: each one counted would have the window judge the
// repository again for nothing. A type not named there counts, so a new type moves the revision
// until it is named. The placement part is a digest of the open heads of repo that the gate places
// for the issue (merge_bot_claimed_heads, for no requested pull request, with the open heads whose
// row names the issue as the broader attribution's): each head's number, head, the branch the gate
// answers, whether it is in the repository, its current claim or none, and whether its claim is
// unread. A claim that names or stops naming the issue, goes stale or is read again, writes no
// event, and still moves it. The approved part is the answer IssueApproved gives: a change of the
// project's gated steps writes no event of the issue, and an approval request that opens or
// closes writes only an ask event the event part leaves out, yet either can move it. An issue
// whose gate names no step needs no approval, so only the issues whose gate names one read it.
// The reads share one snapshot.
func (s *Store) IssueRevisions(ctx context.Context, repo string, issues []string) (map[string]string, error) {
	revisions := make(map[string]string, len(issues))
	if len(issues) == 0 {
		return revisions, nil
	}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select i.key,
			coalesce((select max(e.seq) from events e where e.issue_key=i.key and not (e.type like any ($2::text[]))),0)::text || '/' ||
			coalesce((select max(v.seq) from workflow_tuples p
				join workflow_nodes n on n.kind=p.from_kind and n.id=p.from_id
				join workflow_tuples v on v.from_kind=p.from_kind and v.from_id=p.from_id
				where p.to_kind='issue' and p.to_id=i.key and p.kind='part_of' and p.asserted
					and (p.from_kind='plan' or p.from_kind='step' and (
						n.attributes->>'role'='acceptance' or v.kind='pull_request' and v.to_kind='value' and v.asserted))),0)::text || '/' ||
			coalesce((select md5(string_agg(format('%s %s %s %s %L %s', h.number, h.head_sha, h.head_ref, h.in_repo, h.issue_key, h.unread), ';' order by h.number))
				from merge_bot_claimed_heads($3, i.key, array(select b.number from pull_request_heads b
					where lower(b.repo)=lower($3) and b.issue_key=i.key and b.state='open'), 0) h),''),
			cardinality(`+inboxsql.IssueGateSteps+`) > 0
			from issues i join projects p on p.key=i.project_key where i.key=any($1::text[])`, issues, revisionQuietEvents, repo)
		if err != nil {
			return err
		}
		var gated []string
		for rows.Next() {
			var key, revision string
			var requires bool
			if err := rows.Scan(&key, &revision, &requires); err != nil {
				rows.Close()
				return err
			}
			revisions[key] = revision
			if requires {
				gated = append(gated, key)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		var approvals map[string]workflowstore.WorkflowApprovalBasis
		if len(gated) > 0 {
			if approvals, err = workflowstore.ReadWorkflowApprovals(ctx, tx, gated); err != nil {
				return err
			}
		}
		for key, revision := range revisions {
			approved := true
			if basis, read := approvals[key]; read {
				approved = basis.Approved
			}
			revisions[key] = revision + "/" + strconv.FormatBool(approved)
		}
		return nil
	})
	return revisions, err
}

// revisionQuietEvents is the event types, as LIKE patterns, that IssueRevisions does not count:
// asks, comments, messages, threads, subscriptions, people's own state, handoffs, claims, role
// holders and deliveries of a role. None changes an issue's results, documents, plans, links or
// check states; where an approval request changes whether its issue is approved, the approved
// part moves.
var revisionQuietEvents = []string{
	"ask.%", "comment.%", "message.%", "thread.%", "subscription.%", "user\\_%", "handoff.%",
	"decision.kept", "issue.claimed", "issue.released", "issue.role_holders_changed", "role.undelivered",
}
