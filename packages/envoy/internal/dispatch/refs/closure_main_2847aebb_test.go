package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// main2847aebbClosure is the references read as main 2847aebb64af built it, the oracle the read's
// answer is held to: Closure's assembly at that commit, copied here, sending that build's frozen
// out and in statements (refstest.Main2847aebbClosure) and naming the nodes through
// main2847aebbRegistry, the registry with that build's loaders of the six kinds whose statements
// the repair after it changed. A kind whose loader that repair did not change resolves through
// this build's own entry, which is that commit's. Every statement it sends starts with
// ClosureTag, as Closure's do.
func main2847aebbClosure(t testing.TB, ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins) (References, error) {
	t.Helper()
	return frozenClosure(ctx, q, who, issueKey, origins, refstest.Main2847aebbClosure(t))
}

// frozenClosure is main2847aebbClosure sending frozen's statements, which a control changes.
func frozenClosure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins, frozen refstest.Main2847aebbClosureStatements) (References, error) {
	tagged := taggedQueryer{q}
	args := closureArgs(issueKey, who)
	out, err := readLinkRows(ctx, tagged, frozen.Out, args)
	if err != nil {
		return References{}, fmt.Errorf("read the links out of %s's own content: %w", issueKey, err)
	}
	in, err := readLinkRows(ctx, tagged, frozen.In, args)
	if err != nil {
		return References{}, fmt.Errorf("read the links into %s and its own content: %w", issueKey, err)
	}
	lookups := make([]edgeRow, 0, len(out)+len(in))
	for _, rows := range [...][]linkRow{out, in} {
		for _, row := range rows {
			lookups = append(lookups, edgeRow{otherKind: row.kind, otherID: row.id})
			if row.movedTo != nil {
				lookups = append(lookups, edgeRow{otherKind: graphstore.KindLens, otherID: *row.movedTo})
			}
		}
	}
	nodes, err := resolveNodesWith(ctx, tagged, who, true, lookups, main2847aebbRegistry(frozen))
	if err != nil {
		return References{}, err
	}
	members := []Member{}
	for _, row := range out {
		node, found := nodes[[2]string{row.kind, row.id}]
		if !found {
			continue
		}
		if row.movedTo != nil {
			if lens, seen := nodes[[2]string{graphstore.KindLens, *row.movedTo}]; seen {
				members = append(members, Member{Kind: graphstore.KindLens, Address: lens.Ref, RefKey: row.id, Depth: 1, Via: row.via})
				continue
			}
		}
		if node.Kind == graphstore.KindArtifact {
			members = append(members, Member{Kind: graphstore.KindArtifact, Address: node.Ref, RefKey: node.refKey, Depth: 1, Via: row.via})
		}
	}
	slices.SortFunc(members, func(left, right Member) int { return strings.Compare(left.RefKey, right.RefKey) })
	return References{
		Members:    members,
		Links:      related(out, nodes, origins),
		LinkedFrom: related(in, nodes, origins),
	}, nil
}

// main2847aebbRegistry is nodeRegistry with the artifact, issue, comment, message, ask and block
// loaders main 2847aebb64af ran, each sending its frozen statement with the arguments that build
// bound and scanning its rows as that build did.
func main2847aebbRegistry(frozen refstest.Main2847aebbClosureStatements) map[string]nodeKind {
	registry := maps.Clone(nodeRegistry)
	replace := func(kind string, load nodeLoader) {
		entry := registry[kind]
		entry.load = load
		registry[kind] = entry
	}
	issues := func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, keys []string, nodes map[[2]string]resolvedNode) error {
		return main2847aebbIssues(ctx, q, frozen.Issue, who, keys, nodes)
	}
	replace("issue", issues)
	replace("artifact", func(ctx context.Context, q store.Queryer, who model.Actor, _ string, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error {
		return main2847aebbArtifacts(ctx, q, frozen, who, byRefKey, ids, nodes)
	})
	replace("comment", func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
		return main2847aebbComments(ctx, q, frozen.Comment, who, ids, nodes)
	})
	replace("message", func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
		return main2847aebbMessages(ctx, q, frozen.Message, who, ids, nodes)
	})
	replace("ask", func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
		return main2847aebbAsks(ctx, q, frozen.Ask, who, ids, nodes)
	})
	replace(BlockNodeKind, func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
		return main2847aebbBlocks(ctx, q, frozen, who, ids, nodes)
	})
	return registry
}

