package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	// LinkFactsDeletion is the name of the row in table_copies that says how far LinkFacts is.
	LinkFactsDeletion = "link_facts_deletion"

	linkFactsBatch     = 10_000
	linkFactsIdleWait  = 30 * time.Second
	linkFactsLockWait  = "2s"
	linkFactsSaidEvery = 100
)

var errKeyFillHoldsLinkFacts = errors.New("the key fill of graph_tuples has begun and not ended")

// LinkFacts deletes the facts of graph_tuples that repeat a link of a text, which text_links holds.
type LinkFacts struct {
	store    *store.Store
	log      *slog.Logger
	clock    clock.Clock
	interval time.Duration
	batch    int64
}

type linkFactsPlace struct {
	At      int64 `json:"at"`
	Top     int64 `json:"top"`
	Batches int64 `json:"batches"`
}

// NewLinkFacts is the deletion over database. A nonzero interval, which only a test sets, takes the place of each of its
// waits.
func NewLinkFacts(database *store.Store, log *slog.Logger, now clock.Clock, interval time.Duration) *LinkFacts {
	return &LinkFacts{store: database, log: log, clock: now, interval: interval, batch: linkFactsBatch}
}

// Run deletes one batch after another until no such fact is left, and then ends. Behind each batch it rests for as long as
// the batch took. Each batch stores its place in the row of table_copies and holds that row, so two processes never work
// on one batch, and a process that starts later goes on where the last one stopped.
func (l *LinkFacts) Run(ctx context.Context) {
	ctx = poolguard.WithTransactionTracking(ctx)
	saidThatItWaits := false
	for {
		began := l.clock.Now()
		ended, err := l.step(ctx)
		rest := l.clock.Now().Sub(began)
		switch {
		case ended || errors.Is(err, store.ErrTableCopyGone) || ctx.Err() != nil:
			return
		case errors.Is(err, errKeyFillHoldsLinkFacts):
			if !saidThatItWaits {
				l.log.Info("dispatch: the deletion of the facts that repeat a link waits for the key fill of graph_tuples")
			}
			saidThatItWaits, rest = true, linkFactsIdleWait
		case err != nil:
			if !errors.Is(err, store.ErrTableCopyHeld) {
				l.log.Error("dispatch: a batch of facts that repeat a link was not deleted", "error", err)
			}
			rest = linkFactsIdleWait
		}
		if l.clock.Sleep(ctx, cmp.Or(l.interval, rest)) != nil {
			return
		}
	}
}

// step deletes the next batch. The batches ascend, because a fact that takes a link back is younger than the fact it takes
// back: in the other order a link that has ended would hold again between two batches. No trigger lets such a fact in any
// more, so the highest seq at the start stands for the whole deletion.
func (l *LinkFacts) step(ctx context.Context) (ended bool, err error) {
	var held store.TableCopy
	var place linkFactsPlace
	if err := pgx.BeginFunc(ctx, l.store.Pool, func(tx pgx.Tx) error {
		if held, err = store.HoldTableCopy(ctx, tx, LinkFactsDeletion); err != nil || held.CopiedAt != nil {
			return err
		}
		if err := json.Unmarshal(held.Place, &place); err != nil {
			return fmt.Errorf("read how far the deletion of the facts is: %w", err)
		}
		now := l.clock.Now()
		if held.CopyStartedAt == nil {
			held.CopyStartedAt = &now
			if err := tx.QueryRow(ctx, `select coalesce(max(seq), 0) from public.graph_tuples`).Scan(&place.Top); err != nil {
				return fmt.Errorf("read the highest seq of graph_tuples: %w", err)
			}
		}
		after := place.At
		place.At, place.Batches = min(after+l.batch, place.Top), place.Batches+1
		deleted, err := deleteLinkFacts(ctx, tx, after, place.At)
		if err != nil {
			return fmt.Errorf("delete the facts of seq %d to %d: %w", after+1, place.At, err)
		}
		held.Counts["facts"] += deleted
		if place.At == place.Top {
			held.CopiedAt = &now
		}
		if held.Place, err = json.Marshal(place); err != nil {
			return fmt.Errorf("write how far the deletion of the facts is: %w", err)
		}
		return held.Save(ctx, tx)
	}); err != nil {
		return false, err
	}
	ended = held.CopiedAt != nil
	if place.Batches > 0 && (ended || place.Batches%linkFactsSaidEvery == 0) {
		l.log.Info("dispatch: facts that repeat a link are deleted", "facts", held.Counts["facts"], "seq", place.At, "of", place.Top, "ended", ended)
	}
	return ended, nil
}

func deleteLinkFacts(ctx context.Context, tx pgx.Tx, after, to int64) (int64, error) {
	var filling bool
	if err := tx.QueryRow(ctx, `
		select exists (select from public.key_fills where table_name = 'graph_tuples' and started_at is not null and done_at is null)
		from set_config('lock_timeout', $1, true)`, linkFactsLockWait).Scan(&filling); err != nil {
		return 0, fmt.Errorf("read how far the key fill of graph_tuples is: %w", err)
	}
	if filling {
		return 0, errKeyFillHoldsLinkFacts
	}
	deleted, err := tx.Exec(ctx, `
		delete from public.graph_tuples
		where seq > $1 and seq <= $2 and public.repeats_text_link(from_kind, from_id, kind, to_kind)`, after, to)
	return deleted.RowsAffected(), err
}
