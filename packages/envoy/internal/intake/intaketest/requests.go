//go:build unix

package intaketest

//ci:reads packages/envoy/scripts/fixtures/github/** GitHubFixture os.ReadFile of the fixture its caller names, at any depth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/hooks"
)

// The test webhook secrets every receiver a test starts holds, test values and no secret.
const (
	GitHubSecret = "intake-test-github-secret"
	SlackSecret  = "intake-test-slack-secret"
)

// AppHook is the example hook list's App hook: legion-envoy's webhook, as a GitHub delivery from it
// carries it (X-GitHub-Hook-Installation-Target-Type integration, X-GitHub-Hook-ID its id).
var AppHook = hooks.Hook{Kind: hooks.App, Owner: hooks.LegionEnvoy, ID: "500000001", Profile: "intake-legion-envoy-hook"}

// HookList is the example hook list: AppHook alone.
func HookList() hooks.List { return hooks.List{AppHook} }

// GitHubHeaders are the hook headers a delivery from AppHook carries.
func GitHubHeaders() map[string]string {
	return map[string]string{
		"X-GitHub-Hook-Installation-Target-Type": "integration",
		"X-GitHub-Hook-Installation-Target-ID":   "5341305",
		"X-GitHub-Hook-ID":                       AppHook.ID,
	}
}

// GitHubSignature is the X-Hub-Signature-256 GitHub sends for body under secret.
func GitHubSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// GitHubRequest is a GitHub delivery of event with the id delivery to url, signed under
// GitHubSecret, with AppHook's headers and headers after them.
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
	for name, value := range GitHubHeaders() {
		request.Header.Set(name, value)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return request
}

// SlackSignature is the X-Slack-Signature Slack sends for body at timestamp under secret.
func SlackSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// SlackRequest is a Slack Events API request of body to url, signed under SlackSecret at at.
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

// GitHubFixture is a GitHub webhook body of packages/envoy/scripts/fixtures/github, by its path
// under that directory (recorded/<event>-<action>.json for a recorded payload).
func GitHubFixture(t testing.TB, name string) []byte {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	body, err := os.ReadFile(filepath.Join(filepath.Dir(here), "..", "..", "..", "scripts", "fixtures", "github", name))
	if err != nil {
		t.Fatalf("read the GitHub fixture %s: %v", name, err)
	}
	return body
}
