package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
)

type survivals struct {
	mu    sync.Mutex
	doing []string
}

func (s *survivals) survive(doing, _ string, then func()) {
	if recovered := recover(); recovered != nil {
		s.mu.Lock()
		s.doing = append(s.doing, doing)
		s.mu.Unlock()
		then()
	}
}

func TestReadLineReadsWhatTheWordsWriteAndWhatTheyWantInOneDecision(t *testing.T) {
	t.Parallel()
	source := scripted{yes: map[string]bool{"op:status": true, "asks": true}}
	var calls []map[string]agentloop.Question
	decide := func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		calls = append(calls, questions)
		found, err := source.Decide(ctx, state, questions)
		found["wants"] = agentloop.Decision{Choice: question.LineDo, Probabilities: map[string]float64{question.LineDo: 0.8, question.LineAsk: 0.2}}
		found["written"] = agentloop.Decision{Choice: "asks", Probabilities: map[string]float64{"asks": 0.9, "title": 0.1}}
		return found, err
	}
	var kept survivals
	request := Request{Words: "close DEMO-4 and say why it slipped", Project: "DEMO"}
	got, found := ReadLine(t.Context(), decide, request, kept.survive)
	if len(calls) != 1 {
		t.Fatalf("the line asked %d decisions, want one", len(calls))
	}
	for _, id := range []string{"op:status", "beyond", "asks", "wants", "acts", question.Drafts} {
		if _, held := calls[0][id]; !held {
			t.Errorf("the line's decision asked %v, want %s among them", slices.Sorted(maps.Keys(calls[0])), id)
		}
	}
	if got.Writes == nil || *got.Writes != (question.Writes{Change: true}) || got.Asked == nil || got.Asked.Wants[question.LineDo] != 0.8 || !got.Asked.Asks {
		t.Fatalf("the words read as %+v, want a change that wants do and asks", got)
	}
	if line, decided := question.FirstLine(got); line != question.LineDo || !decided {
		t.Errorf("the first line is %s (decided %v), want do", line, decided)
	}
	if len(found) != len(calls[0]) || found["op:status"].Noul == 0 {
		t.Errorf("the line gave back %d answers, want the %d of its decision", len(found), len(calls[0]))
	}
	ask := AskLine(request)
	if again := ask.Read(found); again.Writes == nil || *again.Writes != *got.Writes || again.Asked.Asks != got.Asked.Asks {
		t.Errorf("AskLine reads the line's answers as %+v, want what the line read: %+v", again, got)
	}
	if ask.State["request"] != request.Words || ask.State["this_project"] != "DEMO" {
		t.Errorf("the line's state is %v, want the words and the page's project", ask.State)
	}
	if len(kept.doing) != 0 {
		t.Errorf("a read that did not panic was survived: %v", kept.doing)
	}
}

func TestReadLineLeavesADecisionThatPanicsUnread(t *testing.T) {
	t.Parallel()
	decide := func(context.Context, json.RawMessage, map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		panic("the decision broke")
	}
	var kept survivals
	got, found := ReadLine(t.Context(), decide, Request{Words: "close DEMO-4"}, kept.survive)
	if got.Writes != nil || got.Asked != nil || found != nil {
		t.Fatalf("a decision that panicked read as %+v with %v, want it unread", got, found)
	}
	if len(kept.doing) != 1 {
		t.Errorf("the survived panics are %v, want the one decision", kept.doing)
	}
}

func TestReadLineAsksNoDecisionOfAKeyOrAQuotedPhrase(t *testing.T) {
	t.Parallel()
	decide := func(context.Context, json.RawMessage, map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		t.Error("a decision was asked of words that only find")
		return nil, nil
	}
	var kept survivals
	for _, words := range []string{"DEMO-4", `"we should drop the redis fallback entirely"`, `issue titled "remove legacy auth middleware"`} {
		got, _ := ReadLine(t.Context(), decide, Request{Words: words}, kept.survive)
		if line, decided := question.FirstLine(got); line != question.LineSearch || !decided {
			t.Errorf("%s gives %s (decided %v), want search", words, line, decided)
		}
	}
}

func TestAskLineReadsAnswersThatMissAQuestionAsUnread(t *testing.T) {
	t.Parallel()
	source := scripted{yes: map[string]bool{"op:status": true, "asks": true}}
	request := Request{Words: "close DEMO-4 and say why it slipped", Project: "DEMO"}
	ask := AskLine(request)
	state, err := json.Marshal(ask.State)
	if err != nil {
		t.Fatal(err)
	}
	found, err := source.Decide(t.Context(), state, ask.Questions)
	if err != nil {
		t.Fatal(err)
	}
	found["wants"] = agentloop.Decision{Choice: question.LineDo, Probabilities: map[string]float64{question.LineDo: 0.8, question.LineAsk: 0.2}}
	found["written"] = agentloop.Decision{Choice: "asks", Probabilities: map[string]float64{"asks": 0.9, "title": 0.1}}
	if whole := ask.Read(found); whole.Writes == nil || whole.Asked == nil {
		t.Fatalf("whole answers read as %+v, want the writes and the line", whole)
	}
	delete(found, "op:status")
	if partial := ask.Read(found); partial.Writes != nil || partial.Asked == nil {
		t.Errorf("answers that miss a question of the writes read as %+v, want the writes unread and the line's own read", partial)
	}
	if words := AskLine(Request{Words: "DEMO-4"}); len(words.Questions) != 0 || !words.Read(nil).Finds {
		t.Errorf("a key asks %v, want no question and words to find", words.Questions)
	}
}

func TestTheFirstLineReadsThePageTheWordsWereTypedOn(t *testing.T) {
	t.Parallel()
	words := "make highlights cover titles too, not just the body"
	if page, _ := AskLine(Request{Words: words, Path: "/issues/DEMO-9/spec", Issue: "DEMO-9"}).State["page"].(string); page != "the page /issues/DEMO-9/spec" {
		t.Fatalf("the first line read the page as %q; want the spec of DEMO-9 that the words were typed on", page)
	}
	if page, held := AskLine(Request{Words: words}).State["page"]; held {
		t.Errorf("the first line read the page as %v for words typed on no known page; want no page", page)
	}
}
