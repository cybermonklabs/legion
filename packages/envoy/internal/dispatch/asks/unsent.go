package asks

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Unsent is the asks of one transaction: what its write queue is to write of them, which a later
// read of the same transaction finds in no table yet, and what the transaction read of them under
// their owner's lock. Once the queue went, the tables answer, and Unsent answers nothing. A nil
// Unsent holds nothing.
type Unsent struct {
	writes  *writequeue.Writes
	origins text.Origins
	texts   *doctext.Texts
	known   map[string]known
	// added is the asks that this transaction opens, whose rows and ask.opened events no table
	// holds before the queue goes, each with whether its node is marked.
	added       map[string]bool
	settled     map[string]settlement
	settleReads map[string]*heldAnswerRead
	parts       map[string]refs.ItemIndex
	partReads   map[string]*refs.ItemIndexRead
	references  map[string][]refs.Target
	events      []*Event
	requestless map[string]bool
}

type known struct {
	ask       Ask
	scope     string
	project   string
	blockHeld bool
	opened    *int64
	changed   bool
	// followed is whether the transaction renewed this approval request, with other versions of its
	// documents or another summary, or answered it.
	followed bool
}

// UnsentAnchor is the anchor of an ask that the queue changes, as the queue leaves it.
type UnsentAnchor struct {
	ID     string
	Anchor model.Anchor
	Open   bool
}

// NewUnsent returns the unsent asks of a transaction whose writes wait in writes. The links of
// an ask's text are read with origins.
func NewUnsent(writes *writequeue.Writes, origins text.Origins) *Unsent {
	unsent := &Unsent{writes: writes, origins: origins}
	writes.Require(unsent.eventsAppended)
	return unsent
}

// ReadingWith is u, whose asks' texts texts reads.
func (u *Unsent) ReadingWith(texts *doctext.Texts) *Unsent {
	u.texts = texts
	return u
}

func (u *Unsent) held() bool {
	return u != nil && !u.writes.Sealed()
}

func (u *Unsent) refusal() error {
	if u == nil {
		return writequeue.ErrNoQueue
	}
	return u.writes.Refusal()
}

func (u *Unsent) queue(ctx context.Context, step writequeue.Step) error {
	if err := u.refusal(); err != nil {
		return err
	}
	return u.writes.Write(ctx, step)
}

func (u *Unsent) change(ask known) {
	ask.changed = true
	u.remember(ask)
}

func (u *Unsent) remember(ask known) {
	if u.known == nil {
		u.known = make(map[string]known, 1)
	}
	u.known[ask.ask.ID] = ask
}

func (u *Unsent) open(ask Ask, scope, project string, marked bool) {
	if u.added == nil {
		u.added = make(map[string]bool, 1)
	}
	u.added[ask.ID] = marked
	u.change(known{ask: ask, scope: scope, project: project})
}

func (u *Unsent) isOpening(askID string) bool {
	if u == nil {
		return false
	}
	_, opening := u.added[askID]
	return opening
}

func (u *Unsent) queueReads(ctx context.Context, b *pgx.Batch, askID string) (keep func(), err error) {
	held := queueHeldAnswer(b, askID)
	parts, err := refs.QueueWholeItemIndex(ctx, u.writes.Tx(), b, refs.ItemAsk, askID)
	if err != nil {
		return nil, err
	}
	return func() {
		if u.settleReads == nil {
			u.settleReads = make(map[string]*heldAnswerRead, 1)
			u.partReads = make(map[string]*refs.ItemIndexRead, 1)
		}
		u.settleReads[askID], u.partReads[askID] = held, parts
	}, nil
}

func (u *Unsent) planSettle(ctx context.Context, askID string, change Change) (settlement, error) {
	tx := u.writes.Tx()
	var settled settlement
	var err error
	if earlier, planned := u.settled[askID]; planned {
		settled, err = planSettleAfter(earlier, change)
	} else if marked, opening := u.added[askID]; opening {
		settled, err = planSettle(askID, change, heldAnswer{marked: marked})
	} else if read, ahead := u.settleReads[askID]; ahead {
		delete(u.settleReads, askID)
		settled, err = read.planSettle(change)
	} else {
		settled, err = readAndPlanSettle(u.writes.ReadContext(ctx), tx, askID, change)
	}
	if err != nil {
		return settlement{}, err
	}
	if u.settled == nil {
		u.settled = make(map[string]settlement, 1)
	}
	u.settled[askID] = settled
	return settled, nil
}

// Settled returns the ask as the last settlement planned of it leaves it: its state, its answer
// and its resolution.
func (u *Unsent) Settled(askID string) (Ask, bool) {
	if !u.held() {
		return Ask{}, false
	}
	settled, planned := u.settled[askID]
	return settled.Ask, planned
}

// Blocks returns the asks of a document's blocks that the queue changes, by their block.
func (u *Unsent) Blocks(artifactID string) map[string]Ask {
	if !u.held() {
		return nil
	}
	return u.changedBlocks(artifactID)
}

func (u *Unsent) changedBlocks(artifactID string) map[string]Ask {
	var blocks map[string]Ask
	for _, kept := range u.known {
		if !kept.changed || kept.ask.BlockID == nil || kept.ask.BlockArtifactID == nil || *kept.ask.BlockArtifactID != artifactID {
			continue
		}
		if blocks == nil {
			blocks = make(map[string]Ask, 1)
		}
		blocks[*kept.ask.BlockID] = kept.ask
	}
	return blocks
}

