package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The fill counts every issue a definition holds no stored count of: after the first deploy of the
// count kept in the background, and after any change of the definition (backlink_definition.go),
// no issue has a stored count of the new definition, and a read answers none of it until the fill
// has counted the issue. It counts the issues with the most links first, so the issues whose live
// count costs most are stored first, then the rest by key.
//
// It runs beside the mark loop, one issue per count pass, each the mark loop's own pass
// (BacklinkWorker.count): the claim keeps it and the mark loop, of any process or definition, off
// one issue at once, so fresh marks never wait for the fill, and a count the fill stores holds
// every write its snapshot holds, as any count does. An issue made during the fill, or one whose
// claim another worker held, is counted by a later round of the fill or by the mark loop, since an
// issue's insert marks it; the fill ends only in a snapshot that finds no issue without a stored
// count, so its end takes in every issue made before it, and an issue made after it is the mark
// loop's alone and leaves the fill's start and end as they were.

// backlinkIssueLinksSQL is the number of rows in refs and block_refs that point at each issue that
// has any (links), the order the fill and the sweep take the issues in, most first.
const backlinkIssueLinksSQL = `
	with links (key, n) as (
		select l.to_id, pg_catalog.count(*) from (
			select r.to_id from public.refs r where r.to_kind = 'issue'
			union all
			select b.to_id from public.block_refs b where b.to_kind = 'issue'
		) l (to_id) group by l.to_id
	)`

// backlinkFillRankSQL is the issues definition $1 holds no stored count of, the issues with the
// most rows in refs and block_refs that point at them first, then by key, so the issues with none
// come last in key order.
const backlinkFillRankSQL = backlinkIssueLinksSQL + `
	select i.key from public.issues i
	left join links on links.key = i.key
	where not exists (select 1 from public.issue_backlink_counts c where c.issue_key = i.key and c.definition_id = $1 and c.part = '')
	order by coalesce(links.n, 0) desc, i.key collate "C"`

