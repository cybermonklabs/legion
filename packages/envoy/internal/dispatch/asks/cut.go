package asks

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// LeaveOut is QueueLeaveOut by itself, for asks that were read before: each at its JSON pointer.
func (r *Reads) LeaveOut(ctx context.Context, asks []model.Ask, at func(index int) string, trees bool) error {
	ids := make([]string, len(asks))
	for index := range asks {
		ids[index] = asks[index].ID
	}
	batch := &pgx.Batch{}
	leaveOut := r.QueueLeaveOut(ctx, batch, ids, trees)
	if err := r.Send(ctx, batch); err != nil {
		return fmt.Errorf("read what no record gives of the asks at the cut: %w", err)
	}
	for index, ask := range asks {
		leaveOut(ask, at(index))
	}
	return nil
}

// QueueLeaveOut adds to a batch the reads of what no record gives of the asks at a past time. Once
// the batch has closed, the function returned leaves it out of the answer for an ask at its JSON
// pointer, and with trees the trees of what it leaves out. It says whether the ask's anchor names no
// block and no record says that of it (docs.PositionOf). At present nothing is queued or left out.
func (r *Reads) QueueLeaveOut(ctx context.Context, b *pgx.Batch, ids []string, trees bool) func(ask model.Ask, place string) (undatedBlock bool) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(ids) == 0 {
		return func(model.Ask, string) bool { return false }
	}
	var unworded, undatedBlocks map[string]bool
	asof.QueueIDsAt(b, asof.AsksWordingUnknownStatement, ids, cut, &unworded)
	asof.QueueIDsAt(b, asof.AskAnchorBlocksNotGivenStatement, ids, cut, &undatedBlocks)
	var named func(askID, person string) bool
	if r.QueueNamed != nil {
		named = r.QueueNamed(ctx, b, ids)
	}
	return func(ask model.Ask, place string) bool {
		undatedBlock := ask.Anchor.NamesNoBlock() && undatedBlocks[ask.ID]
		asof.LeaveOut(ctx, place+"/"+model.ReferencedByCountKey, place+"/rewrite")
		LeaveOutParts(ctx, place, len(ask.Options), ask.Answer != nil)
		if unworded[ask.ID] {
			asof.LeaveOut(ctx, place+"/question", place+"/options", place+"/multiple", place+"/urgency")
			if trees {
				asof.LeaveOut(ctx, place+"/question_tree")
			}
		}
		if ask.WaitingOnPerson == "" || named != nil && !named(ask.ID, ask.WaitingOnPerson) {
			asof.LeaveOut(ctx, place+"/waiting_on_person")
		}
		if ask.Approval != nil && len(ask.Approval.Documents) == 0 {
			asof.LeaveOut(ctx, place+"/approval/documents")
		}
		if undatedBlock {
			asof.LeaveOut(ctx, place+"/anchor/block_id")
		}
		return undatedBlock
	}
}

// LeaveOutParts leaves out the ids of the parts of the ask at place, which are kept for the present.
func LeaveOutParts(ctx context.Context, place string, options int, answered bool) {
	asof.LeaveOut(ctx, place+"/revision")
	option := asof.ElementsOf(place + "/options")
	for index := range options {
		asof.LeaveOut(ctx, option(index)+"/id")
	}
	if answered {
		asof.LeaveOut(ctx, place+"/answer/id")
	}
}
