package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// BlockAskPartMarks is what a part of type part of ask askID is a copy of, where blockAsk says the
// ask is a block ask (model.GraphNode's FlatText, QuestionOf and AnswerOf): its question part and
// each option are its block's flat text, the question part a copy of the ask's question, and its
// answer part joins the chosen labels and the answerer's own words (AskAnswerPieces). A part of
// any other ask is a request's text, and marks nothing.
func BlockAskPartMarks(blockAsk bool, part, askID string) (flat bool, questionOf, answerOf string) {
	switch {
	case !blockAsk:
		return false, "", ""
	case part == AskQuestionPart:
		return true, askID, ""
	case part == AskAnswerPart:
		return false, "", askID
	}
	return true, "", ""
}

// AskAnswerPieceKind is what an AskAnswerPiece holds.
type AskAnswerPieceKind int

const (
	// AskAnswerJoin is the text between two pieces: askLabelJoin between two labels, askAnswerJoin
	// before the answer's own words.
	AskAnswerJoin AskAnswerPieceKind = iota
	// AskAnswerLabel is a label the answer selected, a copy of an option's label.
	AskAnswerLabel
	// AskAnswerWritten is the text the answer was given: the answerer's own words.
	AskAnswerWritten
)

// AskAnswerPiece is one piece of an answer part's text (askAnswerText). Label is the index in
// model.AskAnswer.Selected of the label an AskAnswerLabel piece holds. Cut says the text the
// piece was split from stops inside it, its last piece: Text is then the head of the piece that
// text holds.
type AskAnswerPiece struct {
	Kind  AskAnswerPieceKind
	Text  string
	Label int
	Cut   bool
}

// askAnswerPieces is the pieces of answer's part text, whole and in order: the labels it selected
// with askLabelJoin between them, then askAnswerJoin and the text it was given, either half alone
// where the other is empty.
func askAnswerPieces(answer model.AskAnswer) []AskAnswerPiece {
	written := ""
	if answer.Text != nil {
		written = *answer.Text
	}
	labeled := len(answer.Selected) > 1 || len(answer.Selected) == 1 && answer.Selected[0] != ""
	pieces := make([]AskAnswerPiece, 0, 2*len(answer.Selected)+1)
	if labeled || written == "" {
		for index, label := range answer.Selected {
			if index > 0 {
				pieces = append(pieces, AskAnswerPiece{Kind: AskAnswerJoin, Text: askLabelJoin})
			}
			pieces = append(pieces, AskAnswerPiece{Kind: AskAnswerLabel, Text: label, Label: index})
		}
	}
	if written != "" {
		if labeled {
			pieces = append(pieces, AskAnswerPiece{Kind: AskAnswerJoin, Text: askAnswerJoin})
		}
		pieces = append(pieces, AskAnswerPiece{Kind: AskAnswerWritten, Text: written})
	}
	return pieces
}

// AskAnswerPieces splits text, a copy of the text of answer's part or a head of it, as
// BlockExcerpt cuts one with no ellipsis, into the pieces that part joins (askAnswerPieces): every
// piece where text is the whole part, and where it is a head the pieces up to the cut, the one the
// cut falls inside cut to what text holds of it. ok is false for an empty text and for one that is
// neither, such as one an earlier answer's part held, whose pieces this answer cannot tell apart.
func AskAnswerPieces(text string, answer model.AskAnswer) (pieces []AskAnswerPiece, ok bool) {
	if text == "" {
		return nil, false
	}
	pieces = askAnswerPieces(answer)
	left := text
	for index := range pieces {
		piece := &pieces[index]
		if rest, whole := strings.CutPrefix(left, piece.Text); whole {
			if left = rest; left == "" {
				return pieces[:index+1], true
			}
			continue
		}
		if !strings.HasPrefix(piece.Text, left) {
			return nil, false
		}
		piece.Text, piece.Cut = left, true
		return pieces[:index+1], true
	}
	return nil, false
}
