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

func withholdUnreadNames(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, page *ReferencedByPage) error {
	type name struct {
		kind, id string
		pinned   bool
	}
	nodes := []*model.GraphNode{&page.Node}
	for index := range page.Edges {
		nodes = append(nodes, &page.Edges[index].Node)
	}
	parentOf := func(node *model.GraphNode) name {
		kind := standingAddressKind(node.Parent.Kind, node.Parent.ID)
		return name{kind, node.Parent.ID, kind == BlockNodeKind && node.ParentVersion != nil}
	}
	held := map[name]bool{}
	var kinds, ids []string
	var pinned []bool
	named := func(n name) {
		if !held[n] {
			held[n] = true
			kinds, ids, pinned = append(kinds, n.kind), append(ids, n.id), append(pinned, n.pinned)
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
	args := []any{kinds, ids, VisibilityArg(who), pinned}
	reader := readerArgument(binder(&args), viewer)
	readable := `case when n.pinned then ` + pinnedBlockReadable("n.id", "$3", reader) + ` else ` + sourceReadable("n.kind", "n.id", "$3", reader) + `
		and (n.kind = '` + BlockNodeKind + `' or ` + VisibleEnd(AnyKind, "n.kind", "n.id", false, "$3") + `) end`
	rows, err := q.Query(ctx, `select n.kind, n.id, n.pinned from unnest($1::text[], $2::text[], $4::boolean[]) as n (kind, id, pinned)
		where not coalesce(`+readable+`, false)`, args...)
	if err != nil {
		return fmt.Errorf("read which nodes a page of %s names %s may not read: %w", page.Node.ID, who.ID, err)
	}
	unread := map[name]bool{}
	var unreadName name
	if _, err := pgx.ForEachRow(rows, []any{&unreadName.kind, &unreadName.id, &unreadName.pinned}, func() error {
		unread[unreadName] = true
		return nil
	}); err != nil {
		return fmt.Errorf("read which nodes a page of %s names %s may not read: %w", page.Node.ID, who.ID, err)
	}
	for _, node := range nodes {
		if node.Parent != nil && unread[parentOf(node)] {
			node.Parent, node.ParentVersion = nil, nil
			if slices.Contains(placedReasoningKinds, node.Kind) {
				node.IssueKey = nil
			}
		}
		if node.IssueKey != nil && unread[name{kind: graphstore.KindIssue, id: *node.IssueKey}] {
			node.IssueKey = nil
		}
	}
	return nil
}
