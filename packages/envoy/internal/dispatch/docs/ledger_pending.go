package docs

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type pendingRoom struct {
	head       int64
	generation int64
	deletes    int64
	recovered  *int64
	rebuilt    bool
	appended   int64
	changed    bool
}

func (pending *pendingRoom) historyHead() historyHead {
	return historyHead{head: pending.head, generation: pending.generation}
}

func pendingRoomOf(ctx context.Context, tx pgx.Tx, room string) *pendingRoom {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.rooms[room]
	}
	return nil
}

type PendingAnchor struct {
	ID     string
	Kind   MarkKind
	Anchor model.Anchor
	Open   bool
	Writes RefreshWrites
	Event  func(ctx context.Context, tx pgx.Tx) (func(refreshed model.AnchorRefresh) (model.Event, error), error)
}

func (l *Ledger) RegisterPendingAnchor(row PendingAnchor) {
	artifactID := row.Anchor.ArtifactID
	if l.anchors == nil {
		l.anchors = make(map[string][]*PendingAnchor)
	}
	for index, registered := range l.anchors[artifactID] {
		if registered.ID == row.ID {
			l.anchors[artifactID][index] = &row
			return
		}
	}
	l.anchors[artifactID] = append(l.anchors[artifactID], &row)
}

func (l *Ledger) RefreshedAnchor(artifactID, id string) (model.Anchor, bool) {
	for _, registered := range l.anchors[artifactID] {
		if registered.ID == id {
			return registered.Anchor, true
		}
	}
	return model.Anchor{}, false
}

func pendingAnchorsOf(ctx context.Context, artifactID string) []*PendingAnchor {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.writes.Sealed() {
		return nil
	}
	unsent := ledger.Asks.Anchors(artifactID)
	pending := slices.DeleteFunc(slices.Clone(ledger.anchors[artifactID]), func(row *PendingAnchor) bool {
		return slices.ContainsFunc(unsent, func(ask asks.UnsentAnchor) bool { return ask.ID == row.ID })
	})
	for _, ask := range unsent {
		pending = append(pending, &PendingAnchor{ID: ask.ID, Kind: MarkAsk, Anchor: ask.Anchor, Open: ask.Open})
	}
	return pending
}

func (l *Ledger) RegisterPendingArtifact(artifactID string, address refs.DocumentAddress) {
	if l.artifacts == nil {
		l.artifacts = make(map[string]refs.DocumentAddress)
	}
	l.artifacts[artifactID] = address
}

type ArtifactOwnerRow struct {
	IssueKey   *string
	Project    string
	Slug, Name string
	Primary    bool
}

func (l *Ledger) RegisterArtifactOwner(artifactID string, row ArtifactOwnerRow) {
	if l.owners == nil {
		l.owners = make(map[string]artifactOwner, 1)
	}
	l.owners[artifactID] = artifactOwner{IssueKey: row.IssueKey, Project: row.Project, Slug: row.Slug, Name: row.Name, Primary: row.Primary}
}

func (l *Ledger) registeredOwner(artifactID string) (artifactOwner, bool) {
	if l == nil {
		return artifactOwner{}, false
	}
	owner, registered := l.owners[artifactID]
	return owner, registered
}

type lockedOwner struct {
	owner artifactOwner
	open  bool
}

func (l *Ledger) heldOwner(artifactID string) (lockedOwner, bool) {
	if l == nil {
		return lockedOwner{}, false
	}
	held, locked := l.lockedOwners[artifactID]
	return held, locked
}

func (l *Ledger) holdOwner(artifactID string, owner artifactOwner, open bool) {
	if l == nil {
		return
	}
	if l.lockedOwners == nil {
		l.lockedOwners = make(map[string]lockedOwner, 1)
	}
	l.lockedOwners[artifactID] = lockedOwner{owner: owner, open: open}
}

func (l *Ledger) forgetHeldOwner(artifactID string) {
	if l != nil {
		delete(l.lockedOwners, artifactID)
	}
}