// RunBacklinkFill runs the fill of identity's definition until ctx ends: for each definition the
// process holds whose fill has not ended, a round of the fill at once, again at once after a round
// that counted an issue and did not end the fill, at once at the registration of a definition the
// process did not hold (BacklinkIdentity.Refresh), which is how soon it starts the fill of a
// definition the process comes to hold, and every BacklinkFallbackTick otherwise. The end of each
// round that counted an issue, each of whose counts committed and let its issue's claim go, wakes a
// mark loop whose last pass skipped an issue a claim held (RunBacklinkMarks), as a count's notice
// does (BacklinkIdentity.CountCommitted), which a count that found the part set stored does not
// send. A round that counted nothing waits for the tick: each round reads every issue's links
// again (backlinkFillRankSQL), and the issues it skipped are held by count passes that store their
// counts. While the process holds no definition it fills nothing. A failed round is logged and
// tried again at the next registration or tick.
func RunBacklinkFill(ctx context.Context, identity *BacklinkIdentity, passes int) {
	ticker := time.NewTicker(BacklinkFallbackTick)
	defer ticker.Stop()
	var worker *BacklinkWorker
	for {
		// A registration before this point is one the read below sees.
		identity.fillRegistered.clear()
		if definition, ok := identity.Current(); ok {
			if worker == nil || worker.Definition != definition.ID {
				worker = identity.worker(definition)
			}
			round, err := worker.fill(ctx, passes)
			if ctx.Err() != nil {
				return
			}
			if round.counted > 0 {
				identity.released.signal()
			}
			switch {
			case err != nil:
				worker.logger().Error("dispatch: backlink count fill", "definition", worker.Definition, "error", err)
			case !round.ended && round.counted > 0:
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-identity.fillRegistered:
		case <-ticker.C:
		}
	}
}

// backlinkFillRound is what one round of the fill did: how many issues it counted, and whether
// the fill has ended, by this round or before it.
type backlinkFillRound struct {
	counted int
	ended   bool
}

// backlinkFillBackOff is how long a fill pass that found no free slot waits before it looks again.
const backlinkFillBackOff = 250 * time.Millisecond

// fill is one round of the definition's fill. Where the fill has ended it does nothing. Otherwise
// it records the fill's start where no round did before, reads once the issues the definition
// holds no stored count of, in the fill's order (backlinkFillRankSQL), counts each in that order
// that holds none still, one count pass each, and then ends the fill where its own snapshot finds
// no issue without a stored count (endFill). An issue whose claim another worker holds, or that
// the issue hold holds, is left for a later round.
func (w *BacklinkWorker) fill(ctx context.Context, passes int) (backlinkFillRound, error) {
	var round backlinkFillRound
	switch err := w.Pool.QueryRow(ctx, `
		select fill_ended_at is not null from public.issue_backlink_count_definitions where id = $1
	`, w.Definition).Scan(&round.ended); {
	case errors.Is(err, pgx.ErrNoRows):
		return round, fmt.Errorf("fill backlink count definition %s: %w", w.Definition, ErrBacklinkCatalogMoved)
	case err != nil:
		return round, fmt.Errorf("read the fill of backlink count definition %s: %w", w.Definition, err)
	case round.ended:
		return round, nil
	}
	if _, err := w.Pool.Exec(ctx, `
		update public.issue_backlink_count_definitions set fill_started_at = pg_catalog.clock_timestamp()
		where id = $1 and fill_started_at is null
	`, w.Definition); err != nil {
		return round, fmt.Errorf("start the fill of backlink count definition %s: %w", w.Definition, err)
	}
	rows, err := w.Pool.Query(ctx, backlinkFillRankSQL, w.Definition)
	if err != nil {
		return round, fmt.Errorf("rank the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return round, fmt.Errorf("rank the issues backlink count definition %s fills: %w", w.Definition, err)
	}
	if err := w.reach(ctx, backlinkFillRanked, nil, ""); err != nil {
		return round, err
	}
	for _, issue := range issues {
		// The mark loop may have counted it since the ranking was read.
		var stored bool
		if err := w.Pool.QueryRow(ctx, `
			select exists (select 1 from public.issue_backlink_counts where issue_key = $1 and definition_id = $2 and part = '')
		`, issue, w.Definition).Scan(&stored); err != nil {
			return round, fmt.Errorf("read the stored backlink count of %s: %w", issue, err)
		}
		if stored {
			continue
		}
		counted, err := w.count(ctx, issue)
		if err != nil {
			return round, err
		}
		if counted {
			round.counted++
		}
	}
	if round.ended, err = w.endFill(ctx); err != nil {
		return round, err
	}
	if round.ended {
		w.logger().Info("dispatch: backlink count fill ended", "process", w.Process, "definition", w.Definition)
	}
	return round, nil
}

// endFill records the end of the definition's fill, in one REPEATABLE READ transaction whose
// snapshot finds no issue without a stored count of the definition, and only where no round
// recorded it before: so the end takes in every issue made before that snapshot, and an issue made
// after it cannot move it. It answers whether the fill has ended; false where an issue still holds
// no stored count, or where a commit after its snapshot refused it, for a later round to end.
func (w *BacklinkWorker) endFill(ctx context.Context) (bool, error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return false, fmt.Errorf("end the fill of backlink count definition %s: %w", w.Definition, err)
	}
	defer tx.Rollback(context.Background())
	tag, err := tx.Exec(ctx, `
		update public.issue_backlink_count_definitions d set fill_ended_at = pg_catalog.clock_timestamp()
		where d.id = $1 and d.fill_ended_at is null
		and not exists (select 1 from public.issues i
			where not exists (select 1 from public.issue_backlink_counts c where c.issue_key = i.key and c.definition_id = $1 and c.part = ''))
	`, w.Definition)
	if err == nil {
		err = tx.Commit(ctx)
	}
	switch {
	case err != nil && backlinkRetry(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("end the fill of backlink count definition %s: %w", w.Definition, err)
	}
	return tag.RowsAffected() > 0, nil
}
