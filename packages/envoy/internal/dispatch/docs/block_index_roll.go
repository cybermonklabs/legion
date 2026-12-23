package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const blockIndexEventPage = 1000

var readEventPage = `
	with page as (
		select id, type, issue_key, case type
			when 'artifact.version' then ` + store.CastableUUID(`payload->>'artifact_id'`) + `
			when 'artifact.created' then ` + store.CastableUUID(`payload->'artifact'->>'id'`) + `
		end as artifact_id, case when type in ('comment.created', 'comment.answered')
			then ` + store.CastableUUID(`payload->>'id'`) + `
		end as comment_id
		from events
		where id > $1 and id <= $2
		order by id
		limit $3
	),
	named as (
		select a.id from artifacts a
		where a.kind = 'doc' and (
			a.id = any(array(select artifact_id from page where artifact_id is not null))
			or a.issue_key = any(array(select distinct issue_key from page where type = 'issue.created' and issue_key is not null)))
	),
	commented as (
		select comment_id, min(id) as cause from page
		where comment_id is not null
		  and exists (select 1 from comments c where c.id = page.comment_id and c.node_kind is null)
		group by comment_id
	)
	select (select count(*) from page), (select max(id) from page),
	       coalesce((select array_agg(id::text order by id) from named), '{}'),
	       coalesce((select array_agg(comment_id::text order by comment_id) from commented), '{}'),
	       coalesce((select array_agg(cause order by comment_id) from commented), '{}')`

var markVersionedDocuments = `
	with held as (
		select b.artifact_id from document_block_versions b
		where b.artifact_id = any($1::uuid[])
		  and ` + refs.OwedMarkAbsent("b", "$2::integer") + `
		  and not coalesce(b.store_version = b.version, false)
		order by b.artifact_id
		for no key update of b
	),
	marked as (
		update document_block_versions b set store_owed_at = coalesce(b.store_owed_at, now()), store_owed_rule = $2::integer
		from held
		where b.artifact_id = held.artifact_id and ` + refs.OwedMarkAbsent("b", "$2::integer") + `
		returning b.artifact_id
	)
	select count(*) from marked`

func (s *Service) readEventsAfterCursor(ctx context.Context, tick *BlockIndexTick) (full bool, debt objectPassDebt, err error) {
	if err := s.startAgainIfTheEventLogWasReset(ctx); err != nil {
		return false, objectPassDebt{}, err
	}
	horizon := s.blockIndexHorizon()
	if _, err := horizon.Safe(ctx); err != nil {
		return false, objectPassDebt{}, fmt.Errorf("read the event log's safe horizon: %w", err)
	}
	safe, safeAt := horizon.ProvenEvent()
	live, err := processes.Live(ctx, s.store.Pool)
	if err != nil {
		return false, objectPassDebt{}, err
	}
	tick.AnotherBuild = slices.ContainsFunc(live, func(process processes.Process) bool {
		return process.Commit != s.buildCommit
	})
	// A transaction whose events name comments that name no node, under owners its hold does not
	// cover, rolls back before it locks them, and the next attempt holds the owners it read.
	var held []store.Owner
	for attempt := 1; ; attempt++ {
		full, debt, err := s.readEventsHolding(ctx, tick, horizon, safe, safeAt, held)
		var unheld commentOwnersUnheld
		if !errors.As(err, &unheld) || attempt == commentOwnerHoldAttempts {
			return full, debt, err
		}
		held = unheld.owners
	}
}

// commentOwnerHoldAttempts is how many transactions one block-index tick begins, each holding the
// owners of the comments the one before it found unheld, before it answers that refusal and
// leaves the events to the next tick.
const commentOwnerHoldAttempts = 3

// commentOwnersUnheld is a tick's transaction finding that the comments its events name, whose
// rows name no node, stand under owners its hold does not cover (owners, every owner of those
// comments): it answers this before it locks them, waiting for none, and rolls back.
type commentOwnersUnheld struct{ owners []store.Owner }

func (e commentOwnersUnheld) Error() string {
	return fmt.Sprintf("the comments the events after the cursor name stand under owners %v, which the tick's transaction does not hold", e.owners)
}

// holdsEveryOwner reports whether held names every owner of owners.
func holdsEveryOwner(held, owners []store.Owner) bool {
	for _, owner := range owners {
		if !slices.Contains(held, owner) {
			return false
		}
	}
	return true
}

