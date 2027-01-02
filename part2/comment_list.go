package conversations

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (h commentHandlers) list(ctx context.Context, in *comments.ListInput) (*comments.ListAnswer, error) {
	if err := refuseCommentList(ctx, in); err != nil {
		return nil, err
	}
	page, err := in.Paging().Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	s := h.server()
	request, _ := routing.RequestOf(ctx)
	if _, atCut := asof.CutFrom(ctx); atCut {
		httpanswer.DeclareReadBound(request.Writer(), commentsAtCutReadBound)
	}
	parts := PostParts{
		Trees: request.Headers.Get(texttrees.Header) == "1", Deliveries: slices.Contains(in.Include, "deliveries"),
		Replies: slices.Contains(in.Include, "replies"), At: asof.ElementsOf("/items"),
	}
	answer := &comments.ListAnswer{}
	err = s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		answer.Body, err = s.listedComments(ctx, tx, in, page, parts)
		return err
	})
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// listedComments reads one page of the list that in names. What the caller sees is read on q too, so that q as one snapshot gives no
// comment of an issue or a document that the caller lost before it.
func (s *Server) listedComments(ctx context.Context, q core.Queryer, in *comments.ListInput, page resource.PlacePage, parts PostParts) (comments.CommentList, error) {
	ctx, viewer, err := core.SnapshotViewerOf(ctx, q)
	if err != nil {
		return comments.CommentList{}, core.ViewerReadRefusal(err)
	}
	listing, err := commentListingOf(ctx, q, viewer, in)
	if err != nil {
		return comments.CommentList{}, err
	}
	rows, total, err := listing.read(ctx, q, page)
	if err != nil {
		return comments.CommentList{}, err
	}
	rows, next := keyset.Cut(page.Page, rows, placeOfListed)
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.id
	}
	posts, err := s.ReadPosts(ctx, q, ids, parts)
	if err != nil {
		return comments.CommentList{}, err
	}
	list := comments.CommentList{List: dispatchwire.List[comments.CommentRow]{Items: make([]comments.CommentRow, len(posts)), Total: total, Next: next}}
	for index, post := range posts {
		list.Items[index] = comments.CommentRow{CommentItem: post.CommentItem, Replies: post.Replies}
	}
	return list, nil
}