// OpeningBlocks returns the asks of blocks that this transaction opens, by their document.
func (u *Unsent) OpeningBlocks() map[string][]Ask {
	if !u.held() {
		return nil
	}
	blocks := make(map[string][]Ask)
	for id := range u.added {
		if kept := u.known[id]; kept.ask.BlockArtifactID != nil {
			blocks[*kept.ask.BlockArtifactID] = append(blocks[*kept.ask.BlockArtifactID], kept.ask)
		}
	}
	return blocks
}

// PendingBlockAsks answers refs.Pending for the changed asks of a document, also once the queue
// went.
func (u *Unsent) PendingBlockAsks(artifactID string) []refs.PendingBlockAsk {
	if u == nil {
		return nil
	}
	var pending []refs.PendingBlockAsk
	for _, ask := range u.changedBlocks(artifactID) {
		pending = append(pending, pendingBlockAsk(ask))
	}
	return pending
}

// PendingAsk answers refs.Pending for one changed ask of a block, also once the queue went.
func (u *Unsent) PendingAsk(id string) (refs.PendingBlockAsk, bool) {
	if u == nil {
		return refs.PendingBlockAsk{}, false
	}
	kept, found := u.known[id]
	if !found || !kept.changed || kept.ask.BlockID == nil {
		return refs.PendingBlockAsk{}, false
	}
	pending := pendingBlockAsk(kept.ask)
	if pending.ArtifactID != nil && kept.project != "" {
		pending.Project = &kept.project
	}
	return pending, true
}

func pendingBlockAsk(ask Ask) refs.PendingBlockAsk {
	return refs.PendingBlockAsk{BlockID: *ask.BlockID, ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID}
}

// Approval returns the approval request that names the document as the queue leaves it, or nil
// where the transaction neither moved nor answered one: the newest open one, else an answered one.
func (u *Unsent) Approval(artifactID string) *Ask {
	if !u.held() {
		return nil
	}
	var newest *Ask
	for _, kept := range u.known {
		if !kept.followed || kept.ask.Approval.Document(artifactID) == nil {
			continue
		}
		if ask := kept.ask; newest == nil || isNewerRequest(ask, *newest) {
			newest = &ask
		}
	}
	return newest
}

// changedRequests returns the ids of the approval requests that name one of the documents and that
// the queue changes, and the newest of those that it leaves open, or nil.
func (u *Unsent) changedRequests(artifactIDs []string) (newest *Ask, changed []string) {
	changed = []string{}
	for id, kept := range u.known {
		if !kept.changed || kept.ask.Approval == nil || !slices.ContainsFunc(artifactIDs, func(artifactID string) bool {
			return kept.ask.Approval.Document(artifactID) != nil
		}) {
			continue
		}
		changed = append(changed, id)
		if ask := kept.ask; ask.State == StateOpen && (newest == nil || isNewerRequest(ask, *newest)) {
			newest = &ask
		}
	}
	return newest, changed
}

func (u *Unsent) keepRequestless(artifactIDs []string) {
	if u.requestless == nil {
		u.requestless = make(map[string]bool, len(artifactIDs))
	}
	for _, artifactID := range artifactIDs {
		u.requestless[artifactID] = true
	}
}

// Requestless is whether the transaction read, under the owner's lock, that no open approval
// request names the document, and has opened none since.
func (u *Unsent) Requestless(artifactID string) bool {
	if !u.held() || !u.requestless[artifactID] {
		return false
	}
	newest, _ := u.changedRequests([]string{artifactID})
	return newest == nil
}

func isNewerRequest(ask, than Ask) bool {
	if open := ask.State == StateOpen; open != (than.State == StateOpen) {
		return open
	}
	if !ask.CreatedAt.Equal(than.CreatedAt) {
		return ask.CreatedAt.After(than.CreatedAt)
	}
	return ask.ID > than.ID
}

func (u *Unsent) partsOf(ctx context.Context, askID string) (refs.ItemIndex, error) {
	if index, kept := u.parts[askID]; kept {
		return index, nil
	}
	tx := u.writes.Tx()
	if read := u.partReads[askID]; read != nil {
		delete(u.partReads, askID)
		return read.Index(ctx, tx)
	}
	return refs.ReadItemIndex(ctx, tx, refs.ItemAsk, askID)
}

func (u *Unsent) keepParts(askID string, index refs.ItemIndex) {
	if u.parts == nil {
		u.parts = make(map[string]refs.ItemIndex, 1)
	}
	u.parts[askID] = index
}

func (u *Unsent) keepReferences(askID string, held []refs.Target) {
	if u.references == nil {
		u.references = make(map[string][]refs.Target, 1)
	}
	u.references[askID] = held
}

// Anchors returns the anchors on a document of the asks that the queue changes, the oldest ask first.
func (u *Unsent) Anchors(artifactID string) []UnsentAnchor {
	if !u.held() {
		return nil
	}
	var quoting []Ask
	for _, kept := range u.known {
		if kept.changed && kept.ask.Anchor != nil && kept.ask.Anchor.ArtifactID == artifactID {
			quoting = append(quoting, kept.ask)
		}
	}
	slices.SortFunc(quoting, func(a, b Ask) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	anchors := make([]UnsentAnchor, len(quoting))
	for index, ask := range quoting {
		anchors[index] = UnsentAnchor{ID: ask.ID, Anchor: *ask.Anchor, Open: ask.State == StateOpen}
	}
	return anchors
}
