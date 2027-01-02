package webhook

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const sharedDelivery = "72d3162e-cc78-11e3-81ab-4c9367dc0958"

func appDelivery(id string) map[string]string {
	return map[string]string{"X-GitHub-Hook-Installation-Target-Type": "integration", "X-GitHub-Hook-Installation-Target-ID": id}
}

func TestOneGUIDWithTwoInstallationsIsOneStreamMessage(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, event string
		body        map[string]any
		silent      bool
	}{
		{name: "check_run of a pull request", event: "check_run", body: githubFixture(t, "check-run-first"), silent: true},
		{name: "check_run of an Actions job on the default branch", event: "check_run", body: githubFixture(t, "check-run-actions-job-without-pr")},
		{name: "check_suite of a pull request", event: "check_suite", body: githubFixture(t, "check-suite-first"), silent: true},
		{name: "issue_comment on an issue", event: "issue_comment", body: githubFixture(t, "issue-comment-created")},
		{name: "issue_comment that mentions the trigger", event: "issue_comment", body: withComment(githubFixture(t, "issue-comment-pr-created"), "@legion please review")},
		{name: "issues labeled", event: "issues", body: map[string]any{
			"action":     "labeled",
			"issue":      map[string]any{"number": 7, "title": "Widget", "body": "It breaks.", "updated_at": "2026-11-22T00:00:00Z", "user": map[string]any{"login": "octocat"}},
			"label":      map[string]any{"id": 11, "name": "bug"},
			"repository": githubRepository(),
			"sender":     map[string]any{"login": "octocat", "type": "User"},
		}},
		{name: "merge_group asking for checks", event: "merge_group", body: mergeGroupBody()},
		{name: "pull_request opened", event: "pull_request", body: githubFixture(t, "pull-request-opened")},
		{name: "pull_request_review submitted", event: "pull_request_review", body: githubFixture(t, "pull-request-review-submitted")},
		{name: "pull_request_review_comment created", event: "pull_request_review_comment", body: githubFixture(t, "pull-request-review-comment-created")},
		{name: "push to a branch", event: "push", body: githubFixture(t, "push")},
		{name: "status of a commit", event: "status", silent: true, body: map[string]any{
			"sha": "1111111111111111111111111111111111111111", "context": "ci/build", "state": "success",
			"target_url": "https://example.invalid/build/1", "repository": githubRepository(),
			"sender": map[string]any{"login": "octocat", "type": "User"},
		}},
		{name: "sub_issues added", event: "sub_issues", body: githubFixture(t, "sub-issues-added")},
		{name: "workflow_run completed", event: "workflow_run", body: githubFixture(t, "workflow-run-completed")},
		{name: "workflow_run completed on the default branch, published again under its event", event: "workflow_run", body: githubFixture(t, "workflow-run-default-branch-schedule")},
		{name: "repository privatized", event: "repository", body: map[string]any{
			"action":     "privatized",
			"repository": map[string]any{"id": 186853002, "name": "example-repo", "full_name": "example-org/example-repo", "owner": map[string]any{"login": "example-org"}},
			"sender":     map[string]any{"id": 1, "login": "octocat", "type": "User"},
		}},
		{name: "installation_repositories removed", event: "installation_repositories", body: map[string]any{
			"action":               "removed",
			"repositories_removed": []any{map[string]any{"id": 1296269, "full_name": "example-org/example-repo"}},
			"sender":               map[string]any{"id": 1, "login": "octocat", "type": "User"},
		}},
		{name: "installation deleted", event: "installation", body: map[string]any{
			"action":       "deleted",
			"repositories": []any{map[string]any{"id": 1296269, "full_name": "example-org/example-repo"}},
			"sender":       map[string]any{"id": 1, "login": "octocat", "type": "User"},
		}},
		{name: "github_app_authorization revoked", event: "github_app_authorization", body: map[string]any{
			"action": "revoked",
			"sender": map[string]any{"id": 1, "login": "octocat", "type": "User"},
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := githubStream(t)
			handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithRepositoryCache(true))
			first := withInstallation(t, row.body, 1001)
			second := withInstallation(t, row.body, 2002)
			if bytes.Equal(first, second) {
				t.Fatal("the two Apps' bodies are the same bytes; the row needs them to differ in installation")
			}
			want := githubTopics(t, row.event, first)
			if row.event == "push" {
				want = append(want, "notifications.github.repository_cache")
			}
			if row.silent != (len(want) == 0) {
				t.Fatalf("the listener publishes this %s body on %v; the row says silent=%v", row.event, want, row.silent)
			}
			postDelivery(t, handler, row.event, sharedDelivery, first, appDelivery("5341240"))
			postDelivery(t, handler, row.event, sharedDelivery, second, appDelivery("5341305"))

			held := githubStreamEnvelopes(t, client)
			if got := envelopeTopics(held); !slices.Equal(got, want) {
				t.Fatalf("the stream holds %d messages on %v, want one on each of %v", len(got), got, want)
			}
			for _, item := range held {
				if item.SourceEventID != sharedDelivery || item.DedupeKey != "github."+sharedDelivery {
					t.Errorf("the copy on %s has source event id %q and dedupe key %q, want the delivery %s and github. before it",
						item.Topic, item.SourceEventID, item.DedupeKey, sharedDelivery)
				}
			}
		})
	}

	t.Run("one body under two GUIDs", func(t *testing.T) {
		t.Parallel()
		client := githubStream(t)
		handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithRepositoryCache(true))
		body := withInstallation(t, githubFixture(t, "push"), 1001)
		postDelivery(t, handler, "push", sharedDelivery, body, appDelivery("5341240"))
		postDelivery(t, handler, "push", "9a0c5d8e-cc78-11e3-8c2f-1c5a2b7d3e41", body, appDelivery("5341240"))
		held := githubStreamEnvelopes(t, client)
		want := []string{
			"github." + sharedDelivery, "github." + sharedDelivery,
			"github.9a0c5d8e-cc78-11e3-8c2f-1c5a2b7d3e41", "github.9a0c5d8e-cc78-11e3-8c2f-1c5a2b7d3e41",
		}
		got := make([]string, 0, len(held))
		for _, item := range held {
			got = append(got, item.DedupeKey)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("stored keys = %v on %v, want two subjects for each GUID", got, envelopeTopics(held))
		}
	})
}

