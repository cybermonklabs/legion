//go:build unix

package intaketest

//ci:reads packages/envoy/scripts/fixtures/github/** GitHubFixture os.ReadFile, through fixturetest.Github, of the fixture its caller names, at any depth, or of the recorded body a scenario of that name is built from

import (
	"bytes"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts/fixturetest"
	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/testcheckout"
)

// The test secrets every receiver a test starts holds, test values and no secret: GitHubSecret is
// the webhook secret of the first example App, the App each GitHubRequest comes from, and
// SlackSecret is Slack's signing secret.
const (
	GitHubSecret = "intake-test-github-secret"
	SlackSecret  = "intake-test-slack-secret"
)

// The example App's webhook and installation target IDs are deliberately different.
const (
	FirstAppHookID = "500000001"
	FirstAppID     = "900000001"
)

// AppHeaders are the hook headers a delivery from an App's webhook carries:
// X-GitHub-Hook-Installation-Target-Type integration, X-GitHub-Hook-Installation-Target-ID its App
// id and X-GitHub-Hook-ID its webhook id.
func AppHeaders(hookID, appID string) map[string]string {
	return map[string]string{
		"X-GitHub-Hook-Installation-Target-Type": "integration",
		"X-GitHub-Hook-Installation-Target-ID":   appID,
		"X-GitHub-Hook-ID":                       hookID,
	}
}

// DefaultGitHubHeaders are the hook headers of a delivery from the first example App, which each
// GitHubRequest carries.
func DefaultGitHubHeaders() map[string]string { return AppHeaders(FirstAppHookID, FirstAppID) }

// GitHubSignature is the X-Hub-Signature-256 GitHub sends for body under secret.
func GitHubSignature(secret string, body []byte) string {
	return verify.GithubSignature(secret, body)
}

// GitHubRequest is a GitHub delivery of event with the id delivery to url from the first example
// App: signed under its webhook secret, GitHubSecret, with its headers (DefaultGitHubHeaders) and
// headers after them.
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

// SlackSignature is the X-Slack-Signature Slack sends for body at timestamp under secret.
func SlackSignature(secret, timestamp string, body []byte) string {
	return verify.SlackSignature(secret, timestamp, body)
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
// under that directory (recorded/<event>-<action>.json for a recorded payload), or the consumer
// scenario fixturetest.Github builds from a recorded payload under that name, as
// issue-comment-created.json names the scenario of the hand-written fixture it replaced.
func GitHubFixture(t testing.TB, name string) []byte {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	root := testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", "..", "scripts", "fixtures", "github"))
	return fixturetest.Github(t, root, strings.TrimSuffix(name, ".json"))
}
