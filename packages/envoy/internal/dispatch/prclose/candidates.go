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

// Rules names every rule a close attempt records, the words pull_request_closes.rule admits.
var Rules = []string{ruleDone, ruleBacklog, ruleIdle}

type candidate struct {
	repo                              string
	number                            int
	storedHeadState                   string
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

// candidateStatement reads unfinished attempts independently of eligibility so a close made on
// GitHub can be recorded after the issue moves. Refused attempts take turns after new work.
// A quiet pass does only this read.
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

func (c *Closer) candidates(ctx context.Context, now time.Time) ([]candidate, error) {
	rows, err := c.pool.Query(ctx, candidateStatement, now.Add(-backlogWait), now.Add(-idleAfter), c.envoy != nil)
	if err != nil {
		return nil, fmt.Errorf("list pull request close candidates: %w", err)
	}
	defer rows.Close()
	var candidates []candidate
	for rows.Next() {
		var row candidate
		var id *int64
		var attemptedAt *time.Time
		if err := rows.Scan(&row.repo, &row.number, &row.issue, &row.rule, &row.url, &row.storedHeadState,
			&row.entryEvent, &row.enteredAt, &row.idleSince,
			&id, &row.attempt.commentID, &row.attempt.commentedAt, &attemptedAt, &row.attempt.closeSent, &row.attempt.status); err != nil {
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
// admission also protects it, even before the daemon has recorded any phase for that issue. Only
// an issue of a project Dispatch reads a daemon of is protected (legion.ReadSourceOf): one with an
// address, typed or retired, or one with none of whose daemon a good snapshot read has been
// recorded since the project was created or since a delete forgot its daemon.
func legionBusy(ctx context.Context, tx pgx.Tx, project, issue string, idle bool) (bool, error) {
	if _, err := legion.ReadSourceOf(ctx, tx, project); errors.Is(err, legion.ErrNoSettings) {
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
