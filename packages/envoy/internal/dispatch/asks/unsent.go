package asks

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Unsent holds what a transaction's write queue is to write of asks, which a later read of the
// same transaction finds in no table yet. A nil Unsent holds nothing.
type Unsent struct {
	writes      *writequeue.Writes
	blocks      map[string]map[string]model.Ask
	approvals   map[string]*model.Ask
	restored    []string
	settled     map[string]Settled
	added       map[string]bool
	settleReads map[string]*HeldAnswerRead
	parts       map[string]refs.ItemIndex
	partReads   map[string]*refs.ItemIndexRead
	references  map[string][]refs.Target
	anchors     map[string][]UnsentAnchor
}

// UnsentAnchor is the anchor of an open ask as a queued refresh leaves it.
type UnsentAnchor struct {
	ID     string
	Anchor model.Anchor
}

// NewUnsent returns the unsent asks of a transaction whose writes wait in writes.
func NewUnsent(writes *writequeue.Writes) *Unsent {
	return &Unsent{writes: writes}
}

func (u *Unsent) refusal() error {
	if u == nil {
		return writequeue.ErrNoQueue
	}
	return u.writes.Refusal()
}

// QueueReads queues on b what PlanSettle and Parts read of an ask, so that its caller sends them
// with reads of its own in one round trip.
func (u *Unsent) QueueReads(b *pgx.Batch, askID string) error {
	if err := u.refusal(); err != nil {
		return err
	}
	if _, added := u.added[askID]; added {
		return nil
	}
	held := QueueHeldAnswer(b, askID)
	parts, err := refs.QueueWholeItemIndex(b, refs.ItemAsk, askID)
	if err != nil {
		return err
	}
	if u.settleReads == nil {
		u.settleReads = make(map[string]*HeldAnswerRead, 1)
		u.partReads = make(map[string]*refs.ItemIndexRead, 1)
	}
	u.settleReads[askID], u.partReads[askID] = held, parts
	return nil
}

// PlanSettle plans change on the ask as the settlements planned before it leave the ask. The
// caller queues what it answers.
func (u *Unsent) PlanSettle(ctx context.Context, askID string, change Change) (Settled, error) {
	if err := u.refusal(); err != nil {
		return Settled{}, err
	}
	var settled Settled
	var err error
	if earlier, planned := u.settled[askID]; planned {
		settled, err = PlanSettleAfter(earlier, change)
	} else if marked, added := u.added[askID]; added {
		settled, err = PlanSettleNew(askID, marked, change)
	} else if read, ahead := u.settleReads[askID]; ahead {
		delete(u.settleReads, askID)
		settled, err = read.PlanSettle(change)
	} else {
		tx := u.writes.Tx()
		settled, err = PlanSettle(u.writes.ReadContext(ctx), tx, askID, change)
	}
	if err != nil {
		return Settled{}, err
	}
	if u.settled == nil {
		u.settled = make(map[string]Settled, 1)
	}
	u.settled[askID] = settled
	return settled, nil
}

// Settled returns the last settlement planned of the ask.
func (u *Unsent) Settled(askID string) (Settled, bool) {
	if u == nil {
		return Settled{}, false
	}
	settled, planned := u.settled[askID]
	return settled, planned
}

// KeepNew records an ask whose insert the queue holds. marked is the result of
// graphstore.AskFacts for that insert.
func (u *Unsent) KeepNew(askID string, marked bool) {
	if u == nil {
		return
	}
	if u.added == nil {
		u.added = make(map[string]bool)
	}
	u.added[askID] = marked
}

// NewBlocks returns the kept block asks whose insert the queue holds, by their document.
func (u *Unsent) NewBlocks() map[string][]model.Ask {
	if u == nil || len(u.added) == 0 {
		return nil
	}
	added := make(map[string][]model.Ask)
	for artifactID, kept := range u.blocks {
		for _, ask := range kept {
			if _, found := u.added[ask.ID]; found {
				added[artifactID] = append(added[artifactID], ask)
			}
		}
	}
	return added
}

// KeepBlock records the ask of a document's block as the queue leaves it.
func (u *Unsent) KeepBlock(artifactID string, ask model.Ask) {
	if u == nil || ask.BlockID == nil {
		return
	}
	if u.blocks == nil {
		u.blocks = make(map[string]map[string]model.Ask)
	}
	if u.blocks[artifactID] == nil {
		u.blocks[artifactID] = make(map[string]model.Ask)
	}
	u.blocks[artifactID][*ask.BlockID] = ask
}

// Blocks returns the kept asks of a document by their block. The caller does not modify it.
func (u *Unsent) Blocks(artifactID string) map[string]model.Ask {
	if u == nil {
		return nil
	}
	return u.blocks[artifactID]
}

