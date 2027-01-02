package conversationnodes

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AfterNode is the node a write's after names in issue's conversation tree, other than the
// parent the write names: a requirement, a check, a criterion, a constraint, or an ask or a comment
// of issue, deleted or not, that every reader of the issue sees (graphstore.SeenByEveryReaderSQL).
// ok is false for any other address. Whether the node stands right under the parent, or stands at
// all, is graphstore.PlaceRank's to answer.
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
	if err := q.QueryRow(ctx, `select `+graphstore.SeenByEveryReaderSQL(`$1::text`, `$2::text`, `''`), node.kind, node.id).Scan(&shown); err != nil {
		return false, fmt.Errorf("read who sees the %s %s: %w", node.kind, node.id, err)
	}
	return shown, nil
}

// CriteriaAbove reads the criteria between the node kind/id and the node parentKind/parentID of an
// issue's conversation tree, where kind/id stands beneath a criterion that stands right under the
// parent with only criteria between them, as the conversation read without criteria lists such a
// node under the parent (graphstore.TreeParentSQL): standing, the criterion kind/id stands right
// under, and top, the one that stands right under the parent. ok is false for any other node, one
// that stands right under the parent or is the parent included.
func CriteriaAbove(ctx context.Context, q store.Queryer, parentKind, parentID, kind, id string) (standing, top string, ok bool, err error) {
	if uuid.Validate(id) != nil {
		return "", "", false, nil
	}
	parent, node, walked := nodeKey{kind: parentKind, id: parentID}, nodeKey{kind: kind, id: id}, map[nodeKey]bool{}
	for !walked[node] {
		walked[node] = true
		above, found, read := treeParentOf(ctx, q, node)
		switch {
		case read != nil || !found:
			return "", "", false, read
		case above == parent && standing != "":
			return standing, node.id, true, nil
		case above.kind != graphstore.KindCriterion:
			return "", "", false, nil
		case standing == "":
			standing = above.id
		}
		node = above
	}
	return "", "", false, nil
}

func treeParentOf(ctx context.Context, q store.Queryer, node nodeKey) (nodeKey, bool, error) {
	var above nodeKey
	err := q.QueryRow(ctx, graphstore.TreeParentSQL(`$1::text`, `$2::text`), node.kind, node.id).Scan(&above.kind, &above.id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nodeKey{}, false, nil
	case err != nil:
		return nodeKey{}, false, fmt.Errorf("read the node the %s %s stands under: %w", node.kind, node.id, err)
	}
	return above, true, nil
}

func (b *batch) criterionParent(ctx context.Context, parent nodeKey, after string) (nodeKey, error) {
	kind, id, seen, err := AfterNode(ctx, b.tx, b.issue, after)
	if err != nil || !seen {
		return parent, err
	}
	standing, _, beneath, err := CriteriaAbove(ctx, b.tx, parent.kind, parent.id, kind, id)
	if err != nil || !beneath {
		return parent, err
	}
	return nodeKey{kind: graphstore.KindCriterion, id: standing}, nil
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
