package refs

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BlockFirstVersion is a left join lateral, aliased alias, over the first version that held block
// block of document artifact (SQL expressions of the outer row): F, the lowest version
// document_block_history records a text of the block in, as alias.version, and F's authors and
// time as alias.authors and alias.created_at. alias.known is whether Dispatch knows the block was
// made in F (madeThereSQL). A block first seen when its document was first indexed, or after a
// version no block-aware build indexed, may be older than F. A block with no recorded text leaves
// every column null.
func BlockFirstVersion(alias, artifact, block string) string {
	return `left join lateral (
		select t.version, ` + madeThereSQL("t.artifact_id", "t.version") + ` as known,
		       v.authors, v.created_at
		from document_block_history t
		left join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.version
		where t.artifact_id = ` + artifact + ` and t.block_id = ` + block + ` and t.present
		order by t.version limit 1
	) ` + alias + ` on true`
}

// madeThereSQL is whether Dispatch knows that a block version first holds was made there, over
// the SQL artifact and version of the document that holds it: version is 1, or a block-aware build
// indexed the version before it, which did not hold the block. It is the one rule of the first
// version of a block that BlockFirstVersion records and of a block the owed version of a document
// whose block index is owed first holds (OwedBlockNode).
func madeThereSQL(artifact, version string) string {
	return `(` + version + ` = 1 or exists (
		select 1 from document_indexed_versions i where i.artifact_id = ` + artifact + ` and i.version = ` + version + ` - 1
	))`
}

// BlockFirstColumns selects BlockFirstVersion's columns, aliased alias, in BlockFirst.Targets'
// order.
func BlockFirstColumns(alias string) string {
	return alias + `.version, ` + alias + `.known, ` + alias + `.authors, ` + alias + `.created_at`
}

// BlockFirst is the first version that held a block, as BlockFirstColumns selects it.
type BlockFirst struct {
	version   *int
	known     *bool
	authors   []byte
	createdAt *time.Time
}

// Targets are the places that a scan of BlockFirstColumns fills.
func (f *BlockFirst) Targets() []any {
	return []any{&f.version, &f.known, &f.authors, &f.createdAt}
}

// Maker is who made the block and when: the authors and time of the version that first held it
// when Dispatch knows the block was made there, else nobody recorded at no time. Authors that do
// not decode (storedActors) fail.
func (f BlockFirst) Maker() ([]model.Actor, *time.Time, error) {
	if f.known == nil || !*f.known {
		return []model.Actor{}, nil, nil
	}
	authors, err := storedActors(f.authors)
	if err != nil {
		return nil, nil, err
	}
	return authors, f.createdAt, nil
}

// RemovedBlockNode is the node nodeID of block blockID of document (its resolved artifact node),
// which no current version holds since version removedVersion deleted it, built as loadBlockNodes
// builds a current block's but with no text or changed version: made as a current block is
// (BlockFirstVersion), last changed by that deletion, with its version's authors and time, part of
// the document at the latest version a block-aware build indexed below removedVersion, the last
// one known to hold it (null when none is), and at the state and visibility the store holds for
// it (storedNode), which the index pass that deleted it stated gone. The caller adds its pin.
// Authors that do not decode (storedActors) fail the read.
func RemovedBlockNode(ctx context.Context, q store.Queryer, document model.GraphNode, nodeID, blockID string, removedVersion int) (model.GraphNode, error) {
	var first BlockFirst
	var removedBy []byte
	var removedAt *time.Time
	var held *int
	var stored StoredNode
	documentID := document.ID
	storedJoin, storedColumns := storedNode(BlockNodeKind, "$4")
	if err := q.QueryRow(ctx, `
		select `+BlockFirstColumns("first")+`, removed.authors, removed.created_at,
		       `+indexedBelowSQL("b.artifact_id", "$3")+`,
		       `+storedColumns+`
		from (select $1::uuid as artifact_id, $2::text as block_id) b
		`+BlockFirstVersion("first", "b.artifact_id", "b.block_id")+`
		left join artifact_versions removed on removed.artifact_id = b.artifact_id and removed.number = $3
		`+storedJoin+`
	`, documentID, blockID, removedVersion, nodeID).Scan(append(first.Targets(), &removedBy, &removedAt, &held, &stored.State, &stored.Visibility)...); err != nil {
		return model.GraphNode{}, fmt.Errorf("read the facts of removed block %q of %s: %w", blockID, documentID, err)
	}
	madeBy, madeAt, err := first.Maker()
	if err != nil {
		return model.GraphNode{}, fmt.Errorf("decode the maker of removed block %q of %s: %w", blockID, documentID, err)
	}
	changedBy, err := storedActors(removedBy)
	if err != nil {
		return model.GraphNode{}, fmt.Errorf("decode the last change of removed block %q of %s: %w", blockID, documentID, err)
	}
	node := model.GraphNode{
		Kind:          "block",
		ID:            nodeID,
		BlockID:       blockID,
		IssueKey:      document.IssueKey,
		Project:       document.Project,
		Ref:           BlockRef(document.Ref, blockID),
		Document:      document.Ref,
		MadeBy:        madeBy,
		MadeAt:        madeAt,
		ChangedBy:     changedBy,
		ChangedAt:     removedAt,
		Parent:        &model.NodeParent{Kind: "artifact", ID: documentID, Ref: document.Ref, NamedDocument: documentParentNamed(documentID)},
		ParentVersion: held,
	}
	setStored(&node, stored)
	return node, nil
}

// indexedBelowSQL is the latest version of document artifact a block-aware build indexed below
// version, as a scalar expression over the SQL artifact and version, null where none is: the last
// version known to hold a block that version deleted, which is the version a removed block's own
// node belongs to (RemovedBlockNode) and the version a lens on it names it at (pinnedParentSQL).
func indexedBelowSQL(artifact, version string) string {
	return `(select max(indexed.version) from document_indexed_versions indexed
		where indexed.artifact_id = ` + artifact + ` and indexed.version < ` + version + `)`
}