// readEventsHolding is the transaction of readEventsAfterCursor, which holds held before it begins
// (store.Pool.BeginHolding): the owners of the comments it locks, read by an attempt before it,
// and none on a tick's first attempt. The owners of the comments its page names are read in it
// and locked only where held covers them all, the lock its own LockOwners then takes granted at
// once; otherwise it answers commentOwnersUnheld with those owners, having locked none of them.
// Holding them before it begins puts them ahead of the events' ACCESS SHARE lock its first reads
// take, which conflicts with ACCESS EXCLUSIVE alone: a truncate of the log, which takes no owner
// lock.
func (s *Service) readEventsHolding(ctx context.Context, tick *BlockIndexTick, horizon *events.Horizon, safe int64, safeAt time.Time, held []store.Owner) (full bool, debt objectPassDebt, err error) {
	return s.readEventsHoldingOnce(ctx, tick, horizon, safe, safeAt, held)
}

// readEventsHoldingOnce is readEventsHolding's transaction, its event-log and cursor reads
// included.
func (s *Service) readEventsHoldingOnce(ctx context.Context, tick *BlockIndexTick, horizon *events.Horizon, safe int64, safeAt time.Time, held []store.Owner) (full bool, debt objectPassDebt, err error) {
	tx, err := s.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldOwners(held...))
	if err != nil {
		return false, objectPassDebt{}, err
	}
	defer tx.Rollback(ctx)
	queued, ledger := queueWrites(ctx, tx)
	evidence, err := s.checkTheEventLogUnderTheCursor(queued, tx)
	if err != nil {
		return false, objectPassDebt{}, fmt.Errorf("recheck the event log inside the block-index tick: %w", err)
	}
	if evidence.reset {
		if err := tx.Rollback(ctx); err != nil {
			return false, objectPassDebt{}, err
		}
		return false, objectPassDebt{}, s.startAgainFromTheFirstEvent(ctx, evidence)
	}
	newest, atSafe, err := events.EventCursorCheck(queued, tx, safe)
	if err != nil {
		return false, objectPassDebt{}, fmt.Errorf("check the block-index horizon against the event log: %w", err)
	}
	if events.EventLogWasReset(safe, safeAt, newest, atSafe) {
		horizon.Reset()
		if err := tx.Rollback(ctx); err != nil {
			return false, objectPassDebt{}, err
		}
		return false, objectPassDebt{}, nil
	}
	var cursor *int64
	var seen bool
	if err := tx.QueryRow(queued, `
		select coalesce(
			(select event_id from block_index_event_cursors where build_commit = $1),
			case when $2::bigint > 0 then coalesce(
				(select max(event_id) from block_index_event_cursors where marking_rule = $3::integer),
				(select event_id from graph_backfill_horizon where marking_rule = $3::integer),
				$2::bigint) end),
			coalesce((select another_build_seen from block_index_event_cursors where build_commit = $1), false)
	`, s.buildCommit, safe, s.markingRule).Scan(&cursor, &seen); err != nil {
		return false, objectPassDebt{}, fmt.Errorf("read this build's block-index event cursor: %w", err)
	}
	if cursor == nil {
		return false, objectPassDebt{owed: tick.AnotherBuild}, nil
	}
	next := max(*cursor, safe)
	finished := s.objectPassFinished.Load()
	owes := tick.AnotherBuild || seen || finished == 0 || s.now().Sub(time.Unix(0, finished)) >= objectPassInterval
	var read, written int
	var marked int64
	var named []string
	var commented refs.CommentWrite
	if safe > *cursor {
		var last *int64
		var comments []string
		var causes []int64
		if err := tx.QueryRow(queued, readEventPage, *cursor, safe, blockIndexEventPage).Scan(
			&read, &last, &named, &comments, &causes,
		); err != nil {
			return false, objectPassDebt{}, fmt.Errorf("read the events after the cursor: %w", err)
		}
		if full = read == blockIndexEventPage; full {
			next = *last
		}
		if !owes {
			if owes, err = graphcensus.EventsOweObjectPass(queued, tx, *cursor, next); err != nil {
				return false, objectPassDebt{}, err
			}
		}
		if len(comments) > 0 {
			owners, err := refs.CommentOwners(queued, tx, comments)
			if err != nil {
				return false, objectPassDebt{}, err
			}
			if !holdsEveryOwner(held, owners) {
				return false, objectPassDebt{}, commentOwnersUnheld{owners: owners}
			}
			if err := store.LockOwners(queued, tx, owners...); err != nil {
				return false, objectPassDebt{}, err
			}
			if commented, err = refs.CommentsNamingNoNode(queued, tx, comments, causes); err != nil {
				return false, objectPassDebt{}, err
			}
		}
	}
	var nextAt *time.Time
	if err := tx.QueryRow(queued, `select (select created_at from events where id = $1)`, next).Scan(&nextAt); err != nil {
		return false, objectPassDebt{}, fmt.Errorf("read the event at the cursor's next position: %w", err)
	}
	var recorded *time.Time
	if err := write(queued, tx, func(b *store.WriteBatch) error {
		b.Queue("move this build's block-index event cursor", `
			insert into block_index_event_cursors (build_commit, event_id, event_at, marking_rule, another_build_seen, object_nodes_owed_at)
			values ($1, $2, $6, $5, $4, case when $3 then clock_timestamp() end)
			on conflict (build_commit) do update
			set event_id = greatest(block_index_event_cursors.event_id, excluded.event_id),
			    event_at = case when block_index_event_cursors.event_id <= excluded.event_id
			                    then excluded.event_at else block_index_event_cursors.event_at end,
			    marking_rule = excluded.marking_rule,
			    another_build_seen = excluded.another_build_seen,
			    object_nodes_owed_at = coalesce(excluded.object_nodes_owed_at, block_index_event_cursors.object_nodes_owed_at)
			returning object_nodes_owed_at
		`, s.buildCommit, next, owes, tick.AnotherBuild, s.markingRule, nextAt).QueryRow(func(row pgx.Row) error {
			return row.Scan(&recorded)
		})
		return nil
	}); err != nil {
		return false, objectPassDebt{}, err
	}
	if len(named) > 0 {
		if err := write(queued, tx, func(b *store.WriteBatch) error {
			b.Queue("mark the documents the events after the cursor name", markVersionedDocuments, named, s.markingRule).QueryRow(func(row pgx.Row) error {
				return row.Scan(&marked)
			})
			return nil
		}); err != nil {
			return false, objectPassDebt{}, err
		}
	}
	if commented.Comments() > 0 {
		if err := write(queued, tx, func(b *store.WriteBatch) error {
			commented.Queue(b)
			return nil
		}); err != nil {
			return false, objectPassDebt{}, fmt.Errorf("write the nodes of the comments the events after the cursor name: %w", err)
		}
		written = commented.Comments()
	}
	if err := ledger.runQueue(ctx, nil); err != nil {
		return false, objectPassDebt{}, fmt.Errorf("write what the events after the cursor name: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, objectPassDebt{}, fmt.Errorf("commit what the events after the cursor name: %w", err)
	}
	tick.Events, tick.Marked, tick.Comments = read, int(marked), written
	return full, objectPassDebt{owed: recorded != nil, recorded: recorded}, nil
}

