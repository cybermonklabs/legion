package graphcensus

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// PriorityMemberDifference is one disagreement between priority_members and the recursive walk
// over priority_tuples and issues: a pair one side holds and the other does not hold with the same
// own and inherited, with the values of the side that holds it. A pair both sides hold with other
// values is one difference in each direction, so the report shows both sides' values.
type PriorityMemberDifference struct {
	PriorityID string
	IssueKey   string
	Own        bool
	Inherited  bool
}

func (d PriorityMemberDifference) censusFields() string {
	return fmt.Sprintf("priority=%s issue=%s own=%t inherited=%t", d.PriorityID, d.IssueKey, d.Own, d.Inherited)
}

// PriorityMemberFields are the issue values priority_members stores on each row (migration
// 20261206010100), as a row stores them or as its issue holds them: the project, the status,
// when it closed, whether a session holds it (claimed_by is not null), its last_seq and its
// newest-event pair (last_event_at, last_event_at_seq). A row written before that migration and
// not yet filled holds them null.
type PriorityMemberFields struct {
	Project        *string
	Status         *string
	ClosedAt       *time.Time
	Claimed        *bool
	LastSeq        *int64
	LastEventAt    *time.Time
	LastEventAtSeq *int64
}

func (f PriorityMemberFields) String() string {
	return fmt.Sprintf("project=%s status=%s closed_at=%s claimed=%s last_seq=%s last_event_at=%s last_event_at_seq=%s",
		fieldText(f.Project), fieldText(f.Status), fieldText(f.ClosedAt), fieldText(f.Claimed),
		fieldText(f.LastSeq), fieldText(f.LastEventAt), fieldText(f.LastEventAtSeq))
}

// scanTargets are f's targets in the order priorityMemberFieldsDifferingQuery answers them.
func (f *PriorityMemberFields) scanTargets() []any {
	return []any{&f.Project, &f.Status, &f.ClosedAt, &f.Claimed, &f.LastSeq, &f.LastEventAt, &f.LastEventAtSeq}
}

