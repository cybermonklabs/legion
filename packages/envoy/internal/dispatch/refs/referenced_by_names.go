package refs

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const placedParentTag = "placed parent"

func withholdUnreadNames(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, page *ReferencedByPage) error {
	type name struct {
		kind, id string
	}
	nodes := []*model.GraphNode{&page.Node}
	for index := range page.Edges {
		nodes = append(nodes, &page.Edges[index].Node)
	}
	parentOf := func(node *model.GraphNode) name {
		return name{standingAddressKind(node.Parent.Kind, node.Parent.ID), node.Parent.ID}
	}
	placedOnABlock := func(node *model.GraphNode) bool {
		return node.Parent != nil && node.Parent.Kind == BlockNodeKind && slices.Contains(placedReasoningKinds, node.Kind)
	}
	held := map[name]bool{}
	var kinds, ids, placed []string
	named := func(n name) {
		if n.kind != BlockNodeKind && !held[n] {
			held[n] = true
			kinds, ids = append(kinds, n.kind), append(ids, n.id)
		}
	}
	for _, node := range nodes {
		if node.Parent != nil {
			named(parentOf(node))
		}
		if placedOnABlock(node) && !slices.Contains(placed, node.Parent.ID) {
			placed = append(placed, node.Parent.ID)
		}
		if node.IssueKey != nil {
			named(name{kind: graphstore.KindIssue, id: *node.IssueKey})
		}
	}
	if len(ids) == 0 && len(placed) == 0 {
		return nil
	}
	args := []any{kinds, ids, VisibilityArg(who), placed}
	reader := readerArgument(binder(&args), viewer)
	readable := nodeReadable("n.kind", "n.id", "$3", reader)
	placedReadable := `(case when ` + documentBlockAddress(`'`+BlockNodeKind+`'`, `p.id`) + ` then ` +
		unhiddenKind(BlockNodeKind, `p.id`, `$3`) + ` and ` + placedBlockReadable(`p.id`, `$3`, reader) + `
		else true end)`
	rows, err := q.Query(ctx, `select n.kind, n.id from unnest($1::text[], $2::text[]) as n (kind, id)
		where not coalesce(`+readable+`, false)
		union all
		select '`+placedParentTag+`', p.id from unnest($4::text[]) as p (id)
		where not coalesce(`+placedReadable+`, false)`, args...)
	if err != nil {
		return fmt.Errorf("read which nodes a page of %s names %s may not read: %w", page.Node.ID, who.ID, err)
	}
	unread, unreadPlaced := map[name]bool{}, map[string]bool{}
	var unreadName name
	if _, err := pgx.ForEachRow(rows, []any{&unreadName.kind, &unreadName.id}, func() error {
		if unreadName.kind == placedParentTag {
			unreadPlaced[unreadName.id] = true
		} else {
			unread[unreadName] = true
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read which nodes a page of %s names %s may not read: %w", page.Node.ID, who.ID, err)
	}
	for _, node := range nodes {
		if node.Parent != nil && (unread[parentOf(node)] || placedOnABlock(node) && unreadPlaced[node.Parent.ID]) {
			node.Parent, node.ParentVersion = nil, nil
		}
		if node.IssueKey != nil && unread[name{kind: graphstore.KindIssue, id: *node.IssueKey}] {
			node.IssueKey = nil
		}
	}
	return nil
}