// A signed installation or installation_repositories delivery names, as app_id, the App whose
// webhook delivered it, taken from the target headers where the target is an App (integration).
// A repository webhook's delivery, a delivery with no target headers and a repository event name
// none, and an unsigned delivery publishes nothing.
func TestInstallationEnvelopesNameTheAppWhoseWebhookDeliveredThem(t *testing.T) {
	t.Parallel()
	removal := []byte(`{"action": "removed", "installation": {"id": 2, "account": {"login": "acme"}},
		"repositories_removed": [{"id": 3130, "full_name": "acme/widgets"}], "sender": {"id": 1, "login": "octocat", "type": "User"}}`)
	privatized := []byte(`{"action": "privatized", "installation": {"id": 2},
		"repository": {"id": 3130, "name": "widgets", "full_name": "acme/widgets", "owner": {"login": "acme"}},
		"sender": {"id": 1, "login": "octocat", "type": "User"}}`)
	repositoryHook := map[string]string{"X-GitHub-Hook-Installation-Target-Type": "repository", "X-GitHub-Hook-Installation-Target-ID": "7001"}
	for index, tc := range []struct {
		name, event string
		body        []byte
		headers     map[string]string
		want        string
	}{
		{"a removal through App 7001's webhook", "installation_repositories", removal, appDelivery("7001"), "7001"},
		{"a removal through App 7002's webhook", "installation_repositories", removal, appDelivery("7002"), "7002"},
		{"a removal through a repository webhook", "installation_repositories", removal, repositoryHook, ""},
		{"a removal with no target headers", "installation_repositories", removal, nil, ""},
		{"a privatization through App 7001's webhook", "repository", privatized, appDelivery("7001"), ""},
	} {
		pub := &mockPublisher{}
		handler := GitHubHandler("s", "@legion", "", pub, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		postDelivery(t, handler, tc.event, "d-app-"+strconv.Itoa(index), tc.body, tc.headers)
		if len(pub.published) != 1 {
			t.Fatalf("%s: published %d envelopes, want one", tc.name, len(pub.published))
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(pub.published[0].Payload), &payload); err != nil {
			t.Fatalf("%s: payload %s: %v", tc.name, pub.published[0].Payload, err)
		}
		if app, named := payload["app_id"]; app != tc.want || named != (tc.want != "") {
			t.Errorf("%s: payload %s, want app_id %q (empty: no app_id)", tc.name, pub.published[0].Payload, tc.want)
		}
	}
	pub := &mockPublisher{}
	handler := GitHubHandler("s", "@legion", "", pub, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(removal))
	req.Header.Set("X-GitHub-Delivery", "d-app-unsigned")
	req.Header.Set("X-GitHub-Event", "installation_repositories")
	req.Header.Set("X-Hub-Signature-256", githubSign("another secret", removal))
	for name, value := range appDelivery("7002") {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || len(pub.published) != 0 {
		t.Fatalf("a removal signed with another secret answered %d and published %d envelopes, want 401 and none", rec.Code, len(pub.published))
	}
}

func githubFixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", name+".json"))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the fixture %s: %v", name, err)
	}
	return body
}

