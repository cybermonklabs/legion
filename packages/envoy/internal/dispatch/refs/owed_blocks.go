package refs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// KeepUnchangedVersion gives node, a block of a document whose block index is owed as
// OwedBlockNode built it, whose Text the caller set to its whole text at the owed version, the
// last change the block-index reconciliation records for it when it indexes that version, by
// the rule planBlockTexts keeps a row's changed version by: where the index holds a row of the
// block (document_blocks) whose text_sha256 is that text's sha256 (BlockTextSum), the block answers
// the row's changed version, that change's time and that version's authors, and belongs to its
// document at that version; a block the index holds no row of, or one whose text the owed version
// moved, keeps the owed version OwedBlockNode gave it. The reconciliation also keeps the changed
// version of a block whose text only another renderer version's spelling moved (KeepRespelled), by
// reading both texts' trees (pmdoc.FragmentReadsAs) and the earlier version's whole markdown; this
// read makes neither, so such a block answers the owed version while the index is owed.
// Authors that do not decode (storedActors) fail.
func KeepUnchangedVersion(ctx context.Context, q store.Queryer, node *model.GraphNode) error {
	var sum string
	var changed int
	var changedAt time.Time
	var authors []byte
	err := q.QueryRow(ctx, `
		select b.text_sha256, b.changed_version, b.changed_at, v.authors
		from document_blocks b
		left join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.changed_version
		where b.artifact_id = $1::uuid and b.block_id = $2`, node.Parent.ID, node.BlockID).Scan(&sum, &changed, &changedAt, &authors)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the indexed row of block %s: %w", node.ID, err)
	}
	if sum != BlockTextSum(node.Text) {
		return nil
	}
	changers, err := storedActors(authors)
	if err != nil {
		return fmt.Errorf("decode the authors of version %d of block %s: %w", changed, node.ID, err)
	}
	node.ChangedVersion, node.ChangedAt, node.ChangedBy, node.ParentVersion = changed, &changedAt, changers, &changed
	return nil
}

// OwedBlock is a block of a document whose block index is owed, as OwedBlockNode reads it for a
// reader.
type OwedBlock struct {
	// Seen is whether the reader may see the document, by its kind's predicate (VisibleKind) and,
	// where the reader's viewer does not see every row, its access rule (nodeKind.access).
	// Nothing else is read of a document the reader may not see, and every other field is then
	// empty.
	Seen bool
	// Retired is whether the document is retired. No pass indexes a retired document, so the index
	// that is owed never comes, and what the index lists of it is final.
	Retired bool
	// Version is the owed version: the document's newest document version (versions.IsDocument),
	// the one the block-index reconciliation indexes (owedVersionJoin).
	Version int
	// Stated is whether the store holds the node the block resolves through while the index is
	// owed (writeStatedBlock) and the reader may see it, by the block's predicate (VisibleKind). A
	// node the reader may not see is not Stated, and nothing of it is answered, so its block
	// answers as a block the store holds no node of: as Node answers a node reserved for an author
	// who is not the reader what an address nobody holds answers.
	Stated bool
	// Node is the block's node. Where Seen it carries the block's address and its document, with
	// the document's issue and project, and where Stated too everything else loadBlockNodes builds
	// of a block, but its text.
	Node model.GraphNode
}

