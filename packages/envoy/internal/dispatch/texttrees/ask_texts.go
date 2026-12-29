package texttrees

import (
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type AskTextField uint8

const (
	AskQuestionText AskTextField = iota
	AskOptionLabelText
	AskOptionDescriptionText
	AskAnswerText
	AskResolutionReasonText
)

type AskText struct {
	Field  AskTextField
	Option int
	Text   string
}

func (t AskText) Path(prefix string) string {
	switch t.Field {
	case AskOptionLabelText:
		return prefix + ".options." + strconv.Itoa(t.Option) + ".label"
	case AskOptionDescriptionText:
		return prefix + ".options." + strconv.Itoa(t.Option) + ".description"
	case AskAnswerText:
		return prefix + ".answer.text"
	case AskResolutionReasonText:
		return prefix + ".resolution.reason"
	default:
		return prefix + ".question"
	}
}

type AskContent struct {
	Question   string
	Options    []model.AskOption
	Answer     *model.AskAnswer
	Resolution *model.AskResolution
}

func AskContentOf(ask model.Ask) AskContent {
	return AskContent{
		Question:   ask.Question,
		Options:    ask.Options,
		Answer:     ask.Answer,
		Resolution: ask.Resolution,
	}
}

func AskEditPreviousContent(previous model.AskEditPrevious) AskContent {
	return AskContent{Question: previous.Question, Options: previous.Options}
}

func VisitAskTexts(content AskContent, visit func(AskText)) {
	visitAskText(visit, AskText{Field: AskQuestionText, Option: -1, Text: content.Question})
	for index, option := range content.Options {
		visitAskText(visit, AskText{Field: AskOptionLabelText, Option: index, Text: option.Label})
		visitAskText(visit, AskText{Field: AskOptionDescriptionText, Option: index, Text: option.Description})
	}
	if content.Answer != nil && content.Answer.Text != nil {
		visitAskText(visit, AskText{Field: AskAnswerText, Option: -1, Text: *content.Answer.Text})
	}
	if content.Resolution != nil {
		visitAskText(visit, AskText{Field: AskResolutionReasonText, Option: -1, Text: content.Resolution.Reason})
	}
}

func visitAskText(visit func(AskText), text AskText) {
	if text.Text == "" {
		return
	}
	visit(text)
}

func AppendAskTexts(texts []string, content AskContent) []string {
	VisitAskTexts(content, func(text AskText) { texts = append(texts, text.Text) })
	return texts
}

func AskWrittenTexts(texts []string, question string, options []model.AskOption) []string {
	return AppendAskTexts(texts, AskContent{Question: question, Options: options})
}
