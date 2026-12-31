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
	live, err := processes.Live(ctx, s.store.Pool)
	if err != nil {
		return false, objectPassDebt{}, err
	}
	tick.AnotherBuild = slices.ContainsFunc(live, func(process processes.Process) bool {
		return process.Commit != s.buildCommit
	})
	var page eventPage
	var recorded *time.Time
	var marked int64
	var written int
	if err := s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "event-cursor",
		Opening: func(ctx context.Context, tx pgx.Tx, most int) (err error) {
			page, err = s.openEventPage(ctx, tx, horizon, tick.AnotherBuild, most)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if page.cursor == nil {
				return tx.Rollback(ctx)
			}
			queued := withLedger(ctx, page.ledger)
			var commented refs.CommentWrite
			if len(page.comments) > 0 {
				if commented, err = refs.CommentsNamingNoNode(queued, tx, page.comments, page.causes); err != nil {
					return err
				}
			}
			var nextAt *time.Time
			if err := tx.QueryRow(queued, `select (select created_at from events where id = $1)`, page.next).Scan(&nextAt); err != nil {
				return fmt.Errorf("read the event at the cursor's next position: %w", err)
			}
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
				`, s.buildCommit, page.next, page.owes, tick.AnotherBuild, s.markingRule, nextAt).QueryRow(func(row pgx.Row) error {
					return row.Scan(&recorded)
				})
				return nil
			}); err != nil {
				return err
			}
			if len(page.named) > 0 {
				if err := write(queued, tx, func(b *store.WriteBatch) error {
					b.Queue("mark the documents the events after the cursor name", markVersionedDocuments, page.named, s.markingRule).QueryRow(func(row pgx.Row) error {
						return row.Scan(&marked)
					})
					return nil
				}); err != nil {
					return err
				}
			}
			if commented.Comments() > 0 {
				if err := write(queued, tx, func(b *store.WriteBatch) error {
					commented.Queue(b)
					return nil
				}); err != nil {
					return fmt.Errorf("write the nodes of the comments the events after the cursor name: %w", err)
				}
				written = commented.Comments()
			}
			if err := page.ledger.writes.Send(ctx); err != nil {
				return fmt.Errorf("write what the events after the cursor name: %w", err)
			}
			return nil
		},
	}); err != nil {
		return false, objectPassDebt{}, err
	}
	switch {
	case page.evidence.reset:
		return false, objectPassDebt{}, s.startAgainFromTheFirstEvent(ctx, page.evidence)
	case page.horizonReset:
		horizon.Reset()
		return false, objectPassDebt{}, nil
	case page.cursor == nil:
		return false, objectPassDebt{owed: tick.AnotherBuild}, nil
	}
	tick.Events, tick.Marked, tick.Comments = page.read, int(marked), written
	return page.full, objectPassDebt{owed: recorded != nil, recorded: recorded}, nil
}

// eventPage is what a tick read of the events after its cursor before its first write. A nil cursor
// leaves nothing to write.
type eventPage struct {
	ledger          *Ledger
	evidence        blockIndexCursorEvidence
	horizonReset    bool
	cursor          *int64
	next            int64
	read            int
	full, owes      bool
	named, comments []string
	causes          []int64
}

// openEventPage reads the events after the cursor and locks the owners of the comments they name.
// Where it may not lock them all, the page ends before the first event whose comment it leaves.
func (s *Service) openEventPage(ctx context.Context, tx pgx.Tx, horizon *events.Horizon, anotherBuild bool, most int) (page eventPage, err error) {
	ctx, page.ledger = queueWrites(ctx, tx)
	if page.evidence, err = s.checkTheEventLogUnderTheCursor(ctx, tx); err != nil {
		return page, fmt.Errorf("recheck the event log inside the block-index tick: %w", err)
	}
	if page.evidence.reset {
		return page, nil
	}
	safe, safeAt := horizon.ProvenEvent()
	newest, atSafe, err := events.EventCursorCheck(ctx, tx, safe)
	if err != nil {
		return page, fmt.Errorf("check the block-index horizon against the event log: %w", err)
	}
	if page.horizonReset = events.EventLogWasReset(safe, safeAt, newest, atSafe); page.horizonReset {
		return page, nil
	}
	var seen bool
	if err := tx.QueryRow(ctx, `
		select coalesce(
			(select event_id from block_index_event_cursors where build_commit = $1),
			case when $2::bigint > 0 then coalesce(
				(select max(event_id) from block_index_event_cursors where marking_rule = $3::integer),
				(select event_id from graph_backfill_horizon where marking_rule = $3::integer),
				$2::bigint) end),
			coalesce((select another_build_seen from block_index_event_cursors where build_commit = $1), false)
	`, s.buildCommit, safe, s.markingRule).Scan(&page.cursor, &seen); err != nil {
		return page, fmt.Errorf("read this build's block-index event cursor: %w", err)
	}
	if page.cursor == nil {
		return page, nil
	}
	page.next = max(*page.cursor, safe)
	finished := s.objectPassFinished.Load()
	page.owes = anotherBuild || seen || finished == 0 || s.now().Sub(time.Unix(0, finished)) >= objectPassInterval
	if safe <= *page.cursor {
		return page, nil
	}
	if err := page.readUpTo(ctx, tx, safe); err != nil {
		return page, err
	}
	owners, before, err := refs.OwnersOfComments(ctx, tx, page.comments, page.causes, most)
	if err != nil {
		return page, err
	}
	if before > 0 {
		if err := page.readUpTo(ctx, tx, before-1); err != nil {
			return page, err
		}
		page.full = true
	}
	if !page.owes {
		if page.owes, err = graphcensus.EventsOweObjectPass(ctx, tx, *page.cursor, page.next); err != nil {
			return page, err
		}
	}
	return page, store.LockOwners(ctx, tx, owners...)
}

func (page *eventPage) readUpTo(ctx context.Context, tx pgx.Tx, newest int64) error {
	var last *int64
	if err := tx.QueryRow(ctx, readEventPage, *page.cursor, newest, blockIndexEventPage).Scan(
		&page.read, &last, &page.named, &page.comments, &page.causes,
	); err != nil {
		return fmt.Errorf("read the events after the cursor: %w", err)
	}
	page.next = newest
	if page.full = page.read == blockIndexEventPage; page.full {
		page.next = *last
	}
	return nil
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
