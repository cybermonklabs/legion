package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
)

type plantingPublisher struct {
	*mockPublisher
	plant func()
	once  sync.Once
}

func (p *plantingPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	p.once.Do(p.plant)
	return p.mockPublisher.PublishEachWithin(ctx, item, published)
}

func (p *plantingPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, id string, published func(string, bool, bool, int)) (uint64, error) {
	p.once.Do(p.plant)
	return p.mockPublisher.PublishStoredEachWithin(ctx, item, stream, id, published)
}

type redirectTransport struct {
	base *url.URL
	next http.RoundTripper
}

func (r redirectTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	sent := request.Clone(request.Context())
	sent.URL.Scheme, sent.URL.Host, sent.Host = r.base.Scheme, r.base.Host, r.base.Host
	sent.URL.Path, sent.URL.RawPath = r.base.Path+request.URL.Path, ""
	return r.next.RoundTrip(sent)
}

func githubRequestsOfADelivery(t *testing.T, event string, body map[string]any, plant func()) ([]githubtest.Request, []string) {
	t.Helper()
	requests, published := githubRequestsAndEnvelopes(t, event, body, plant)
	topics := make([]string, 0, len(published))
	for _, item := range published {
		topics = append(topics, item.Topic)
	}
	return requests, topics
}

func githubRequestsAndEnvelopes(t *testing.T, event string, body map[string]any, plant func(), opts ...GitHubOption) ([]githubtest.Request, []contracts.Envelope) {
	t.Helper()
	fake := githubtest.NewCounter(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}})
	base, err := url.Parse(fake.URL())
	if err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	unmarked := func(context.Context) string { return "" }
	http.DefaultTransport = redirectTransport{base: base, next: fake.HTTPClient(unmarked).Transport}
	t.Cleanup(func() { http.DefaultTransport = original })
	if plant == nil {
		plant = func() {}
	}
	publisher := &plantingPublisher{mockPublisher: &mockPublisher{}, plant: plant}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), opts...)
	postDelivery(t, handler, event, "d-requests", raw, nil)
	var published []contracts.Envelope
	for _, item := range publisher.published {
		if strings.HasPrefix(item.Topic, "notifications.github.") {
			published = append(published, item)
		}
	}
	return fake.Requests(), published
}

func requestsPastMain(mainRequests int, requests []githubtest.Request) error {
	if len(requests) <= mainRequests {
		return nil
	}
	return fmt.Errorf("the delivery sent %d GitHub requests, past main's %d: %+v", len(requests), mainRequests, requests)
}

type workflowRunRequestCase struct {
	name         string
	body         map[string]any
	topics       int
	mainRequests int
}

func workflowRunRequestCases(t *testing.T) []workflowRunRequestCase {
	t.Helper()
	titled := func(fixture, action, title string) map[string]any {
		body := githubFixture(t, fixture)
		body["action"] = action
		body["workflow_run"].(map[string]any)["display_title"] = title
		return body
	}
	return []workflowRunRequestCase{
		{name: "a dispatched run on a branch, requested", body: titled("workflow-run-other-branch-dispatch", "requested", "Test exact targets · 0123456789abcdef"), topics: 1},
		{name: "a run on the default branch, with its copy", body: titled("workflow-run-default-branch-schedule", "completed", "e2e"), topics: 2},
		{name: "a display title past its cap", body: titled("workflow-run-other-branch-dispatch", "completed", strings.Repeat("<", 4096)), topics: 1},
		{name: "a run of a pull request, on its pull request workflow subject", body: githubFixture(t, "workflow-run-with-pr"), topics: 1},
		{name: "a run of two pull requests, on each one's subject", body: twoPullRequests(githubFixture(t, "workflow-run-with-pr")), topics: 2},
	}
}

func twoPullRequests(body map[string]any) map[string]any {
	body["workflow_run"].(map[string]any)["pull_requests"] = []any{map[string]any{"number": 42}, map[string]any{"number": 43}}
	return body
}

