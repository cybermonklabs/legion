package conversationnodes

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// AfterNode is the node a write's after names in issue's conversation tree, other than the
// parent the write names: a requirement, a check, a constraint, or an ask, a comment or a message
// of issue, deleted or not, that every reader of the issue sees (its graph row is of the project's
// visibility, with no parties). ok is false for any other address. Whether the node stands right
// under the parent is graphstore.PlaceRank's to answer.
func AfterNode(ctx context.Context, q store.Queryer, issue, after string) (kind, id string, ok bool, err error) {
	named, ok := treeNodeOf(issue, after)
	if !ok {
		return "", "", false, nil
	}
	if ok, err = seenByEveryReader(ctx, q, named); err != nil || !ok {
		return "", "", false, err
	}
	return named.kind, named.id, true, nil
}

func seenByEveryReader(ctx context.Context, q store.Queryer, node nodeKey) (bool, error) {
	var shown bool
	if err := q.QueryRow(ctx, `
		select exists (select from graph_nodes n
			where n.kind = $1 and n.id = $2 and n.visibility = $3 and coalesce(cardinality(n.parties), 0) = 0)
	`, node.kind, node.id, graphstore.VisibilityProject).Scan(&shown); err != nil {
		return false, fmt.Errorf("read who sees the %s %s: %w", node.kind, node.id, err)
	}
	return shown, nil
}

func (b *batch) treePlace(ctx context.Context, key, parent nodeKey, under, after string) (graphstore.TreePlace, error) {
	place := graphstore.TreePlace{ParentKind: parent.kind, ParentID: parent.id}
	if after != "" {
		if named, ok := b.treeNode(after); ok && named == parent || parent.kind == graphstore.KindIssue && after == under {
			place.AfterKind, place.AfterID = parent.kind, parent.id
		} else {
			kind, id, ok, err := AfterNode(ctx, b.tx, b.issue, after)
			if err != nil {
				return graphstore.TreePlace{}, err
			}
			if !ok {
				return graphstore.TreePlace{}, afterRefused(key, under, after)
			}
			place.AfterKind, place.AfterID = kind, id
		}
	}
	return place, nil
}

// standsThere reports whether key, which stands under parent, already stands where a move with after
// puts it. An empty after leaves it where it stands.
func (b *batch) standsThere(ctx context.Context, key, parent nodeKey, under, after string) (bool, error) {
	if after == "" {
		return true, nil
	}
	place, err := b.treePlace(ctx, key, parent, under, after)
	if err != nil {
		return false, err
	}
	return graphstore.StandsAt(ctx, b.tx, place, key.kind, key.id)
}

func (b *batch) place(ctx context.Context, key, parent nodeKey, under, after string) (string, error) {
	place, err := b.treePlace(ctx, key, parent, under, after)
	if err != nil {
		return "", err
	}
	position, found, err := graphstore.PlaceRank(ctx, b.tx, place, key.kind, key.id, b.at)
	if err != nil {
		return "", err
	}
	if !found {
		return "", afterRefused(key, under, after)
	}
	return position, nil
}

func afterRefused(key nodeKey, under, after string) error {
	return refuse(apicode.UnderInput, "%s", AfterRefused(article(key.kind), under, after))
}

// AfterRefused is the refusal of an after that names no node standing right under the node under
// names, for a write of what ("an ask", "a requirement"). A malformed address, a missing node, a
// node of another issue or under another node, the node itself and a node the writer cannot read
// get the same words, so the refusal cannot show which.
func AfterRefused(what, under, after string) string {
	return fmt.Sprintf("after %s names no node that stands right under %s and that you can read: name %s itself, "+
		"which writes %s first under it, or by its dispatch:// address a node that stands right under it, "+
		"which writes %s right after that node", after, under, under, what, what)
}
