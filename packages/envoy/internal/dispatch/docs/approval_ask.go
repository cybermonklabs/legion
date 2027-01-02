package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func MoveApprovalAsk(ctx context.Context, tx pgx.Tx, broker *events.Broker, artifactID string, version model.Version, markdown string, mover model.Actor, bySettlement bool) error {
	return moveApprovalAsk(ctx, tx, broker, artifactID, version, versions.Stored{Text: markdown}, nil, mover, nil, bySettlement)
}

func moveApprovalAsk(ctx context.Context, tx pgx.Tx, broker *events.Broker, artifactID string, version model.Version, stored versions.Stored, tree *pmdoc.Node, mover model.Actor, keptEditor *model.Actor, bySettlement bool) error {
	unsent, lock, err := lockedAsks(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	ask, err := asks.OpenRequest(ctx, unsent, lock, artifactID)
	if err != nil {
		return err
	}
	if ask == nil {
		return nil
	}
	moved := ask.Approval.Document(artifactID)
	if moved == nil || moved.Version == version.Number {
		return nil
	}
	if keptEditor != nil && moved.Version < version.Number-1 {
		mover = *keptEditor
	}
	summary, err := asks.ApprovalSummary(*ask)
	if err != nil {
		return err
	}
	keepsTurn := false
	if bySettlement && moved.RequestedVersion == moved.Version {
		if keepsTurn, err = repeatUnderDocumentSchema(ctx, artifactID, func(overtaken bool) (bool, error) {
			restored, err := restoresApprovedText(ctx, tx, artifactID, moved.Version, stored.Text)
			if err != nil || restored {
				return restored, err
			}
			return changesAskAttributesAlone(ctx, tx, artifactID, moved.Version, version.Number, stored, tree, overtaken)
		}); err != nil {
			return err
		}
	}
	documents := slices.Clone(ask.Approval.Documents)
	for index := range documents {
		if documents[index].ArtifactID == artifactID {
			documents[index].Version = version.Number
			if keepsTurn {
				documents[index].RequestedVersion = version.Number
			}
		}
	}
	_, renewed, err := asks.RenewApproval(ctx, unsent, lock, ask.ID, asks.Renewal{Documents: documents, Summary: summary, KeepsTurn: keepsTurn}, mover)
	if err != nil {
		return err
	}
	return appendAskEvent(ctx, tx, broker, renewed)
}

func lockedAsks(ctx context.Context, tx pgx.Tx, artifactID string) (*asks.Unsent, store.OwnerLock, error) {
	owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
	return unsentAsks(ctx, tx), owner.lock, err
}

func appendAskEvent(ctx context.Context, tx pgx.Tx, broker *events.Broker, event *asks.Event) error {
	return write(ctx, tx, func(b *store.WriteBatch) error { return event.Append(b, broker, eventSink(ctx)) })
}

// DecidedText is what a decision on the text of a document compares with the version that its person read. Newest is the
// document's newest version, or 0 where it has none. Edited says that an edit of the content is stored after that version and
// that no settlement has judged it: one that was judged and made no version left the text as the version holds it.
type DecidedText struct {
	Newest int
	Edited bool
}

// LockDecidedText reads the DecidedText of a document and holds the document's room lock through the end of the transaction,
// so that no edit is stored before the decision is.
func LockDecidedText(ctx context.Context, tx pgx.Tx, artifactID string) (DecidedText, error) {
	if err := LockDocumentRoom(ctx, tx, artifactID); err != nil {
		return DecidedText{}, err
	}
	var text DecidedText
	var cursor int64
	err := tx.QueryRow(ctx, `
		select number, doc_update_version from artifact_versions
		where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&text.Newest, &cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return DecidedText{}, nil
	}
	if err != nil {
		return DecidedText{}, fmt.Errorf("read the newest version of document %s: %w", artifactID, err)
	}
	owed, err := settlementPending(ctx, tx, artifactID)
	if err != nil || !owed {
		return text, err
	}
	text.Edited, err = contentChangedSinceVersion(ctx, tx, artifactID, cursor)
	return text, err
}