// PendingBlockAsks answers refs.Pending for the kept asks of a document.
func (u *Unsent) PendingBlockAsks(artifactID string) []refs.PendingBlockAsk {
	kept := u.Blocks(artifactID)
	if len(kept) == 0 {
		return nil
	}
	pending := make([]refs.PendingBlockAsk, 0, len(kept))
	for blockID, ask := range kept {
		pending = append(pending, pendingBlockAsk(blockID, ask))
	}
	return pending
}

// PendingAsk answers refs.Pending for one kept ask.
func (u *Unsent) PendingAsk(id string) (refs.PendingBlockAsk, bool) {
	if u == nil {
		return refs.PendingBlockAsk{}, false
	}
	for _, kept := range u.blocks {
		for blockID, ask := range kept {
			if ask.ID == id {
				return pendingBlockAsk(blockID, ask), true
			}
		}
	}
	return refs.PendingBlockAsk{}, false
}

func pendingBlockAsk(blockID string, ask model.Ask) refs.PendingBlockAsk {
	return refs.PendingBlockAsk{BlockID: blockID, ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID}
}

// KeepApproval records an approval request as the queue leaves it, for the document and for each
// document it names.
func (u *Unsent) KeepApproval(artifactID string, ask *model.Ask) {
	if u == nil {
		return
	}
	if u.approvals == nil {
		u.approvals = make(map[string]*model.Ask)
	}
	u.approvals[artifactID] = ask
	if ask.Approval != nil {
		for _, document := range ask.Approval.Documents {
			u.approvals[document.ArtifactID] = ask
		}
	}
}

// Approval returns the kept approval request of a document, or nil. Once the queue went, the
// table answers for it.
func (u *Unsent) Approval(artifactID string) *model.Ask {
	if u == nil || u.writes.Sealed() {
		return nil
	}
	return u.approvals[artifactID]
}

// KeepRestored records asks that the queue sets back to open.
func (u *Unsent) KeepRestored(ids []string) {
	if u != nil {
		u.restored = append(u.restored, ids...)
	}
}

// Restored returns the asks that the queue sets back to open.
func (u *Unsent) Restored() []string {
	if u == nil {
		return nil
	}
	return u.restored
}

// Parts returns the index of an ask's parts as the queue leaves it, or else as tx reads it. It
// takes the read of QueueReads only while the queue is open, since the queue's writes change it.
func (u *Unsent) Parts(ctx context.Context, tx pgx.Tx, askID string) (refs.ItemIndex, error) {
	if u != nil {
		if index, kept := u.parts[askID]; kept {
			return index, nil
		}
		if read := u.partReads[askID]; read != nil && !u.writes.Sealed() {
			delete(u.partReads, askID)
			return read.Index(ctx, tx)
		}
	}
	return refs.ReadItemIndex(ctx, tx, refs.ItemAsk, askID)
}

// KeepParts records the index of an ask's parts as the queue leaves it.
func (u *Unsent) KeepParts(askID string, index refs.ItemIndex) {
	if u == nil {
		return
	}
	if u.parts == nil {
		u.parts = make(map[string]refs.ItemIndex)
	}
	u.parts[askID] = index
}

// References returns the references of an ask as the queue leaves them.
func (u *Unsent) References(askID string) ([]refs.Target, bool) {
	if u == nil {
		return nil, false
	}
	held, kept := u.references[askID]
	return held, kept
}

// KeepReferences records the references of an ask as the queue leaves them.
func (u *Unsent) KeepReferences(askID string, held []refs.Target) {
	if u == nil {
		return
	}
	if u.references == nil {
		u.references = make(map[string][]refs.Target)
	}
	u.references[askID] = held
}

// KeepAnchor records the anchor of an open ask as the queue leaves it.
func (u *Unsent) KeepAnchor(id string, anchor model.Anchor) {
	if u == nil {
		return
	}
	if u.anchors == nil {
		u.anchors = make(map[string][]UnsentAnchor)
	}
	kept := u.anchors[anchor.ArtifactID]
	if at := slices.IndexFunc(kept, func(ask UnsentAnchor) bool { return ask.ID == id }); at >= 0 {
		kept[at].Anchor = anchor
		return
	}
	u.anchors[anchor.ArtifactID] = append(kept, UnsentAnchor{ID: id, Anchor: anchor})
}

// Anchors returns the kept anchors on a document.
func (u *Unsent) Anchors(artifactID string) []UnsentAnchor {
	if u == nil {
		return nil
	}
	return u.anchors[artifactID]
}