//nolint:paralleltest // it replaces http.DefaultTransport, which every test of the process shares.
func TestAWorkflowRunDeliverySendsNoMoreGitHubRequestsThanMain(t *testing.T) {
	for _, tc := range workflowRunRequestCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			requests, topics := githubRequestsOfADelivery(t, "workflow_run", tc.body, nil)
			if len(topics) != tc.topics {
				t.Fatalf("published on %q, want %d GitHub topics", topics, tc.topics)
			}
			if err := requestsPastMain(tc.mainRequests, requests); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("a request planted in the route fails the count", func(t *testing.T) {
		for _, tc := range workflowRunRequestCases(t) {
			if tc.topics == 0 {
				continue
			}
			t.Run(tc.name, func(t *testing.T) {
				requests, _ := githubRequestsOfADelivery(t, "workflow_run", tc.body, func() {
					response, err := http.Get("https://api.github.com/repos/example-org/example-repo/actions/runs")
					if err == nil {
						_ = response.Body.Close()
					}
				})
				if err := requestsPastMain(tc.mainRequests, requests); err == nil {
					t.Errorf("a delivery that sent %d GitHub requests passed the count", len(requests))
				}
			})
		}
	})
}

func installationGrantBody(event, action string) map[string]any {
	body := map[string]any{
		"action":       action,
		"installation": map[string]any{"id": float64(957387), "account": map[string]any{"login": "octocat"}},
		"sender":       map[string]any{"login": "octocat", "id": float64(1)},
	}
	repositories := []any{map[string]any{"id": float64(186853002), "full_name": "octocat/Hello-World"}}
	switch {
	case event == contracts.GitHubAuthorityKindInstallationRepositories:
		body["repositories_added"] = repositories
	case action != "unsuspend":
		body["repositories"] = repositories
	}
	return body
}

var installationGrantDeliveries = []struct{ event, action string }{
	{contracts.GitHubAuthorityKindInstallation, "created"},
	{contracts.GitHubAuthorityKindInstallation, "new_permissions_accepted"},
	{contracts.GitHubAuthorityKindInstallation, "unsuspend"},
	{contracts.GitHubAuthorityKindInstallationRepositories, "added"},
}