func githubRepository() map[string]any {
	return map[string]any{"name": "example-repo", "full_name": "example-org/example-repo", "owner": map[string]any{"login": "example-org"}}
}

func mergeGroupBody() map[string]any {
	return map[string]any{
		"action": "checks_requested",
		"merge_group": map[string]any{
			"head_sha": "2222222222222222222222222222222222222222",
			"head_ref": "refs/heads/gh-readonly-queue/main/pr-42-1111111111111111111111111111111111111111",
			"base_sha": "1111111111111111111111111111111111111111",
			"base_ref": "refs/heads/main",
		},
		"repository": githubRepository(),
		"sender":     map[string]any{"login": "github-merge-queue[bot]", "type": "Bot"},
	}
}

func withComment(body map[string]any, text string) map[string]any {
	comment := maps.Clone(body["comment"].(map[string]any))
	comment["body"] = text
	body["comment"] = comment
	return body
}

func withInstallation(t *testing.T, body map[string]any, id int) []byte {
	t.Helper()
	delivered := maps.Clone(body)
	delivered["installation"] = map[string]any{"id": id, "node_id": "MDIzOkludGVncmF0aW9uSW5zdGFsbGF0aW9u" + strconv.Itoa(id)}
	raw, err := json.Marshal(delivered)
	if err != nil {
		t.Fatalf("encode the delivery: %v", err)
	}
	return raw
}

func githubTopics(t *testing.T, event string, body []byte) []string {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode the delivery: %v", err)
	}
	return envelopeTopics(contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: event, Delivery: "topics", Body: decoded, EventID: "topics", TraceID: "topics",
	}, "@legion"))
}

func envelopeTopics(items []contracts.Envelope) []string {
	topics := make([]string, 0, len(items))
	for _, item := range items {
		topics = append(topics, item.Topic)
	}
	return topics
}

func connectOwningStream(t *testing.T, servers []string, options ...bus.ConnectOption) (*bus.Client, error) {
	t.Helper()
	logs := &logtest.Buffer{}
	dump := func() { t.Logf("the bus client's log:\n%s", logs.String()) }
	own := bus.WithLogger(logging.NewWithWriter("test", logs).Slog())
	client, err := bus.ConnectOwningStream(servers, append(slices.Clone(options), own)...)
	if err != nil {
		dump()
		return nil, err
	}
	t.Cleanup(func() {
		bustest.Close(t, client)
		if t.Failed() {
			dump()
		}
	})
	return client, nil
}

func githubStream(t *testing.T) *bus.Client {
	t.Helper()
	client, err := connectOwningStream(t, []string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	return client
}

func postDelivery(t *testing.T, handler http.Handler, event, guid string, body []byte, headers map[string]string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", guid)
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delivery %s of %s answered %d, want 200; body = %s", guid, event, rec.Code, rec.Body.String())
	}
}

func githubStreamEnvelopes(t *testing.T, client *bus.Client) []contracts.Envelope {
	t.Helper()
	const subjects = "notifications.github.>"
	info, err := client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subjects})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	var held uint64
	for _, count := range info.State.Subjects {
		held += count
	}
	items := make([]contracts.Envelope, 0, held)
	if held == 0 {
		return items
	}
	sub, err := client.JS().SubscribeSync(subjects, nats.BindStream(bus.Stream), nats.OrderedConsumer(), nats.DeliverAll())
	if err != nil {
		t.Fatalf("read %s: %v", subjects, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	for range held {
		msg, err := sub.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("read message %d of %d: %v", len(items)+1, held, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode the message on %s: %v", msg.Subject, err)
		}
		items = append(items, item)
	}
	return items
}
