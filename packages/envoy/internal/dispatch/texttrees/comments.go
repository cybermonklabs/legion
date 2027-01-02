package texttrees

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func NewReplyBlockRead(block *model.ReplyBlock, reader *Reader) *displaymodel.ReplyBlockRead {
	if block == nil {
		return nil
	}
	read := &displaymodel.ReplyBlockRead{ReplyBlock: *block, QuoteWithheld: block.QuoteWithheld, NamedDocument: model.NamedDocumentOf(block.Scope)}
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
	c.Moved = c.Comment.Moved
	c.Note = c.Comment.Note
	c.AddressedTo = c.Comment.AddressedTo()
	c.Mentions = make([]displaymodel.MentionRead, len(c.Comment.Mentions))
	for index, mention := range c.Comment.Mentions {
		c.Mentions[index] = displaymodel.MentionRead{Mention: mention, AddedAt: mention.AddedAt}
	}
	c.Suggestion = newSuggestionRead(c.Comment.Suggestion, reader)
	c.ReplyBlock = NewReplyBlockRead(c.Comment.ReplyBlock, reader)
	c.NamedDocument = model.NamedDocumentOf(c.Scope)
	reader.Body(&c.BodyTree, c.Comment.Body)
}

func ShapeMessage(m *displaymodel.ShapedMessage, reader *Reader) {
	m.ReplyBlock = NewReplyBlockRead(m.Message.ReplyBlock, reader)
	m.NamedDocument = model.NamedDocumentOf(m.Scope)
	reader.Body(&m.BodyTree, m.Message.Body)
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
