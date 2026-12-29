package refs

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// UnresolvedMentions is each item that a document's markdown names by its address and that who does not get, because it is
// hidden from who or because nothing stands there. Its kind and id come from the address alone, so the two read alike. A
// bare key of either is plain text to who, and the mention of a block is listed only with the block's document, so neither
// is among them. listed are the mentions that who gets: an address whose short id begins one of those names that item.
func UnresolvedMentions(ctx context.Context, q store.Queryer, who model.Actor, markdown string, origins text.Origins, listed []model.OutgoingReference) ([]model.OutgoingReference, error) {
	named := text.Indexed(DocumentIndexed(markdown, text.ExtractAt(markdown, origins)))
	allKinds, allIDs := refTargets(text.Refs(named))
	var kinds, ids []string
	for index, kind := range allKinds {
		if !slices.Contains(nodeKinds, kind) || isBlockOfDocumentOrItem(kind) || shortForListed(kind, allIDs[index], listed) {
			continue
		}
		kinds, ids = append(kinds, kind), append(ids, allIDs[index])
	}
	unresolved := []model.OutgoingReference{}
	if len(kinds) == 0 {
		return unresolved, nil
	}
	rows, err := q.Query(ctx, `
		select named.kind, named.id from unnest($1::text[], $2::text[]) named(kind, id)
		where (`+VisibleEnd(AnyKind, "named.kind", "named.id", true, "$3")+`) is not true
	`, kinds, ids, VisibilityArg(who))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var reference model.OutgoingReference
		if err := rows.Scan(&reference.Kind, &reference.ToID); err != nil {
			return nil, err
		}
		unresolved = append(unresolved, reference)
	}
	return unresolved, rows.Err()
}

func isBlockOfDocumentOrItem(kind string) bool {
	return kind == "block" || slices.ContainsFunc(itemKinds, func(item ItemKind) bool { return item.BlockKind() == kind })
}

func shortForListed(kind, id string, listed []model.OutgoingReference) bool {
	if !slices.Contains(itemKinds, ItemKind(kind)) || !mentions.IsIDPrefix(id) {
		return false
	}
	return slices.ContainsFunc(listed, func(reference model.OutgoingReference) bool {
		return reference.Kind == kind && strings.HasPrefix(reference.ToID, strings.ToLower(id))
	})
}