// OwedBlockNode is block nodeID, `<ref_key>#<block id>`, of a document whose block index is owed
// (BlockIndexOwedSQL), read for who, and owed false, with nothing else, for a block of any other
// document. document_blocks then holds an earlier version's rows of the document, or none, and no
// row says which blocks the owed version holds, so loadBlockNodes would answer the block as that
// earlier version left it.
//
// Where the store holds the block's node that writeStatedBlock admits, and who may see it, the
// node is built as loadBlockNodes builds a block's, at the owed version: made as the index records
// it when it indexes that version (blockFirst.maker): by the authors and at the time of the
// first version whose text of the block the index recorded (blockFirstVersion), or, where it
// recorded none, of the owed version, which then first holds the block; last changed by the owed
// version, with that version's time and authors; belonging to the document at that version; and at
// the state and the visibility the store holds for the node. A block whose text the owed version
// did not move keeps an earlier changed version once indexed, which KeepUnchangedVersion gives a
// node whose text the caller holds. Authors that do not decode (storedActors) fail the read.
// Nothing here indexes the document; the reconciliation does, out of the request.
//
// A document who may not see is not Seen. A node who may not see, of a document who may see, is
// not Stated, as a block the store holds no node of is, and the block's predicate is bound in the
// join that reads the node, so its row is not read: a caller that answers every block that is
// not Stated alike answers a block who may not see what it answers a block id nothing holds on
// that document, as Node answers a node reserved for another author (visibility.go).
func OwedBlockNode(ctx context.Context, q store.Queryer, who model.Actor, nodeID string) (block OwedBlock, owed bool, err error) {
	refKey, blockID, addressed := strings.Cut(nodeID, "#")
	args := []any{nodeID, refKey, VisibilityArg(who), blockID}
	readable, err := heldAccess(&args, who, graphstore.KindArtifact, "a.ref_key", true)
	if err != nil {
		return OwedBlock{}, false, err
	}
	if !addressed {
		return OwedBlock{}, false, nil
	}
	var document documentParent
	var seen, retired, known, stated bool
	var version int
	var versionAt time.Time
	var authors []byte
	var first blockFirst
	var stored StoredNode
	targets := append(document.targets(), &seen, &retired, &version, &versionAt, &authors, &known)
	targets = append(append(targets, first.targets()...), &stated, &stored.State, &stored.Visibility)
	// The block's first recorded text is read by blockFirstVersion's own join, as loadBlockNodes
	// reads it, and the node through writeStatedBlock's rule and the block's predicate; the query is
	// built here, at the read, since VisibleKind reads the registry this package's init builds.
	err = q.QueryRow(ctx, `
		select `+documentColumns("a")+`,
		       `+VisibleKind(graphstore.KindArtifact, "a.ref_key", "$3")+readable+`, `+DocumentRetired("a.id")+`,
		       owed.number, owed.created_at, owed.authors, `+madeThereSQL("a.id", "owed.number")+`,
		       `+blockFirstColumns("first")+`,
		       coalesce(stated.held, false), `+StoredColumnsOf("stated")+`
		from artifacts a
		`+owedVersionJoin("owed", "a")+`
		`+blockFirstVersion("first", "a.id", "$4")+`
		left join lateral (
			select true as held, `+StoredRowOf("n")+`
			from graph_nodes n
			where n.kind = '`+BlockNodeKind+`' and n.id = $1 and `+writeStatedBlock("n")+` and `+VisibleKind(BlockNodeKind, "$1", "$3")+`
		) stated on true
		where a.ref_key = $2 and `+BlockIndexOwedSQL("a", "owed.number"),
		args...).Scan(targets...)
	if errors.Is(err, pgx.ErrNoRows) {
		return OwedBlock{}, false, nil
	}
	if err != nil {
		return OwedBlock{}, false, fmt.Errorf("read whether the block index of %s is owed: %w", refKey, err)
	}
	if !seen {
		return OwedBlock{}, true, nil
	}
	parent := document.parent()
	block = OwedBlock{Seen: true, Retired: retired, Version: version, Stated: stated, Node: model.GraphNode{
		Kind: BlockNodeKind, ID: nodeID, BlockID: blockID, IssueKey: document.issueKey, Project: document.project,
		Ref: BlockRef(parent.Ref, blockID), Document: parent.Ref, Parent: parent,
	}}
	if !stated {
		return block, true, nil
	}
	if first.version == nil {
		first = blockFirst{version: &version, known: &known, authors: authors, createdAt: &versionAt}
	}
	node := &block.Node
	if node.MadeBy, node.MadeAt, err = first.maker(); err != nil {
		return OwedBlock{}, true, fmt.Errorf("decode the maker of block %s: %w", nodeID, err)
	}
	if node.ChangedBy, err = storedActors(authors); err != nil {
		return OwedBlock{}, true, fmt.Errorf("decode the authors of version %d of %s: %w", version, refKey, err)
	}
	node.ChangedVersion, node.ChangedAt, node.ParentVersion = version, &versionAt, &version
	setStored(node, stored)
	return block, true, nil
}

