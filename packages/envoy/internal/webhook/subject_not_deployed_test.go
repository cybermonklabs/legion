package webhook

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestAGitHubDeliveryWhileTheDeployedStreamLacksItsSubjectIsAnswered503(t *testing.T) {
	t.Parallel()
	push := []byte(`{"ref":"refs/heads/main","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`)
	publisher := &mockPublisher{err: bus.ErrSubjectNotDeployed}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	rec := serveSigned(handler, "push", "d-not-deployed", push, "", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", rec.Code, rec.Body.String())
	}
	const topic = "notifications.github.sjawhar.legion.push.branch.main"
	if len(publisher.published) != 1 || publisher.published[0].Topic != topic {
		t.Errorf("publish attempts = %+v, want one on %s", publisher.published, topic)
	}
}
