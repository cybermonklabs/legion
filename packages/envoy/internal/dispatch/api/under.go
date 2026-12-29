package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var underNodeKinds = []string{graphstore.KindRequirement, graphstore.KindCheck}

var underRefusal = apicode.Refusal{Condition: apicode.UnderNamesNoNode, Code: apicode.UnderInput}

var afterRefusal = apicode.Refusal{Condition: apicode.AfterNamesNoSibling, Code: apicode.UnderInput}

type underPlace struct{ kind, id, ref string }

func (p *underPlace) tuples(kind, id string, who model.Actor, at time.Time) []graphstore.Tuple {
	if p == nil {
		return nil
	}
	return []graphstore.Tuple{graphstore.PlacedUnder(kind, id, p.kind, p.id, who, at, graphstore.NoEvent)}
}

func (p *underPlace) address() string {
	if p == nil {
		return ""
	}
	return p.ref
}

func (s *server) underReader(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	caller, ok := s.actingReader(w, r)
	if !ok {
		return model.Actor{}, false
	}
	reader, err := s.graphReader(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	return reader.Reader(), true
}

func askUnderInput(owner owner, input createAskInput) error {
	switch {
	case input.After != nil && input.Under == nil:
		return errorf(apicode.InvalidAsk, "after places the ask among the nodes under its under: send under with it")
	case input.Under == nil:
		return nil
	case owner.IssueKey == nil:
		return errorf(apicode.InvalidAsk,
			"under places an ask in its issue's conversation tree, and an ask on a project document stands in no tree: send it without under")
	case input.Anchor != nil:
		return errorf(apicode.InvalidAsk, "under and anchor each say where the ask stands: send one of them")
	}
	return nil
}

func commentUnderInput(owner owner, input commentInput) (commentInput, error) {
	if input.After != nil && input.Under == nil {
		return input, errorf(apicode.InvalidComment, "after places the comment among the nodes under its under: send under with it")
	}
	if input.Under == nil {
		return input, nil
	}
	if owner.IssueKey == nil {
		return input, errorf(apicode.InvalidComment,
			"under places a comment in its issue's conversation tree, and a comment on a project document stands in no tree: send it without under")
	}
	for _, member := range []struct {
		name string
		set  bool
	}{
		{"anchor", input.Anchor != nil}, {"reply_to", input.ReplyTo != nil}, {"ask_id", input.AskID != nil},
		{"reply_to_block", input.ReplyToBlock != nil}, {"suggestion", input.Suggestion != nil},
	} {
		if member.set {
			return input, errorf(apicode.InvalidComment, "under and %s each say where the comment stands: send one of them", member.name)
		}
	}
	switch kind, id, _, _ := underTarget(*input.Under, underNodeKinds); kind {
	case graphstore.KindComment:
		input.ReplyTo = &id
	case graphstore.KindAsk:
		input.AskID = &id
	}
	return input, nil
}

func askUnderPlace(ctx context.Context, q store.Queryer, reader model.Actor, issue string, under *string) (*underPlace, error) {
	if under == nil {
		return nil, nil
	}
	place, err := resolveUnder(ctx, q, reader, issue, *under, underNodeKinds)
	if err == nil && place == nil {
		err = askUnderRefused(issue)
	}
	return place, err
}

func commentUnderPlace(ctx context.Context, q store.Queryer, reader model.Actor, issue string, under *string) (*underPlace, error) {
	if under == nil {
		return nil, nil
	}
	place, err := resolveUnder(ctx, q, reader, issue, *under, underNodeKinds)
	switch {
	case err != nil:
		return nil, err
	case place == nil:
		return nil, commentUnderRefused(issue)
	case place.kind == graphstore.KindMessage:
		return nil, commentUnderMessageRefused(issue, place.id)
	case place.kind == graphstore.KindAsk || place.kind == graphstore.KindComment:
		return nil, nil
	}
	return place, nil
}

func underTarget(address string, kinds []string) (kind, id, issue string, ok bool) {
	rest, addressed := strings.CutPrefix(address, "dispatch://")
	if !addressed {
		return "", "", "", false
	}
	if named, node, found := strings.Cut(rest, "/"); found && slices.Contains(kinds, named) {
		parsed, err := uuid.Parse(node)
		return named, node, "", err == nil && parsed.String() == node
	}
	ref, parsed := text.ParseRef(address, text.Origins{})
	if !parsed {
		return "", "", "", false
	}
	target, targeted := refs.TargetOf(ref)
	switch target.Kind {
	case graphstore.KindIssue:
		return target.Kind, target.ID, target.ID, targeted && address == "dispatch://"+target.ID
	case graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage:
		return target.Kind, target.ID, ref.IssueKey, targeted && address == "dispatch://"+ref.IssueKey+"/"+target.Kind+"/"+target.ID
	}
	return "", "", "", false
}

func resolveUnder(ctx context.Context, q store.Queryer, reader model.Actor, issue, address string, kinds []string) (*underPlace, error) {
	kind, id, named, ok := underTarget(address, kinds)
	switch {
	case !ok:
		return nil, nil
	case slices.Contains(kinds, kind):
		return underGraphNode(ctx, q, issue, kind, id)
	case named != issue:
		return nil, nil
	}
	node, found, err := refs.Node(ctx, q, reader, kind, id, true)
	if err != nil || !found {
		return nil, err
	}
	if node.IssueKey == nil || *node.IssueKey != issue || node.DeletedAt != nil || node.State == graphstore.StateGone {
		return nil, nil
	}
	return &underPlace{kind: kind, id: node.ID, ref: node.Ref}, nil
}

func underGraphNode(ctx context.Context, q store.Queryer, issue, kind, id string) (*underPlace, error) {
	var held bool
	if err := q.QueryRow(ctx, `
		select exists (
			select from graph_nodes n
			join issues i on i.key = $3 and i.project_key = n.project_key
			where n.kind = $1 and n.id = $2 and (n.state <> $4 or $8) and n.visibility = $5
			  and coalesce(cardinality(n.parties), 0) = 0
			  and coalesce((
				select t.asserted from graph_tuples t
				where t.from_kind = n.kind and t.from_id = n.id and t.kind = $6 and t.to_kind = $7 and t.to_id = $3
				order by t.seq desc limit 1
			  ), false)
		)
	`, kind, id, issue, graphstore.StateGone, graphstore.VisibilityProject, graphstore.TupleOfIssue, graphstore.KindIssue,
		graphstore.IsConversationKind(kind)).Scan(&held); err != nil {
		return nil, fmt.Errorf("read the %s node %s under %s: %w", kind, id, issue, err)
	}
	if !held {
		return nil, nil
	}
	return &underPlace{kind: kind, id: id, ref: "dispatch://" + kind + "/" + id}, nil
}

// underParent is the node a write's under names that the written ask or comment stands right
// under: the issue, or its ask, comment, message, requirement or check. A comment under an ask or
// a comment is its reply, and stands right under it as well.
func underParent(under string) (kind, id string) {
	kind, id, _, _ = underTarget(under, underNodeKinds)
	return kind, id
}

// afterRank is the rank tuple, written by who at at, that places the ask or comment kind/id right
// after the node after names among the nodes right under the node under names, or first under it
// where after names it; none where the write names no after. An after that names no node right
// under it that reader can read is refused 400 UNDER_INPUT.
func afterRank(
	ctx context.Context, q store.Queryer, reader, who model.Actor, issue, under string, after *string, kind, id string, at time.Time,
) ([]graphstore.Tuple, error) {
	if after == nil {
		return nil, nil
	}
	what := "an " + kind
	if kind == graphstore.KindComment {
		what = "a " + kind
	}
	refused := errorf(apicode.UnderInput, "%s", conversationnodes.AfterRefused(what, under, *after))
	parentKind, parentID := underParent(under)
	place := graphstore.TreePlace{ParentKind: parentKind, ParentID: parentID}
	if afterKind, afterID := underParent(*after); afterKind == parentKind && afterID == parentID {
		place.AfterKind, place.AfterID = parentKind, parentID
	} else {
		named, err := resolveUnder(ctx, q, reader, issue, *after, underNodeKinds)
		if err != nil {
			return nil, err
		}
		if named == nil || named.kind == graphstore.KindIssue {
			return nil, refused
		}
		place.AfterKind, place.AfterID = named.kind, named.id
	}
	key, found, err := graphstore.PlaceRank(ctx, q, place, kind, id, at)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refused
	}
	return []graphstore.Tuple{graphstore.RankTuple(kind, id, key, who, at, graphstore.NoEvent)}, nil
}

func underNodeNames(items []string, kinds []string) string {
	for _, kind := range kinds {
		items = append(items, "a "+kind)
	}
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

func askUnderRefused(issue string) error {
	return errorf(apicode.UnderInput,
		"under names no node an ask of %[1]s can stand under: give the issue itself, dispatch://%[1]s, or the "+
			"dispatch:// address of %[2]s of %[1]s that you can read; a deleted ask, comment or message does not count",
		issue, underNodeNames([]string{"an ask", "a comment", "a message"}, underNodeKinds))
}

func commentUnderRefused(issue string) error {
	return errorf(apicode.UnderInput,
		"under names no node a comment of %[1]s can stand under: give the issue itself, dispatch://%[1]s, or the "+
			"dispatch:// address of %[2]s of %[1]s that you can read; a deleted ask or comment does not count, and under "+
			"an ask or a comment the comment is a reply to it",
		issue, underNodeNames([]string{"an ask", "a comment"}, underNodeKinds))
}

func commentUnderMessageRefused(issue, message string) error {
	return errorf(apicode.UnderInput,
		"under names a message of %[1]s, and a comment cannot stand under a message: reply to the message with "+
			"POST /api/v2/issues/%[1]s/messages and in_reply_to %[2]s", issue, message)
}
