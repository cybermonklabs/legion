package texttrees

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func NewReplyBlockRead(block *model.ReplyBlock, reader *Reader) *displaymodel.ReplyBlockRead {
	if block == nil {
		return nil
	}
	read := &displaymodel.ReplyBlockRead{ReplyBlock: *block, NamedDocument: model.NamedDocumentOf(block.Scope)}
	excerpt, mode := ReplyBlockMarkdown(*block)
	reader.TextIn(mode, &read.TextTree, excerpt)
	return read
}

// ReplyBlockMarkdown is the text of a replied-to block and the mode that a reader draws it in.
func ReplyBlockMarkdown(block model.ReplyBlock) (string, pmdoc.DisplayMode) {
	owner, excerpt := refs.ReplyBlockOwner(block.Node), block.Text
	if refs.ItemBodyBlock(owner) {
		excerpt = pmdoc.PieceMarkdown(excerpt)
	}
	return excerpt, ModeOfKind(string(owner))
}

// NewSuggestionRead is a comment's suggestion with the tree of its replacement text.
func NewSuggestionRead(suggestion *model.Suggestion, reader *Reader) *displaymodel.SuggestionRead {
	if suggestion == nil {
		return nil
	}
	read := &displaymodel.SuggestionRead{Suggestion: *suggestion}
	reader.Body(&read.ReplaceWithTree, suggestion.ReplaceWith)
	return read
}

func ShapeComment(c *displaymodel.ShapedComment, reader *Reader) {
	c.Suggestion = NewSuggestionRead(c.Comment.Suggestion, reader)
	c.ReplyBlock = NewReplyBlockRead(c.Comment.ReplyBlock, reader)
	c.NamedDocument = model.NamedDocumentOf(c.Scope)
	reader.Body(&c.BodyTree, c.Comment.Body)
}

func NewShapedComment(ctx context.Context, comment model.Comment, trees bool) displaymodel.ShapedComment {
	read := displaymodel.ShapedComment{Comment: comment}
	ShapeBuilt(ctx, trees, func(reader *Reader) { ShapeComment(&read, reader) })
	return read
}

func ShapedComments(comments []model.Comment, reader *Reader) []displaymodel.ShapedComment {
	if comments == nil {
		return nil
	}
	reads := make([]displaymodel.ShapedComment, len(comments))
	for index := range comments {
		reads[index].Comment = comments[index]
		ShapeComment(&reads[index], reader)
	}
	return reads
}
