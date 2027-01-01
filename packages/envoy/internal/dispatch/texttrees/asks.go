package texttrees

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func AskRewriteOf(rewrite model.TextRewrite) displaymodel.AskRewriteRead {
	original := rewrite.Original
	return displaymodel.AskRewriteRead{
		State: rewrite.State, By: rewrite.By, At: rewrite.At, Reason: rewrite.Reason,
		Original: displaymodel.RewriteWordingRead{
			Title: original.Title, Body: original.Body,
			Options: AskOptions(original.Options), Multiple: original.Multiple,
		},
		Instructions: rewrite.Instructions,
		BlockReceipt: rewrite.BlockReceipt,
	}
}

func (r *Reader) RewriteOriginal(read *displaymodel.AskRewriteRead, original model.TextWording) {
	RegisterAskTexts(r, AskContent{Question: original.Body, Options: original.Options}, func(text AskText) *displaymodel.DisplayTree {
		return AskWordingTreeField(&read.Original.BodyTree, read.Original.Options, text)
	})
}

// AskRewrite is rewrite as an ask's read carries it, with its display trees from reader, or nil for none.
func AskRewrite(rewrite *model.TextRewrite, reader *Reader) *displaymodel.AskRewriteRead {
	if rewrite == nil {
		return nil
	}
	read := AskRewriteOf(*rewrite)
	reader.RewriteOriginal(&read, rewrite.Original)
	return &read
}

func (r *Reader) ShapeAsk(a *displaymodel.ShapedAsk) {
	a.Options = AskOptions(a.Ask.Options)
	a.Answer = askAnswerWithTree(a.Ask.Answer)
	a.Resolution = AskResolutionWithTree(a.Ask.Resolution)
	a.Rewrite = AskRewrite(a.Ask.Rewrite, r)
	a.NamedDocument = model.NamedDocumentOf(a.Scope)
	RegisterAskTexts(r, AskContentOf(a.Ask), func(text AskText) *displaymodel.DisplayTree {
		return askTreeField(a, text)
	})
	RegisterChosenLabels(r, a.Answer)
}

func askTreeField(a *displaymodel.ShapedAsk, text AskText) *displaymodel.DisplayTree {
	switch text.Field {
	case AskQuestionText:
		return &a.QuestionTree
	case AskAnswerText:
		if a.Answer == nil {
			return nil
		}
		return &a.Answer.TextTree
	case AskResolutionReasonText:
		if a.Resolution == nil {
			return nil
		}
		return &a.Resolution.ReasonTree
	default:
		return AskOptionTreeField(a.Options, text)
	}
}

func RegisterAskTexts(
	reader *Reader,
	content AskContent,
	fieldOf func(AskText) *displaymodel.DisplayTree,
) {
	VisitAskTexts(content, func(text AskText) {
		if field := fieldOf(text); field != nil {
			reader.Text(field, text.Text)
		}
	})
}

func AskOptionTreeField(reads []displaymodel.AskOptionRead, text AskText) *displaymodel.DisplayTree {
	if text.Option < 0 || text.Option >= len(reads) {
		return nil
	}
	switch text.Field {
	case AskOptionLabelText:
		return &reads[text.Option].LabelTree
	case AskOptionDescriptionText:
		return &reads[text.Option].DescriptionTree
	default:
		return nil
	}
}

func AskOptions(options []model.AskOption) []displaymodel.AskOptionRead {
	if options == nil {
		return nil
	}
	reads := make([]displaymodel.AskOptionRead, len(options))
	for index, option := range options {
		reads[index] = displaymodel.AskOptionRead{AskOption: option}
	}
	return reads
}

func NewShapedAsk(ask model.Ask, trees bool) displaymodel.ShapedAsk {
	read := displaymodel.ShapedAsk{Ask: ask}
	ShapeBuilt(trees, func(reader *Reader) { reader.ShapeAsk(&read) })
	return read
}

func AskAnswers(answers []model.AskAnswer, reader *Reader) []displaymodel.AskAnswerWithTree {
	if answers == nil {
		return nil
	}
	reads := make([]displaymodel.AskAnswerWithTree, len(answers))
	for index := range answers {
		reads[index] = displaymodel.AskAnswerWithTree{AskAnswer: answers[index]}
		reader.TextOf(&reads[index].TextTree, answers[index].Text)
		RegisterChosenLabels(reader, &reads[index])
	}
	return reads
}

func AskEdits(edits []model.AskEdit, reader *Reader) []displaymodel.AskEditRead {
	if edits == nil {
		return nil
	}
	reads := make([]displaymodel.AskEditRead, len(edits))
	for index, edit := range edits {
		reads[index] = displaymodel.AskEditRead{AskEdit: edit, Previous: displaymodel.AskEditPreviousRead{
			AskEditPrevious: edit.Previous,
			Options:         AskOptions(edit.Previous.Options),
		}}
		previous := &reads[index].Previous
		RegisterAskTexts(reader, AskEditPreviousContent(edit.Previous), func(text AskText) *displaymodel.DisplayTree {
			return AskWordingTreeField(&previous.QuestionTree, previous.Options, text)
		})
	}
	return reads
}

func AskWordingTreeField(question *displaymodel.DisplayTree, options []displaymodel.AskOptionRead, text AskText) *displaymodel.DisplayTree {
	if text.Field == AskQuestionText {
		return question
	}
	return AskOptionTreeField(options, text)
}

func NewAskAnswer(answer *model.AskAnswer, reader *Reader) *displaymodel.AskAnswerWithTree {
	read := askAnswerWithTree(answer)
	if read != nil {
		reader.TextOf(&read.TextTree, answer.Text)
		RegisterChosenLabels(reader, read)
	}
	return read
}

func askAnswerWithTree(answer *model.AskAnswer) *displaymodel.AskAnswerWithTree {
	if answer == nil {
		return nil
	}
	return &displaymodel.AskAnswerWithTree{AskAnswer: *answer}
}

func AskResolutionWithTree(resolution *model.AskResolution) *displaymodel.AskResolutionWithTree {
	if resolution == nil {
		return nil
	}
	return &displaymodel.AskResolutionWithTree{AskResolution: *resolution}
}

func RegisterChosenLabels(reader *Reader, answer *displaymodel.AskAnswerWithTree) {
	if answer == nil {
		return
	}
	RegisterSelectedLabels(reader, answer.Selected, &answer.SelectedTrees)
}

func RegisterSelectedLabels(reader *Reader, selected []string, trees *[]displaymodel.DisplayTree) {
	if reader == nil || len(selected) == 0 {
		return
	}
	*trees = make([]displaymodel.DisplayTree, len(selected))
	for index, label := range selected {
		reader.Text(&(*trees)[index], label)
	}
}
