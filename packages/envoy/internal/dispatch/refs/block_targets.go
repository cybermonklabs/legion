package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// DocumentAddress is where a document sits: the reference key its blocks' node ids are built
// from, the issue holding it, the parent of an issue this transaction creates too, and the
// dispatch:// address a citation of the document reports. A write hands the address over rather
// than a read of it taking those from the artifacts row, because a transaction creating the
// document has only queued that row: its own reads cannot see it, while the caller knows what
// the queued insert will write. It is what a read of the document's address answers before and
// after the write phase has run (docs.addressOfDocument), and what a citation of the document
// resolves to meanwhile (Pending.PendingArtifact).
type DocumentAddress struct {
	// RefKey is the document's reference key, its owner's key and its slug (migration 0071).
	RefKey string
	// IssueKey is the issue the document belongs to, "" for a project's or a session's document.
	IssueKey string
	// Ref is the document's own dispatch:// address, as ArtifactRef spells it from the row the
	// insert writes: the reference a Referenced by panel is opened on, which an event naming
	// the document as a changed target carries (model.ChangedReference.Ref).
	Ref string
	// PendingParent is the parent of IssueKey when this transaction creates that issue's row
	// too, "" when it does not or when the issue is a root. The ancestors walk starts there
	// while the issues row is only queued: no read of this transaction can see that row, so the
	// walk from the issue itself (IssueAncestors) would answer nothing, and the ancestors are
	// that parent followed by its own. A pending issue with no parent is a root, and both paths
	// answer the empty list.
	PendingParent string
	// Project is the project the document belongs to, an issue's or its own, and Session the
	// session whose conversation holds it, "" where it is a project's: the scope its block
	// nodes carry (IndexedVersion's Project and Parties), from the address this transaction
	// recorded for a row it is creating or from the stored row (docs' addressOfDocument).
	Project, Session string
}

// WritingAncestors is the issues above the issue of the document at address, nearest first, the
// issues whose blocks and requirements a write of the document may name beside its own issue's.
// Where this transaction creates the issue's row too, the walk starts at its PendingParent.
func WritingAncestors(ctx context.Context, q store.Queryer, address DocumentAddress) ([]string, error) {
	var ancestors []string
	above := address.IssueKey
	if address.PendingParent != "" {
		above = address.PendingParent
		ancestors = append(ancestors, address.PendingParent)
	}
	rest, err := IssueAncestors(ctx, q, above)
	if err != nil {
		return nil, err
	}
	return append(ancestors, rest...), nil
}