// main2847aebbIssues is loadIssueNodes at main 2847aebb64af.
func main2847aebbIssues(ctx context.Context, q store.Queryer, statement string, who model.Actor, keys []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, keys, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load issue nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, project, title, status string
		var createdBy, changedBy []byte
		var createdAt time.Time
		var changedAt *time.Time
		var parentKey *string
		var stored StoredNode
		if err := rows.Scan(&key, &project, &title, &status, &createdBy, &createdAt, &parentKey, &changedBy, &changedAt, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan issue node: %w", err)
		}
		node := model.GraphNode{Kind: "issue", ID: key, IssueKey: new(key), Project: project, Ref: "dispatch://" + key, Parent: issueParent(parentKey)}
		if err := setMadeAndChanged(&node, createdBy, createdAt, changedBy, changedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		nodes[[2]string{"issue", key}] = resolvedNode{GraphNode: node, text: title, status: status}
	}
	return rows.Err()
}

// main2847aebbArtifacts is loadArtifactNodes at main 2847aebb64af, for the read by ref_key the
// references read makes; a read by uuid is no shape it froze.
func main2847aebbArtifacts(ctx context.Context, q store.Queryer, frozen refstest.Main2847aebbClosureStatements, who model.Actor, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error {
	if !byRefKey {
		return fmt.Errorf("main 2847aebb's frozen artifact loader reads by ref_key alone")
	}
	statement, addressed := frozen.ArtifactMany, any(ids)
	if len(ids) == 1 {
		statement, addressed = frozen.ArtifactOne, ids[0]
	}
	rows, err := q.Query(ctx, statement, addressed, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load artifact nodes: %w", err)
	}
	defer rows.Close()
	var retiredIssues map[string]string
	for rows.Next() {
		var id, refKey, project, slug, name, kind string
		var issueKey, session *string
		var primary, retired bool
		var createdBy, authors, deletedBy []byte
		var createdAt time.Time
		var versionAt, deletedAt *time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &refKey, &issueKey, &project, &session, &slug, &name, &kind, &primary, &createdBy, &createdAt, &authors, &versionAt, &deletedAt, &deletedBy, &stored.State, &stored.Visibility, &retired); err != nil {
			return fmt.Errorf("scan artifact node: %w", err)
		}
		lookup := refKey
		if retired && deletedAt == nil && issueKey != nil {
			if retiredIssues == nil {
				retiredIssues = make(map[string]string)
			}
			retiredIssues[lookup] = *issueKey
			continue
		}
		node := model.GraphNode{Kind: "artifact", ID: id, IssueKey: issueKey, Project: project, Ref: ArtifactRef(issueKey, project, session, slug, kind, primary)}
		if err := setMadeAndChanged(&node, createdBy, createdAt, authors, versionAt, storedActors); err != nil {
			return err
		}
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("decode the deleted mark of document %s: %w", id, err)
		}
		setStored(&node, stored)
		switch {
		case issueKey != nil:
			node.Parent = issueParent(issueKey)
		case session != nil:
			node.Parent = &model.NodeParent{Kind: "session", ID: *session}
		}
		nodes[[2]string{"artifact", lookup}] = resolvedNode{GraphNode: node, text: name, refKey: refKey}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if len(retiredIssues) == 0 {
		return nil
	}
	keys := make([]string, 0, len(retiredIssues))
	for _, key := range retiredIssues {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	issues := make(map[[2]string]resolvedNode, len(keys))
	if err := main2847aebbIssues(ctx, q, frozen.Issue, who, keys, issues); err != nil {
		return err
	}
	for lookup, key := range retiredIssues {
		if issue, found := issues[[2]string{"issue", key}]; found {
			nodes[[2]string{"artifact", lookup}] = issue
		}
	}
	return nil
}

// main2847aebbAsks is loadAskNodes at main 2847aebb64af.
func main2847aebbAsks(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load ask nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, slug, name, question string
		var issueKey *string
		var author, editedBy []byte
		var createdAt time.Time
		var editedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &question, &author, &createdAt, &editedAt, &editedBy}, document.targets()...)
		if err := rows.Scan(append(targets, &version, &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan ask node: %w", err)
		}
		node := model.GraphNode{Kind: "ask", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("ask", issueKey, project, slug, id)}
		if err := setMadeAndChanged(&node, author, createdAt, editedBy, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		node.Parent = issueParent(issueKey)
		if parent := document.parent(); parent != nil {
			node.Parent, node.ParentVersion = parent, version
		}
		nodes[[2]string{"ask", id}] = resolvedNode{GraphNode: node, text: question, documentName: projectDocumentName(issueKey, project, slug, name)}
	}
	return rows.Err()
}

