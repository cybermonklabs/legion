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

// The test secrets every receiver a test starts holds, test values and no secret: GitHubSecret is
// the webhook secret of FirstApp, the App the rig configures, and SlackSecret is Slack's signing
// secret.
const (
	GitHubSecret = "intake-test-github-secret"
	SlackSecret  = "intake-test-slack-secret"
)

// ExampleApp is a GitHub App an installation could configure: its entry on the processor's hook
// list and the webhook secret the installation gives the receiver for it
// (ENVOY_GITHUB_WEBHOOK_SECRET).
type ExampleApp struct {
	Hook          hooks.Hook
	WebhookSecret string
}

// FirstApp and SecondApp are two different single Apps an installation could configure, test
// values and no App of any deployment. Each has a slug, a webhook id, an App id, a Cipher profile
// entry and a webhook secret of its own, and each App id differs from its webhook id. SecondApp's
// App id is FirstApp's webhook id, so a test that reads both reads an App id equal to another
// hook's webhook id. The rig configures FirstApp (HookList, GitHubSecret).
var (
	FirstApp = ExampleApp{
		Hook:          hooks.Hook{Kind: hooks.App, Owner: "example-app-one", ID: "500000001", AppID: "900000001", Profile: "intake-example-app-one-hook"},
		WebhookSecret: GitHubSecret,
	}
	SecondApp = ExampleApp{
		Hook:          hooks.Hook{Kind: hooks.App, Owner: "example-app-two", ID: "500000002", AppID: "500000001", Profile: "intake-example-app-two-hook"},
		WebhookSecret: "intake-test-example-app-two-github-secret",
	}
)

// ExampleApps is both example Apps, so a test that runs under each covers both.
func ExampleApps() []ExampleApp { return []ExampleApp{FirstApp, SecondApp} }

// HookList is the example hook list the rig's processors read: FirstApp's hook alone.
func HookList() hooks.List { return hooks.List{FirstApp.Hook} }

// GitHubHeaders are the hook headers a delivery from hook, an App's webhook, carries:
// X-GitHub-Hook-Installation-Target-Type integration, X-GitHub-Hook-Installation-Target-ID its App
// id and X-GitHub-Hook-ID its webhook id.
func GitHubHeaders(hook hooks.Hook) map[string]string {
	return map[string]string{
		"X-GitHub-Hook-Installation-Target-Type": "integration",
		"X-GitHub-Hook-Installation-Target-ID":   hook.AppID,
		"X-GitHub-Hook-ID":                       hook.ID,
	}
}

// GitHubSignature is the X-Hub-Signature-256 GitHub sends for body under secret.
func GitHubSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// GitHubRequest is a GitHub delivery of event with the id delivery to url from FirstApp, the App
// the rig configures: signed under its webhook secret, with its headers and headers after them.
func GitHubRequest(t testing.TB, url, event, delivery string, body []byte, headers map[string]string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("make the GitHub delivery %s: %v", delivery, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-Hub-Signature-256", GitHubSignature(FirstApp.WebhookSecret, body))
	for name, value := range GitHubHeaders(FirstApp.Hook) {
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