// fieldText is the value p points to as the census prints it, and null for none.
func fieldText[T any](p *T) string {
	if p == nil {
		return "null"
	}
	if at, isTime := any(*p).(time.Time); isTime {
		return at.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprint(*p)
}

// PriorityMemberFieldsDifference is a row of priority_members whose stored fields are not its
// issue's: the pair, what the row stores and what the issue holds.
type PriorityMemberFieldsDifference struct {
	PriorityID string
	IssueKey   string
	Stored     PriorityMemberFields
	Issue      PriorityMemberFields
}

// PriorityMemberChainDifference is a row of priority_members whose stored chain of projects
// (migration 20261207080700) is not the one its walk gives: the pair, the chain the row stores, nil
// where it is null, and the walk's.
type PriorityMemberChainDifference struct {
	PriorityID string
	IssueKey   string
	Stored     []string
	Walk       []string
}

// chainText is a chain as the census prints it, {A,B}, and null for a chain the table holds null.
func chainText(chain []string) string {
	if chain == nil {
		return "null"
	}
	return "{" + strings.Join(chain, ",") + "}"
}

// PriorityMembersReport is the census of priority_members against the recursive walk over its two
// sources (`priority_tuples` and `issues.parent_key`), of the fields each row stores against its
// issue's, and of the chain of projects each row stores against its walk's, taken in one read-only
// repeatable-read transaction so every side reads one snapshot: the walk's census of the pairs
// (tableWalkReport), the rows whose stored fields are not their issue's, and the rows whose chain
// is not their walk's. ChainsCompared says whether the census compared the chains: only once the
// record of the chain fill (priority_members_chain_fill, store.PriorityMembersChainFill) reads
// done, since a row that fill has not reached holds its chain null and the priorities read walks
// until then (api/priority_queries.go, priorityMembersChainFilled). After that a null chain is a
// difference.
type PriorityMembersReport struct {
	tableWalkReport[PriorityMemberDifference]
	FieldsDiffering         int64
	ReportedFieldsDiffering []PriorityMemberFieldsDifference
	ChainsCompared          bool
	ChainsDiffering         int64
	ReportedChainsDiffering []PriorityMemberChainDifference
}

// Differences is the total number of disagreements: the pairs of each direction, the rows whose
// stored fields are not their issue's, and the rows whose chain is not their walk's.
func (r *PriorityMembersReport) Differences() int64 {
	return r.tableWalkReport.Differences() + r.FieldsDiffering + r.ChainsDiffering
}

// Equal answers whether priority_members matches the walk and its issues: zero differences in
// either direction, no row whose fields are not its issue's and no row whose chain is not its
// walk's. Zero differences of the pairs alone makes the two counts and the two digests equal
// (tableWalkReport.Equal); Write still prints both counts and both digests.
func (r *PriorityMembersReport) Equal() bool {
	return r.Differences() == 0
}

// Write prints the census summary, up to reportedDifferences disagreements per direction, the
// count of the rows whose fields differ with up to reportedDifferences of them, and the count of
// the rows whose chain differs with up to reportedDifferences of them, or that the chains were not
// compared.
func (r *PriorityMembersReport) Write(w io.Writer) {
	r.writeSides(w)
	fmt.Fprintf(w, "census: priority_members fields_differing=%s\n", pgmigrate.Thousands(r.FieldsDiffering))
	for _, d := range r.ReportedFieldsDiffering {
		fmt.Fprintf(w, "census: priority_members fields_differ priority=%s issue=%s stored=(%s) issue=(%s)\n",
			d.PriorityID, d.IssueKey, d.Stored, d.Issue)
	}
	r.writeNotPrinted(w, "fields_differ", r.FieldsDiffering, len(r.ReportedFieldsDiffering))
	if r.ChainsCompared {
		fmt.Fprintf(w, "census: priority_members chains_differing=%s\n", pgmigrate.Thousands(r.ChainsDiffering))
		for _, d := range r.ReportedChainsDiffering {
			fmt.Fprintf(w, "census: priority_members chain_differs priority=%s issue=%s stored=%s walk=%s\n",
				d.PriorityID, d.IssueKey, chainText(d.Stored), chainText(d.Walk))
		}
		r.writeNotPrinted(w, "chain_differs", r.ChainsDiffering, len(r.ReportedChainsDiffering))
	} else {
		fmt.Fprintf(w, "census: priority_members chains not compared: the record of the chain fill (priority_members_chain_fill) reads not done\n")
	}
	r.writeVerdict(w, r.Differences())
}

// priorityMembersWalkCTE computes the authoritative `advances` membership from priority_tuples
// and issues.parent_key with the priorities read's own downward walk
// (prioritystore.AdvancesMemberWalk, which api/priority_queries.go's priorityMemberTerms splice),
// over live and gone priorities alike and restricted to existing issues, bounded by
// refs.IssueDepthCap (32). Each pair's `nearest` is the fewest links of the walk from an issue
// that states the priority down to the member issue, 0 where the member issue states it itself.
var priorityMembersWalkCTE = `
with recursive member_children as materialized (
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
` + prioritystore.AdvancesMemberWalk("member_children", refs.IssueDepthCap) + `,
walk as materialized (
	select priority as priority_id,
	       key as issue_key,
	       bool_or(depth = 0) as own,
	       bool_or(depth > 0) as inherited,
	       min(depth) as nearest
	from members_spread
	group by priority, key
)`

// priorityMembersDifferenceTerms follow priorityMembersWalkCTE: `tbl` is priority_members read
// once, and `only_tbl` and `only_walk` are the rows each side holds that the other does not hold
// with the same own and inherited, each with its own side's values.
const priorityMembersDifferenceTerms = `,
tbl as materialized (
	select priority_id, issue_key, own, inherited from priority_members
),
only_tbl as (
	select t.priority_id, t.issue_key, t.own, t.inherited
	from tbl t
	left join walk w on w.priority_id = t.priority_id and w.issue_key = t.issue_key
	where w.priority_id is null
	   or t.own is distinct from w.own
	   or t.inherited is distinct from w.inherited
),
only_walk as (
	select w.priority_id, w.issue_key, w.own, w.inherited
	from walk w
	left join tbl t on t.priority_id = w.priority_id and t.issue_key = w.issue_key
	where t.priority_id is null
	   or w.own is distinct from t.own
	   or w.inherited is distinct from t.inherited
)`

// priorityMembersChainTerms follow priorityMembersWalkCTE: `walk_climb` climbs from the member
// issue of each pair of the walk up issues.parent_key its `nearest` links, to the nearest issue
// that states its priority, with the project of each issue it reaches, the member issue's first;
// `walk_chains` is each pair's chain, the distinct projects of its climb in byte order (collate
// "C"), the rule migration 20261207080700 writes each row's chain by; and `chains_differing` is
// each row of priority_members whose chain is not its pair's walk's, a null chain among them. A
// row whose pair the walk does not hold is the pairs' census's to name (only_in_table).
const priorityMembersChainTerms = `,
walk_climb (priority_id, issue_key, project_key, parent_key, steps) as (
	select w.priority_id, w.issue_key, i.project_key, i.parent_key, w.nearest
	from walk w
	join issues i on i.key = w.issue_key
	union all
	select c.priority_id, c.issue_key, p.project_key, p.parent_key, c.steps - 1
	from walk_climb c
	join issues p on p.key = c.parent_key
	where c.steps > 0
),
walk_chains as (
	select priority_id, issue_key, array_agg(project_key order by project_key collate "C") as chain_projects
	from (select distinct priority_id, issue_key, project_key from walk_climb) climbed
	group by priority_id, issue_key
),
chains_differing as (
	select m.priority_id, m.issue_key, m.chain_projects as stored, w.chain_projects as walked
	from priority_members m
	join walk_chains w on w.priority_id = m.priority_id and w.issue_key = m.issue_key
	where m.chain_projects is distinct from w.chain_projects
)`

// priorityMemberFieldsDifferingQuery reads the rows of priority_members whose stored fields are not
// their issue's (PriorityMemberFields), each with both: the census counts them and takes its
// samples from them, so the count and the samples read one predicate. A row whose issue is gone has
// no issue to differ from, and the pairs' census names it (only_in_table).
const priorityMemberFieldsDifferingQuery = `
	select m.priority_id, m.issue_key,
	       m.project_key, m.status, m.closed_at, m.claimed, m.last_seq::bigint, m.last_event_at, m.last_event_at_seq,
	       i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq::bigint, i.last_event_at, i.last_event_at_seq
	from priority_members m
	join issues i on i.key = m.issue_key
	where (m.project_key, m.status, m.closed_at, m.claimed, m.last_seq, m.last_event_at, m.last_event_at_seq)
	      is distinct from (i.project_key, i.status, i.closed_at, i.claimed_by is not null, i.last_seq, i.last_event_at, i.last_event_at_seq)`

// CensusPriorityMembers compares priority_members against the recursive walk over priority_tuples
// and issues on database, the fields each of its rows stores against its issue's, and, once the
// record of the chain fill reads done, the chain each row stores against its walk's, in one
// repeatable-read read-only transaction. Zero differences means the projection equals its sources,
// counted and digested. No field of a pair is null, and each side's digest reads the rows in
// (priority_id, issue_key) order under collate "C".
func CensusPriorityMembers(ctx context.Context, database *store.Store) (*PriorityMembersReport, error) {
	tx, err := beginCensus(ctx, database, "priority_members")
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	walk, err := censusTableWalkIn[PriorityMemberDifference](ctx, tx, "priority_members",
		priorityMembersWalkCTE+priorityMembersDifferenceTerms,
		`priority_id, issue_key, own::text, inherited::text`,
		`priority_id, issue_key, own, inherited`, `priority_id collate "C", issue_key collate "C"`)
	if err != nil {
		return nil, err
	}
	report := &PriorityMembersReport{tableWalkReport: *walk}
	if err := tx.QueryRow(ctx, `select count(*) from (`+priorityMemberFieldsDifferingQuery+`
		) fields_differing`).Scan(&report.FieldsDiffering); err != nil {
		return nil, fmt.Errorf("read priority_members fields_differing: %w", err)
	}
	if report.FieldsDiffering > 0 {
		diffs, err := readPriorityMemberFieldsDiffs(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("read priority_members fields_differ samples: %w", err)
		}
		report.ReportedFieldsDiffering = diffs
	}
	if err := tx.QueryRow(ctx, `select done from priority_members_chain_fill`).Scan(&report.ChainsCompared); err != nil {
		return nil, fmt.Errorf("read whether the priority_members chain fill is done: %w", err)
	}
	if report.ChainsCompared {
		if err := readPriorityMemberChainDiffs(ctx, tx, report); err != nil {
			return nil, fmt.Errorf("read priority_members chains_differing: %w", err)
		}
	}
	return report, nil
}

// readPriorityMemberFieldsDiffs reads the first reportedDifferences rows of
// priorityMemberFieldsDifferingQuery in the order the report prints them.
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

// readPriorityMemberChainDiffs reads into report how many rows of priority_members hold a chain
// that is not their walk's (priorityMembersChainTerms) and the first reportedDifferences of them in
// the order the report prints them, in one statement, so the count and the samples read one walk.
func readPriorityMemberChainDiffs(ctx context.Context, tx pgx.Tx, report *PriorityMembersReport) error {
	rows, err := tx.Query(ctx, priorityMembersWalkCTE+priorityMembersChainTerms+`
		select priority_id, issue_key, stored, walked, count(*) over ()
		from chains_differing
		order by priority_id collate "C", issue_key collate "C"
		limit `+strconv.Itoa(reportedDifferences))
	if err != nil {
		return err
	}
	var d PriorityMemberChainDifference
	_, err = pgx.ForEachRow(rows, []any{&d.PriorityID, &d.IssueKey, &d.Stored, &d.Walk, &report.ChainsDiffering}, func() error {
		report.ReportedChainsDiffering = append(report.ReportedChainsDiffering, d)
		d = PriorityMemberChainDifference{}
		return nil
	})
	return err
}
