package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var ErrExactApprovalMoved = errors.New("the approved document package changed; open a new exact-edit ask")

// ExactApprovedDocument is the settled text and the person's review that still covers it.
type ExactApprovedDocument struct {
	Snapshot model.AskExactDocument
	Markdown string
	Blocks   []model.ArtifactBlock
	Review   model.ArtifactReview
	base     model.EditPrecondition
}

// ReadExactApprovedDocument compares the current room with the exact version its review pinned.
func (l *Ledger) ReadExactApprovedDocument(ctx context.Context, artifactID string) (ExactApprovedDocument, error) {
	if err := l.service.JoinWrite(ctx, artifactID); err != nil {
		return ExactApprovedDocument{}, err
	}
	markdown, token, blocks, err := l.service.TextWithTokenAndBlocks(ctx, artifactID)
	if err != nil {
		return ExactApprovedDocument{}, err
	}
	latest, err := latestVersion(ctx, l.tx, artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ExactApprovedDocument{}, ErrExactApprovalMoved
	}
	if err != nil {
		return ExactApprovedDocument{}, err
	}
	if latest.markdown != markdown || latest.Number == 0 || token == "" {
		return ExactApprovedDocument{}, ErrExactApprovalMoved
	}
	review, err := NewestReview(ctx, l.tx, artifactID)
	if err != nil {
		return ExactApprovedDocument{}, err
	}
	snapshot := ExactDocumentSnapshot(artifactID, latest.Number, markdown)
	if !personReviewApproves(review, latest.Number) || review.ContentSHA256 == nil || *review.ContentSHA256 != snapshot.ContentSHA256 {
		return ExactApprovedDocument{}, ErrExactApprovalMoved
	}
	return ExactApprovedDocument{
		Snapshot: snapshot, Markdown: markdown, Blocks: blocks, Review: *review,
		base: model.EditPrecondition{Document: token, DeleteCount: new(joinedLiveWrite(ctx, artifactID).deletes)},
	}, nil
}

// CheckExactRendering keeps typed block identities and attributes outside the wording choice.
func CheckExactRendering(before, after string) error {
	prior, err := pmdoc.ParseRendering(before)
	if err != nil {
		return err
	}
	result, _, err := parseWrittenReplacing(prior, after)
	if err != nil {
		return err
	}
	rendered, err := renderTree(result)
	if err != nil {
		return err
	}
	if rendered != after {
		return errors.New("the replacement does not read back as the displayed Markdown")
	}
	if !slices.EqualFunc(exactTypedBlocks(prior), exactTypedBlocks(result), func(a, b exactTypedBlock) bool {
		return a.kind == b.kind && a.id == b.id && a.parent == b.parent &&
			maps.EqualFunc(a.attributes, b.attributes, reflect.DeepEqual)
	}) {
		return errors.New("the replacement changes the placement, type or attributes of a typed block")
	}
	return nil
}

type exactTypedBlock struct {
	kind, id, parent string
	attributes       pmdoc.BlockValues
}

func exactTypedBlocks(tree *pmdoc.Node) []exactTypedBlock {
	var blocks []exactTypedBlock
	var walk func(*pmdoc.Node, string)
	walk = func(node *pmdoc.Node, parent string) {
		if pmdoc.IsTypedBlock(node.Type) {
			blocks = append(blocks, exactTypedBlock{node.Type, node.ID(), parent, node.Attrs.Block})
			parent = node.ID()
		}
		for _, child := range node.Children {
			walk(child, parent)
		}
	}
	walk(tree, "")
	return blocks
}

// ExactDocumentSnapshot names a document version by the UTF-8 bytes the review pins.
func ExactDocumentSnapshot(id string, version int, markdown string) model.AskExactDocument {
	digest := sha256.Sum256([]byte(markdown))
	return model.AskExactDocument{ArtifactID: id, Version: version, ContentSHA256: hex.EncodeToString(digest[:])}
}

// WriteExactDocument queues only the offered rendering, without carrying an older review by similarity.
func (l *Ledger) WriteExactDocument(ctx context.Context, base ExactApprovedDocument, result model.AskExactDocument, markdown string, actor model.Actor, askID string, anchor *model.Anchor) (VersionResult, error) {
	written, err := WriteDocumentText(WithPersonScope(ctx), l.service, base.Snapshot.ArtifactID, markdown, actor, nil, false, &base.base)
	if err != nil {
		return VersionResult{}, err
	}
	if written.Markdown != markdown || ExactDocumentSnapshot(result.ArtifactID, written.Version.Number, written.Markdown) != result {
		return VersionResult{}, ErrExactApprovalMoved
	}
	if anchor != nil {
		if refreshed := pendingAnchor(l.anchors[anchor.ArtifactID], askID); refreshed != nil {
			*anchor = refreshed.Anchor
		}
	}
	return VersionResult{Version: written.Version, Wrote: true, Changes: written.Changes, Blocks: written.Blocks}, nil
}
