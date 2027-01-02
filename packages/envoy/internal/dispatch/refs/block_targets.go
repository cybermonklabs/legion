package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"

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

const pointedBlocks = `(select distinct named.node_id, split_part(named.node_id, '#', 1) as ref_key from unnest($1::text[]) named(node_id))`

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
	var elsewhere, issues []string
	qualified := []string{}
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

	statement, args := `
		select pointed.node_id, coalesce(d.type, ''), a.ref_key, coalesce(a.issue_key, ''), false
		from `+pointedBlocks+` pointed
		join artifacts a on a.ref_key = pointed.ref_key
		left join document_blocks d on d.node_id = pointed.node_id
		where not (pointed.node_id = any($2))`, []any{elsewhere, qualified}
	if actor.Credential != nil {
		credential, err := access.CredentialArgument(actor)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		const viewer = `(select arg from writer_visibility)`
		statement = `
			with writer_visibility as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg),
			targets as materialized (
				select pointed.node_id, coalesce(d.type, '') as type, a.ref_key, a.issue_key, i.parent_key
				from ` + pointedBlocks + ` pointed
				join artifacts a on a.ref_key = pointed.ref_key
				left join issues i on i.key = a.issue_key
				left join document_blocks d on d.node_id = pointed.node_id
					and (not (pointed.node_id = any($2)) and ` + access.EveryRowSeen(viewer) + ` or ` + VisibleKind("block", "d.node_id", "$4") + `)
				where not (pointed.node_id = any($2)) and ` + access.EveryRowSeen(viewer) + ` or (` +
			targetDocumentReadable(viewer, "$4") + ` and (not (pointed.node_id = any($2)) or
					not exists (select from artifact_deletions where artifact_id = a.id and deleted_at is not null)
					and not ` + DocumentRetired("a.id") + `))
			), membership as materialized (
				select k.issue_key, k.issue_key = any($5) or ` + IssueAncestorsTerm("k.parent_key") + ` && $5::text[] as in_tree
				from (select distinct issue_key, parent_key from targets
				      where node_id = any($2) and issue_key is not null) k
			)
			select t.node_id, t.type, t.ref_key, coalesce(t.issue_key, ''), coalesce(m.in_tree, false)
			from targets t left join membership m on m.issue_key = t.issue_key and t.node_id = any($2)`
		args = append(args, credential, VisibilityArg(actor), slices.Concat([]string{writing.Issue}, writing.Ancestors))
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