// BlockTargets reads the introduced pointers as the document index would hold them after the
// write. A target in another document that stands carries that document's place, and no Types
// where the index lists no such block: an owed index can still give it one. A target whose
// document does not stand is absent, and so is one in a document that the writer may not read.
// A write of the server itself carries no credential: every document answers it, but for a
// qualified need's target. The resolver reads the writer's ancestors only for a target outside
// the writing document, and walks only named issues to check membership in the same tree.
func BlockTargets(
	ctx context.Context,
	q store.Queryer,
	artifactID string,
	address DocumentAddress,
	written []pmdoc.BlockOffset,
	pointers []pmdoc.BlockPointer,
	actor model.Actor,
) (pmdoc.BlockWriting, map[string]pmdoc.BlockTarget, error) {
	writing := pmdoc.BlockWriting{Document: address.RefKey, Issue: address.IssueKey}
	nodes, _, _ := uniqueBlocks(written)
	own := make(map[string]string, len(nodes))
	for _, node := range nodes {
		own[node.ID] = node.Type
	}
	found := make(map[string]pmdoc.BlockTarget, len(pointers))
	var elsewhere, qualified, issues []string
	for _, pointer := range pointers {
		target := pointer.Target
		nodeID := text.TargetID(target)
		if target.Kind == "issue" {
			issues = append(issues, nodeID)
			continue
		}
		// A ref_key holds no '#', so the node id's document part ends at its first one.
		if document, _, _ := strings.Cut(nodeID, "#"); document != writing.Document {
			elsewhere = append(elsewhere, nodeID)
			if pointer.ChecksIssueTree(writing.Issue) {
				qualified = append(qualified, nodeID)
			}
		} else if typ, ok := own[target.Block]; ok {
			found[nodeID] = pmdoc.BlockTarget{Types: []string{typ}, Document: writing.Document, Issue: writing.Issue}
		}
	}
	if len(issues) != 0 && writing.Issue != "" && actor.Credential != nil {
		if err := issueNeedTargets(ctx, q, actor, issues, found); err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
	}
	if len(elsewhere) == 0 {
		return writing, found, nil
	}
	ancestors, err := WritingAncestors(ctx, q, address)
	if err != nil {
		return pmdoc.BlockWriting{}, nil, err
	}
	writing.Ancestors = ancestors

	const ordinaryTargets = `
		select pointed.node_id, coalesce(d.type, ''), a.ref_key, coalesce(a.issue_key, ''), false
		from (select distinct unnest($1::text[]) as node_id) pointed
		join artifacts a on a.ref_key = split_part(pointed.node_id, '#', 1)
		left join document_blocks d on d.node_id = pointed.node_id`
	statement, args := ordinaryTargets, []any{elsewhere}
	switch {
	case len(qualified) > 0 && actor.Credential == nil:
		statement, args = ordinaryTargets+` where not (pointed.node_id = any($2))`, []any{elsewhere, qualified}
	case len(qualified) > 0:
		viewer, err := access.Resolve(ctx, q, actor)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		statement = `
			with targets as materialized (
				select pointed.node_id, coalesce(d.type, '') as type, a.ref_key, a.issue_key, i.parent_key
				from (select distinct unnest($1::text[]) as node_id) pointed
				join artifacts a on a.ref_key = split_part(pointed.node_id, '#', 1)
				left join issues i on i.key = a.issue_key
				left join document_blocks d on d.node_id = pointed.node_id
					and (not (pointed.node_id = any($2)) and ` + access.EveryRowSeen("$3") + ` or ` + VisibleKind("block", "d.node_id", "$4") + `)
				where not (pointed.node_id = any($2)) and ` + access.EveryRowSeen("$3") + ` or (` +
			targetDocumentReadable("$3", "$4") + ` and (not (pointed.node_id = any($2)) or
					not exists (select from artifact_deletions where artifact_id = a.id and deleted_at is not null)
					and not ` + DocumentRetired("a.id") + `))
			), membership as materialized (
				select k.issue_key, k.issue_key = any($5) or ` + IssueAncestorsTerm("k.parent_key") + ` && $5::text[] as in_tree
				from (select distinct issue_key, parent_key from targets
				      where node_id = any($2) and issue_key is not null) k
			)
			select t.node_id, t.type, t.ref_key, coalesce(t.issue_key, ''), coalesce(m.in_tree, false)
			from targets t left join membership m on m.issue_key = t.issue_key and t.node_id = any($2)`
		args = []any{elsewhere, qualified, access.VisibilityArgument(viewer), VisibilityArg(actor), slices.Concat([]string{writing.Issue}, writing.Ancestors)}
	case actor.Credential != nil:
		credential, err := access.CredentialArgument(actor)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		const viewer = `(select arg from writer_visibility)`
		statement = `with writer_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)` +
			ordinaryTargets + ` and (` + access.EveryRowSeen(viewer) + ` or ` + VisibleKind("block", "d.node_id", "$3") + `)
		where ` + access.EveryRowSeen(viewer) + ` or (` + targetDocumentReadable(viewer, "$3") + `)`
		args = []any{elsewhere, credential, VisibilityArg(actor)}
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return pmdoc.BlockWriting{}, nil, fmt.Errorf("read the blocks %s points at: %w", artifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID, typ, document, issue string
		var sharesTree bool
		if err := rows.Scan(&nodeID, &typ, &document, &issue, &sharesTree); err != nil {
			return pmdoc.BlockWriting{}, nil, fmt.Errorf("scan a block %s points at: %w", artifactID, err)
		}
		target := found[nodeID]
		if typ != "" {
			target.Types = append(target.Types, typ)
		}
		target.Document, target.Issue = document, issue
		target.InIssueTree = sharesTree
		found[nodeID] = target
	}
	if err := rows.Err(); err != nil {
		return pmdoc.BlockWriting{}, nil, err
	}
	return writing, found, nil
}

func targetDocumentReadable(viewer, credential string) string {
	return access.DocumentClause("a", viewer) + ` and ` +
		VisibleKind("issue", "a.issue_key", credential) + ` and ` + VisibleKind("artifact", "a.ref_key", credential)
}

func issueNeedTargets(ctx context.Context, q store.Queryer, actor model.Actor, issues []string, found map[string]pmdoc.BlockTarget) error {
	readable, err := ReadableIssues(ctx, q, actor, issues)
	if err != nil {
		return err
	}
	for _, issue := range readable {
		found[issue] = pmdoc.BlockTarget{Issue: issue}
	}
	return nil
}

// ReadableIssues is which of issues actor may read, in no order: none for an actor with no
// credential, which reads as nobody.
func ReadableIssues(ctx context.Context, q store.Queryer, actor model.Actor, issues []string) ([]string, error) {
	if len(issues) == 0 || actor.Credential == nil {
		return nil, nil
	}
	defer access.Span(ctx)()
	viewer, err := access.Resolve(ctx, q, actor)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `select i.key from issues i where i.key = any($1) and `+
		access.ProjectClause("i.project_key", "$2")+` and `+VisibleKind("issue", "i.key", "$3"),
		issues, access.VisibilityArgument(viewer), VisibilityArg(actor))
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues the caller may read: %w", len(issues), err)
	}
	readable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues the caller may read: %w", len(issues), err)
	}
	return readable, nil
}

