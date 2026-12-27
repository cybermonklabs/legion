package texttrees

import "strconv"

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

type AskOption interface {
	AskOptionTexts() (label, description string)
}

type AskContent[O AskOption] struct {
	Question         string
	Options          []O
	AnswerText       string
	ResolutionReason string
}

func VisitAskTexts[O AskOption](content AskContent[O], visit func(AskText)) {
	visitAskText(visit, AskText{Field: AskQuestionText, Option: -1, Text: content.Question})
	for index, option := range content.Options {
		label, description := option.AskOptionTexts()
		visitAskText(visit, AskText{Field: AskOptionLabelText, Option: index, Text: label})
		visitAskText(visit, AskText{Field: AskOptionDescriptionText, Option: index, Text: description})
	}
	visitAskText(visit, AskText{Field: AskAnswerText, Option: -1, Text: content.AnswerText})
	visitAskText(visit, AskText{Field: AskResolutionReasonText, Option: -1, Text: content.ResolutionReason})
}

func visitAskText(visit func(AskText), text AskText) {
	if text.Text == "" {
		return
	}
	visit(text)
}

func AppendAskTexts[O AskOption](texts []string, content AskContent[O]) []string {
	VisitAskTexts(content, func(text AskText) { texts = append(texts, text.Text) })
	return texts
}

func AskWrittenTexts[O AskOption](texts []string, question string, options []O) []string {
	return AppendAskTexts(texts, AskContent[O]{Question: question, Options: options})
}
