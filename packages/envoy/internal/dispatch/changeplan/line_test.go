//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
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
	request := Request{Words: "close DEMO-4 and say why it slipped", Page: going.Page{Project: "DEMO"}}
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
	request := Request{Words: "close DEMO-4 and say why it slipped", Page: going.Page{Project: "DEMO"}}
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

func TestTheFirstLineReadsThePageOnlyWhereItShowsADocument(t *testing.T) {
	t.Parallel()
	words := "make highlights cover titles too, not just the body"
	for _, row := range []struct {
		request Request
		page    string
	}{
		{Request{Page: going.Page{Path: "/issues/DEMO-9/spec", Issue: "DEMO-9", Project: "DEMO"}}, "the page /issues/DEMO-9/spec"},
		{Request{Page: going.Page{Path: "/issues/DEMO-9/artifacts/plan-md", Issue: "DEMO-9", Project: "DEMO"}}, "the document plan-md of issue DEMO-9"},
		{Request{Page: going.Page{Path: "/projects/DEMO/documents/style-guide", Project: "DEMO"}}, "the page /projects/DEMO/documents/style-guide"},
	} {
		row.request.Words = words
		if page, _ := AskLine(row.request).State["this_page"].(string); page != row.page {
			t.Errorf("on %s the first line read the page as %q, want %q: the document the words were typed on", row.request.Page.Path, page, row.page)
		}
	}
	for _, request := range []Request{
		{Page: going.Page{Path: "/projects/OPS/issues", Project: "OPS"}},
		{Page: going.Page{Path: "/projects/OPS", Project: "OPS"}},
		{Page: going.Page{Path: "/issues/DEMO-9", Issue: "DEMO-9", Project: "DEMO"}},
		{Page: going.Page{Path: "/projects/DEMO/documents", Project: "DEMO"}},
		{Page: going.Page{Path: "/agents"}},
		{Page: going.Page{Path: "/"}},
		{},
	} {
		request.Words = "Alert: disk use over 90 percent on the backup host"
		without := request
		without.Page.Path = ""
		got, want := AskLine(request).State, AskLine(without).State
		if page, held := got["this_page"]; held {
			t.Errorf("on %q the first line read the page as %v, want no page: it shows no document", request.Page.Path, page)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("on %q the first line's state is %v, want %v: a page that shows no document is asked as the bounds were set", request.Page.Path, got, want)
		}
	}
}

func TestTheFirstLineGivesTheDocumentPageAfterTheWords(t *testing.T) {
	t.Parallel()
	request := Request{Words: "add the label pdf to this issue", Page: going.Page{Path: "/issues/DEMO-9/spec", Issue: "DEMO-9", Project: "DEMO"}}
	state, err := json.Marshal(AskLine(request).State)
	if err != nil {
		t.Fatal(err)
	}
	words, page := strings.Index(string(state), `"request":`), strings.Index(string(state), "the page /issues/DEMO-9/spec")
	if words < 0 || page < 0 || page < words {
		t.Errorf("the first line's state is %s, want the page after the words: a page before them weakens the other questions of the decision", state)
	}
}

func TestTheFirstLineNamesTheIssueOfItsPageAfterTheWords(t *testing.T) {
	t.Parallel()
	for _, request := range []Request{
		{Words: "make this depend on DEMO-3", Page: going.Page{Path: "/issues/DEMO-9", Issue: "DEMO-9", Project: "DEMO"}},
		{Words: "make this depend on DEMO-3", Page: going.Page{Path: "/issues/DEMO-9/children", Issue: "DEMO-9", Project: "DEMO"}},
	} {
		ask := AskLine(request)
		if issue := ask.State["this_issue"]; issue != "DEMO-9" {
			t.Errorf("on %s the first line's state names the issue %v, want DEMO-9: words such as this or it mean the issue of the page", request.Page.Path, issue)
		}
		state, err := json.Marshal(ask.State)
		if err != nil {
			t.Fatal(err)
		}
		if words, issue := strings.Index(string(state), `"request":`), strings.Index(string(state), `"this_issue":`); words < 0 || issue < words {
			t.Errorf("on %s the first line's state is %s, want the issue after the words", request.Page.Path, state)
		}
	}
	for _, request := range []Request{
		{Words: "make this depend on DEMO-3", Page: going.Page{Path: "/projects/DEMO", Project: "DEMO"}},
		{Words: "make this depend on DEMO-3", Page: going.Page{Path: "/issues/DEMO-9/spec", Issue: "DEMO-9", Project: "DEMO"}},
		{Words: "make this depend on DEMO-3", Page: going.Page{Path: "/"}},
	} {
		if issue, held := AskLine(request).State["this_issue"]; held {
			t.Errorf("on %s the first line's state names the issue %v, want none: the page shows no issue, or a document whose page words name it", request.Page.Path, issue)
		}
	}
}
