package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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
				_, _ = fmt.Fprintf(w, `{"data":{"enqueuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, answerHead)
			})
			writer, ok := any(mergebotgithub.NewLandWrites(client, client, nil)).(interface {
				Enqueue(context.Context, string, string, string, string, bool) (int, error)
			})
			if !ok {
				t.Fatal("queue writer has no enqueue operation")
			}
			position, err := writer.Enqueue(t.Context(), repo, "PR_7", head, "intent", false)
			if mismatch && err == nil {
				t.Fatal("accepted a response at the wrong head")
			}
			if !mismatch && (err != nil || position != 1) {
				t.Fatalf("enqueue = %d, %v", position, err)
			}
		})
	}
}

// GitHub refuses an App token's enqueuePullRequest of a pull request that changes a file under
// .github/workflows/ unless the token holds Workflows write, answering UNPROCESSABLE. So an enqueue
// the caller marks as a possible workflow change carries a token with Workflows write; the stand-in
// refuses the entry made with any other token, as GitHub does.
func TestAWorkflowChangeIsEnqueuedWithWorkflowsWrite(t *testing.T) {
	const refused = `{"data":{"enqueuePullRequest":null},"errors":[{"type":"UNPROCESSABLE","message":"Pull request refusing to allow a GitHub App to create or update workflow ` + "`.github/workflows/ci.yaml`" + ` without ` + "`workflows`" + ` permission"}]}`
	for _, workflows := range []bool{true, false} {
		t.Run(fmt.Sprint(workflows), func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer queue-workflows-token" {
					_, _ = fmt.Fprint(w, refused)
					return
				}
				_, _ = fmt.Fprintf(w, `{"data":{"enqueuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, head)
			})
			position, err := mergebotgithub.NewLandWrites(client, client, nil).Enqueue(t.Context(), repo, "PR_7", head, "intent", workflows)
			var refusal *mergebot.QueueRefusal
			if workflows && (err != nil || position != 1) || !workflows && !errors.As(err, &refusal) {
				t.Fatalf("enqueue of a workflow change asked with workflows=%t answered %d, %v", workflows, position, err)
			}
		})
	}
}

func TestQueueWritesDequeueAndRejectAnotherAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		refused      bool
	}{
		{"accepted", fmt.Sprintf(`{"data":{"dequeuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, head), false},
		{"unprocessable", `{"errors":[{"type":"UNPROCESSABLE","message":"refused"}]}`, true},
		{"other-pull", fmt.Sprintf(`{"data":{"dequeuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"id":"PR_8","number":8,"headRefOid":%q}}}}}`, head), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				_, _ = fmt.Fprint(w, tc.answer)
			})
			position, err := mergebotgithub.NewLandWrites(client, client, nil).Dequeue(t.Context(), repo, "PR_7", head, "intent")
			var refusal *mergebot.QueueRefusal
			if tc.refused != errors.As(err, &refusal) || !tc.refused && (err != nil || position != 1) {
				t.Fatalf("dequeue = %d, %v; want a refusal: %t", position, err, tc.refused)
			}
		})
	}
}

// noLimits is a shared limit store that holds no limit, so the client records what GitHub
// answers and returns a rate-limited answer as *githubapp.RateLimitError beside its body.
type noLimits struct{}

func (noLimits) Wait(context.Context, string) (time.Duration, time.Time, error) {
	return 0, time.Time{}, nil
}
func (noLimits) Record(context.Context, string, time.Duration) error { return nil }
func (noLimits) Strike(context.Context, string, time.Duration) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, nil
}

// A refusal discards a tested group, so only an answer that proves GitHub did not apply the
// mutation is one; every other answer leaves the outcome to the timeline.
func TestQueueWritesRefuseOnlyOnGitHubsRefusal(t *testing.T) {
	const rateLimited = `{"data":{"enqueuePullRequest":null},"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 7."}]}`
	for _, tc := range []struct {
		name    string
		status  int
		answer  string
		limits  bool
		refused bool
	}{
		{"unprocessable", http.StatusOK, `{"data":{"enqueuePullRequest":null},"errors":[{"type":"UNPROCESSABLE","message":"Pull request is not in a mergeable state"}]}`, false, true},
		{"not-found", http.StatusOK, `{"data":{"enqueuePullRequest":null},"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a node with the global id of 'PR_7'"}]}`, false, true},
		{"forbidden", http.StatusOK, `{"data":{"enqueuePullRequest":null},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`, false, true},
		{"wrong-head", http.StatusOK, fmt.Sprintf(`{"data":{"enqueuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, other), false, true},
		{"other-pull", http.StatusOK, fmt.Sprintf(`{"data":{"enqueuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"id":"PR_8","number":8,"headRefOid":%q}}}}}`, head), false, true},
		{"bad-request", http.StatusUnprocessableEntity, `{"message":"Validation Failed"}`, false, true},
		{"rate-limited", http.StatusOK, rateLimited, false, false},
		{"rate-limited-recorded", http.StatusOK, rateLimited, true, false},
		{"something-went-wrong", http.StatusOK, `{"data":{"enqueuePullRequest":null},"errors":[{"message":"Something went wrong while executing your query. Please include ` + "`AB12:3456`" + ` when reporting this issue."}]}`, false, false},
		{"refusal-beside-unknown", http.StatusOK, `{"data":{"enqueuePullRequest":null},"errors":[{"type":"UNPROCESSABLE","message":"Pull request is not in a mergeable state"},{"message":"Something went wrong while executing your query."}]}`, false, false},
		{"secondary-limit", http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`, false, false},
		{"too-many", http.StatusTooManyRequests, `{"message":"Too many requests"}`, false, false},
		{"unreadable", http.StatusOK, `{"data":{"enqueuePullRequest":`, false, false},
		{"no-data", http.StatusOK, `{}`, false, false},
		{"no-payload", http.StatusOK, `{"data":{"enqueuePullRequest":null}}`, false, false},
		{"no-entry", http.StatusOK, `{"data":{"enqueuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":null}}}`, false, false},
		{"other-intent", http.StatusOK, fmt.Sprintf(`{"data":{"enqueuePullRequest":{"clientMutationId":"another","mergeQueueEntry":{"position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, head), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.answer)
			}
			var options []githubapp.Option
			if tc.limits {
				options = append(options, githubapp.WithLimits(noLimits{}))
			}
			client := landClient(t, handle, options...)
			_, err := mergebotgithub.NewLandWrites(client, client, nil).Enqueue(t.Context(), repo, "PR_7", head, "intent", false)
			var refusal *mergebot.QueueRefusal
			if err == nil || errors.As(err, &refusal) != tc.refused {
				t.Fatalf("enqueue answered %v; want an error that is a refusal: %t", err, tc.refused)
			}
		})
	}
}