const blockIndexResetMessage = "dispatch: the event log was reset under the block index's event cursor; the tick forgot its horizon and reads the log again from its first event"

func (s *Service) startAgainIfTheEventLogWasReset(ctx context.Context) error {
	evidence, err := s.checkTheEventLogUnderTheCursor(ctx, s.store.Pool)
	if err != nil {
		return err
	}
	if !evidence.reset {
		return nil
	}
	return s.startAgainFromTheFirstEvent(ctx, evidence)
}

type blockIndexCursorEvidence struct {
	cursor, newest int64
	cursorAt       *time.Time
	reset          bool
}

func (s *Service) checkTheEventLogUnderTheCursor(ctx context.Context, q store.Queryer) (blockIndexCursorEvidence, error) {
	var evidence blockIndexCursorEvidence
	switch err := q.QueryRow(ctx, `
		select event_id, event_at from block_index_event_cursors where build_commit = $1
	`, s.buildCommit).Scan(&evidence.cursor, &evidence.cursorAt); {
	case errors.Is(err, pgx.ErrNoRows):
		return evidence, nil
	case err != nil:
		return evidence, fmt.Errorf("read this build's block-index event cursor to check the event log against it: %w", err)
	}
	newest, atCursor, err := events.EventCursorCheck(ctx, q, evidence.cursor)
	if err != nil {
		return evidence, fmt.Errorf("check the event log against this build's block-index event cursor: %w", err)
	}
	evidence.newest = newest
	evidence.reset = newest < evidence.cursor
	if evidence.cursorAt != nil {
		evidence.reset = events.EventLogWasReset(evidence.cursor, *evidence.cursorAt, newest, atCursor)
	}
	return evidence, nil
}

