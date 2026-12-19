package reviewer

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

// TestCPromptWritesTheRequestBodiesOfARewriteWithoutInstructions is check c-prompt's comparison
// (dispatch://INFRA-8756/verification#c-prompt). It writes, into the directory C_PROMPT_OUT names,
// the body of each request the modeltest stand-in gets for a Rewrite of askRecord under
// DefaultRules without instructions: one call with no writer's answer and one with an answer, as a
// refine makes, on a Chat Completions deployment and on an Anthropic Messages service. Each body
// holds the system prompt, the user message and the reply schema. The test is the same at the head
// and at the merge base, except for the instructions argument that Rewrite takes at the head.
func TestCPromptWritesTheRequestBodiesOfARewriteWithoutInstructions(t *testing.T) {
	dir := os.Getenv("C_PROMPT_OUT")
	if dir == "" {
		t.Skip("C_PROMPT_OUT names no directory to write the request bodies in")
	}
	question, err := RewriteQuestion("a-1", askRecord().Text)
	if err != nil {
		t.Fatal(err)
	}
	calls := []struct {
		name   string
		answer Answer
	}{
		{"first", Answer{}},
		{"refine", Answer{Question: question, Text: "The node is the test server. Its first call fails."}},
	}
	for _, provider := range []struct {
		name  string
		model func(url, id string) Model
	}{{"chat", chatModel}, {"anthropic", anthropicModel}} {
		stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: rewriteReply(t, keptRewrite())}})
		for _, call := range calls {
			if _, err := Rewrite(t.Context(), provider.model(stand.URL, "rewriter"), DefaultRules, askRecord(), call.answer, "", nil); err != nil {
				t.Fatalf("%s, %s call: %v", provider.name, call.name, err)
			}
		}
		requests := stand.Requests()
		if len(requests) != len(calls) {
			t.Fatalf("%s: the stand-in got %d requests, want %d", provider.name, len(requests), len(calls))
		}
		for i, request := range requests {
			path := filepath.Join(dir, fmt.Sprintf("%s-%s.json", provider.name, calls[i].name))
			if err := os.WriteFile(path, request.Body, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("wrote %s: %d bytes", path, len(request.Body))
		}
	}
}
