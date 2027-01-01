package changeplan

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
)

func TestReadWantsReadsTheWordsWithThePlansOwnOperationQuestions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		words string
		yes   map[string]bool
		want  Wants
	}{
		{"close DEMO-4", map[string]bool{"op:status": true}, Wants{Change: true}},
		{"a new bug for the csv cut", map[string]bool{"op:create": true}, Wants{Create: true}},
		{"post a comment on DEMO-4 that it is fixed", map[string]bool{"beyond": true}, Wants{Change: true}},
		{"draft a release note for DEMO-4", map[string]bool{"beyond": true, question.Drafts: true}, Wants{}},
		{"csv export", nil, Wants{}},
	} {
		var asked []string
		source := scripted{yes: row.yes}
		decide := func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
			for id := range questions {
				asked = append(asked, id)
			}
			return source.Decide(ctx, state, questions)
		}
		got, err := ReadWants(t.Context(), decide, Request{Words: row.words, Page: going.Page{Project: "DEMO"}})
		if err != nil {
			t.Fatal(err)
		}
		if got != row.want {
			t.Errorf("%q reads as %+v, want %+v", row.words, got, row.want)
		}
		for _, operation := range operations {
			if operation.id != "claim" && operation.id != "release" && !strings.Contains(strings.Join(asked, " "), "op:"+operation.id) {
				t.Errorf("%q was not asked the plan's question op:%s; it was asked %v", row.words, operation.id, asked)
			}
		}
	}
}