func (s *Service) startAgainFromTheFirstEvent(ctx context.Context, evidence blockIndexCursorEvidence) error {
	if _, err := s.store.Pool.Exec(ctx, `
		update block_index_event_cursors set event_id = 0, event_at = null
		where build_commit = $1 and event_id = $2 and event_at is not distinct from $3::timestamptz
	`, s.buildCommit, evidence.cursor, evidence.cursorAt); err != nil {
		return fmt.Errorf("move this build's block-index event cursor back to the start of the reset event log: %w", err)
	}
	s.blockIndexHorizon().Reset()
	s.log().Warn(blockIndexResetMessage, "cursor", evidence.cursor, "newest", evidence.newest)
	return nil
}

const objectPassBatches = 4

const orphanedNodesSwept = 20

const objectPassInterval = 10 * time.Minute

type objectPassDebt struct {
	owed     bool
	recorded *time.Time
}

func (s *Service) writeObjectNodesAnotherBuildWrote(ctx context.Context, tick *BlockIndexTick, debt objectPassDebt) (more bool, err error) {
	if !debt.owed {
		return false, nil
	}
	pass, passErr := graphcensus.WriteOwedObjectNodes(ctx, s.store, objectPassBatches)
	tick.ObjectNodes = int(pass.Rows)
	more = pass.More
	if pass.Moved != nil {
		s.log().Error("dispatch: block index left rows whose node the store holds in another project", "error", pass.Moved)
	}
	failed := []error{passErr}
	orphaned, err := graphcensus.OrphanedDocumentNodes(ctx, s.store.Pool, orphanedNodesSwept+1)
	failed = append(failed, err)
	more = more || len(orphaned) > orphanedNodesSwept
	for _, ref := range orphaned[:min(len(orphaned), orphanedNodesSwept)] {
		switch err := graphcensus.StateOrphanedGone(ctx, s.store, ref); {
		case errors.Is(err, graphcensus.ErrNotOrphaned):
			s.log().Info("dispatch: block index left a document node it read as orphaned", "node", ref, "reason", err)
		case err != nil:
			failed = append(failed, fmt.Errorf("state the orphaned node of %s gone: %w", ref, err))
		default:
			tick.OrphansGone++
		}
	}
	if staleLensesGone, err := graphcensus.StateStaleLensesGone(ctx, s.store); err != nil {
		failed = append(failed, fmt.Errorf("state the stale lenses gone: %w", err))
	} else {
		tick.StaleLensesGone = staleLensesGone
	}
	switch err := errors.Join(failed...); {
	case err != nil:
		return more, fmt.Errorf("write the nodes of the rows another build wrote: %w", err)
	case more:
		return more, nil
	}
	if debt.recorded == nil {
		return false, nil
	}
	s.objectPassFinished.Store(s.now().UnixNano())
	if _, err := s.store.Pool.Exec(ctx, `
		update block_index_event_cursors set object_nodes_owed_at = null
		where build_commit = $1 and object_nodes_owed_at = $2
	`, s.buildCommit, *debt.recorded); err != nil {
		return false, fmt.Errorf("clear this build's debt of the object pass: %w", err)
	}
	return false, nil
}

func (s *Service) blockIndexHorizon() *events.Horizon {
	s.horizonOnce.Do(func() {
		pool, err := s.store.Pool.Horizon()
		if err != nil && !errors.Is(err, store.ErrPoolClosed) {
			s.log().Error("dispatch: could not open the event horizon's pool; the block-index tick observes the event log through the shared request pool until the process restarts",
				"error", err)
		}
		if err == nil {
			s.eventHorizon = events.NewHorizon(pool).Named("block_index")
		} else {
			s.eventHorizon = events.NewHorizon(s.store.Pool).Named("block_index")
		}
	})
	return s.eventHorizon
}
