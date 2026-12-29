//go:build unix

package intaketest

//ci:reads packages/envoy/scripts/fixtures/github/** GitHubFixture os.ReadFile of the fixture its caller names, at any depth

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/verify"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

const (
	GitHubSecret = "intake-test-github-secret"
	SlackSecret  = "intake-test-slack-secret"
)

const (
	FirstAppHookID = "500000001"
	FirstAppID     = "900000001"
)

func AppHeaders(hookID, appID string) map[string]string {
	return map[string]string{
		"X-GitHub-Hook-Installation-Target-Type": "integration",
		"X-GitHub-Hook-Installation-Target-ID":   appID,
		"X-GitHub-Hook-ID":                       hookID,
	}
}

func DefaultGitHubHeaders() map[string]string { return AppHeaders(FirstAppHookID, FirstAppID) }

func GitHubSignature(secret string, body []byte) string {
	return verify.GithubSignature(secret, body)
}

func GitHubRequest(t testing.TB, url, event, delivery string, body []byte, headers map[string]string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("make the GitHub delivery %s: %v", delivery, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-Hub-Signature-256", GitHubSignature(GitHubSecret, body))
	for name, value := range DefaultGitHubHeaders() {
		request.Header.Set(name, value)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return request
}

func SlackSignature(secret, timestamp string, body []byte) string {
	return verify.SlackSignature(secret, timestamp, body)
}

func SlackRequest(t testing.TB, url string, body []byte, at time.Time) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("make the Slack request: %v", err)
	}
	timestamp := strconv.FormatInt(at.Unix(), 10)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Slack-Request-Timestamp", timestamp)
	request.Header.Set("X-Slack-Signature", SlackSignature(SlackSecret, timestamp, body))
	return request
}

func GitHubFixture(t testing.TB, name string) []byte {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	body, err := os.ReadFile(testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", "..", "scripts", "fixtures", "github", name)))
	if err != nil {
		t.Fatalf("read the GitHub fixture %s: %v", name, err)
	}
	return body
}
