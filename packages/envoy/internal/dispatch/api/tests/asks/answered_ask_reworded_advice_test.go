//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

// If this test fails because it is brittle, delete it.
func TestAnAgentsEditAnswersWithTheAnsweredAskWhoseWordsComeBack(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)
	document := "Context.\n\n:::ask{#chosen urgency=\"high\" multiple=\"false\"}\nWhich **name** do we ship?\n\n- Keep: The name we have.\n- Change: A new one.\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "REV", "An answered decision", document)
	for owner, artifact := range map[string]string{
		"an issue's document":  issue.PrimaryArtifactID,
		"a project's document": testserver.UploadProjectDocument(t, handler, "REV", "names.md", document),
	} {
		t.Run(owner, func(t *testing.T) {
			testserver.AwaitSettled(t, database, artifact)
			var ask string
			if err := database.Pool.QueryRow(context.Background(),
				`select id::text from asks where block_artifact_id = $1 and block_id = 'chosen'`, artifact).Scan(&ask); err != nil {
				t.Fatalf("read the block's ask: %v", err)
			}
			apitest.AnswerDecisionBlock(t, handler, ask, "alice", []string{"Keep"}, keptAskAnswer, nil)
			testserver.AwaitSettled(t, database, artifact)
			decided := testserver.DocumentMarkdown(t, handler, artifact)
			for _, edit := range []struct {
				name, find, with string
				person           bool
				reverting        []displaymodel.AdviceAsk
				settled          string
			}{
				{
					name: "an agent's edit of the question", find: "do we ship", with: "do we drop",
					reverting: []displaymodel.AdviceAsk{{ID: ask, Question: keptAskQuestion}}, settled: decided,
				},
				{name: "a person's edit of the question", find: "do we ship", with: "do we drop", person: true, settled: decided},
				{
					name: "an agent's edit elsewhere", find: "Context.", with: "Background.",
					settled: strings.Replace(decided, "Context.", "Background.", 1),
				},
			} {
				path := "/api/v1/artifacts/" + artifact + "/edits"
				body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": edit.find, "with": edit.with}}}
				var answer *httptest.ResponseRecorder
				if edit.person {
					answer = apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
				} else {
					body["actor"] = apitest.SessionActor()
					answer = apitest.SessionRequest(t, handler, http.MethodPost, path, body)
				}
				if answer.Code != http.StatusOK {
					t.Fatalf("%s: status=%d body=%s, want it taken", edit.name, answer.Code, answer.Body.String())
				}
				advice := apitest.DecodeBody[struct {
					Advice struct {
						Reverting []displaymodel.AdviceAsk `json:"answered_asks_reverting"`
					} `json:"advice"`
				}](t, answer).Advice
				if !slices.Equal(advice.Reverting, edit.reverting) {
					t.Errorf("%s: the answer names the asks %+v, want %+v", edit.name, advice.Reverting, edit.reverting)
				}
				testserver.AwaitSettled(t, database, artifact)
				if settled := testserver.DocumentMarkdown(t, handler, artifact); settled != edit.settled {
					t.Errorf("%s: the document settled as\n%s\nwant\n%s", edit.name, settled, edit.settled)
				}
			}
		})
	}
}
