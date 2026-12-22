package texttrees

import "strconv"

// AskTextField names the field one of an ask's stored texts stands in. A caller that needs only
// the text ignores it (a write's store, the background fill), one that answers a text by its path
// builds that path from it (AskText.Path, api's event trees), and one that holds a tree field for
// each text finds the field from it (api's shapedAsk.shape): a walk that answered a path alone
// would leave that last caller matching strings.
type AskTextField uint8

const (
	AskQuestionText AskTextField = iota
	AskOptionLabelText
	AskOptionDescriptionText
	AskAnswerText
	AskResolutionReasonText
)

type AskText struct {
	Field AskTextField
	// Option is the index of the option Field stands in, and -1 for every field that is no
	// option's.
	Option int
	Text   string
}

// Path is where this text stands under prefix, as an event's trees map is keyed and as the read
// shapes name their fields - "payload.question", "payload.options.0.label", "payload.answer.text"
// - so a dashboard that reads a payload's tree by its field's path finds it.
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

// AskOption is what the walk reads of one of an ask's answer options: its label and its
// description, each "" where the option holds none.
type AskOption interface {
	AskOptionTexts() (label, description string)
}

// AskContent is the stored content of one ask-shaped object: an ask itself (api's askContentOf),
// or the question and options an edit carried away (api's askEditPreviousContent), which holds no
// answer and no resolution. AnswerText is the text of the answer it carries and ResolutionReason
// the reason it was resolved with, each "" where there is none. It is this package's own shape so
// that the three places an ask is held - the row, the event payload and the fill's three jsonb
// columns - all walk the one way, and O is the option type of the place that holds it, so the walk
// reads the options where they stand and copies none of them.
type AskContent[O AskOption] struct {
	Question         string
	Options          []O
	AnswerText       string
	ResolutionReason string
}

// VisitAskTexts calls visit for every stored text content holds, in the order a reader meets them:
// the question, each option's label and description, the answer's text and the resolution's
// reason. It is the one list of an ask's stored texts, which every path that touches one walks:
// the write that stores their trees (AskWrittenTexts, api's asks), the read that registers them
// with its request's reader (api's shapedAsk.shape and askEditReads), the event path that answers
// them by path (api's event trees) and the background fill that stores the trees of an ask's row
// (texttreefill). A text named by one of them and not another would be a tree re-read on every
// request, or one stored for no reader.
//
// An empty text is never visited: it has no tree and no stored row (pmdoc.DisplayJSON), so an
// option with no description, an answer whose author wrote no text and a field a payload holds as
// null are all simply absent.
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

// AskWrittenTexts appends to texts every stored text a write of an ask writes: its question, and
// the label and description of each of its answer options. The ask's answer and the reason it was
// resolved with are not among them - they are written by the transitions, whose published event
// carries them and stores their trees (api's closeAsk, storeEventDisplayTrees) - and a rewording's
// replaced question and labels are this same list over what the edit carried away (api's
// askEditReads).
func AskWrittenTexts[O AskOption](texts []string, question string, options []O) []string {
	return AppendAskTexts(texts, AskContent[O]{Question: question, Options: options})
}