//nolint:paralleltest // it replaces http.DefaultTransport, which every test of the process shares.
func TestAnInstallationGrantDeliveryPublishesOnceAndSendsNoGitHubRequest(t *testing.T) {
	for _, tc := range installationGrantDeliveries {
		t.Run(tc.event+" "+tc.action, func(t *testing.T) {
			requests, topics := githubRequestsOfADelivery(t, tc.event, installationGrantBody(tc.event, tc.action), nil)
			t.Logf("%d GitHub requests, published on %q", len(requests), topics)
			if want := contracts.GithubSubject("unknown", "unknown", tc.event); len(topics) != 1 || topics[0] != want {
				t.Fatalf("published on %q, want %q alone", topics, want)
			}
			if err := requestsPastMain(0, requests); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("a request planted in the route fails the count", func(t *testing.T) {
		for _, tc := range installationGrantDeliveries {
			t.Run(tc.event+" "+tc.action, func(t *testing.T) {
				requests, _ := githubRequestsOfADelivery(t, tc.event, installationGrantBody(tc.event, tc.action), func() {
					response, err := http.Get("https://api.github.com/app/installations/957387")
					if err == nil {
						_ = response.Body.Close()
					}
				})
				if err := requestsPastMain(0, requests); err == nil {
					t.Errorf("a delivery that sent %d GitHub requests passed the count", len(requests))
				}
			})
		}
	})
}

type bodyRequestCase struct {
	name, event string
	body        map[string]any
}

func bodyRequestCases(t *testing.T) []bodyRequestCase {
	t.Helper()
	decoded := func(raw []byte) map[string]any {
		body, ok := decodeNumbers(t, raw).(map[string]any)
		if !ok {
			t.Fatalf("the body %s is no object", raw)
		}
		return body
	}
	title := map[string]any{"title": oldText("An old title")}
	return []bodyRequestCase{
		{"an issue opened", "issues", githubFixture(t, "recorded/issues-opened")},
		{"an issue whose title was edited", "issues", decoded(ctxVariant(t, githubFixtureBody(t, "recorded/issues-edited.json"), func(body map[string]any) { body["changes"] = title }))},
		{"a sub-issue added", "sub_issues", decoded(subIssuesDelivery(t, "sub_issue_added"))},
		{"a pull request whose title was edited", "pull_request", decoded(pullRequestEdited(t, title))},
	}
}

// An issue, sub-issue or pull request delivery whose envelopes carry its body projection sends no
// GitHub request, on main as with an issue's created_at and an edit's changed fields, which the
// listener takes from the webhook body alone. Control: a request planted in the route fails the
// count.
//
//nolint:paralleltest // it replaces http.DefaultTransport, which every test of the process shares.
func TestAProjectedIssueOrPullRequestBodySendsNoGitHubRequest(t *testing.T) {
	const mainRequests = 0
	for _, tc := range bodyRequestCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			requests, published := githubRequestsAndEnvelopes(t, tc.event, tc.body, nil, WithBodies(true))
			if !slices.ContainsFunc(published, func(item contracts.Envelope) bool { return item.GithubBody != "" }) {
				t.Fatalf("published %d envelopes, none with a body projection", len(published))
			}
			if err := requestsPastMain(mainRequests, requests); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("a request planted in the route fails the count", func(t *testing.T) {
		for _, tc := range bodyRequestCases(t) {
			t.Run(tc.name, func(t *testing.T) {
				requests, _ := githubRequestsAndEnvelopes(t, tc.event, tc.body, func() {
					response, err := http.Get("https://api.github.com/repos/scrubbed-login-1/Hello-World/issues/1")
					if err == nil {
						_ = response.Body.Close()
					}
				}, WithBodies(true))
				if err := requestsPastMain(mainRequests, requests); err == nil {
					t.Errorf("a delivery that sent %d GitHub requests passed the count", len(requests))
				}
			})
		}
	})
}

const relayKeyMarker = "\n\n<!-- legion-key: 0123456789abcdef -->"

var relayKeyCommentDeliveries = []struct{ event, fixture, topic string }{
	{event: "issue_comment", fixture: "issue-comment-created", topic: "notifications.github.example-org.example-repo.issue.7.comment"},
	{event: "pull_request_review_comment", fixture: "pull-request-review-comment-created", topic: "notifications.github.example-org.example-repo.pr.42.comment"},
}

func relayKeyCommentBody(t *testing.T, fixture string) map[string]any {
	t.Helper()
	body := githubFixture(t, fixture)
	body["comment"].(map[string]any)["body"] = strings.Repeat("a", 65536-len(relayKeyMarker)) + relayKeyMarker
	return body
}

// A created comment past the envelope's body cap whose body ends with a relay key marker is
// published with the marker as its body's end and sends no GitHub request, as on main. Control: a
// request planted in the route fails the count.
//
//nolint:paralleltest // it replaces http.DefaultTransport, which every test of the process shares.
func TestACutCommentWithARelayKeySendsNoGitHubRequest(t *testing.T) {
	const mainRequests = 0
	for _, tc := range relayKeyCommentDeliveries {
		for _, bodies := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, bodies %t", tc.event, bodies), func(t *testing.T) {
				requests, published := githubRequestsAndEnvelopes(t, tc.event, relayKeyCommentBody(t, tc.fixture), nil, WithBodies(bodies))
				t.Logf("%d GitHub requests, %d envelopes published", len(requests), len(published))
				if err := requestsPastMain(mainRequests, requests); err != nil {
					t.Fatal(err)
				}
				at := slices.IndexFunc(published, func(item contracts.Envelope) bool { return item.Topic == tc.topic })
				if at < 0 {
					t.Fatalf("published %d envelopes, none on %s", len(published), tc.topic)
				}
				var payload struct {
					Body string `json:"body"`
				}
				if err := json.Unmarshal([]byte(published[at].Payload), &payload); err != nil || !strings.HasSuffix(payload.Body, relayKeyMarker) {
					t.Fatalf("the envelope on %s has a body of %d bytes that does not end with the relay key marker (%v)", tc.topic, len(payload.Body), err)
				}
			})
		}
	}
	t.Run("a request planted in the route fails the count", func(t *testing.T) {
		for _, tc := range relayKeyCommentDeliveries {
			t.Run(tc.event, func(t *testing.T) {
				requests, _ := githubRequestsAndEnvelopes(t, tc.event, relayKeyCommentBody(t, tc.fixture), func() {
					response, err := http.Get("https://api.github.com/repos/example-org/example-repo/issues/comments/1")
					if err == nil {
						_ = response.Body.Close()
					}
				})
				if err := requestsPastMain(mainRequests, requests); err == nil {
					t.Errorf("a delivery that sent %d GitHub requests passed the count", len(requests))
				}
			})
		}
	})
}
