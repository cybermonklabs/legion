//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARepeatedAcceptAnswersTheSameSentence(t *testing.T) {
	t.Parallel()
	_, handler, _ := testserver.BrowserDocumentService(t)
	for _, address := range []struct {
		name, project, method, path string
		body                        map[string]any
	}{
		{"v1", "ONE", http.MethodPost, "/api/v1/comments/%s/accept", map[string]any{}},
		{"v2", "TWO", http.MethodPut, "/api/v2/comments/%s/state", map[string]any{"state": "accepted"}},
	} {
		t.Run(address.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, address.project, "A repeated accept", "Ana rests. The deploy runs on Friday.\n")
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "Monday is free.", "anchor": map[string]any{"artifact": "spec", "quote": "Friday"},
				"suggestion": map[string]string{"replace_with": "Monday"},
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("suggest: status=%d body=%s", created.Code, created.Body.String())
			}
			target := fmt.Sprintf(address.path, apitest.DecodeBody[model.Comment](t, created).ID)
			for repeat, send := range []string{"the accept", "its repeat under the same key"} {
				answered := apitest.KeyedRequest(t, handler, address.method, target, address.body, "alice", "accept-"+address.name)
				if answered.Code != http.StatusOK {
					t.Fatalf("%s: status=%d body=%s", send, answered.Code, answered.Body.String())
				}
				if replayed := apitest.Replayed(answered); replayed != (repeat == 1) {
					t.Errorf("%s was answered from its key: %v", send, replayed)
				}
				answer := apitest.DecodeBody[map[string]json.RawMessage](t, answered)
				if sentence, before := string(answer["sentence"]), string(answer["before_version"]); sentence != `"The deploy runs on Monday."` || before != `{"number":1,"exact":true}` {
					t.Errorf("%s answered the sentence %s and the version %s from before, want the changed sentence and version 1", send, sentence, before)
				}
			}
		})
	}
}
