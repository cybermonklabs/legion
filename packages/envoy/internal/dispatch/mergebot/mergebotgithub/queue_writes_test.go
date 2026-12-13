package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func TestQueueWritesUseExpectedHeadAndRejectMismatch(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprint(mismatch), func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/graphql" || r.Header.Get("Authorization") != "Bearer queue-write-token" {
					t.Errorf("wrong queue request: %s %s", r.URL, r.Header.Get("Authorization"))
				}
				var request struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if !strings.Contains(request.Query, "enqueuePullRequest") || !strings.Contains(request.Query, "expectedHeadOid") || request.Variables["head"] != head || request.Variables["id"] != "PR_7" {
					t.Errorf("wrong enqueue body: %+v", request)
				}
				answerHead := head
				if mismatch {
					answerHead = other
				}
				_, _ = fmt.Fprintf(w, `{"data":{"enqueuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"number":7,"headRefOid":%q}}}}}`, answerHead)
			})
			writer, ok := any(mergebotgithub.NewLandWrites(client, nil)).(interface {
				Enqueue(context.Context, string, string, string, string) (int, error)
			})
			if !ok {
				t.Fatal("queue writer has no enqueue operation")
			}
			position, err := writer.Enqueue(t.Context(), repo, "PR_7", head, "intent")
			if mismatch && err == nil {
				t.Fatal("accepted a response at the wrong head")
			}
			if !mismatch && (err != nil || position != 1) {
				t.Fatalf("enqueue = %d, %v", position, err)
			}
		})
	}
}

func TestQueueWritesDequeueAndRejectGraphQLError(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprint(refused), func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if r.URL.Path != "/graphql" || r.Header.Get("Authorization") != "Bearer queue-write-token" || !strings.Contains(request.Query, "dequeuePullRequest") || request.Variables["id"] != "PR_7" {
					t.Errorf("wrong dequeue request: %s %+v", r.URL, request)
				}
				if refused {
					_, _ = fmt.Fprint(w, `{"errors":[{"message":"refused"}]}`)
					return
				}
				_, _ = fmt.Fprintf(w, `{"data":{"dequeuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"number":7,"headRefOid":%q}}}}}`, head)
			})
			writer, ok := any(mergebotgithub.NewLandWrites(client, nil)).(interface {
				Dequeue(context.Context, string, string, string, string) (int, error)
			})
			if !ok {
				t.Fatal("queue writer has no dequeue operation")
			}
			position, err := writer.Dequeue(t.Context(), repo, "PR_7", head, "intent")
			if refused && err == nil {
				t.Fatal("accepted a GraphQL refusal")
			}
			if !refused && (err != nil || position != 1) {
				t.Fatalf("dequeue = %d, %v", position, err)
			}
		})
	}
}
