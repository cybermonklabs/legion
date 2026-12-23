package githubapp_test

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestRealGitHubAnswerCarriesTheRateHeadersTheCounterReads(t *testing.T) {
	owner, repo, token := realGitHubInstallation(t)
	counter := githubrate.NewCounter()
	const installation, caller = "real", "rate-proof"
	counter.Register(token, installation)
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.real-github-rate", PEM: key}, "", githubapp.WithRateCounter(counter))
	if err != nil {
		t.Fatal(err)
	}
	_, status, headers, err := client.Read(githubrate.WithCaller(t.Context(), caller), token,
		"/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(repo))
	if err != nil || status != http.StatusOK {
		t.Fatalf("GitHub read: status %d, %v", status, err)
	}
	bucket, err := githubrate.CoreBucket(headers)
	if err != nil {
		t.Fatalf("GitHub core headers: %v", err)
	}
	core, _ := counter.Own(installation)
	if core[caller] != 1 {
		t.Fatalf("rate counter recorded %v, want one REST request; GitHub core bucket: %+v", core, bucket)
	}
	t.Logf("live core bucket: %+v; counter recorded %v", bucket, core)
}

func realGitHubInstallation(t *testing.T) (string, string, string) {
	t.Helper()
	if os.Getenv("DISPATCH_REAL_GITHUB_BRANCH") == "" {
		t.Skip("set DISPATCH_REAL_GITHUB_BRANCH, DISPATCH_REAL_GITHUB_REPO and DISPATCH_REAL_GITHUB_HOSTS_FILE to run the real GitHub proof")
	}
	owner, repo, ok := strings.Cut(os.Getenv("DISPATCH_REAL_GITHUB_REPO"), "/")
	hosts := os.Getenv("DISPATCH_REAL_GITHUB_HOSTS_FILE")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") || hosts == "" {
		t.Fatal("set DISPATCH_REAL_GITHUB_REPO to owner/repo and DISPATCH_REAL_GITHUB_HOSTS_FILE to a gh hosts file")
	}
	return owner, repo, hostsFileToken(t, hosts)
}

// hostsFileToken returns the oauth_token of the github.com block of a gh hosts.yml. The token
// is never logged.
func hostsFileToken(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("DISPATCH_REAL_GITHUB_HOSTS_FILE: %v", err)
	}
	var hosts struct {
		GitHub struct {
			OAuthToken string `yaml:"oauth_token"`
		} `yaml:"github.com"`
	}
	// The decode error is not printed: yaml errors can quote the file, and the file holds a token.
	if err := yaml.Unmarshal(data, &hosts); err != nil {
		t.Fatalf("DISPATCH_REAL_GITHUB_HOSTS_FILE %s does not parse as YAML", path)
	}
	if hosts.GitHub.OAuthToken == "" {
		t.Fatalf("DISPATCH_REAL_GITHUB_HOSTS_FILE %s holds no oauth_token for github.com", path)
	}
	return hosts.GitHub.OAuthToken
}
