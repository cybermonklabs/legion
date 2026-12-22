package webhook

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
)

// recordingObserver keeps each delivery the route tells it of, and fails with err.
type recordingObserver struct {
	deliveries []string
	events     []string
	refs       []string
	err        error
}

func (o *recordingObserver) Observe(_ context.Context, delivery, event string, body map[string]any) error {
	o.deliveries = append(o.deliveries, delivery)
	o.events = append(o.events, event)
	ref, _ := body["ref"].(string)
	o.refs = append(o.refs, ref)
	return o.err
}

// The GitHub route tells the merge-state requester of each delivery it published, as GitHub sent
// it, after the publish; a requester that fails fails the delivery, so GitHub's redelivery sends it
// again; a CI delivery, which the route records and does not publish, is not told.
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
		if len(pub.published) != 1 || len(observer.events) != 1 || observer.events[0] != "push" || observer.refs[0] != "refs/heads/main" || observer.deliveries[0] != "d-merge-1" {
			t.Fatalf("published %d, told %v %v %v", len(pub.published), observer.deliveries, observer.events, observer.refs)
		}
	})

	t.Run("a requester that fails fails the delivery", func(t *testing.T) {
		logged := captureLog(t)
		observer, pub := &recordingObserver{err: errors.New("kv down")}, &mockPublisher{}
		if code := post(t, observer, pub, "push", "d-merge-2", push); code != 503 {
			t.Fatalf("status = %d, want 503", code)
		}
		// The failure line names the delivery and its event after the error, as every failure
		// line of the route does (failureLine).
		want := `github merge state record failed: kv down delivery="d-merge-2" event="push"`
		if got := linesStarting(logged.String(), "github merge state record "); len(got) != 1 || got[0] != want {
			t.Fatalf("failure lines = %q, want %q", got, want)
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
