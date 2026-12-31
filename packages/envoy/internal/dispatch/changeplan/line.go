package changeplan

import (
	"context"
	"encoding/json"
	"maps"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Survive is deferred in each goroutine that ReadLine starts. It recovers a panic of the decision
// that the goroutine reads, says so, and calls then, which leaves the decision unread.
type Survive func(doing, run string, then func())

// ReadLine reads the words with the two typed decisions the first line needs, at the same time:
// what the words would write, and question.AsksQuestions. Words that are an issue key or one
// quoted phrase are a thing to find, which the words alone show, so no decision is asked. The
// caller bounds the time, and question.FirstLine turns the reading into the line. A decision that
// fails, panics or runs out of time is left unread, which FirstLine takes as not decided. The
// command bar's line route reads the line of words as they are typed, and a run that starts with
// no line reads its own with it.
func ReadLine(ctx context.Context, decide Decide, request Request, survive Survive) question.Reading {
	if text.IsIssueKey(request.Words) || question.Quoted(request.Words) {
		return question.Reading{Finds: true}
	}
	writes, asked := make(chan *question.Writes, 1), make(chan *question.Asked, 1)
	go func() {
		defer survive("read what a first line changes", "", func() { writes <- nil })
		wants, err := ReadWants(ctx, decide, request)
		if err != nil {
			writes <- nil
			return
		}
		writes <- &question.Writes{Create: wants.Create, Change: wants.Change}
	}()
	go func() {
		defer survive("read whether a first line asks", "", func() { asked <- nil })
		state, _ := json.Marshal(map[string]string{"request": request.Words})
		found, err := decide(ctx, state, question.AsksQuestions())
		if err != nil {
			asked <- nil
			return
		}
		asked <- question.ReadAsked(found)
	}()
	read := <-asked
	return question.Reading{Writes: <-writes, Asked: read}
}

// LineAsk is the judgment of the first line as one typed decision, which a caller asks together
// with questions of its own about the same words. State is what the questions read, the words as
// request among it; Questions are those of the words' writes, which ReadWants asks, and
// question.AsksQuestions; Read reads their answers into a reading, with a nil field for a part
// whose answers are missing. Words that are an issue key or one quoted phrase have no Questions.
type LineAsk struct {
	State     map[string]any
	Questions map[string]agentloop.Question
	Read      func(found map[string]agentloop.Decision) question.Reading
}

// AskLine is the judgment of the first line of request's words as one typed decision.
func AskLine(request Request) LineAsk {
	if text.IsIssueKey(request.Words) || question.Quoted(request.Words) {
		return LineAsk{Read: func(map[string]agentloop.Decision) question.Reading { return question.Reading{Finds: true} }}
	}
	p := wantsPlanner(request)
	state, writes := p.intentAsk()
	questions := maps.Clone(writes)
	maps.Copy(questions, question.AsksQuestions())
	return LineAsk{State: p.stated(state), Questions: questions, Read: func(found map[string]agentloop.Decision) question.Reading {
		reading := question.Reading{Asked: question.ReadAsked(found)}
		if misanswered(writes, found) != "" {
			return reading
		}
		if asked, err := p.readIntent(found); err == nil {
			wants := wantsOf(asked)
			reading.Writes = &question.Writes{Create: wants.Create, Change: wants.Change}
		}
		return reading
	}}
}
