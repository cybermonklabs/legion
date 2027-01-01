package changeplan

import (
	"context"
	"encoding/json"
	"maps"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Survive is deferred by ReadLine around its decision. It recovers a panic of the decision, says
// so, and calls then, which leaves the decision unread.
type Survive func(doing, run string, then func())

// ReadLine reads the words with the one typed decision the first line needs, AskLine's: what the
// words would write and question.AsksQuestions, together. Words that are an issue key or one
// quoted phrase are a thing to find, which the words alone show, so no decision is asked. The
// caller bounds the time, and question.FirstLine turns the reading into the line. A decision that
// fails, panics or runs out of time is left unread, which FirstLine takes as not decided. Found
// are the decision's answers by question, nil where none came. The command bar's line route reads
// the line of words as they are typed, and a run of the same words on the same page takes Found
// as its own first line.
func ReadLine(ctx context.Context, decide Decide, request Request, survive Survive) (reading question.Reading, found map[string]agentloop.Decision) {
	ask := AskLine(request)
	if len(ask.Questions) == 0 {
		return ask.Read(nil), nil
	}
	defer survive("read the first line", "", func() { reading, found = question.Reading{}, nil })
	state, err := json.Marshal(ask.State)
	if err != nil {
		return question.Reading{}, nil
	}
	if found, err = decide(ctx, state, ask.Questions); err != nil {
		return question.Reading{}, nil
	}
	return ask.Read(found), found
}

// LineAsk is the judgment of the first line as one typed decision, which a caller asks together
// with questions of its own about the same words. State is what the questions read: the words as
// request among it and, after them, where the words were typed: on a document's own page, the
// page as this_page, so that words there that say what the document's work should do read as an
// edit of it; on another page of an issue, its key as this_issue, so that words such as this or
// it name that issue. Every other page is asked as the bounds of question.FirstLine were set.
// Questions are those of the words' writes, which the planner's intent asks, and
// question.AsksQuestions; Read reads their answers into a reading, with a nil field for a part whose
// answers are missing. Words that are an issue key or one quoted phrase have no Questions.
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
	if page := (going.Page{Path: request.Path, Project: request.Project, Issue: request.Issue, Block: request.Block, Session: request.Session}); page.ShowsDocument() {
		state["this_page"] = page.Words()
	} else if request.Issue != "" {
		state["this_issue"] = request.Issue
	}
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
