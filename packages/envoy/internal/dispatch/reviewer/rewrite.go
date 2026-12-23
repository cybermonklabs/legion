package reviewer

import (
	"context"

	"github.com/sjawhar/envoy/agentloop"
)

// Answer is the writer session's answer to Dispatch's one side question: the
// question Dispatch sent (RewriteQuestion, DefineQuestion) and the text the agent wrote for a
// person in answer. It is no session text. The zero Answer is none: the session was not running,
// its host answers no side question, or no answer came in time, and the call reads the record
// alone.
type Answer struct {
	Question, Text string
}

// Rewritten is what one rewrite answered.
type Rewritten struct {
	Text       Text
	NotApplied *NotApplied
	Calls      []Call
}

// Rewrite writes record's text again for its reader by rules, from the record and, where answer
// holds one, the writer's answer. draft, where it is not nil, is given the rewrite as the model
// writes it (call). A model call that gives no usable answer is a *ModelError, and the Rewritten
// then still carries the calls made.
func Rewrite(ctx context.Context, m Model, rules []RuleSet, record Record, answer Answer, draft func(Text)) (Rewritten, error) {
	m.Model.Effort = rewriteEffort(m.Model.Effort)
	p, err := prepare(PurposeRewrite, rules, record, extra{question: answer.Question, answer: answer.Text})
	if err != nil {
		return Rewritten{}, err
	}
	var rewritten Rewritten
	kind := record.Text.Kind
	shown := drafting(draft, func(reply Text) (Text, bool) {
		reply = ofKind(reply, kind)
		return reply, reply.Title != "" || reply.Body != "" || len(reply.Options) > 0
	})
	reply, c, err := call[Text](ctx, m, PurposeRewrite, p, rewriteSchema(kind), nil, shown)
	rewritten.Calls = append(rewritten.Calls, c)
	if err != nil {
		return rewritten, err
	}
	rewritten.Text = ofKind(reply, kind)
	rewritten.NotApplied = Preserve(record, answer.Text, rewritten.Text)
	return rewritten, nil
}

func rewriteEffort(effort string) string {
	if effort == "off" {
		return agentloop.EffortThinkingOff
	}
	return effort
}

func ofKind(text Text, kind Kind) Text {
	text = text.unembedded()
	text.Kind = kind
	if kind != KindIssue {
		text.Title = ""
	}
	if !kind.asks() {
		text.Options, text.Multiple = nil, false
	}
	return text
}

type questionData struct {
	ID, Kind string
	Ask      bool
	Text     string
	Words    []string
}

// RewriteQuestion is the side question Dispatch sends the writer session of text, whose id is id,
// before a person's Rewrite of it: what the reader needs to answer it, or to
// understand it, without the session's conversation.
func RewriteQuestion(id string, text Text) (string, error) {
	return render("rewrite-question", questionData{ID: id, Kind: text.Kind.spoken(), Ask: text.Kind.asks(), Text: spokenText(text)})
}

func spokenText(text Text) string {
	switch {
	case text.Kind.asks():
		return askText(text.Body, text.Options)
	case text.Kind == KindIssue:
		return "Title: " + text.Title + "\n\n" + text.Body
	default:
		return text.Body
	}
}
