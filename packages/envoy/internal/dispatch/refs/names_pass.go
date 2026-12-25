package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const namesTag = "/* refs.withholdNames */\n"

type nodeName struct{ kind, id string }

func parentName(parent *model.NodeParent) nodeName {
	return nodeName{standingAddressKind(parent.Kind, parent.ID), parent.ID}
}

func withholdNames(ctx context.Context, q store.Queryer, who model.Actor, argument []byte, nodes map[[2]string]resolvedNode) error {
	parents, ties, keys := map[nodeName]bool{}, map[nodeName]bool{}, map[string]bool{}
	for _, node := range nodes {
		for _, parent := range [...]*model.NodeParent{node.Parent, node.fallbackParent} {
			if parent != nil {
				parents[parentName(parent)] = false
			}
		}
		if key := node.IssueKey; key != nil && (node.Kind != graphstore.KindIssue || node.ID != *key) {
			keys[*key] = false
			for _, tie := range node.keyTies {
				ties[tie] = false
			}
		}
	}
	if len(parents) == 0 && len(ties) == 0 && len(keys) == 0 {
		return nil
	}
	args := []any{VisibilityArg(who)}
	bind := binder(&args)
	var viewer func() string
	if argument != nil {
		viewer = boundOnce(bind, argument)
	}
	var arms []string
	for _, group := range [...]struct {
		tag      string
		names    map[nodeName]bool
		byRefKey bool
	}{{"parent", parents, false}, {"tie", ties, true}} {
		if len(group.names) == 0 {
			continue
		}
		kinds, ids := make([]string, 0, len(group.names)), make([]string, 0, len(group.names))
		for name := range group.names {
			kinds, ids = append(kinds, name.kind), append(ids, name.id)
		}
		named := slices.Compact(slices.Sorted(slices.Values(kinds)))
		arms = append(arms, `select '`+group.tag+`', n.kind, n.id from unnest(`+bind(kinds)+`::text[], `+bind(ids)+`::text[]) n (kind, id)
		where not coalesce(`+nameReadable(named, `n.kind`, `n.id`, `$1`, group.byRefKey, viewer)+`, false)`)
	}
	if len(keys) > 0 {
		readable := unhiddenKind(graphstore.KindIssue, `k.key`, `$1`)
		if viewer != nil {
			readable += ` and not ` + access.IssueKeyHiddenClause(`k.key`, viewer())
		}
		arms = append(arms, `select 'key', '`+graphstore.KindIssue+`', k.key from unnest(`+bind(slices.Collect(maps.Keys(keys)))+`::text[]) k (key)
		where not coalesce(`+readable+`, false)`)
	}
	rows, err := q.Query(ctx, namesTag+strings.Join(arms, `
		union all
		`), args...)
	if err != nil {
		return fmt.Errorf("read which names of the nodes it resolves %s may not read: %w", who.ID, err)
	}
	var group string
	var name nodeName
	if _, err := pgx.ForEachRow(rows, []any{&group, &name.kind, &name.id}, func() error {
		switch group {
		case "parent":
			parents[name] = true
		case "tie":
			ties[name] = true
		default:
			keys[name.id] = true
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read which names of the nodes it resolves %s may not read: %w", who.ID, err)
	}
	for at, node := range nodes {
		if node.Parent != nil && parents[parentName(node.Parent)] {
			node.Parent, node.ParentVersion = nil, nil
			if fallback := node.fallbackParent; fallback != nil && !parents[parentName(fallback)] {
				node.Parent = fallback
			}
		}
		if key := node.IssueKey; key != nil && (keys[*key] || slices.ContainsFunc(node.keyTies, func(tie nodeName) bool { return ties[tie] })) {
			node.IssueKey = nil
		}
		nodes[at] = node
	}
	return nil
}

func nameReadable(kinds []string, kindExpr, idExpr, seen string, byRefKey bool, viewer func() string) string {
	var arms strings.Builder
	for _, kind := range kinds {
		entry := nodeRegistry[kind]
		if entry.load == nil {
			continue
		}
		address := idExpr
		if kind == graphstore.KindArtifact && !byRefKey {
			address = artifactStoreAddress(idExpr)
		}
		rule := unhiddenKind(kind, address, seen)
		if at := slices.IndexFunc(itemKinds, func(item ItemKind) bool { return item.BlockKind() == kind }); at >= 0 {
			rule = itemBlockVisibleByID(itemKinds[at], idExpr, seen)
		}
		switch {
		case kind == BlockNodeKind:
			rule += ` and ` + blockSourceReadable(idExpr, seen, byRefKey, viewer)
		case viewer != nil:
			if readable := entry.access(idExpr, seen, byRefKey, viewer); readable != everyRowTrue {
				rule += ` and ` + readable
			}
		}
		arms.WriteString(`
			when '` + kind + `' then ` + rule)
	}
	if arms.Len() == 0 {
		return `false`
	}
	return `(case ` + kindExpr + arms.String() + `
			else false end)`
}