// blockFirstVersion is a left join lateral, aliased alias, over the first version that held block
// block of document artifact (SQL expressions of the outer row): F, the lowest version
// document_block_history records a text of the block in, as alias.version, and F's authors and
// time as alias.authors and alias.created_at. alias.known is whether Dispatch knows the block was
// made in F (madeThereSQL). A block first seen when its document was first indexed, or after a
// version no block-aware build indexed, may be older than F. A block with no recorded text leaves
// every column null.
func blockFirstVersion(alias, artifact, block string) string {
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
// version of a block that blockFirstVersion records and of a block the owed version of a document
// whose block index is owed first holds (OwedBlockNode).
func madeThereSQL(artifact, version string) string {
	return `(` + version + ` = 1 or exists (
		select 1 from document_indexed_versions i where i.artifact_id = ` + artifact + ` and i.version = ` + version + ` - 1
	))`
}

// blockFirstColumns selects blockFirstVersion's columns, aliased alias, in blockFirst.targets'
// order.
func blockFirstColumns(alias string) string {
	return alias + `.version, ` + alias + `.known, ` + alias + `.authors, ` + alias + `.created_at`
}

// blockFirst is the first version that held a block, as blockFirstColumns selects it.
type blockFirst struct {
	version   *int
	known     *bool
	authors   []byte
	createdAt *time.Time
}

func (f *blockFirst) targets() []any {
	return []any{&f.version, &f.known, &f.authors, &f.createdAt}
}

// maker is who made the block and when: the authors and time of the version that first held it
// when Dispatch knows the block was made there, else nobody recorded at no time. Authors that do
// not decode (storedActors) fail.
func (f blockFirst) maker() ([]model.Actor, *time.Time, error) {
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
// (blockFirstVersion), last changed by that deletion, with its version's authors and time, part of
// the document at the latest version a block-aware build indexed below removedVersion, the last
// one known to hold it (null when none is), and at the state and visibility the store holds for
// it (storedNode), which the index pass that deleted it stated gone. The caller adds its pin.
// Authors that do not decode (storedActors) fail the read.
func RemovedBlockNode(ctx context.Context, q store.Queryer, document model.GraphNode, nodeID, blockID string, removedVersion int) (model.GraphNode, error) {
	var first blockFirst
	var removedBy []byte
	var removedAt *time.Time
	var held *int
	var stored StoredNode
	documentID := document.ID
	storedJoin, storedColumns := storedNode(BlockNodeKind, "$4")
	if err := q.QueryRow(ctx, `
		select `+blockFirstColumns("first")+`, removed.authors, removed.created_at,
		       `+indexedBelowSQL("b.artifact_id", "$3")+`,
		       `+storedColumns+`
		from (select $1::uuid as artifact_id, $2::text as block_id) b
		`+blockFirstVersion("first", "b.artifact_id", "b.block_id")+`
		left join artifact_versions removed on removed.artifact_id = b.artifact_id and removed.number = $3
		`+storedJoin+`
	`, documentID, blockID, removedVersion, nodeID).Scan(append(first.targets(), &removedBy, &removedAt, &held, &stored.State, &stored.Visibility)...); err != nil {
		return model.GraphNode{}, fmt.Errorf("read the facts of removed block %q of %s: %w", blockID, documentID, err)
	}
	madeBy, madeAt, err := first.maker()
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