// main2847aebbComments is loadCommentNodes at main 2847aebb64af.
func main2847aebbComments(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load comment nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, slug, name, body string
		var issueKey, replyTo, replyBlock, askID *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &replyTo, &replyBlock, &askID}, document.targets()...)
		if err := rows.Scan(append(targets, &version, &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan comment node: %w", err)
		}
		node := model.GraphNode{Kind: "comment", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("comment", issueKey, project, slug, id), EditedAt: editedAt}
		if err := setMadeAndChanged(&node, author, createdAt, author, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("comment node %s: %w", id, err)
		}
		switch parent := document.parent(); {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, slug, *replyBlock)
		case replyTo != nil:
			node.Parent = itemParent("comment", issueKey, project, slug, *replyTo)
		case askID != nil:
			node.Parent = itemParent("ask", issueKey, project, slug, *askID)
		case parent != nil:
			node.Parent, node.ParentVersion = parent, version
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"comment", id}] = resolvedNode{GraphNode: node, text: body, documentName: projectDocumentName(issueKey, project, slug, name)}
	}
	return rows.Err()
}

// main2847aebbMessages is loadMessageNodes at main 2847aebb64af.
func main2847aebbMessages(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load message nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, body string
		var issueKey, inReplyTo, replyBlock *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &issueKey, &project, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &inReplyTo, &replyBlock,
			&stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan message node: %w", err)
		}
		node := model.GraphNode{Kind: "message", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("message", issueKey, project, "", id), EditedAt: editedAt}
		if err := setMadeAndChanged(&node, author, createdAt, author, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("message node %s: %w", id, err)
		}
		switch {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, "", *replyBlock)
		case inReplyTo != nil:
			node.Parent = itemParent("message", issueKey, project, "", *inReplyTo)
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"message", id}] = resolvedNode{GraphNode: node, text: body}
	}
	return rows.Err()
}

// main2847aebbLoaderStatement is the statement main 2847aebb64af's loader of kind, a comment's,
// an ask's, a message's or a block's, sent for ids, as frozen holds it, and what that build bound
// for them: the ids and who's credential, except for a block, where its blockNodesAddressed chose
// by the number of blocks - one block by its node id, two to blockNodesKeptPlan with each array
// read once before the read, and more under QueryExecModeDescribeExec, the two array forms holding
// the blocks to the documents their ids name.
func main2847aebbLoaderStatement(frozen refstest.Main2847aebbClosureStatements, kind string, who model.Actor, ids []string) (string, []any) {
	switch kind {
	case "comment":
		return frozen.Comment, []any{ids, VisibilityArg(who)}
	case "ask":
		return frozen.Ask, []any{ids, VisibilityArg(who)}
	case "message":
		return frozen.Message, []any{ids, VisibilityArg(who)}
	case BlockNodeKind:
		switch {
		case len(ids) == 1:
			return frozen.BlockOne, []any{ids[0], VisibilityArg(who)}
		case len(ids) > blockNodesKeptPlan:
			return frozen.BlockDescribed, []any{pgx.QueryExecModeDescribeExec, ids, VisibilityArg(who), blockDocuments(ids)}
		}
		return frozen.BlockKept, []any{ids, VisibilityArg(who), blockDocuments(ids)}
	}
	panic("main 2847aebb64af's frozen statements hold no loader of kind " + kind)
}

// main2847aebbBlocks is loadBlockNodes at main 2847aebb64af: the statement and the arguments that
// build chose (main2847aebbLoaderStatement), and its scan of the rows, which this build's keeps
// letter for letter.
func main2847aebbBlocks(ctx context.Context, q store.Queryer, frozen refstest.Main2847aebbClosureStatements, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	statement, args := main2847aebbLoaderStatement(frozen, BlockNodeKind, who, ids)
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("load block nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID, blockID, excerpt, textSum string
		var changedVersion int
		var changedAt time.Time
		var changedBy []byte
		var document documentParent
		var first blockFirst
		var stored StoredNode
		targets := append([]any{&nodeID, &blockID, &excerpt, &textSum, &changedVersion, &changedAt, &changedBy}, document.targets()...)
		if err := rows.Scan(append(append(targets, first.targets()...), &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan block node: %w", err)
		}
		changers, err := storedActors(changedBy)
		if err != nil {
			return fmt.Errorf("decode the last change of block %s: %w", nodeID, err)
		}
		parent := document.parent()
		node := model.GraphNode{
			Kind:           "block",
			ID:             nodeID,
			BlockID:        blockID,
			IssueKey:       document.issueKey,
			Project:        document.project,
			Ref:            BlockRef(parent.Ref, blockID),
			Document:       parent.Ref,
			ChangedVersion: changedVersion,
			ChangedBy:      changers,
			ChangedAt:      &changedAt,
			Parent:         parent,
			ParentVersion:  &changedVersion,
		}
		if node.MadeBy, node.MadeAt, err = first.maker(); err != nil {
			return fmt.Errorf("decode the maker of block %s: %w", nodeID, err)
		}
		setStored(&node, stored)
		nodes[[2]string{"block", nodeID}] = resolvedNode{GraphNode: node, text: excerpt, textSum: textSum}
	}
	return rows.Err()
}
