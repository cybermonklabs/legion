package docs

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func MoveApprovalAsk(ctx context.Context, tx pgx.Tx, codec doctext.Codec, broker *events.Broker, artifactID string, version model.Version, markdown string, mover model.Actor, bySettlement bool) error {
	return moveApprovalAskWith(ctx, tx, codec, broker, artifactID, version, versions.Stored{Text: markdown}, nil, mover, nil, bySettlement)
}

func moveApprovalAsk(ctx context.Context, tx pgx.Tx, broker *events.Broker, artifactID string, version model.Version, stored versions.Stored, tree *pmdoc.Node, mover model.Actor, keptEditor *model.Actor, bySettlement bool) error {
	return moveApprovalAskWith(ctx, tx, doctext.Go(), broker, artifactID, version, stored, tree, mover, keptEditor, bySettlement)
}

func moveApprovalAskWith(ctx context.Context, tx pgx.Tx, codec doctext.Codec, broker *events.Broker, artifactID string, version model.Version, stored versions.Stored, tree *pmdoc.Node, mover model.Actor, keptEditor *model.Actor, bySettlement bool) error {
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
			restored, err := restoresApprovedText(ctx, tx, codec, artifactID, moved.Version, stored.Text)
			if err != nil || restored {
				return restored, err
			}
			return changesAskAttributesAlone(ctx, tx, codec, artifactID, moved.Version, version.Number, stored, tree, overtaken)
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