func (l *Ledger) RegisterPendingIssue(key string) {
	if l.issues == nil {
		l.issues = make(map[string]struct{}, 1)
	}
	l.issues[key] = struct{}{}
}

func (l *Ledger) PendingIssue(key string) bool {
	if l == nil {
		return false
	}
	_, pending := l.issues[key]
	return pending
}

func (l *Ledger) createsIssueOf(artifactID string) bool {
	return l != nil && l.PendingIssue(l.artifacts[artifactID].IssueKey)
}

func (l *Ledger) PendingArtifact(refKey string) (string, string, bool) {
	if l == nil {
		return "", "", false
	}
	for id, address := range l.artifacts {
		if address.RefKey == refKey {
			return id, address.Ref, true
		}
	}
	return "", "", false
}

func (l *Ledger) PendingMarkdown(artifactID string) (string, bool) {
	if l == nil || l.writes.Sealed() {
		return "", false
	}
	pending, queued := l.latest[artifactID]
	return pending.markdown, queued
}

func (l *Ledger) PendingBlockAsks(artifactID string) []refs.PendingBlockAsk {
	if l == nil {
		return nil
	}
	return l.Asks.PendingBlockAsks(artifactID)
}

func (l *Ledger) PendingAsk(id string) (refs.PendingBlockAsk, bool) {
	if l == nil {
		return refs.PendingBlockAsk{}, false
	}
	return l.Asks.PendingAsk(id)
}

func (l *Ledger) PendingCopies(artifactID string) map[string]string {
	if l == nil {
		return nil
	}
	return l.copies[artifactID]
}

func (l *Ledger) holdCopies(artifactID string, copiedFrom map[string]string) {
	if l.copies == nil {
		l.copies = make(map[string]map[string]string, 1)
	}
	l.copies[artifactID] = copiedFrom
}

func pendingArtifact(ctx context.Context, artifactID string) (refs.DocumentAddress, bool) {
	ledger := ledgerFrom(ctx)
	if ledger == nil {
		return refs.DocumentAddress{}, false
	}
	address, pending := ledger.artifacts[artifactID]
	return address, pending
}

func recordPendingReview(ctx context.Context, tx pgx.Tx, artifactID string, review model.ArtifactReview) error {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return nil
	}
	createdAt, err := ledger.Now(ctx)
	if err != nil {
		return err
	}
	review.CreatedAt = createdAt
	if ledger.reviews == nil {
		ledger.reviews = make(map[string]model.ArtifactReview)
	}
	ledger.reviews[artifactID] = review
	return nil
}

func (l *Ledger) queuedReferences(source refs.Target) ([]refs.Target, bool) {
	if l == nil {
		return nil, false
	}
	held, queued := l.referenced[source]
	return held, queued
}

func (l *Ledger) keepReferences(source refs.Target, held []refs.Target) {
	if l.referenced == nil {
		l.referenced = make(map[refs.Target][]refs.Target)
	}
	l.referenced[source] = held
}

func (l *Ledger) PendingReview(artifactID string) (model.ArtifactReview, bool) {
	if l == nil || l.writes.Sealed() {
		return model.ArtifactReview{}, false
	}
	review, queued := l.reviews[artifactID]
	return review, queued
}

func (l *Ledger) keepStoredReview(artifactID string, newest *model.ArtifactReview) {
	if l == nil {
		return
	}
	if l.storedReviews == nil {
		l.storedReviews = make(map[string]*model.ArtifactReview, 1)
	}
	l.storedReviews[artifactID] = newest
}

// StoredReview answers the document's newest review as the transaction read it under its owner's
// lock, nil where it has none, and whether the transaction read it. PendingReview has the review
// that the transaction writes itself.
func (l *Ledger) StoredReview(artifactID string) (newest *model.ArtifactReview, read bool) {
	if l == nil || l.writes.Sealed() {
		return nil, false
	}
	newest, read = l.storedReviews[artifactID]
	return newest, read
}
