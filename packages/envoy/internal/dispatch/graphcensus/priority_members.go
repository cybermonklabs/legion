package graphcensus

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

type PriorityMemberDifference struct {
	PriorityID string
	IssueKey   string
	Own        bool
	Inherited  bool
}

func (d PriorityMemberDifference) censusFields() string {
	return fmt.Sprintf("priority=%s issue=%s own=%t inherited=%t", d.PriorityID, d.IssueKey, d.Own, d.Inherited)
}

type PriorityMemberFields struct {
	Project         *string
	Status          *string
	ClosedAt        *time.Time
	Claimed         *bool
	LastSeq         *int64
	LastEventAt     *time.Time
	LastEventAtSeq  *int64
	NewestEventHour *time.Time
	Rank            *string
	CreatedAt       *time.Time
}

func (f PriorityMemberFields) String() string {
	return fmt.Sprintf("project=%s status=%s closed_at=%s claimed=%s last_seq=%s last_event_at=%s last_event_at_seq=%s newest_event_hour=%s rank=%s created_at=%s",
		fieldText(f.Project), fieldText(f.Status), fieldText(f.ClosedAt), fieldText(f.Claimed),
		fieldText(f.LastSeq), fieldText(f.LastEventAt), fieldText(f.LastEventAtSeq), fieldText(f.NewestEventHour), fieldText(f.Rank), fieldText(f.CreatedAt))
}

func (f *PriorityMemberFields) scanTargets() []any {
	return []any{&f.Project, &f.Status, &f.ClosedAt, &f.Claimed, &f.LastSeq, &f.LastEventAt, &f.LastEventAtSeq, &f.NewestEventHour, &f.Rank, &f.CreatedAt}
}

func fieldText[T any](p *T) string {
	if p == nil {
		return "null"
	}
	if at, isTime := any(*p).(time.Time); isTime {
		return at.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprint(*p)
}

type PriorityMemberFieldsDifference struct {
	PriorityID string
	IssueKey   string
	Stored     PriorityMemberFields
	Issue      PriorityMemberFields
}

type PriorityMembersReport struct {
	tableWalkReport[PriorityMemberDifference]
	FieldsDiffering         int64
	ReportedFieldsDiffering []PriorityMemberFieldsDifference
	IssueGone               int64
}

func (r *PriorityMembersReport) Differences() int64 {
	return r.tableWalkReport.Differences() + r.FieldsDiffering
}

func (r *PriorityMembersReport) Equal() bool {
	return r.Differences() == 0
}

func (r *PriorityMembersReport) Write(w io.Writer) {
	r.writeSides(w)
	_, _ = fmt.Fprintf(w, "census: priority_members fields_differing=%s issue_gone=%s\n", pgmigrate.Thousands(r.FieldsDiffering), pgmigrate.Thousands(r.IssueGone))
	for _, d := range r.ReportedFieldsDiffering {
		fmt.Fprintf(w, "census: priority_members fields_differ priority=%s issue=%s stored=(%s) issue=(%s)\n",
			d.PriorityID, d.IssueKey, d.Stored, d.Issue)
	}
	r.writeNotPrinted(w, "fields_differ", r.FieldsDiffering, len(r.ReportedFieldsDiffering))
	r.writeVerdict(w, r.Differences())
}

var priorityMembersCensus = tableWalkCensus{
	table: "priority_members",
	terms: `member_children as materialized (
	select parent_key, key from issues where parent_key is not null
),
members_seed as (
	select newest.from_id as key, newest.to_id as priority
	from (
		` + prioritystore.AdvancesTupleRead(`, t.asserted`, ``) + `
	) newest
	join issues i on i.key = newest.from_id
	where newest.asserted
),
` + prioritystore.AdvancesMemberWalk("member_children", refs.IssueDepthCap),
	walk: `select priority as priority_id,
	       key as issue_key,
	       bool_or(depth = 0) as own,
	       bool_or(depth > 0) as inherited
	from members_spread
	group by priority, key`,
	keys:   []string{"priority_id", "issue_key"},
	values: []string{"own", "inherited"},
	digest: `priority_id, issue_key, own::text, inherited::text`,
	sample: `priority_id, issue_key, own, inherited`,
}

const issueNewestEventHour = `case when i.last_seq > 0 and i.last_event_at_seq = i.last_seq
	            then date_bin('1 hour', i.last_event_at, timestamptz '2000-01-01 00:00:00+00') end`

const priorityMemberFieldsDifferingQuery = `
	select m.priority_id, m.issue_key,
	       m.project_key, m.status, m.closed_at, m.claimed, m.last_seq::bigint, m.last_event_at, m.last_event_at_seq, m.newest_event_hour, m.rank, m.created_at,
	       i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq::bigint, i.last_event_at, i.last_event_at_seq,
	       ` + issueNewestEventHour + `, i.rank, i.created_at
	from priority_members m
	join issues i on i.key = m.issue_key
	where (m.project_key, m.status, m.closed_at, m.claimed, m.last_seq, m.last_event_at, m.last_event_at_seq, m.newest_event_hour, m.rank, m.created_at)
	      is distinct from (i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq, i.last_event_at, i.last_event_at_seq,
	                        ` + issueNewestEventHour + `, i.rank, i.created_at)`

func CensusPriorityMembers(ctx context.Context, database store.Snapshots) (*PriorityMembersReport, error) {
	tx, err := beginCensus(ctx, database, priorityMembersCensus.table)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	walk, err := censusTableWalkIn[PriorityMemberDifference](ctx, tx, priorityMembersCensus)
	if err != nil {
		return nil, err
	}
	report := &PriorityMembersReport{tableWalkReport: *walk}
	if err := tx.QueryRow(ctx, `select
		(select count(*) from (`+priorityMemberFieldsDifferingQuery+`
		) fields_differing),
		(select count(*) from priority_members m where not exists (select from issues i where i.key = m.issue_key))`,
	).Scan(&report.FieldsDiffering, &report.IssueGone); err != nil {
		return nil, fmt.Errorf("read priority_members fields_differing and issue_gone: %w", err)
	}
	if report.FieldsDiffering > 0 {
		diffs, err := readPriorityMemberFieldsDiffs(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("read priority_members fields_differ samples: %w", err)
		}
		report.ReportedFieldsDiffering = diffs
	}
	return report, nil
}

func readPriorityMemberFieldsDiffs(ctx context.Context, tx pgx.Tx) ([]PriorityMemberFieldsDifference, error) {
	rows, err := tx.Query(ctx, priorityMemberFieldsDifferingQuery+`
		order by m.priority_id collate "C", m.issue_key collate "C"
		limit `+strconv.Itoa(reportedDifferences))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PriorityMemberFieldsDifference, error) {
		var d PriorityMemberFieldsDifference
		targets := append([]any{&d.PriorityID, &d.IssueKey}, d.Stored.scanTargets()...)
		err := row.Scan(append(targets, d.Issue.scanTargets()...)...)
		return d, err
	})
}
