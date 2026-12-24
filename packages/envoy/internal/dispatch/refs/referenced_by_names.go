package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
	held := map[name]bool{}
	var kinds, ids []string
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
		if node.IssueKey != nil {
			named(name{kind: graphstore.KindIssue, id: *node.IssueKey})
		}
	}
	if len(ids) == 0 {
		return nil
	}
	args := []any{kinds, ids, VisibilityArg(who)}
	reader := readerArgument(binder(&args), viewer)
	readable := sourceReadable("n.kind", "n.id", "$3", reader) + ` and ` + VisibleEnd(AnyKind, "n.kind", "n.id", false, "$3")
	rows, err := q.Query(ctx, `select n.kind, n.id from unnest($1::text[], $2::text[]) as n (kind, id)
		where not coalesce(`+readable+`, false)`, args...)
	if err != nil {
		return fmt.Errorf("read which nodes a page of %s names %s may not read: %w", page.Node.ID, who.ID, err)
	}
	unread := map[name]bool{}
	var unreadName name
	if _, err := pgx.ForEachRow(rows, []any{&unreadName.kind, &unreadName.id}, func() error {
		unread[unreadName] = true
		return nil
	}); err != nil {
		return fmt.Errorf("read which nodes a page of %s names %s may not read: %w", page.Node.ID, who.ID, err)
	}
	for _, node := range nodes {
		if node.Parent != nil && unread[parentOf(node)] {
			node.Parent, node.ParentVersion = nil, nil
		}
		if node.IssueKey != nil && unread[name{kind: graphstore.KindIssue, id: *node.IssueKey}] {
			node.IssueKey = nil
		}
	}
	return nil
}
