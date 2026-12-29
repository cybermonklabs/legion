package asking

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Thread is what followed an ask: its history and the replies to it.
type Thread struct {
	asks.History
	Replies []model.Comment
}

// ThreadsOf names the asks whose threads a request reads. Its caller has judged them.
type ThreadsOf struct {
	IDs []string
	// Answers asks for every answer that each ask was given.
	Answers bool
	// Places are the JSON pointers of the threads in the answer, by their asks, for a read at a past
	// time: what no record gives then is left out there, with its trees where Trees is set.
	Places map[string]string
	Trees  bool
}

// Threads reads what followed each of the asks, as who may see it: in tx, or outside a transaction
// where tx is nil.
func (a *Asks) Threads(ctx context.Context, tx store.Tx, who model.Actor, of ThreadsOf) (map[string]Thread, error) {
	threads := make(map[string]Thread, len(of.IDs))
	if len(of.IDs) == 0 {
		return threads, nil
	}
	reads := a.Reads
	if tx != nil {
		reads = reads.In(tx)
	}
	replies, err := a.Server.Replies(ctx, tx, who, of)
	if err != nil {
		return nil, err
	}
	histories, err := reads.HistoriesUnchecked(ctx, of.IDs, of.Answers)
	if err != nil {
		return nil, err
	}
	_, past := asof.CutFrom(ctx)
	for _, id := range of.IDs {
		threads[id] = Thread{History: histories[id], Replies: replies[id]}
		if place, placed := of.Places[id]; past && placed {
			asof.LeaveOutReach(ctx, histories[id].Route, place)
		}
	}
	return threads, nil
}

// PositionOf is docs.PositionOf for the anchor of an ask.
func (a *Asks) PositionOf(ctx context.Context, anchor *model.Anchor, place string, undated bool) (model.AnchorPosition, error) {
	return docs.PositionOf(ctx, a.Docs, anchor, place, undated)
}
