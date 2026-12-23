package reviewer

import (
	"context"

	"github.com/sjawhar/envoy/agentloop"
)

type Answer struct {
	Question, Text string
}

type Rewritten struct {
	Text       Text
	NotApplied *NotApplied
	Calls      []Call
}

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
