package githubapp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestRealGitHubRefReadsALargeHead resolves, against GitHub itself, the head of
// DISPATCH_REAL_GITHUB_BRANCH of DISPATCH_REAL_GITHUB_REPO (owner/repo), a branch whose commit
// answer in JSON is over the 1 MiB response cap, with the installation token of the gh hosts file
// DISPATCH_REAL_GITHUB_HOSTS_FILE names. It first reads that JSON answer whole, so the fixture is
// proven large rather than assumed, then Client.Ref must answer the same SHA. It is gated on
// DISPATCH_REAL_GITHUB_BRANCH: CI holds no App token.
func TestRealGitHubRefReadsALargeHead(t *testing.T) {
	branch := os.Getenv("DISPATCH_REAL_GITHUB_BRANCH")
	if branch == "" {
		t.Skip("set DISPATCH_REAL_GITHUB_BRANCH, DISPATCH_REAL_GITHUB_REPO and DISPATCH_REAL_GITHUB_HOSTS_FILE to run the real GitHub large-head proof")
	}
	get := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is required with DISPATCH_REAL_GITHUB_BRANCH", name)
		}
		return value
	}
	repository := get("DISPATCH_REAL_GITHUB_REPO")
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		t.Fatalf("DISPATCH_REAL_GITHUB_REPO = %q, want owner/repo", repository)
	}
	token := hostsFileToken(t, get("DISPATCH_REAL_GITHUB_HOSTS_FILE"))
	ctx := context.Background()

	// The precondition: GitHub's JSON answer for the commit, read without a cap, is over 1 MiB.
	target := "https://api.github.com/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) +
		"/commits/" + url.PathEscape(branch)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("build GET %s: %v", target, err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := (&http.Client{Timeout: 60 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read GET %s: %v", target, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", target, response.StatusCode)
	}
	if len(body) <= 1<<20 {
		t.Fatalf("GET %s answered %d bytes of JSON, want more than 1048576: the fixture is too small", target, len(body))
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(body, &commit); err != nil || commit.SHA == "" {
		t.Fatalf("decode the commit of %s@%s: sha=%q err=%v", repository, branch, commit.SHA, err)
	}
	t.Logf("GET %s: %d bytes of JSON, sha %s", target, len(body), commit.SHA)

	// The App key is never used: Ref reads under the installation token it is given.
	_, keyPEM := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.real-github-ref", PEM: keyPEM}, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sha, err := client.Ref(ctx, token, owner, repo, branch)
	if err != nil {
		t.Fatalf("Ref: %v", err)
	}
	if sha != commit.SHA {
		t.Fatalf("Ref = %q, want %q", sha, commit.SHA)
	}
	t.Logf("Ref(%s@%s) = %s", repository, branch, sha)
}

func TestRealGitHubListsAPageAfterAShortOneByItsLink(t *testing.T) {
	owner, repo, token := realGitHubInstallation(t)
	// The public capture has more than 100 check runs. Keep GitHub's response headers
	// and next-page request intact; expose only one check run on page 1 so this test
	// cannot pass with an implementation that advances only after a full page.
	const commit = "91933da61a4a1d0c4633ec1a75b61a0bd5dbab54"
	var linkedID int64
	var firstShortened bool
	transport := realGitHubTransport(func(r *http.Request) (*http.Response, error) {
		response, err := http.DefaultTransport.RoundTrip(r)
		if err != nil || response.StatusCode != http.StatusOK {
			return response, err
		}
		page := r.URL.Query().Get("page")
		if page != "" && page != "1" && page != "2" {
			return response, nil
		}
		saved, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return nil, err
		}
		var body struct {
			TotalCount int               `json:"total_count"`
			Runs       []json.RawMessage `json:"check_runs"`
		}
		if err := json.Unmarshal(saved, &body); err != nil {
			return nil, err
		}
		if page == "2" && len(body.Runs) > 0 {
			var first struct{ ID int64 }
			if err := json.Unmarshal(body.Runs[0], &first); err != nil {
				return nil, err
			}
			linkedID = first.ID
		} else if page != "2" && len(body.Runs) > 1 && strings.Contains(response.Header.Get("Link"), `rel="next"`) {
			body.Runs = body.Runs[:1]
			saved, err = json.Marshal(body)
			if err != nil {
				return nil, err
			}
			firstShortened = true
		}
		response.Body = io.NopCloser(bytes.NewReader(saved))
		response.ContentLength = int64(len(saved))
		response.Header.Set("Content-Length", strconv.Itoa(len(saved)))
		return response, nil
	})
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.real-github-pages", PEM: key}, "",
		githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	var runs []int64
	err = client.ReadListPages(t.Context(), token, githubapp.RepoPath(owner, repo)+"/commits/"+commit+"/check-runs?filter=all", 100, 10,
		githubapp.PollResponseLimit, nil, func(body []byte) (bool, error) {
			var page struct {
				Runs []struct{ ID int64 } `json:"check_runs"`
			}
			if err := json.Unmarshal(body, &page); err != nil {
				return false, err
			}
			for _, run := range page.Runs {
				runs = append(runs, run.ID)
			}
			return false, nil
		})
	if err != nil || !firstShortened || linkedID == 0 || len(runs) < 2 || runs[1] != linkedID {
		t.Fatalf("read %d runs, short first page=%t, linked page's first ID=%d: %v", len(runs), firstShortened, linkedID, err)
	}
	t.Logf("read check run %d from the live Link's next page", linkedID)
}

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

type realGitHubTransport func(*http.Request) (*http.Response, error)

func (fn realGitHubTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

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
