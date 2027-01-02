package refs

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOptionsOfOneAskStayQuickAgainstManyQuestions(t *testing.T) {
	t.Parallel()
	named := map[string]text.Ref{}
	for i := range 20_500 {
		name := fmt.Sprintf("1a2b3c4d-%05d", i)
		if i < 500 {
			name = fmt.Sprintf("q%d", i)
		}
		named[name] = text.Ref{Kind: "ask", IssueKey: "CORE-1", ID: name}
	}
	questions := mentions.NewQuestions(named)
	parts := make([]itemblocks.Block, 3_000)
	ids, texts := make([]string, len(parts)), make([]string, len(parts))
	for i := range parts {
		parts[i].Text = fmt.Sprintf("#ffff%04d", i)
		ids[i], texts[i] = fmt.Sprintf("part%d", i), parts[i].Text
	}
	within := func(t *testing.T, work func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); work() }()
		if _, ended := testwait.Within(done, store.IdleTransactionTimeout); !ended {
			t.Fatalf("%d options against %d questions take longer than the %s that a transaction may sit idle", len(parts), len(named), store.IdleTransactionTimeout)
		}
	}

	t.Run("the check", func(t *testing.T) {
		t.Parallel()
		change := ScopeChange{changed: questions}
		within(t, func() {
			if reached, err := change.reachesAny(t.Context(), nil, texts, text.Origins{}); err != nil || reached {
				t.Error("no option names a changed question, and the answer is yes")
			}
			if reached, err := change.reachesAny(t.Context(), nil, append(texts[:len(texts):len(texts)], "#q499"), text.Origins{}); err != nil || !reached {
				t.Error("the last option names a changed question, and the answer is no")
			}
		})
	})
	t.Run("the indexing", func(t *testing.T) {
		t.Parallel()
		reader := &Reader{kind: string(ItemAsk), source: &sourceReads{asked: true, questions: questions}}
		linked := append(parts[:len(parts):len(parts)], itemblocks.Block{Text: "#q498"}, itemblocks.Block{Type: AskAnswerPart, Text: "#q499"})
		within(t, func() {
			pairs, err := askPartPairs(linked, append(ids[:len(ids):len(ids)], "option", "answer"), AskText{}, reader, reader.writtenBy(model.Actor{Kind: "user", ID: "alice"}))
			if err != nil || len(pairs) != 2 {
				t.Errorf("the parts hold %d links (%v), want the option's and the answer's: %#v", len(pairs), err, pairs)
			}
		})
	})
}
