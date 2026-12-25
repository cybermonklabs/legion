package webhook

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
)

type recordingObserver struct {
	events []string
	refs   []string
	err    error
}

func (o *recordingObserver) Observe(_ context.Context, event string, body map[string]any) error {
	o.events = append(o.events, event)
	ref, _ := body["ref"].(string)
	o.refs = append(o.refs, ref)
	return o.err
}

// If this test fails because it is brittle, delete it.
func TestGitHubHandlerTellsTheMergeStateRequesterOfEachPublishedDelivery(t *testing.T) {
	post := func(t *testing.T, observer *recordingObserver, pub *mockPublisher, event, delivery, body string) int {
		t.Helper()
		handler := GitHubHandler("s", "@legion", "", pub, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithMergeState(observer))
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", githubSign("s", []byte(body)))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr.Code
	}
	push := `{"ref": "refs/heads/main", "sender": {"login": "octocat", "type": "User"}, "repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}}`

	t.Run("a push is published, then told", func(t *testing.T) {
		observer, pub := &recordingObserver{}, &mockPublisher{}
		if code := post(t, observer, pub, "push", "d-merge-1", push); code != 200 {
			t.Fatalf("status = %d, want 200", code)
		}
		if len(pub.published) != 1 || len(observer.events) != 1 || observer.events[0] != "push" || observer.refs[0] != "refs/heads/main" {
			t.Fatalf("published %d, told %v %v", len(pub.published), observer.events, observer.refs)
		}
	})

	t.Run("a requester that fails fails the delivery", func(t *testing.T) {
		observer, pub := &recordingObserver{err: errors.New("kv down")}, &mockPublisher{}
		if code := post(t, observer, pub, "push", "d-merge-2", push); code != 503 {
			t.Fatalf("status = %d, want 503", code)
		}
	})

	t.Run("a delivery whose publish failed is not told", func(t *testing.T) {
		observer, pub := &recordingObserver{}, &mockPublisher{err: errors.New("bus down")}
		if code := post(t, observer, pub, "push", "d-merge-3", push); code == 200 {
			t.Fatal("a failed publish answered 200")
		}
		if len(observer.events) != 0 {
			t.Fatalf("told %v of a delivery that was not published", observer.events)
		}
	})

	t.Run("a CI delivery is not told", func(t *testing.T) {
		observer := &recordingObserver{}
		checkSuite := `{"action": "completed", "check_suite": {"id": 1, "status": "completed", "conclusion": "success", "head_sha": "deadbeef", "app": {"id": 15368}, "pull_requests": [{"number": 42}]}, "repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}}`
		if code := post(t, observer, &mockPublisher{}, "check_suite", "d-merge-4", checkSuite); code != 200 {
			t.Fatalf("status = %d, want 200", code)
		}
		if len(observer.events) != 0 {
			t.Fatalf("told %v of a CI delivery", observer.events)
		}
	})
}

// TestGitHubHandlerTellsTheMergeStateOnlyOfTheConfiguredAppsInstallations: with the merge window's
// App configured, an installation delivery from another App's webhook is not told; the configured
// App's is, and with no App configured every installation delivery is.
func TestGitHubHandlerTellsTheMergeStateOnlyOfTheConfiguredAppsInstallations(t *testing.T) {
	const own, other = "1001", "2002"
	installation := `{"action": "created", "installation": {"id": 7, "account": {"login": "acme"}}, "sender": {"login": "octocat", "type": "User", "id": 1}}`
	added := `{"action": "added", "installation": {"id": 7, "account": {"login": "acme"}}, "repositories_added": [{"id": 9, "name": "widgets", "full_name": "acme/widgets"}], "repositories_removed": [], "sender": {"login": "octocat", "type": "User", "id": 1}}`
	for _, row := range []struct {
		name, configured, target, event, body string
		told                                  bool
	}{
		{"another App's installation", own, other, "installation", installation, false},
		{"another App's added repositories", own, other, "installation_repositories", added, false},
		{"the configured App's installation", own, own, "installation", installation, true},
		{"the configured App's added repositories", own, own, "installation_repositories", added, true},
		{"an installation with no App configured", "", other, "installation", installation, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			observer := &recordingObserver{}
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				WithMergeState(observer), WithStatusApp(row.configured))
			req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(row.body))
			req.Header.Set("X-GitHub-Delivery", "d-app-"+row.target+"-"+row.event)
			req.Header.Set("X-GitHub-Event", row.event)
			req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
			req.Header.Set("X-GitHub-Hook-Installation-Target-ID", row.target)
			req.Header.Set("X-Hub-Signature-256", githubSign("s", []byte(row.body)))
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != 200 {
				t.Fatalf("status = %d, want 200", rr.Code)
			}
			if told := len(observer.events) > 0; told != row.told {
				t.Fatalf("told %v, want told %t", observer.events, row.told)
			}
		})
	}
}
