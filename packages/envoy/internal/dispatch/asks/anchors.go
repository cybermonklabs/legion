package asks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// RefreshedAnchor is what a new version of a document leaves of the text that an ask quotes, and
// the block that holds the text, or nil. TornParts is the record of its torn words, as JSON, or "".
// Quiet says that no event tells the refresh: it changes nothing but that record, or it only sets the
// orphaned flag of a closed ask.
type RefreshedAnchor struct {
	ID, Quote string
	Orphaned  bool
	BlockID   *string
	TornParts string
	Quiet     bool
}

// RefreshAnchors sets the anchors of asks, open and closed, and returns an event for each in their
// order. The event of a Quiet refresh is nil, and that of a closed ask that no event opened.
func RefreshAnchors(ctx context.Context, u *Unsent, lock store.OwnerLock, anchors []RefreshedAnchor, who model.Actor) ([]*Event, error) {
	if len(anchors) == 0 {
		return nil, nil
	}
	ids, quotes, orphaned := make([]string, len(anchors)), make([]string, len(anchors)), make([]bool, len(anchors))
	blocks, cleared, torn := make([]*string, len(anchors)), make([]*string, len(anchors)), make([]string, len(anchors))
	for index, anchor := range anchors {
		ids[index], quotes[index], orphaned[index], blocks[index] = anchor.ID, anchor.Quote, anchor.Orphaned, anchor.BlockID
		torn[index] = anchor.TornParts
	}
	if _, err := u.read(ctx, lock, true, `a.id = any($1::uuid[])`, ids); err != nil {
		return nil, fmt.Errorf("load refreshed asks: %w", err)
	}
	handed := make([]*Event, len(anchors))
	for index, anchor := range anchors {
		next, err := u.take(ctx, lock, anchor.ID, false)
		if err != nil {
			return nil, err
		}
		if next.opened == nil && next.ask.State == StateOpen {
			return nil, missingOpening(anchor.ID)
		}
		if next.ask.Anchor == nil {
			return nil, fmt.Errorf("refresh the quote of ask %s: it quotes nothing", anchor.ID)
		}
		refreshed := *next.ask.Anchor
		refreshed.Quote, refreshed.Orphaned, refreshed.BlockID = anchor.Quote, anchor.Orphaned, anchor.BlockID
		refreshed.TornParts = anchor.TornParts
		refresh, _ := model.AnchorRefreshOf(*next.ask.Anchor, refreshed)
		if refresh.ClearedBlockID != "" {
			cleared[index] = &refresh.ClearedBlockID
		}
		next.ask.Anchor = &refreshed
		u.change(next)
		if next.opened != nil && !anchor.Quiet {
			handed[index] = u.handRefresh(next.whole(), next.scope, refresh, who)
		}
	}
	return handed, u.queue(ctx, func(b *store.WriteBatch) error {
		b.Queue("refresh the anchors of asks", `
			update asks as target
			set anchor = jsonb_set(
				jsonb_set(
					jsonb_set(
						jsonb_set(target.anchor - 'torn_parts', '{quote}', to_jsonb(refreshed.quote)),
						'{orphaned}', to_jsonb(refreshed.orphaned)),
					'{block_id}', coalesce(to_jsonb(refreshed.block_id), 'null'::jsonb)),
				'{cleared_block_id}',
				coalesce(to_jsonb(refreshed.cleared), target.anchor->'cleared_block_id', 'null'::jsonb),
				refreshed.cleared is not null)
				|| case refreshed.torn when '' then '{}'::jsonb else jsonb_build_object('torn_parts', refreshed.torn::jsonb) end
			from unnest($1::uuid[], $2::text[], $3::boolean[], $4::text[], $5::text[], $6::text[])
				as refreshed(id, quote, orphaned, block_id, cleared, torn)
			where target.id = refreshed.id
		`, ids, quotes, orphaned, blocks, cleared, torn)
		return nil
	})
}

func (u *Unsent) handRefresh(ask Ask, scope string, refresh model.AnchorRefresh, who model.Actor) *Event {
	payload := model.NewAskEventPayload(ask.Wire(), model.ReferenceChanges{}, scope)
	payload.ClearedBlockID, payload.OrphanedBefore = refresh.ClearedBlockID, &refresh.OrphanedBefore
	return handOut(u, ask, model.AskAnchorRefreshed, who, payload, Event{})
}

type storedAnchor struct {
	model.Anchor
	ClearedBlockID string          `json:"cleared_block_id,omitempty"`
	TornParts      json.RawMessage `json:"torn_parts,omitempty"`
}

// LegacySpelledAnchorsUnchecked returns the ids of the asks, of every owner, whose anchor names its
// document in another spelling than the canonical one.
func LegacySpelledAnchorsUnchecked(ctx context.Context, q store.Queryer) ([]string, error) {
	found, err := q.Query(ctx, `select id::text from asks where `+store.LegacyAnchorSpelling("anchor")+` order by id`)
	if err != nil {
		return nil, fmt.Errorf("list the ask anchors spelled in a legacy form: %w", err)
	}
	ids, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the ask anchors spelled in a legacy form: %w", err)
	}
	return ids, nil
}

// RespellAnchor writes the canonical spelling of the document in the anchor of an ask. It says
// whether the anchor had another spelling.
func RespellAnchor(ctx context.Context, tx pgx.Tx, lock store.OwnerLock, id string) (bool, error) {
	var ask Ask
	var spelling *string
	switch err := tx.QueryRow(ctx, `
		select issue_key, artifact_id::text, case when `+store.LegacyAnchorSpelling("anchor")+` then (anchor->>'artifact_id')::uuid::text end
		from asks where id = $1`, id).Scan(&ask.IssueKey, &ask.ArtifactID, &spelling); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read ask anchor %s under its owner: %w", id, err)
	}
	if err := lock.Covers(tx, ownerOf(ask)); err != nil {
		return false, fmt.Errorf("respell ask anchor %s: %w", id, err)
	}
	if spelling == nil {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		update asks set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
		where id = $1`, id, *spelling); err != nil {
		return false, fmt.Errorf("write the canonical spelling of ask anchor %s: %w", id, err)
	}
	return true, nil
}
