package graphcensus

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

type PriorityMemberProjectsDifference struct {
	PriorityID string
	IssueKey   string
	Stored     []string
	Chain      []string
}

// This walk does not call the copy writer: a wrong writer must fail its census too.
const priorityMemberProjectsCensusTerms = `with recursive chain as (
	select m.priority_id, m.issue_key, i.key, i.parent_key, i.project_key, 0 as depth
	from public.priority_members m join public.issues i on i.key = m.issue_key
	union all
	select c.priority_id, c.issue_key, p.key, p.parent_key, p.project_key, c.depth + 1
	from chain c join public.issues p on p.key = c.parent_key where c.depth < 32
), nearest as (
	select c.priority_id, c.issue_key, min(c.depth) as depth from chain c
	where (select t.asserted from public.priority_tuples t
	       where t.from_kind = 'issue' and t.from_id = c.key and t.kind = 'advances'
	         and t.to_kind = 'priority' and t.to_id = c.priority_id
	       order by t.seq desc limit 1)
	group by c.priority_id, c.issue_key
), projects as (
	select c.priority_id, c.issue_key,
	       array_agg(distinct c.project_key collate "C" order by c.project_key collate "C") as chain_projects
	from chain c join nearest n on (n.priority_id, n.issue_key) = (c.priority_id, c.issue_key)
	where c.depth <= n.depth group by c.priority_id, c.issue_key
), ready as (
	select coalesce((select done from public.priority_member_projects_fill where singleton), false)
	       and not exists (select from public.priority_member_projects_owed) as done
), copies as (
	select m.priority_id, m.issue_key, m.rule_projects, p.chain_projects,
	       m.rule_projects is null and p.chain_projects is not null and not r.done as unfilled
	from public.priority_members m
	left join projects p on (p.priority_id, p.issue_key) = (m.priority_id, m.issue_key)
	cross join ready r
	where m.rule_projects is distinct from p.chain_projects
)`

func readPriorityMemberProjectsCensus(ctx context.Context, tx pgx.Tx, report *PriorityMembersReport) error {
	if err := tx.QueryRow(ctx, priorityMemberProjectsCensusTerms+`
		select count(*) filter (where not unfilled), count(*) filter (where unfilled) from copies`).
		Scan(&report.ProjectsDiffering, &report.ProjectsUnfilled); err != nil {
		return fmt.Errorf("count priority_members project copies: %w", err)
	}
	if report.ProjectsDiffering == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, priorityMemberProjectsCensusTerms+`
		select priority_id, issue_key, rule_projects, chain_projects from copies where not unfilled
		order by priority_id collate "C", issue_key collate "C" limit `+strconv.Itoa(reportedDifferences))
	if err != nil {
		return err
	}
	report.ReportedProjectsDiffering, err = pgx.CollectRows(rows, pgx.RowToStructByPos[PriorityMemberProjectsDifference])
	return err
}
