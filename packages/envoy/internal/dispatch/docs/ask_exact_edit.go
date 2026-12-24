package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"reflect"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var ErrExactApprovalMoved = errors.New("the approved document package changed; open a new exact-edit ask")

var errExactTypedBlockChanged = errors.New("the replacement changes the placement, type or attributes of a typed block")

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

// CheckExactRendering requires byte-exact readback without changing typed block attributes or embedded asks.
func CheckExactRendering(before, after string) error {
	prior, err := pmdoc.ParseRendering(before)
	if err != nil {
		return err
	}
	result, _, err := parseExactReplacing(prior, after)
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
	return nil
}

func parseExactReplacing(prior *pmdoc.Node, markdown string) (*pmdoc.Node, pmdoc.WrittenReadBack, error) {
	result, read, err := parseWrittenReplacing(prior, markdown)
	if err != nil {
		return nil, pmdoc.WrittenReadBack{}, err
	}
	held, proposed := exactTypedBlocks(prior), exactTypedBlocks(result)
	if len(held) != len(proposed) {
		return nil, pmdoc.WrittenReadBack{}, errExactTypedBlockChanged
	}
	for i, block := range proposed {
		before, after := held[i].node, block.node
		if before.Type != after.Type || before.ID() != after.ID() || held[i].parent != block.parent {
			return nil, pmdoc.WrittenReadBack{}, errExactTypedBlockChanged
		}
		for _, name := range pmdoc.ServerAttributes(before.Type) {
			if value, ok := before.Attrs.Block[name]; ok {
				if after.Attrs.Block == nil {
					after.Attrs.Block = make(pmdoc.BlockValues)
				}
				after.Attrs.Block[name] = value
			} else {
				delete(after.Attrs.Block, name)
			}
		}
		if !maps.EqualFunc(before.Attrs.Block, after.Attrs.Block, reflect.DeepEqual) {
			return nil, pmdoc.WrittenReadBack{}, errExactTypedBlockChanged
		}
		if pmdoc.TypeWaitsOnPerson(before.Type) && !before.Equal(after) &&
			!pmdoc.StripAnchorMarks(before).Equal(after) {
			return nil, pmdoc.WrittenReadBack{}, errors.New("the replacement changes an embedded ask")
		}
	}
	return result, read, nil
}

type exactTypedBlock struct {
	node   *pmdoc.Node
	parent string
}

func exactTypedBlocks(tree *pmdoc.Node) []exactTypedBlock {
	var blocks []exactTypedBlock
	var walk func(*pmdoc.Node, string)
	walk = func(node *pmdoc.Node, parent string) {
		if pmdoc.IsTypedBlock(node.Type) {
			blocks = append(blocks, exactTypedBlock{node, parent})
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
	ctx = WithPersonScope(ctx)
	artifactID := base.Snapshot.ArtifactID
	stored, err := l.service.replaceText(ctx, artifactID, markdown, actor, &base.base, parseExactReplacing)
	if err != nil {
		return VersionResult{}, err
	}
	if stored.Markdown != markdown {
		return VersionResult{}, ErrExactApprovalMoved
	}
	written, err := l.recordDocumentText(ctx, l.service, artifactID, stored, actor, nil, false)
	if err != nil {
		return VersionResult{}, err
	}
	if ExactDocumentSnapshot(artifactID, written.Version.Number, stored.Markdown) != result {
		return VersionResult{}, ErrExactApprovalMoved
	}
	if anchor != nil {
		if refreshed := pendingAnchor(l.anchors[anchor.ArtifactID], askID); refreshed != nil {
			*anchor = refreshed.Anchor
		}
	}
	return VersionResult{Version: written.Version, Wrote: true, Changes: written.Changes, Blocks: written.Blocks}, nil
}
