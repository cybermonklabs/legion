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

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func TestQueueWritesUseExpectedHeadAndRejectMismatch(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprint(mismatch), func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/graphql" || r.Header.Get("Authorization") != "Bearer "+placeholder(brokertokens.GITHUB_MERGE_BOT_QUEUE) {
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
				_, _ = fmt.Fprintf(w, `{"data":{"enqueuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"id":"MQE_1","enqueuedAt":"2026-12-17T18:00:01Z","position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, answerHead)
			})
			entry, err := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{}).Enqueue(t.Context(), repo, "PR_7", head, "intent", false)
			if mismatch && err == nil {
				t.Fatal("accepted a response at the wrong head")
			}
			if want := (mergebot.QueueEntry{Head: head, Position: 1, ID: "MQE_1", EnqueuedAt: time.Date(2026, 12, 17, 18, 0, 1, 0, time.UTC)}); !mismatch && (err != nil || entry != want) {
				t.Fatalf("enqueue = %+v, %v; want %+v", entry, err, want)
			}
		})
	}
}

// An entry that changes a workflow file is entered with GITHUB_MERGE_BOT_QUEUE_WORKFLOWS, whose
// token GitHub requires of it, and every other queue write with GITHUB_MERGE_BOT_QUEUE: an entry
// that changes none, and every removal, which writes no ref.
func TestQueueWritesTakeTheQueueProfileOfTheirEntry(t *testing.T) {
	for _, row := range []struct {
		name      string
		dequeue   bool
		workflows bool
		profile   string
	}{
		{"an entry that changes no workflow", false, false, brokertokens.GITHUB_MERGE_BOT_QUEUE},
		{"an entry that changes a workflow", false, true, brokertokens.GITHUB_MERGE_BOT_QUEUE_WORKFLOWS},
		{"a removal", true, false, brokertokens.GITHUB_MERGE_BOT_QUEUE},
	} {
		t.Run(row.name, func(t *testing.T) {
			var sent string
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				sent = r.Header.Get("Authorization")
				operation := "enqueuePullRequest"
				if row.dequeue {
					operation = "dequeuePullRequest"
				}
				_, _ = fmt.Fprintf(w, `{"data":{%q:{"clientMutationId":"intent","mergeQueueEntry":{"id":"MQE_1","enqueuedAt":"2026-12-17T18:00:01Z","position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, operation, head)
			})
			grants := &brokerGrants{}
			writes := mergebotgithub.NewLandWrites(client, nil, grants)
			var err error
			if row.dequeue {
				_, err = writes.Dequeue(t.Context(), repo, "PR_7", head, "intent")
			} else {
				_, err = writes.Enqueue(t.Context(), repo, "PR_7", head, "intent", row.workflows)
			}
			if err != nil || len(grants.asked) != 1 || grants.asked[0] != row.profile || sent != "Bearer "+placeholder(row.profile) {
				t.Fatalf("write asked for %v and sent %q (error %v); want %s's grant and its placeholder", grants.asked, sent, err, row.profile)
			}
		})
	}
}

func TestQueueWritesDequeueAndRejectAnotherAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		refused      bool
	}{
		{"accepted", fmt.Sprintf(`{"data":{"dequeuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"id":"MQE_2","enqueuedAt":"2026-12-17T18:00:02Z","position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, head), false},
		{"unprocessable", `{"errors":[{"type":"UNPROCESSABLE","message":"refused"}]}`, true},
		{"other-pull", fmt.Sprintf(`{"data":{"dequeuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"id":"MQE_2","enqueuedAt":"2026-12-17T18:00:02Z","position":1,"pullRequest":{"id":"PR_8","number":8,"headRefOid":%q}}}}}`, head), true},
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
				if r.URL.Path != "/graphql" || r.Header.Get("Authorization") != "Bearer "+placeholder(brokertokens.GITHUB_MERGE_BOT_QUEUE) || !strings.Contains(request.Query, "dequeuePullRequest") || request.Variables["id"] != "PR_7" {
					t.Errorf("wrong dequeue request: %s %+v", r.URL, request)
				}
				_, _ = fmt.Fprint(w, tc.answer)
			})
			entry, err := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{}).Dequeue(t.Context(), repo, "PR_7", head, "intent")
			var refusal *mergebot.QueueRefusal
			if tc.refused != errors.As(err, &refusal) || !tc.refused && (err != nil || entry.ID != "MQE_2" || entry.Position != 1) {
				t.Fatalf("dequeue = %+v, %v; want a refusal: %t", entry, err, tc.refused)
			}
		})
	}
}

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
		{"no-entry-identity", http.StatusOK, fmt.Sprintf(`{"data":{"enqueuePullRequest":{"clientMutationId":"intent","mergeQueueEntry":{"position":1,"pullRequest":{"id":"PR_7","number":7,"headRefOid":%q}}}}}`, head), false, false},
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
			_, err := mergebotgithub.NewLandWrites(landClient(t, handle, options...), nil, &brokerGrants{}).Enqueue(t.Context(), repo, "PR_7", head, "intent", false)
			var refusal *mergebot.QueueRefusal
			if err == nil || errors.As(err, &refusal) != tc.refused {
				t.Fatalf("enqueue answered %v; want an error that is a refusal: %t", err, tc.refused)
			}
		})
	}
}
