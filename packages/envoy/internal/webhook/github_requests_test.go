package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubtest"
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
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	postDelivery(t, handler, event, "d-requests", raw, nil)
	var topics []string
	for _, item := range publisher.published {
		if strings.HasPrefix(item.Topic, "notifications.github.") {
			topics = append(topics, item.Topic)
		}
	}
	return fake.Requests(), topics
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
