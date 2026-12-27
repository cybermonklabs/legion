// Package prclosestore stores Dispatch's closes of stale pull requests.
package prclosestore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Store records each close and its event through broker.
type Store struct {
	pool   *store.Pool
	broker *events.Broker
}

// New is a Store on pool.
func New(pool *store.Pool, broker *events.Broker) *Store { return &Store{pool: pool, broker: broker} }

// Candidate is a pull request to close under Rule, with what an earlier pass recorded of it.
type Candidate struct {
	Repo                              string
	Number                            int
	StoredHeadState                   string
	Issue, Project, Status, Rule, URL string
	EntryEvent                        *int64
	EnteredAt                         time.Time
	IdleSince                         *time.Time
	Claim                             *model.Actor
	Attempt                           Attempt
}

var stateTypes = asof.IssueStateList()

var statusEntry = `left join lateral (
	select e.id, e.created_at from events e
	where i.status in ('done', 'backlog') and e.issue_key = i.key
		and e.type in ` + stateTypes + ` and e.payload->>'status' = i.status
		and e.seq > coalesce((
			select prior.seq from events prior
			where prior.issue_key = i.key and prior.type in ` + stateTypes + ` and prior.payload->>'status' is distinct from i.status
			order by prior.seq desc limit 1
		), 0)
	order by e.seq limit 1
) entry on true`

const entryTime = `coalesce(entry.created_at, case when i.status = 'done' then i.closed_at end, i.updated_at)`

func priorityTerms(seed string) string {
	return refs.IssueChainTerm("chain", seed) + ", " + prioritystore.AdvancesTermsJoining(prioritystore.AdvancesChainOf("chain"), prioritystore.AdvancesLiveJoin)
}

const hasPriority = `(cardinality(a.ids) > 0 or cardinality(a.inherited) > 0)`

var candidateStatement = `with recursive attempts as materialized (
	select h.repo, h.number, p.issue_key, p.status as attempt_status, p.rule, h.url, h.state, p.entry_event,
		p.entered_at, p.idle_since, p.id, p.comment_id, p.commented_at, p.attempted_at, p.refused_at,
		p.close_sent_at is not null as close_sent
	from pull_request_closes p
	join pull_request_heads h on h.repo = p.repo and h.number = p.number
	where p.closed_at is null and p.dropped_at is null
), new_heads as materialized (
	select h.repo, h.number, h.issue_key, h.event_at, h.url
	from pull_request_heads h
	where h.state = 'open' and h.issue_key is not null
		and not exists (select 1 from attempts p where p.repo = h.repo and p.number = h.number)
), idle_subjects as (
	select distinct h.issue_key from new_heads h where $3::boolean and h.event_at < $2
), ` + priorityTerms(`idle_subjects s join issues i on i.key = s.issue_key where i.status not in ('done', 'backlog')`) + `, entries as (
	select h.repo, h.number, h.issue_key, h.url, entry.id as entry_event,
		case when i.status in ('done', 'backlog') then i.status else 'idle' end as rule,
		case when i.status in ('done', 'backlog') then ` + entryTime + ` else h.event_at end as entered_at,
		case when i.status not in ('done', 'backlog') then h.event_at end as idle_since
	from new_heads h join issues i on i.key = h.issue_key
	left join advances a on a.issue_key = i.key collate "C"
	` + statusEntry + `
	where i.status = 'done' or (i.status = 'backlog' and ` + entryTime + ` <= $1)
		or (i.status not in ('done', 'backlog') and h.event_at < $2 and ` + hasPriority + `)
), candidates as (
	select repo, number, issue_key, rule, url, state, entry_event, entered_at, idle_since,
		id, comment_id, commented_at, attempted_at, refused_at, close_sent, attempt_status from attempts
	union all
	select e.repo, e.number, e.issue_key, e.rule, e.url, 'open', e.entry_event, e.entered_at, e.idle_since,
		null, null, null, null, null, false, null from entries e
	where not exists (
		select 1 from pull_request_closes p
		where p.repo = e.repo and p.number = e.number and p.issue_key = e.issue_key and p.rule = e.rule
			and p.entry_event is not distinct from e.entry_event and p.idle_since is not distinct from e.idle_since
			and (p.closed_at is not null or p.dropped_at is not null)
	)
)
select repo, number, issue_key, rule, url, state, entry_event, entered_at, idle_since,
	id, comment_id, commented_at, attempted_at, close_sent, coalesce(attempt_status, '')
from candidates
order by (refused_at is not null), refused_at, (id is null), (rule = 'idle'), entered_at desc, repo, number, id`

