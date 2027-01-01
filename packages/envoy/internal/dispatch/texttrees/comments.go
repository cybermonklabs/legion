package texttrees

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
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

func ReplyBlockMarkdown(block model.ReplyBlock) (string, pmdoc.DisplayMode) {
	owner, excerpt := refs.ReplyBlockOwner(block.Node), block.Text
	if refs.ItemBodyBlock(owner) {
		excerpt = pmdoc.PieceMarkdown(excerpt)
	}
	return excerpt, ModeOfKind(string(owner))
}

func newSuggestionRead(suggestion *model.Suggestion, reader *Reader) *displaymodel.SuggestionRead {
	if suggestion == nil {
		return nil
	}
	read := &displaymodel.SuggestionRead{Suggestion: *suggestion}
	reader.Body(&read.ReplaceWithTree, suggestion.ReplaceWith)
	return read
}

func ShapeComment(c *displaymodel.ShapedComment, reader *Reader) {
	c.Suggestion = newSuggestionRead(c.Comment.Suggestion, reader)
	c.ReplyBlock = NewReplyBlockRead(c.Comment.ReplyBlock, reader)
	c.NamedDocument = model.NamedDocumentOf(c.Scope)
	reader.Body(&c.BodyTree, c.Comment.Body)
}

func NewShapedComment(comment model.Comment, trees bool) displaymodel.ShapedComment {
	read := displaymodel.ShapedComment{Comment: comment}
	ShapeBuilt(trees, func(reader *Reader) { ShapeComment(&read, reader) })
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
