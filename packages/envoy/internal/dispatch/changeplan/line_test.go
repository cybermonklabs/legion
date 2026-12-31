package changeplan

import (
	"context"
	"encoding/json"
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

func TestReadLineReadsWhatTheWordsWriteAndWhatTheyWantAtOnce(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{})
	source := scripted{yes: map[string]bool{"op:status": true, "asks": true}}
	decide := func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		if _, asks := questions["asks"]; !asks {
			<-asked
			return source.Decide(ctx, state, questions)
		}
		close(asked)
		found, err := source.Decide(ctx, state, questions)
		found["wants"] = agentloop.Decision{Choice: question.LineDo, Probabilities: map[string]float64{question.LineDo: 0.8, question.LineAsk: 0.2}}
		found["written"] = agentloop.Decision{Choice: "asks", Probabilities: map[string]float64{"asks": 0.9, "title": 0.1}}
		return found, err
	}
	var kept survivals
	got := ReadLine(t.Context(), decide, Request{Words: "close DEMO-4 and say why it slipped", Project: "DEMO"}, kept.survive)
	if got.Writes == nil || *got.Writes != (question.Writes{Change: true}) || got.Asked == nil || got.Asked.Wants[question.LineDo] != 0.8 || !got.Asked.Asks {
		t.Fatalf("the words read as %+v, want a change that wants do and asks", got)
	}
	if line, decided := question.FirstLine(got); line != question.LineDo || !decided {
		t.Errorf("the first line is %s (decided %v), want do", line, decided)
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
	got := ReadLine(t.Context(), decide, Request{Words: "close DEMO-4"}, kept.survive)
	if got.Writes != nil || got.Asked != nil {
		t.Fatalf("two decisions that panicked read as %+v, want both unread", got)
	}
	if len(kept.doing) != 2 {
		t.Errorf("the survived panics are %v, want both decisions", kept.doing)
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
		got := ReadLine(t.Context(), decide, Request{Words: words}, kept.survive)
		if line, decided := question.FirstLine(got); line != question.LineSearch || !decided {
			t.Errorf("%s gives %s (decided %v), want search", words, line, decided)
		}
	}
}

func TestAskLineReadsInOneDecisionWhatReadLineReadsInTwo(t *testing.T) {
	t.Parallel()
	source := scripted{yes: map[string]bool{"op:status": true, "asks": true}}
	decide := func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		found, err := source.Decide(ctx, state, questions)
		if _, asks := questions["wants"]; asks {
			found["wants"] = agentloop.Decision{Choice: question.LineDo, Probabilities: map[string]float64{question.LineDo: 0.8, question.LineAsk: 0.2}}
			found["written"] = agentloop.Decision{Choice: "asks", Probabilities: map[string]float64{"asks": 0.9, "title": 0.1}}
		}
		return found, err
	}
	request := Request{Words: "close DEMO-4 and say why it slipped", Project: "DEMO"}
	var kept survivals
	apart := ReadLine(t.Context(), decide, request, kept.survive)
	ask := AskLine(request)
	state, err := json.Marshal(ask.State)
	if err != nil {
		t.Fatal(err)
	}
	found, err := decide(t.Context(), state, ask.Questions)
	if err != nil {
		t.Fatal(err)
	}
	together := ask.Read(found)
	if together.Writes == nil || apart.Writes == nil || *together.Writes != *apart.Writes || together.Asked == nil || apart.Asked == nil ||
		together.Asked.Wants[question.LineDo] != apart.Asked.Wants[question.LineDo] || together.Asked.Asks != apart.Asked.Asks {
		t.Fatalf("one decision reads %+v, want what two read: %+v", together, apart)
	}
	if ask.State["request"] != request.Words || ask.State["this_project"] != "DEMO" {
		t.Errorf("the line's state is %v, want the words and the page's project", ask.State)
	}
	delete(found, "op:status")
	if partial := ask.Read(found); partial.Writes != nil || partial.Asked == nil {
		t.Errorf("answers that miss a question of the writes read as %+v, want the writes unread and the line's own read", partial)
	}
	if words := AskLine(Request{Words: "DEMO-4"}); len(words.Questions) != 0 || !words.Read(nil).Finds {
		t.Errorf("a key asks %v, want no question and words to find", words.Questions)
	}
}