// Candidates lists the pull requests to close, unfinished attempts among them. An issue in backlog
// counts if it entered backlog by backlogBefore. A pull request of an open issue that advances a
// priority counts if idle is true and it last changed before idleBefore.
func (s *Store) Candidates(ctx context.Context, backlogBefore, idleBefore time.Time, idle bool) ([]Candidate, error) {
	rows, err := s.pool.Query(ctx, candidateStatement, backlogBefore, idleBefore, idle)
	if err != nil {
		return nil, fmt.Errorf("list pull request close candidates: %w", err)
	}
	defer rows.Close()
	var candidates []Candidate
	for rows.Next() {
		var row Candidate
		var id *int64
		var attemptedAt *time.Time
		if err := rows.Scan(&row.Repo, &row.Number, &row.Issue, &row.Rule, &row.URL, &row.StoredHeadState,
			&row.EntryEvent, &row.EnteredAt, &row.IdleSince,
			&id, &row.Attempt.CommentID, &row.Attempt.CommentedAt, &attemptedAt, &row.Attempt.CloseSent, &row.Attempt.status); err != nil {
			return nil, fmt.Errorf("scan a pull request close candidate: %w", err)
		}
		if id != nil {
			row.Attempt.ID, row.Attempt.AttemptedAt = *id, *attemptedAt
		}
		candidates = append(candidates, row)
	}
	return candidates, rows.Err()
}

const issueSelect = `select i.project_key, i.status, i.claimed_by`

var statusIssueStatement = issueSelect + `, entry.id, ` + entryTime + `
	from issues i ` + statusEntry + ` where i.key = $1`

var idleIssueStatement = `with recursive ` + priorityTerms(`issues i where i.key = $1`) + `
	` + issueSelect + `, coalesce(` + hasPriority + `, false), root.key, root.project_key
	from issues i
	left join advances a on a.issue_key = i.key collate "C"
	left join lateral (
		select parent.key, parent.project_key
		from chain c join issues parent on parent.key = c.key
		where c.depth > 0 and exists (select 1 from unnest(parent.labels) as label where ` + legion.LabelSQL + `)
		order by c.depth limit 1
	) root on true where i.key = $1`

// ErrNoIssue is a Snapshot's answer for a candidate whose issue is gone.
var ErrNoIssue = errors.New("no such issue")

// Snapshot reads one state of the database until it is closed.
type Snapshot struct{ tx pgx.Tx }

// Snapshot opens a read-only snapshot, which its caller closes.
func (s *Store) Snapshot(ctx context.Context) (*Snapshot, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	return &Snapshot{tx: tx}, nil
}

// Queryer reads other modules' rows in the snapshot.
func (s *Snapshot) Queryer() store.Queryer { return s.tx }

// Commit ends the snapshot and answers its error.
func (s *Snapshot) Commit(ctx context.Context) error { return s.tx.Commit(ctx) }

// Close ends the snapshot, and does nothing after Commit.
func (s *Snapshot) Close(ctx context.Context) { _ = s.tx.Rollback(ctx) }

// Root is the nearest issue above another that carries the Legion label.
type Root struct{ Issue, Project string }

// IdleIssue reads the project, status and claim of row's issue into row. It answers whether the
// issue advances a priority, and its root where it has one.
func (s *Snapshot) IdleIssue(ctx context.Context, row *Candidate) (advances bool, root *Root, err error) {
	var ancestor, ancestorProject *string
	err = s.tx.QueryRow(ctx, idleIssueStatement, row.Issue).Scan(&row.Project, &row.Status, &row.Claim, &advances, &ancestor, &ancestorProject)
	if err != nil {
		return false, nil, issueError(err)
	}
	if ancestor != nil {
		root = &Root{Issue: *ancestor, Project: *ancestorProject}
	}
	return advances, root, nil
}

// StatusIssue reads the project, status and claim of row's issue into row. For an issue in done or
// backlog, it answers the event that put the issue there, nil where there is none, and when: without
// that event, the time the issue closed or last changed.
func (s *Snapshot) StatusIssue(ctx context.Context, row *Candidate) (entry *int64, enteredAt time.Time, err error) {
	err = s.tx.QueryRow(ctx, statusIssueStatement, row.Issue).Scan(&row.Project, &row.Status, &row.Claim, &entry, &enteredAt)
	return entry, enteredAt, issueError(err)
}

func issueError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoIssue
	}
	return err
}
