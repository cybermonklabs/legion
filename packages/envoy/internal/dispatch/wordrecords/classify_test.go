package wordrecords

import (
	"context"
	"net/http"
	"testing"
	"time"

	// The records model speaks anthropic-messages, whose SDK a binary links by this import, as
	// cmd/dispatch does (writing_settings.go).
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRecordsClassifierClearsWordsForNonWordVerdicts(t *testing.T) {
	t.Parallel()
	for _, category := range []string{AgentQuestion, None} {
		t.Run(category, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"` + category + `","words":["misleading reader word"]}`}})
			verdict, err := recordsModel(stand).Classify(t.Context(), Input(Text{}, "", Text{Kind: "comment", Text: "A test-owned input marker."}))
			if err != nil {
				t.Fatal(err)
			}
			if verdict.Model != "stand-in-records" || verdict.Verdict != category {
				t.Fatalf("verdict = %+v", verdict)
			}
			if verdict.Words == nil || len(verdict.Words) != 0 {
				t.Fatalf("words = %#v, want a non-nil empty slice for %s", verdict.Words, category)
			}
		})
	}
}

func TestTheRecordsClassifierRetriesOnItsInjectedClock(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t,
		modeltest.Rule{Once: true, Reply: modeltest.Reply{Status: http.StatusServiceUnavailable, Text: "overloaded"}},
		modeltest.Rule{Reply: modeltest.Reply{Text: `{"verdict":"` + WordMeaning + `","words":["store"]}`}},
	)
	fake := clocktest.New(time.Unix(0, 0))
	classifier := recordsModel(stand)
	classifier.Clock = fake
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type answer struct {
		verdict Verdict
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		verdict, err := classifier.Classify(ctx, Input(Text{}, "", Text{Kind: "comment", Text: "What is a store?"}))
		done <- answer{verdict, err}
	}()
	// A provider refusal with no Retry-After waits one second before the one retry.
	fake.AwaitArmedAt(t, "the records provider retry", fake.Now().Add(time.Second))
	if n := len(stand.Requests()); n != 1 {
		t.Fatalf("the provider got %d requests before the retry's clock moved, want 1", n)
	}
	fake.Advance(time.Second)
	got := testwait.Receive(t, "the records verdict after its provider retry", done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.verdict.Model != "stand-in-records" || got.verdict.Verdict != WordMeaning ||
		len(got.verdict.Words) != 1 || got.verdict.Words[0] != "store" {
		t.Fatalf("the retried verdict = %+v, want a word question about store", got.verdict)
	}
	if n := len(stand.Requests()); n != 2 {
		t.Fatalf("the provider got %d requests, want the call and its one retry", n)
	}
}
