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
	// Text is the rewrite.
	Text Text
	// NotApplied is the rule of what a rewrite keeps that Text breaks (Preserve), nil where it
	// keeps them all. A rewrite that breaks one is not applied, and NotApplied is its reason.
	NotApplied *NotApplied
	// Kept are the rules of what a rewrite keeps that the reader's instructions asked the
	// rewrite to change and it kept, as its reply named them (keptOf), nil for a rewrite with no
	// instructions.
	Kept []Keep
	// Calls are the model calls the rewrite made.
	Calls []Call
}

// rewriteReplyFields is a rewrite's reply as rewriteSchema has the model write it: the text, and
// for a call with the reader's instructions, the names of the rules it kept.
type rewriteReplyFields struct {
	Text
	Kept []string `json:"kept"`
}

// Rewrite writes record's text again for its reader by rules, from the record and, where answer
// holds one, the writer's answer, following instructions, the reader's own, where they are not
// empty, and naming the rules of what a rewrite keeps that it kept against them. draft, where it
// is not nil, is given the rewrite as the model writes it (call). A model call that gives no
// usable answer is a *ModelError, and the Rewritten then still carries the calls made.
func Rewrite(ctx context.Context, m Model, rules []RuleSet, record Record, answer Answer, instructions string, draft func(Text)) (Rewritten, error) {
	m.Model.Effort = rewriteEffort(m.Model.Effort)
	p, err := prepare(PurposeRewrite, rules, record, extra{question: answer.Question, answer: answer.Text, instructions: instructions})
	if err != nil {
		return Rewritten{}, err
	}
	var rewritten Rewritten
	kind := record.Text.Kind
	shown := drafting(draft, func(reply rewriteReplyFields) (Text, bool) {
		text := ofKind(reply.Text, kind)
		return text, text.Title != "" || text.Body != "" || len(text.Options) > 0
	})
	reply, c, err := call[rewriteReplyFields](ctx, m, PurposeRewrite, p, rewriteSchema(kind, instructions != ""), nil, shown)
	rewritten.Calls = append(rewritten.Calls, c)
	if err != nil {
		return rewritten, err
	}
	rewritten.Text = ofKind(reply.Text, kind)
	rewritten.NotApplied = Preserve(record, answer.Text, rewritten.Text)
	if instructions != "" {
		rewritten.Kept = keptOf(kind, reply.Kept)
	}
	return rewritten, nil
}

// rewriteEffort is the effort a Rewrite asks of its model group, whose effort Define shares: where
// the group asks for no reasoning ("off", thinking disabled at effort low), a Rewrite asks for no
// thinking alone (agentloop.EffortThinkingOff), so its request is the one it made before effort
// low: at effort low claude-opus-5-5's rewrites buried the decision, Rewrite's first rule
// (dispatch://INFRA-1588/artifact/effort-low-quality-md). Every other effort is kept.
func rewriteEffort(effort string) string {
	if effort == "off" {
		return agentloop.EffortThinkingOff
	}
	return effort
}

// ofKind is a reply's text as a text of kind: its kind set, only the fields the kind has, and each
// field's words as the text holds them (unembedded).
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

// questionData is what a side question is filled from.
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

// spokenText is a text as its reader sees it: an ask's question and its options, one line each;
// an issue's title above its spec; any other kind's body.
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