// OwedDocuments is the ref_key of each of documents, ref_keys, whose block index is owed
// (BlockIndexOwedSQL), read in one query.
func OwedDocuments(ctx context.Context, q store.Queryer, documents []string) ([]string, error) {
	rows, err := q.Query(ctx, `select a.ref_key from artifacts a `+owedVersionJoin("owed", "a")+`
		where a.ref_key = any($1) and `+BlockIndexOwedSQL("a", "owed.number"), documents)
	if err != nil {
		return nil, fmt.Errorf("read which of %d documents owe their block index: %w", len(documents), err)
	}
	owing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which of %d documents owe their block index: %w", len(documents), err)
	}
	return owing, nil
}

// owedVersionJoin is the lateral join, aliased alias, over the version of the document of the
// artifacts row document that its block index owes: its newest document version, by the rule
// versions.IsDocument holds a version row to, the one the block-index reconciliation indexes
// (docs' indexOwedDocument), with its number, created_at and authors. A document with no
// document version joins no row and owes nothing.
func owedVersionJoin(alias, document string) string {
	return `cross join lateral (
		select v.number, v.created_at, v.authors
		from artifact_versions v
		where v.artifact_id = ` + document + `.id and ` + versions.IsDocument("v") + `
		order by v.number desc limit 1
	) ` + alias
}

// BlockIndexOwedSQL is the rule by which the routes that name a block of a document read its
// block index as owed, which OwedBlockNode, OwedDocuments and docs' query for the documents that
// can show a question (issueDocumentsToShow) all read: the predicate that the
// document of the artifacts row document owes its block index at version, the SQL of its newest
// document version (owedVersionJoin). No document_block_versions row of it holds a
// version, as a write of a large document leaves the index to the block-index reconciliation (docs'
// indexPart), and the index holds no record of that version
// (document_indexed_versions). A document whose newest version the index recorded owes nothing
// here although its row holds no version, as rebuild-refs leaves every document (RebuildAll) and
// docs' oweDocumentIndex one it owes a re-index: document_blocks holds that version's rows, which
// answer its blocks as they did before the mark. The Decisions reads keep the test of the row
// alone (decisionread's read of the decisions and api's decisionEntriesRead), which reads such a
// document as owed as well.
//
// Each part compares a scalar subquery with null, because PostgreSQL can answer a not exists
// inside an or by reading document_block_versions whole.
func BlockIndexOwedSQL(document, version string) string {
	return `(select b.version from document_block_versions b where b.artifact_id = ` + document + `.id) is null
		and (select i.version from document_indexed_versions i where i.artifact_id = ` + document + `.id and i.version = ` + version + `) is null`
}

// writeStatedBlock is the rule of which block of a document whose block index is owed resolves
// while the index is owed, over the graph_nodes row alias names: a block whose node the store holds
// under a decision's or a reading's supertag and not gone, whichever write stated it. A write
// that leaves the blocks to a later pass runs the typed-node pass on its own (docs'
// indexDeferredVersion, PlanDecisionNodes), which states the node of each decision and each reading
// its version holds and takes gone the node of each one that version no longer holds, so after such
// a write the rule admits exactly the owed version's decisions and readings. A write that owes the index with no
// tree to read runs no such pass, states no node and takes none gone - one whose tree does not
// render as its markdown, or that wrote no tree, which docs' indexDocument indexes unrendered, and
// an older build's write: the rule then admits each decision and reading an earlier version's pass
// left standing, whether or not the owed version still holds it, and none the owed version added.
func writeStatedBlock(alias string) string {
	return alias + `.supertag in ('` + DecisionSupertag + `', '` + ReadingSupertag + `') and ` +
		alias + `.state <> '` + graphstore.StateGone + `'`
}
