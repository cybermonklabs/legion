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

func mainC38ec898Closure(t testing.TB, ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins) (References, error) {
	t.Helper()
	return frozenClosure(ctx, q, who, issueKey, origins, refstest.MainC38ec898Closure(t))
}

func frozenClosure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins, frozen refstest.MainC38ec898ClosureStatements) (References, error) {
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
	nodes, err := resolveNodesWith(ctx, tagged, who, true, allScopes, lookups, mainC38ec898Registry(frozen))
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

func mainC38ec898Registry(frozen refstest.MainC38ec898ClosureStatements) map[string]nodeKind {
	registry := maps.Clone(nodeRegistry)
	replace := func(kind string, load nodeLoader) {
		entry := registry[kind]
		entry.load = load
		registry[kind] = entry
	}
	issues := func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, keys []string, nodes map[[2]string]resolvedNode) error {
		return mainC38ec898Issues(ctx, q, frozen.Issue, who, keys, nodes)
	}
	replace("issue", issues)
	replace("artifact", func(ctx context.Context, q store.Queryer, who model.Actor, _ string, byRefKey bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
		return mainC38ec898Artifacts(ctx, q, frozen, who, byRefKey, ids, nodes)
	})
	replace("comment", func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
		return mainC38ec898Comments(ctx, q, frozen.Comment, who, ids, nodes)
	})
	replace("message", func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
		return mainC38ec898Messages(ctx, q, frozen.Message, who, ids, nodes)
	})
	replace("ask", func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
		return mainC38ec898Asks(ctx, q, frozen.Ask, who, ids, nodes)
	})
	replace(BlockNodeKind, func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
		return mainC38ec898Blocks(ctx, q, frozen, who, ids, nodes)
	})
	return registry
}

func mainC38ec898Issues(ctx context.Context, q store.Queryer, statement string, who model.Actor, keys []string, nodes map[[2]string]resolvedNode) error {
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

func mainC38ec898Artifacts(ctx context.Context, q store.Queryer, frozen refstest.MainC38ec898ClosureStatements, who model.Actor, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error {
	if !byRefKey {
		return fmt.Errorf("main c38ec898's frozen artifact loader reads by ref_key alone")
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
		node := model.GraphNode{Kind: "artifact", ID: id, IssueKey: issueKey, Project: project, Ref: ArtifactRef(issueKey, project, session, slug, kind, primary),
			NamedDocument: documentParentNamed(id)}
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
			node.Parent = &model.NodeParent{Kind: "session", ID: *session, NamedDocument: noParentDocument()}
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
	if err := mainC38ec898Issues(ctx, q, frozen.Issue, who, keys, issues); err != nil {
		return err
	}
	for lookup, key := range retiredIssues {
		if issue, found := issues[[2]string{"issue", key}]; found {
			nodes[[2]string{"artifact", lookup}] = issue
		}
	}
	return nil
}

func mainC38ec898Asks(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load ask nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, slug, name, question string
		var issueKey, scope *string
		var author, editedBy []byte
		var createdAt time.Time
		var editedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &question, &author, &createdAt, &editedAt, &editedBy}, document.targets()...)
		if err := rows.Scan(append(targets, &version, &scope, &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan ask node: %w", err)
		}
		node := model.GraphNode{Kind: "ask", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("ask", issueKey, project, slug, id)}
		if err := setMadeAndChanged(&node, author, createdAt, editedBy, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		node.NamedDocument = allScopes.named(scope)
		node.Parent = issueParent(issueKey)
		if parent := document.parent(); parent != nil {
			node.Parent, node.ParentVersion = parent, version
		}
		nodes[[2]string{"ask", id}] = resolvedNode{GraphNode: node, text: question, documentName: projectDocumentName(issueKey, project, slug, name)}
	}
	return rows.Err()
}

func mainC38ec898Comments(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load comment nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, slug, name, body string
		var issueKey, replyTo, replyBlock, askID, scope, parentScope *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &replyTo, &replyBlock, &askID}, document.targets()...)
		if err := rows.Scan(append(targets, &version, &scope, &parentScope, &stored.State, &stored.Visibility)...); err != nil {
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
		node.NamedDocument = allScopes.named(scope)
		parentNamed := allScopes.named(parentScope)
		switch parent := document.parent(); {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, slug, *replyBlock, parentNamed)
		case replyTo != nil:
			node.Parent = itemParentNamed("comment", issueKey, project, slug, *replyTo, parentNamed)
		case askID != nil:
			node.Parent = itemParentNamed("ask", issueKey, project, slug, *askID, parentNamed)
		case parent != nil:
			node.Parent, node.ParentVersion = parent, version
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"comment", id}] = resolvedNode{GraphNode: node, text: body, documentName: projectDocumentName(issueKey, project, slug, name)}
	}
	return rows.Err()
}

func mainC38ec898Messages(ctx context.Context, q store.Queryer, statement string, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, statement, ids, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load message nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, body string
		var issueKey, inReplyTo, replyBlock, scope, parentScope *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &issueKey, &project, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &inReplyTo, &replyBlock,
			&scope, &parentScope, &stored.State, &stored.Visibility); err != nil {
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
		node.NamedDocument = allScopes.named(scope)
		parentNamed := allScopes.named(parentScope)
		switch {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, "", *replyBlock, parentNamed)
		case inReplyTo != nil:
			node.Parent = itemParentNamed("message", issueKey, project, "", *inReplyTo, parentNamed)
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"message", id}] = resolvedNode{GraphNode: node, text: body}
	}
	return rows.Err()
}

func mainC38ec898BlockStatement(frozen refstest.MainC38ec898ClosureStatements, who model.Actor, ids []string) (string, []any) {
	switch {
	case len(ids) == 1:
		return frozen.BlockOne, []any{ids[0], VisibilityArg(who)}
	case len(ids) <= blockNodesKeptPlan:
		return frozen.BlockKept, []any{ids, VisibilityArg(who), blockDocuments(ids)}
	}
	return frozen.BlockDescribed, []any{pgx.QueryExecModeDescribeExec, ids, VisibilityArg(who), blockDocuments(ids)}
}

func mainC38ec898Blocks(ctx context.Context, q store.Queryer, frozen refstest.MainC38ec898ClosureStatements, who model.Actor, ids []string, nodes map[[2]string]resolvedNode) error {
	statement, args := mainC38ec898BlockStatement(frozen, who, ids)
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
