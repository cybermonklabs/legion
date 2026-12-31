package asks

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RefreshedAnchor is what a new version of a document leaves of the text that an ask quotes.
type RefreshedAnchor struct {
	ID, Quote string
	Orphaned  bool
}

// RefreshAnchors sets the quotes of open asks, and returns an event for each in their order.
func RefreshAnchors(ctx context.Context, u *Unsent, lock store.OwnerLock, anchors []RefreshedAnchor, who model.Actor) ([]*Event, error) {
	if len(anchors) == 0 {
		return nil, nil
	}
	ids, quotes, orphaned := make([]string, len(anchors)), make([]string, len(anchors)), make([]bool, len(anchors))
	for index, anchor := range anchors {
		ids[index], quotes[index], orphaned[index] = anchor.ID, anchor.Quote, anchor.Orphaned
	}
	if _, err := u.read(ctx, lock, true, `a.id = any($1::uuid[])`, ids); err != nil {
		return nil, fmt.Errorf("load refreshed asks: %w", err)
	}
	handed := make([]*Event, len(anchors))
	for index, anchor := range anchors {
		next, err := u.take(ctx, lock, anchor.ID, true)
		if err != nil {
			return nil, err
		}
		if next.ask.Anchor == nil {
			return nil, fmt.Errorf("refresh the quote of ask %s: it quotes nothing", anchor.ID)
		}
		refreshed := *next.ask.Anchor
		refreshed.Quote, refreshed.Orphaned = anchor.Quote, anchor.Orphaned
		next.ask.Anchor = &refreshed
		u.change(next)
		u.keepAnchor(anchor.ID, refreshed)
		ask := next.whole()
		handed[index] = handOut(u, ask, model.AskAnchorRefreshed, who, model.NewAskEventPayload(ask.Wire(), model.ReferenceChanges{}, next.scope), Event{})
	}
	return handed, u.queue(ctx, func(b *store.WriteBatch) error {
		b.Queue("refresh the quotes of asks", `
			update asks as target
			set anchor = jsonb_set(
				jsonb_set(target.anchor, '{quote}', to_jsonb(refreshed.quote)),
				'{orphaned}', to_jsonb(refreshed.orphaned))
			from unnest($1::uuid[], $2::text[], $3::boolean[]) as refreshed(id, quote, orphaned)
			where target.id = refreshed.id
		`, ids, quotes, orphaned)
		return nil
	})
}
