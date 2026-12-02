package prclose

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	ruleDone    = "done"
	ruleBacklog = "backlog"
	ruleIdle    = "idle"
	backlogWait = time.Hour
	idleAfter   = 7 * 24 * time.Hour
)

type candidate struct {
	repo                              string
	number                            int
	issue, project, status, rule, url string
	entryEvent                        *int64
	enteredAt                         time.Time
	idleSince                         *time.Time
	claim                             *model.Actor
	attempt                           attempt
}

var stateTypes = asof.IssueStateList()

// statusEntry finds the first state event in the current run of the issue's own status (R1, R3).
// Match the partial index's literal type list so both walks can use it on every execution.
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

// candidateStatement names unfinished attempts before new work, then status entries (R1) before
// idle entries (R2). The same entry cannot close twice (R3). A quiet pass does only this read.
var candidateStatement = `with recursive heads as materialized (
	select h.repo, h.number, h.issue_key, h.state, h.event_at, h.url
	from pull_request_heads h
	where h.issue_key is not null and (h.state = 'open' or (h.state = 'closed' and exists (
		select 1 from pull_request_closes p where p.repo = h.repo and p.number = h.number
			and p.closed_at is null and p.comment_id is not null
	)))
), idle_subjects as (
	select distinct h.issue_key from heads h
	where $3::boolean and (h.event_at < $2 or exists (
		select 1 from pull_request_closes p where p.repo = h.repo and p.number = h.number
			and p.rule = 'idle' and p.closed_at is null
	))
), ` + priorityTerms(`idle_subjects s join issues i on i.key = s.issue_key where i.status not in ('done', 'backlog')`) + `, entries as (
	select h.*, i.project_key, i.status, i.claimed_by, entry.id as entry_event,
		case when i.status in ('done', 'backlog') then i.status else 'idle' end as rule,
		case when i.status in ('done', 'backlog') then ` + entryTime + ` else h.event_at end as entered_at,
		case when i.status not in ('done', 'backlog') then h.event_at end as idle_since
	from heads h join issues i on i.key = h.issue_key
	left join advances a on a.issue_key = i.key collate "C"
	` + statusEntry + `
	where i.status = 'done' or (i.status = 'backlog' and ` + entryTime + ` <= $1)
		or (i.status not in ('done', 'backlog') and ` + hasPriority + `)
)
select e.repo, e.number, e.issue_key, e.project_key, e.status, e.rule, e.url, e.entry_event,
	coalesce(p.entered_at, e.entered_at), coalesce(p.idle_since, e.idle_since),
	e.claimed_by, p.id, p.comment_id, p.commented_at, p.attempted_at
from entries e
left join lateral (
	select p.id, p.entered_at, p.idle_since, p.comment_id, p.commented_at, p.attempted_at
	from pull_request_closes p
	where p.repo = e.repo and p.number = e.number and p.issue_key = e.issue_key and p.rule = e.rule
		and p.closed_at is null and p.entry_event is not distinct from e.entry_event
		and ((e.state = 'closed' and p.comment_id is not null) or
			(e.state = 'open' and (e.rule <> 'idle' or p.comment_id is null or
				e.event_at <= p.commented_at + make_interval(secs => $4))))
	order by p.attempted_at desc, p.id desc limit 1
) p on true
where p.id is not null or (e.state = 'open' and (e.rule <> 'idle' or e.event_at < $2) and not exists (
	select 1 from pull_request_closes recorded
	where recorded.repo = e.repo and recorded.number = e.number and recorded.rule = e.rule
		and recorded.entry_event is not distinct from e.entry_event
		and recorded.idle_since is not distinct from e.idle_since and recorded.closed_at is not null
))
order by (p.id is null), (e.rule = 'idle'), coalesce(p.entered_at, e.entered_at) desc, e.repo, e.number`

func (c *Closer) candidates(ctx context.Context, now time.Time) ([]candidate, error) {
	rows, err := c.pool.Query(ctx, candidateStatement, now.Add(-backlogWait), now.Add(-idleAfter), c.envoy != nil, ownCommentEcho.Seconds())
	if err != nil {
		return nil, fmt.Errorf("list pull request close candidates: %w", err)
	}
	defer rows.Close()
	var candidates []candidate
	for rows.Next() {
		var row candidate
		var id *int64
		var attemptedAt *time.Time
		if err := rows.Scan(&row.repo, &row.number, &row.issue, &row.project, &row.status, &row.rule, &row.url,
			&row.entryEvent, &row.enteredAt, &row.idleSince, &row.claim,
			&id, &row.attempt.commentID, &row.attempt.commentedAt, &attemptedAt); err != nil {
			return nil, fmt.Errorf("scan a pull request close candidate: %w", err)
		}
		if id != nil {
			row.attempt.id, row.attempt.attemptedAt = *id, *attemptedAt
		}
		candidates = append(candidates, row)
	}
	return candidates, rows.Err()
}

const issueSelect = `select i.project_key, i.status, i.claimed_by`

var statusIssueStatement = issueSelect + `, entry.id, ` + entryTime + `
	from issues i ` + statusEntry + ` where i.key = $1`

// The closest labeled ancestor may live in another project. Read its actual project,
// not the subject project carried down the shared chain (R2).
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

// storeEligible reads today's status, entry, priority, claim and workflow state in one snapshot.
// The caller checks session liveness only after this transaction has ended (R2, R3).
func (c *Closer) storeEligible(ctx context.Context, row *candidate, now time.Time) (bool, error) {
	tx, err := c.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	idle := row.rule == ruleIdle
	var ancestor, ancestorProject *string
	if idle {
		var advances bool
		err = tx.QueryRow(ctx, idleIssueStatement, row.issue).Scan(&row.project, &row.status, &row.claim, &advances, &ancestor, &ancestorProject)
		if err == nil && (!advances || row.status == ruleDone || row.status == ruleBacklog) {
			return false, nil
		}
	} else {
		var currentEntry *int64
		var enteredAt time.Time
		err = tx.QueryRow(ctx, statusIssueStatement, row.issue).Scan(&row.project, &row.status, &row.claim, &currentEntry, &enteredAt)
		if err == nil {
			if row.status != row.rule || !sameEntry(row.entryEvent, currentEntry) ||
				(row.rule == ruleBacklog && enteredAt.After(now.Add(-backlogWait))) {
				return false, nil
			}
			if row.attempt.id == 0 {
				row.enteredAt = enteredAt
			}
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	busy, err := legionBusy(ctx, tx, row.project, row.issue, idle)
	if err != nil || busy {
		return false, err
	}
	if idle && ancestor != nil {
		busy, err = legionBusy(ctx, tx, *ancestorProject, *ancestor, true)
		if err != nil || busy {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

func sameEntry(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// legionBusy protects an issue in a recorded phase under R3; under R2 a slot or a place in
// admission also protects it, even before the daemon has recorded any phase for that issue.
func legionBusy(ctx context.Context, tx pgx.Tx, project, issue string, idle bool) (bool, error) {
	if _, err := legion.GetSettings(ctx, tx, project); errors.Is(err, legion.ErrNoSettings) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	current, err := legion.ReadIssue(ctx, tx, project, issue)
	if err != nil {
		return false, err
	}
	if current.Recorded && current.State.Phase != legion.PhaseDone {
		return true, nil
	}
	if a := current.Admission; idle && a != nil {
		_, _, waiting := a.Place(issue)
		return slices.Contains(a.Active, issue) || waiting ||
			slices.ContainsFunc(a.Blocked, func(b legion.BlockedIssue) bool { return b.Issue == issue }), nil
	}
	return false, nil
}
