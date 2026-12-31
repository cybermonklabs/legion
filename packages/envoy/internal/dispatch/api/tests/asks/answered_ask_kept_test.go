//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	keptAskQuestion = "Which name do we ship?"
	keptAskAnswer   = "Ship the name we have."
	keptAskContext  = "Context.\n"
)

func TestAnAgentCannotDropAnAnsweredAsk(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)
	personalToken := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	writes := []struct {
		name    string
		path    func(issueKey, artifactID string) string
		body    map[string]any
		upload  bool
		refusal string
		taken   int
		holds   string
	}{
		{
			name:    "an edit that drops the block",
			path:    func(_, artifactID string) string { return "/api/v1/artifacts/" + artifactID + "/edits" },
			body:    map[string]any{"ops": []map[string]any{{"op": "delete", "block": "chosen"}}},
			refusal: "an agent cannot remove its ask block %s from this document",
			taken:   http.StatusOK,
			holds:   keptAskContext,
		},
		{
			name:    "a whole-document replacement that leaves the block out",
			path:    func(issueKey, _ string) string { return "/api/v1/issues/" + issueKey + "/artifacts" },
			body:    map[string]any{"name": "spec.md", "content": keptAskContext},
			upload:  true,
			refusal: "an agent cannot remove its ask block %s from this document",
			taken:   http.StatusCreated,
			holds:   keptAskContext,
		},
		{
			name: "a retype of the block",
			path: func(_, artifactID string) string { return "/api/v1/artifacts/" + artifactID + "/edits" },
			body: map[string]any{"ops": []map[string]any{{
				"op": "retype", "block": "chosen", "type": "callout", "attributes": map[string]any{"kind": "note", "title": "Old choice"},
			}}},
			refusal: "an agent cannot retype its ask block %s to callout",
			taken:   http.StatusOK,
			holds:   `:::callout{#chosen kind="note" title="Old choice"}`,
		},
	}
	people := []struct {
		name string
		send func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"at a browser", func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		}},
		{"through their own token", func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, handler, http.MethodPost, path, body, personalToken)
		}},
	}
	index := 0
	for _, write := range writes {
		for _, person := range people {
			project := fmt.Sprintf("KP%c", 'A'+index)
			index++
			t.Run(write.name+" "+person.name, func(t *testing.T) {
				original := keptAskContext + "\n" +
					":::ask{#chosen urgency=\"high\" multiple=\"false\"}\n" + keptAskQuestion + "\n\n- Keep: The name we have.\n- Change: A new one.\n:::\n"
				issue := apitest.CreateInteractionIssue(t, handler, project, "An answered decision", original)
				askID := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"chosen": keptAskQuestion})["chosen"]
				apitest.AnswerDecisionBlock(t, handler, askID, "alice", []string{"Keep"}, keptAskAnswer, nil)
				testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 1, 1)
				path := write.path(issue.Key, issue.PrimaryArtifactID)
				body := map[string]any{"actor": apitest.SessionActor()}
				for name, value := range write.body {
					body[name] = value
				}
				if write.upload {
					body["precondition"] = apitest.UploadBase(t, handler, issue.PrimaryArtifactID)
				}

				before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
				requireAnswerInSpec(t, handler, issue.PrimaryArtifactID, "before the agent's "+write.name)
				versions := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))
				refused := apitest.SessionRequest(t, handler, http.MethodPost, path, body)
				if refused.Code != http.StatusConflict {
					t.Fatalf("the agent's %s was not refused: status=%d body=%s, want 409 %s", write.name, refused.Code, refused.Body.String(), apicode.AnsweredAskKept.V1Name())
				}
				want := fmt.Sprintf("ask dispatch://%s/ask/%s, asking %q, is answered; ", issue.Key, askID, keptAskQuestion) +
					fmt.Sprintf(write.refusal, "dispatch://"+issue.Key+"/spec#b-chosen")
				if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, refused); refusal.Code != apicode.AnsweredAskKept.V1Name() || refusal.Error != want {
					t.Fatalf("the agent's %s was refused %#v, want %s saying\n%s", write.name, refusal, apicode.AnsweredAskKept.V1Name(), want)
				}
				if after := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); after != versions {
					t.Fatalf("the agent's refused %s left the document %d versions, want the %d it had", write.name, after, versions)
				}
				after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
				if after != before {
					t.Fatalf("the agent's refused %s changed the spec to %q, want it as it was, %q", write.name, after, before)
				}
				requireAnswerInSpec(t, handler, issue.PrimaryArtifactID, "after the agent's refused "+write.name)
				if ask := testserver.ReadBlockAsk(t, handler, askID); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" {
					t.Fatalf("the ask after the agent's refused %s = state %q answer %#v, want alice's answer", write.name, ask.State, ask.Answer)
				}
				if held := removalsOfAsk(t, database, askID); len(held) != 0 {
					t.Fatalf("the agent's refused %s left the removals %+v on the ask's node, want none", write.name, held)
				}

				taken := person.send(t, path, body)
				if taken.Code != write.taken {
					t.Fatalf("the person's %s %s: status=%d body=%s, want %d", write.name, person.name, taken.Code, taken.Body.String(), write.taken)
				}
				spec := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
				if strings.Contains(spec, ":::ask{#chosen") || !strings.Contains(spec, write.holds) {
					t.Fatalf("the spec after the person's %s %s = %q, want no ask block chosen and %q", write.name, person.name, spec, write.holds)
				}
				if held := removalsOfAsk(t, database, askID); len(held) != 1 || !held[0].Asserted ||
					held[0].ToKind != graphstore.KindPerson || held[0].ToID != "alice" {
					t.Fatalf("the person's %s %s left the removals %+v on the ask's node, want one asserted to alice", write.name, person.name, held)
				}

				back := person.send(t, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
					"actor": apitest.SessionActor(), "name": "spec.md", "content": original,
					"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
				})
				if back.Code != http.StatusCreated {
					t.Fatalf("the person's upload of the ask's block back: status=%d body=%s", back.Code, back.Body.String())
				}
				testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
				held := removalsOfAsk(t, database, askID)
				if len(held) != 2 || held[1].Asserted || held[1].ToID != "alice" {
					t.Fatalf("with the ask's block back in the spec, its node holds the removals %+v, want alice's retracted", held)
				}
			})
		}
	}
}

func removalsOfAsk(t *testing.T, database *store.Store, askID string) []graphstore.Tuple {
	t.Helper()
	held, err := graphstore.History(context.Background(), database.Pool, graphstore.KindAsk, askID, graphstore.TupleRemovedBy)
	if err != nil {
		t.Fatalf("read the removals of ask %s: %v", askID, err)
	}
	return held
}

func requireAnswerInSpec(t *testing.T, handler http.Handler, spec, when string) {
	t.Helper()
	text := apitest.AgentText(t, handler, spec)
	for _, want := range []string{`:::ask{#chosen `, `#chosen state="answered" answered_by="alice"`, ` answer="` + keptAskAnswer + `"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("the spec %s = %q, want its ask block chosen answered, holding %s", when, text, want)
		}
	}
}
