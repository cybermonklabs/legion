package delivery

// merge_order.go reads what the merge window judges a merge order by (mergewindow.Snapshot's
// MergeOrders and MergeCompletions): each issue's merge_after list, and whether each predecessor
// has completed its merge. It reads Dispatch's own records alone, never GitHub or a daemon.

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// mergeOrderRelationQuery reads every issue the merge_after relation connects to the keys $1,
// followed both ways until no new key appears: each issue's predecessors, which its merge waits
// for, and its dependents, which wait for it and lend it rank. A recursive union drops each key
// already reached, so a cycle a read meets ends. Each issue comes with its merge_after list in
// byte order (null for none), its project ("" for a key that is no issue) and whether Dispatch
// marks that project private.
const mergeOrderRelationQuery = `
	with recursive reached (key) as (
		select unnest($1::text[])
		union
		select linked.key
		from reached r
		join issue_links l on l.kind = 'merge_after' and r.key in (l.issue_key, l.target_key)
		cross join lateral (values (l.issue_key), (l.target_key)) as linked (key)
	)
	select r.key, coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false),
		array_agg(l.target_key order by l.target_key collate "C") filter (where l.target_key is not null)
	from reached r
	left join issues i on i.key = r.key
	left join projects p on p.key = i.project_key
	left join issue_links l on l.issue_key = r.key and l.kind = 'merge_after'
	group by r.key, i.project_key, p.visibility`

// mergeCompletionQuery reads what the completion of each issue of $1 rests on, in one statement:
//
//   - its Dispatch status;
//   - whether Dispatch's attribution holds a merged pull request of it: one attributed to it
//     (Attributor.MergeOfIssue's rows), or one its links name in a repository it does not resolve
//     to (Attributor.MergeIn's rows, linkedPullRequestTerms' rule over every issue of $1 at once);
//   - its newest phase observation, the text of the issue's `phase` row of legion_current
//     (legion.FieldPhase) under its project, where the row holds a value and the project names a
//     daemon (legion_settings), as api's readLegionIssue reads an issue's Legion state.
//
// The links are read with no rename pairs, since the caller holds none: a link that names a
// renamed repository by its old name finds no stored row, each being stored under the canonical
// name, and reads as no merge there.
var mergeCompletionQuery = `
	with recursive subjects as (select unnest($1::text[]) as key), ` + refs.IssueRepoTerms + `,
	linked_pulls as materialized (
		select link.issue_key, link.repo, link.number
		from (
			select parsed.issue_key, lower(parsed.part[1] || '/' || parsed.part[2]) as repo, parsed.part[3]::int as number
			from (
				select l.issue_key, regexp_match(l.url, '` + pullRequestURLPattern + `') as part
				from issue_external_links l where l.issue_key = any($1::text[])
			) parsed
			where parsed.part is not null and parsed.part[2] not in ('.', '..')
		) link
		join issues i on i.key = link.issue_key
		` + refs.IssueRepoJoin + `
		where not ` + attributionHeld(refs.Renames{}, "link.repo") + `
	)
	select s.key, i.status,
		exists (select 1 from pull_request_heads h where h.issue_key = s.key and h.state = 'merged')
			or exists (select 1 from linked_pulls l ` + linkedHeadJoin + ` where l.issue_key = s.key and h.state = 'merged'),
		(select phase.value #>> '{}' from legion_current phase
			where phase.project = i.project_key and phase.issue_key = s.key and phase.field = 'phase'
				and phase.value <> 'null'::jsonb
				and exists (select 1 from legion_settings daemon where daemon.project = i.project_key))
	from subjects s
	join issues i on i.key = s.key`

// LoadMergeOrderInputs reads the merge order of issueKeys and of every issue the merge_after
// relation connects to them, a predecessor or a dependent, with one statement
// (mergeOrderRelationQuery), and the completion of every predecessor it names with one more
// (mergeCompletionQuery). Every issue the relation reaches has a known MergeOrder, with its project
// and whether that project is private; every predecessor that is an issue has a known
// MergeCompletion (completionOf). Any read that fails answers an error and no partial result, so
// the caller never judges a relation without its completions.
func LoadMergeOrderInputs(ctx context.Context, q refs.Queryer, issueKeys []string) (map[string]mergewindow.MergeOrder, map[string]mergewindow.MergeCompletion, error) {
	orders := map[string]mergewindow.MergeOrder{}
	completions := map[string]mergewindow.MergeCompletion{}
	if len(issueKeys) == 0 {
		return orders, completions, nil
	}
	rows, err := q.Query(ctx, mergeOrderRelationQuery, issueKeys)
	if err != nil {
		return nil, nil, fmt.Errorf("read the merge order of %d issues: %w", len(issueKeys), err)
	}
	defer rows.Close()
	var predecessors []string
	for rows.Next() {
		var key string
		order := mergewindow.MergeOrder{Known: true}
		if err := rows.Scan(&key, &order.Project, &order.Private, &order.After); err != nil {
			return nil, nil, fmt.Errorf("read the merge order of %d issues: %w", len(issueKeys), err)
		}
		orders[key] = order
		predecessors = append(predecessors, order.After...)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the merge order of %d issues: %w", len(issueKeys), err)
	}
	if len(predecessors) == 0 {
		return orders, completions, nil
	}
	slices.Sort(predecessors)
	predecessors = slices.Compact(predecessors)
	rows, err = q.Query(ctx, mergeCompletionQuery, predecessors)
	if err != nil {
		return nil, nil, fmt.Errorf("read the merge completion of %d issues: %w", len(predecessors), err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, status string
		var merged bool
		var phase *string
		if err := rows.Scan(&key, &status, &merged, &phase); err != nil {
			return nil, nil, fmt.Errorf("read the merge completion of %d issues: %w", len(predecessors), err)
		}
		completions[key] = completionOf(status, merged, phase)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the merge completion of %d issues: %w", len(predecessors), err)
	}
	return orders, completions, nil
}

// completionOf is a predecessor's completion from its Dispatch status, whether Dispatch's
// attribution holds a merged pull request of it, and its newest phase observation (nil for none).
// It is complete once merged with no merge work left: where a phase is read, no work is left in
// verifying (merged, open for its production check) or done (legion.PhaseVerifying,
// legion.PhaseDone); where none is, an issue Legion does not run or one that left the workflow, no
// work is left once its status is done. Otherwise it is pending for the first reason that holds:
// parked in backlog or icebox; closed unmerged, done with no merged pull request; still merging,
// in merging or awaiting_merge (legion.PhaseMerging, and legion.PhaseAwaitingMerge, which a daemon
// below API contract 86 serves), or merged with no phase read and not done; else not merged, which
// a merged issue moved back to an earlier phase is too, since its next merge is still to come.
func completionOf(status string, merged bool, phase *string) mergewindow.MergeCompletion {
	workLeft := status != "done"
	if phase != nil {
		workLeft = *phase != "verifying" && *phase != "done"
	}
	var reason string
	switch {
	case merged && !workLeft:
		return mergewindow.MergeCompletion{Known: true, Complete: true}
	case status == "backlog" || status == "icebox":
		reason = mergewindow.CompletionParked
	case status == "done" && !merged:
		reason = mergewindow.CompletionClosedUnmerged
	case phase != nil && (*phase == "merging" || *phase == "awaiting_merge"), merged && phase == nil:
		reason = mergewindow.CompletionStillMerging
	default:
		reason = mergewindow.CompletionNotMerged
	}
	return mergewindow.MergeCompletion{Known: true, Reason: reason}
}
