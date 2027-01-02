package githubfake_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const appJWT = "header.payload.signature"

const userToken = "ghu_notasecrettoken"

const headSHA = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

var wholeSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

var repositories = []string{"acme/widgets", "acme/gadgets", "globex/plant"}

func sampleOf(times map[string]time.Duration, checkRuns ...int) *githubfake.Sample {
	sample := &githubfake.Sample{CapturedAt: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), Source: "a test", Command: "none"}
	for endpoint, took := range times {
		sample.Reads = append(sample.Reads, githubfake.Read{Endpoint: endpoint, Status: 200, TimeStartTransfer: took.Seconds(), TimeTotal: took.Seconds(), Bytes: 1})
	}
	for _, count := range checkRuns {
		sample.Reads = append(sample.Reads, githubfake.Read{Endpoint: "check_runs", Status: 200, TimeTotal: 0, Bytes: 1, CheckRuns: &count})
	}
	return sample
}

func serve(t *testing.T, options githubfake.Options) string {
	t.Helper()
	if options.Repositories == nil {
		options.Repositories = repositories
	}
	fake, err := githubfake.New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return server.URL
}

var testTransport = http.DefaultTransport.(*http.Transport).Clone()

var testClient = &http.Client{Transport: testTransport}

func call(t *testing.T, method, url, token string, body any, header http.Header) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", method, url, err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(t.Context(), method, url, reader)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	for name, values := range header {
		request.Header[name] = values
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := testClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = response.Body.Close() }()
	read, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, url, err)
	}
	return response, read
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

func countsOf(t *testing.T, base string) githubfake.Counts {
	t.Helper()
	response, body := call(t, http.MethodGet, base+githubfake.CountsPath, "", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d %s", githubfake.CountsPath, response.StatusCode, body)
	}
	return decode[githubfake.Counts](t, body)
}

func installationOf(t *testing.T, base, repository string) int64 {
	t.Helper()
	response, body := call(t, http.MethodGet, base+"/repos/"+repository+"/installation", appJWT, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /repos/%s/installation answered %d %s", repository, response.StatusCode, body)
	}
	return decode[struct {
		ID int64 `json:"id"`
	}](t, body).ID
}

func mint(t *testing.T, base, repository string) string {
	t.Helper()
	id := installationOf(t, base, repository)
	response, body := call(t, http.MethodPost, base+"/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", appJWT,
		map[string]any{"permissions": map[string]string{"contents": "read"}}, nil)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("mint answered %d %s", response.StatusCode, body)
	}
	return decode[struct {
		Token string `json:"token"`
	}](t, body).Token
}

type endpointRow struct {
	name   string
	class  string
	method string
	path   string
	token  string
	bearer string
	body   any
	header http.Header
	status int
	check  func(t *testing.T, header http.Header, body []byte)
}

// The fake answers each REST path and the GraphQL query that the server calls, in the shape the
// server decodes, and counts each request once under its endpoint class and its token class. The
// requests are those the server's code sends (servercode_test.go reads them from it): each is
// answered, under a class a row checks, and each row's class is one of theirs.
func TestTheFakeAnswersEachEndpointTheServerCallsAndCountsIt(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 5)})
	acme := installationOf(t, base, "acme/widgets")
	installation := mint(t, base, "acme/widgets")
	acmeID := strconv.FormatInt(acme, 10)

	rows := []endpointRow{
		{name: "the App", class: "GET /app", method: "GET", path: "/app", token: "app_jwt", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				app := decode[struct {
					ID   int64  `json:"id"`
					Slug string `json:"slug"`
				}](t, body)
				if app.ID <= 0 || app.Slug == "" {
					t.Errorf("GET /app answered id %d slug %q; want an id and a slug", app.ID, app.Slug)
				}
			}},
		{name: "the installations", class: "GET /app/installations", method: "GET", path: "/app/installations?per_page=100&page=1", token: "app_jwt", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				var logins []string
				for _, entry := range decode[[]struct {
					Account struct {
						Login string `json:"login"`
					} `json:"account"`
					Permissions map[string]string `json:"permissions"`
				}](t, body) {
					logins = append(logins, entry.Account.Login)
					if entry.Permissions["contents"] != "read" || entry.Permissions["actions"] != "write" || entry.Permissions["pull_requests"] != "write" {
						t.Errorf("installation of %s grants %v; want contents read, actions and pull_requests write", entry.Account.Login, entry.Permissions)
					}
				}
				if !slices.Equal(logins, []string{"acme", "globex"}) {
					t.Errorf("the installations are of %v; want one for each owner, [acme globex]", logins)
				}
			}},
		{name: "one installation", class: "GET /app/installations/{installation}", method: "GET", path: "/app/installations/" + acmeID, token: "app_jwt", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if id := decode[struct {
					ID int64 `json:"id"`
				}](t, body).ID; id != acme {
					t.Errorf("the installation answered id %d; want %d", id, acme)
				}
			}},
		{name: "a token mint", class: "POST /app/installations/{installation}/access_tokens", method: "POST", path: "/app/installations/" + acmeID + "/access_tokens", token: "app_jwt",
			body: map[string]any{"permissions": map[string]string{"checks": "read", "contents": "read"}}, status: 201,
			check: func(t *testing.T, _ http.Header, body []byte) {
				minted := decode[struct {
					Token       string            `json:"token"`
					ExpiresAt   time.Time         `json:"expires_at"`
					Permissions map[string]string `json:"permissions"`
				}](t, body)
				if minted.Token == "" || strings.Count(minted.Token, ".") == 2 || time.Until(minted.ExpiresAt) < 50*time.Minute {
					t.Errorf("the mint answered token %q expiring %v; want a token that is no JWT, for an hour", minted.Token, minted.ExpiresAt)
				}
				if want := map[string]string{"checks": "read", "contents": "read"}; !maps.Equal(minted.Permissions, want) {
					t.Errorf("the token holds %v; want exactly the reads asked for, %v", minted.Permissions, want)
				}
			}},
		{name: "a repository's installation", class: "GET /repos/{owner}/{repo}/installation", method: "GET", path: "/repos/acme/widgets/installation", token: "app_jwt", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if id := decode[struct {
					ID int64 `json:"id"`
				}](t, body).ID; id != acme {
					t.Errorf("acme/widgets is of installation %d; want %d", id, acme)
				}
			}},
		{name: "the installation of an owner the fake serves none for", class: "GET /repos/{owner}/{repo}/installation", method: "GET", path: "/repos/initech/printer/installation", token: "app_jwt", status: 404},
		{name: "the App's webhook deliveries", class: "GET /app/hook/deliveries", method: "GET", path: "/app/hook/deliveries?per_page=100", token: "app_jwt", status: 200, check: emptyList},
		{name: "a redelivery", class: "POST /app/hook/deliveries/{delivery}/attempts", method: "POST", path: "/app/hook/deliveries/12/attempts", token: "app_jwt", status: 202},
		{name: "an installation's repositories", class: "GET /installation/repositories", method: "GET", path: "/installation/repositories?per_page=100&page=1", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				var names []string
				for _, repository := range decode[struct {
					Repositories []struct {
						FullName string `json:"full_name"`
					} `json:"repositories"`
				}](t, body).Repositories {
					names = append(names, repository.FullName)
				}
				if !slices.Equal(names, []string{"acme/gadgets", "acme/widgets"}) {
					t.Errorf("acme's installation lists %v; want [acme/gadgets acme/widgets]", names)
				}
			}},
		{name: "a GraphQL query", class: "POST /graphql", method: "POST", path: "/graphql", token: "installation",
			body: map[string]any{
				"query":     "query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { nameWithOwner } rateLimit { cost } }",
				"variables": map[string]string{"owner": "acme", "name": "widgets"},
			}, status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				data := decode[struct {
					Data struct {
						Repository struct {
							NameWithOwner string `json:"nameWithOwner"`
						} `json:"repository"`
						RateLimit struct {
							Cost int `json:"cost"`
						} `json:"rateLimit"`
					} `json:"data"`
				}](t, body).Data
				if data.RateLimit.Cost != 1 || data.Repository.NameWithOwner != "acme/widgets" {
					t.Errorf("the query answered %+v; want acme/widgets at a cost of 1 point", data)
				}
			}},
		{name: "a user token's account", class: "GET /user", method: "GET", path: "/user", token: "user", bearer: userToken, status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				user := decode[struct {
					ID    int64  `json:"id"`
					Login string `json:"login"`
				}](t, body)
				if user.ID <= 0 || user.Login == "" {
					t.Errorf("GET /user answered %+v; want a numeric id and a login", user)
				}
			}},
		{name: "a user token's account with no token", class: "GET /user", method: "GET", path: "/user", token: "none", status: 401},
		{name: "a user token's revocation", class: "DELETE /applications/{client_id}/token", method: "DELETE", path: "/applications/Iv1.githubfake/token", token: "none",
			header: http.Header{"Authorization": {"Basic SXYxLmdpdGh1YmZha2U6c2VjcmV0"}}, body: map[string]string{"access_token": userToken}, status: 204,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if len(body) != 0 {
					t.Errorf("the revocation answered %q; want no body", body)
				}
			}},
		{name: "the rate limit", class: "GET /rate_limit", method: "GET", path: "/rate_limit", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				resources := decode[struct {
					Resources map[string]struct {
						Limit int `json:"limit"`
					} `json:"resources"`
				}](t, body).Resources
				if resources["core"].Limit != 15000 || resources["graphql"].Limit != 12500 {
					t.Errorf("GET /rate_limit names core %d and graphql %d; want production's 15000 and 12500", resources["core"].Limit, resources["graphql"].Limit)
				}
			}},
		{name: "the repository", class: "GET /repos/{owner}/{repo}", method: "GET", path: "/repos/acme/widgets", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				repository := decode[struct {
					FullName      string `json:"full_name"`
					DefaultBranch string `json:"default_branch"`
				}](t, body)
				if repository.FullName != "acme/widgets" || repository.DefaultBranch != "main" {
					t.Errorf("the repository answered %+v; want acme/widgets with the default branch main", repository)
				}
			}},
		{name: "a branch's commit as a sha", class: "GET /repos/{owner}/{repo}/commits/{ref}", method: "GET", path: "/repos/acme/widgets/commits/main", token: "installation",
			header: http.Header{"Accept": {"application/vnd.github.sha"}}, status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if !wholeSHA.Match(bytes.TrimSpace(body)) {
					t.Errorf("the commit of main answered %q; want a whole sha", body)
				}
			}},
		{name: "a page of a head's check runs", class: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", method: "GET",
			path: "/repos/acme/widgets/commits/" + headSHA + "/check-runs?filter=all&per_page=2&page=1", token: "installation", status: 200,
			check: func(t *testing.T, header http.Header, body []byte) {
				page := decode[struct {
					TotalCount int `json:"total_count"`
					CheckRuns  []struct {
						HeadSHA string `json:"head_sha"`
					} `json:"check_runs"`
				}](t, body)
				if page.TotalCount != 5 || len(page.CheckRuns) != 2 || page.CheckRuns[0].HeadSHA != headSHA {
					t.Errorf("page 1 of 2 runs holds %d runs of %d; want 2 of the 5 the sample gives, at the head", len(page.CheckRuns), page.TotalCount)
				}
				if pages := linkPages(t, base, header.Get("Link")); !maps.Equal(pages, map[string]string{"next": "2", "last": "3"}) {
					t.Errorf("page 1 of 3 links the pages %v; want the next page 2 and the last page 3, under the fake's own URL", pages)
				}
			}},
		{name: "a head's check suites", class: "GET /repos/{owner}/{repo}/commits/{sha}/check-suites", method: "GET",
			path: "/repos/acme/widgets/commits/" + headSHA + "/check-suites?per_page=100&page=1", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				page := decode[struct {
					TotalCount  int         `json:"total_count"`
					CheckSuites []fakeSuite `json:"check_suites"`
				}](t, body)
				if page.TotalCount != 1 || len(page.CheckSuites) != 1 || page.CheckSuites[0].App.ID != 15368 ||
					page.CheckSuites[0].Status != "completed" || page.CheckSuites[0].LatestCheckRunsCount != 5 || page.CheckSuites[0].CreatedAt.IsZero() {
					t.Errorf("the head's suites are %s; want GitHub Actions' one completed suite of the 5 runs the sample gives, with its created_at", body)
				}
			}},
		{name: "a head's commit statuses", class: "GET /repos/{owner}/{repo}/commits/{sha}/status", method: "GET",
			path: "/repos/acme/widgets/commits/" + headSHA + "/status?per_page=100&page=1", token: "installation", status: 200,
			check: hasList("statuses")},
		{name: "a head's commit status list", class: "GET /repos/{owner}/{repo}/commits/{sha}/statuses", method: "GET",
			path: "/repos/acme/widgets/commits/" + headSHA + "/statuses?per_page=100&page=1", token: "installation", status: 200, check: emptyList},
		{name: "a check suite, of a suite the fake holds none of", class: "GET /repos/{owner}/{repo}/check-suites/{suite}", method: "GET",
			path: "/repos/acme/widgets/check-suites/5", token: "installation", status: 404},
		{name: "a page of a check suite's runs", class: "GET /repos/{owner}/{repo}/check-suites/{suite}/check-runs", method: "GET",
			path: "/repos/acme/widgets/check-suites/5/check-runs?filter=latest&per_page=100&page=1", token: "installation", status: 200,
			check: hasList("check_runs")},
		{name: "a commit's pull requests", class: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", method: "GET",
			path: "/repos/acme/widgets/commits/" + headSHA + "/pulls", token: "installation", status: 200, check: emptyList},
		{name: "a comparison page", class: "GET /repos/{owner}/{repo}/compare/{basehead}", method: "GET",
			path: "/repos/acme/widgets/compare/main..." + headSHA + "?per_page=1&page=2", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				comparison := decode[struct {
					Status  string            `json:"status"`
					Commits []json.RawMessage `json:"commits"`
				}](t, body)
				if comparison.Status != "behind" || len(comparison.Commits) != 1 {
					t.Errorf("page 2 of the comparison answered status %q with %d commits; want behind, with one commit", comparison.Status, len(comparison.Commits))
				}
			}},
		{name: "a branch", class: "GET /repos/{owner}/{repo}/git/ref/heads/{branch}", method: "GET", path: "/repos/acme/widgets/git/ref/heads/release/v1", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				ref := decode[struct {
					Ref    string `json:"ref"`
					Object struct {
						SHA string `json:"sha"`
					} `json:"object"`
				}](t, body)
				if ref.Ref != "refs/heads/release/v1" || !wholeSHA.MatchString(ref.Object.SHA) {
					t.Errorf("the branch answered %+v; want refs/heads/release/v1 at a whole sha", ref)
				}
			}},
		{name: "a tag", class: "GET /repos/{owner}/{repo}/git/ref/tags/{tag}", method: "GET", path: "/repos/acme/widgets/git/ref/tags/release%2Fv1", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				ref := decode[struct {
					Ref    string `json:"ref"`
					Object struct {
						SHA  string `json:"sha"`
						Type string `json:"type"`
					} `json:"object"`
				}](t, body)
				if ref.Ref != "refs/tags/release/v1" || !wholeSHA.MatchString(ref.Object.SHA) || ref.Object.Type != "commit" {
					t.Errorf("the tag answered %+v; want refs/tags/release/v1 at a commit's whole sha", ref)
				}
			}},
		{name: "a directory's tree", class: "GET /repos/{owner}/{repo}/git/trees/{tree}", method: "GET", path: "/repos/acme/widgets/git/trees/" + headSHA + "%3Adocs%2Fnotes", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if tree := decode[struct {
					SHA string `json:"sha"`
				}](t, body); !wholeSHA.MatchString(tree.SHA) {
					t.Errorf("the tree answered sha %q; want a whole sha", tree.SHA)
				}
			}},
		{name: "a blob", class: "GET /repos/{owner}/{repo}/git/blobs/{sha}", method: "GET", path: "/repos/acme/widgets/git/blobs/" + headSHA, token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if blob := decode[struct {
					Encoding string `json:"encoding"`
				}](t, body); blob.Encoding != "base64" {
					t.Errorf("the blob is encoded %q; want base64", blob.Encoding)
				}
			}},
		{name: "a commit's root tree", class: "GET /repos/{owner}/{repo}/git/commits/{sha}", method: "GET", path: "/repos/acme/widgets/git/commits/" + headSHA, token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				commit := decode[struct {
					SHA  string `json:"sha"`
					Tree struct {
						SHA string `json:"sha"`
					} `json:"tree"`
				}](t, body)
				if commit.SHA != headSHA || !wholeSHA.MatchString(commit.Tree.SHA) {
					t.Errorf("the commit answered %+v; want the commit asked for, with a whole root tree", commit)
				}
			}},
		{name: "a file's contents", class: "GET /repos/{owner}/{repo}/contents/{path}", method: "GET", path: "/repos/acme/widgets/contents/docs/notes/a.md?ref=" + headSHA, token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if file := decode[struct {
					Type     string `json:"type"`
					Encoding string `json:"encoding"`
				}](t, body); file.Type != "file" || file.Encoding != "base64" {
					t.Errorf("the contents answered %+v; want a base64 file", file)
				}
			}},
		{name: "a branch's classic protection", class: "GET /repos/{owner}/{repo}/branches/{branch}", method: "GET", path: "/repos/acme/widgets/branches/release%2Fv1", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				branch := decode[struct {
					Name       string `json:"name"`
					Protection struct {
						Enabled *bool `json:"enabled"`
					} `json:"protection"`
				}](t, body)
				if branch.Name != "release/v1" || branch.Protection.Enabled == nil || *branch.Protection.Enabled {
					t.Errorf("the branch answered %s; want release/v1 without classic protection, as each branch's rules are none", body)
				}
			}},
		{name: "a branch's rules", class: "GET /repos/{owner}/{repo}/rules/branches/{branch}", method: "GET", path: "/repos/acme/widgets/rules/branches/main?per_page=100&page=1", token: "installation", status: 200, check: emptyList},
		{name: "a ruleset", class: "GET /repos/{owner}/{repo}/rulesets/{id}", method: "GET", path: "/repos/acme/widgets/rulesets/7", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				ruleset := decode[struct {
					ID          int64     `json:"id"`
					Target      string    `json:"target"`
					Enforcement string    `json:"enforcement"`
					UpdatedAt   time.Time `json:"updated_at"`
					Conditions  struct {
						RefName struct {
							Include []string `json:"include"`
						} `json:"ref_name"`
					} `json:"conditions"`
					Rules []json.RawMessage `json:"rules"`
				}](t, body)
				if ruleset.ID != 7 || ruleset.Target != "branch" || ruleset.Enforcement != "active" || !slices.Equal(ruleset.Conditions.RefName.Include, []string{"~ALL"}) ||
					ruleset.Rules == nil || len(ruleset.Rules) != 0 {
					t.Errorf("ruleset 7 answered %s; want ruleset 7, an active branch ruleset of every branch that holds no rule, as each branch's rules are none", body)
				}
				if since := time.Since(ruleset.UpdatedAt); since < 0 || since > time.Minute {
					t.Errorf("ruleset 7 answered updated_at %s; want the fake's clock at the read, so no revision a webhook delivered is newer", ruleset.UpdatedAt)
				}
			}},
		{name: "a branch's open pull requests, of a branch with none", class: "GET /repos/{owner}/{repo}/pulls", method: "GET",
			path: "/repos/acme/widgets/pulls?head=acme%3Afeature&state=open&per_page=20&page=1", token: "installation", status: 200, check: emptyList},
		{name: "a pull request", class: "GET /repos/{owner}/{repo}/pulls/{number}", method: "GET", path: "/repos/acme/widgets/pulls/7", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				pull := decode[struct {
					Number int    `json:"number"`
					State  string `json:"state"`
					Head   struct {
						SHA string `json:"sha"`
					} `json:"head"`
				}](t, body)
				if pull.Number != 7 || pull.State != "open" || pull.Head.SHA != "2f524d5b01f04f974a67d3036d6410e4aae8f2e4" {
					t.Errorf("pull request 7 answered %+v; want open, at its seeded head", pull)
				}
			}},
		{name: "a pull request's close", class: "PATCH /repos/{owner}/{repo}/pulls/{number}", method: "PATCH", path: "/repos/acme/widgets/pulls/7", token: "installation",
			body: map[string]string{"state": "closed"}, status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if state := decode[struct {
					State string `json:"state"`
				}](t, body).State; state != "closed" {
					t.Errorf("the close answered state %q; want closed", state)
				}
			}},
		{name: "a pull request's merge", class: "PUT /repos/{owner}/{repo}/pulls/{number}/merge", method: "PUT", path: "/repos/acme/widgets/pulls/7/merge", token: "installation",
			body: map[string]string{"merge_method": "squash", "sha": headSHA}, status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				merge := decode[struct {
					SHA    string `json:"sha"`
					Merged bool   `json:"merged"`
				}](t, body)
				if !merge.Merged || !wholeSHA.MatchString(merge.SHA) {
					t.Errorf("the merge answered %+v; want merged, with a whole merge commit", merge)
				}
			}},
		{name: "a pull request's background merge", class: "PUT /repos/{owner}/{repo}/pulls/{number}/merge-async", method: "PUT", path: "/repos/acme/widgets/pulls/7/merge-async", token: "installation",
			body: map[string]string{"merge_method": "squash", "sha": headSHA}, status: 202,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if id := decode[struct {
					UUID string `json:"uuid"`
				}](t, body).UUID; id == "" {
					t.Errorf("the background merge answered %s; want its request id", body)
				}
			}},
		{name: "a background merge's state", class: "GET /repos/{owner}/{repo}/pulls/{number}/merge-async/{id}", method: "GET", path: "/repos/acme/widgets/pulls/7/merge-async/r1", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				state := decode[struct {
					Status  string `json:"status"`
					Details struct {
						SHA string `json:"sha"`
					} `json:"details"`
				}](t, body)
				if state.Status != "merged" || !wholeSHA.MatchString(state.Details.SHA) {
					t.Errorf("the background merge's state is %+v; want merged, with a whole merge commit", state)
				}
			}},
		{name: "a pull request's first commit", class: "GET /repos/{owner}/{repo}/pulls/{number}/commits", method: "GET", path: "/repos/acme/widgets/pulls/7/commits?per_page=1", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				commits := decode[[]struct {
					Commit struct {
						Author struct {
							Date time.Time `json:"date"`
						} `json:"author"`
					} `json:"commit"`
				}](t, body)
				if len(commits) != 1 || commits[0].Commit.Author.Date.IsZero() {
					t.Errorf("the commits answered %s; want one commit with its author's date", body)
				}
			}},
		{name: "a pull request's files", class: "GET /repos/{owner}/{repo}/pulls/{number}/files", method: "GET", path: "/repos/acme/widgets/pulls/7/files?per_page=100&page=1", token: "installation", status: 200, check: emptyList},
		{name: "an issue", class: "GET /repos/{owner}/{repo}/issues/{number}", method: "GET", path: "/repos/acme/widgets/issues/7", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if number := decode[struct {
					Number int `json:"number"`
				}](t, body).Number; number != 7 {
					t.Errorf("issue 7 answered number %d", number)
				}
			}},
		{name: "an issue's events", class: "GET /repos/{owner}/{repo}/issues/{number}/events", method: "GET", path: "/repos/acme/widgets/issues/7/events?per_page=100", token: "installation", status: 200, check: emptyList},
		{name: "an issue's comments", class: "GET /repos/{owner}/{repo}/issues/{number}/comments", method: "GET", path: "/repos/acme/widgets/issues/7/comments?per_page=100", token: "installation", status: 200, check: emptyList},
		{name: "a comment", class: "POST /repos/{owner}/{repo}/issues/{number}/comments", method: "POST", path: "/repos/acme/widgets/issues/7/comments", token: "installation",
			body: map[string]string{"body": "closing"}, status: 201,
			check: func(t *testing.T, _ http.Header, body []byte) {
				comment := decode[struct {
					ID   int64  `json:"id"`
					Body string `json:"body"`
				}](t, body)
				if comment.ID <= 0 || comment.Body != "closing" {
					t.Errorf("the comment answered %+v; want an id and the body posted", comment)
				}
			}},
		{name: "a label's add", class: "POST /repos/{owner}/{repo}/issues/{number}/labels", method: "POST", path: "/repos/acme/widgets/issues/7/labels", token: "installation",
			body: map[string][]string{"labels": {"merge-window:held"}}, status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				labels := decode[[]struct {
					Name string `json:"name"`
				}](t, body)
				if len(labels) != 1 || labels[0].Name != "merge-window:held" {
					t.Errorf("the add answered %s; want the label added", body)
				}
			}},
		{name: "a label's removal", class: "DELETE /repos/{owner}/{repo}/issues/{number}/labels/{name}", method: "DELETE", path: "/repos/acme/widgets/issues/7/labels/merge-window:held", token: "installation", status: 200, check: emptyList},
		{name: "a check run", class: "GET /repos/{owner}/{repo}/check-runs/{id}", method: "GET", path: "/repos/acme/widgets/check-runs/42", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				run := decode[struct {
					ID      int64  `json:"id"`
					Name    string `json:"name"`
					HeadSHA string `json:"head_sha"`
				}](t, body)
				if run.ID != 42 || run.Name == "" || !wholeSHA.MatchString(run.HeadSHA) {
					t.Errorf("check run 42 answered %+v; want run 42 with a name at a whole sha", run)
				}
			}},
		{name: "a check run's annotations", class: "GET /repos/{owner}/{repo}/check-runs/{id}/annotations", method: "GET", path: "/repos/acme/widgets/check-runs/42/annotations?per_page=100&page=1", token: "installation", status: 200, check: emptyList},
		{name: "a check run's creation", class: "POST /repos/{owner}/{repo}/check-runs", method: "POST", path: "/repos/acme/widgets/check-runs", token: "installation",
			body: map[string]string{"name": "merge-window", "head_sha": headSHA}, status: 201,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if id := decode[struct {
					ID int64 `json:"id"`
				}](t, body).ID; id <= 0 {
					t.Errorf("the created check run has id %d; want one", id)
				}
			}},
		{name: "a check run's output", class: "PATCH /repos/{owner}/{repo}/check-runs/{id}", method: "PATCH", path: "/repos/acme/widgets/check-runs/42", token: "installation",
			body: map[string]any{"output": map[string]string{"title": "t", "summary": "s"}}, status: 200},
		{name: "the workflows", class: "GET /repos/{owner}/{repo}/actions/workflows", method: "GET", path: "/repos/acme/widgets/actions/workflows?per_page=1", token: "installation", status: 200, check: hasList("workflows")},
		{name: "a workflow", class: "GET /repos/{owner}/{repo}/actions/workflows/{workflow}", method: "GET", path: "/repos/acme/widgets/actions/workflows/ci.yaml", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				if path := decode[struct {
					Path string `json:"path"`
				}](t, body).Path; path != ".github/workflows/ci.yaml" {
					t.Errorf("workflow ci.yaml answered the path %q; want .github/workflows/ci.yaml", path)
				}
			}},
		{name: "a workflow's runs", class: "GET /repos/{owner}/{repo}/actions/workflows/{workflow}/runs", method: "GET",
			path: "/repos/acme/widgets/actions/workflows/ci.yaml/runs?created=2026-12-01T00:00:00Z..2026-12-02T00:00:00Z&per_page=100&page=1", token: "installation", status: 200,
			check: hasList("workflow_runs")},
		{name: "a commit's workflow runs", class: "GET /repos/{owner}/{repo}/actions/runs", method: "GET", path: "/repos/acme/widgets/actions/runs?head_sha=" + headSHA, token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				page := decode[struct {
					TotalCount   int               `json:"total_count"`
					WorkflowRuns []fakeWorkflowRun `json:"workflow_runs"`
				}](t, body)
				if page.TotalCount != 1 || len(page.WorkflowRuns) != 1 || page.WorkflowRuns[0].HeadSHA != headSHA ||
					page.WorkflowRuns[0].CheckSuiteID <= 0 || page.WorkflowRuns[0].RunAttempt != 1 || page.WorkflowRuns[0].RunStartedAt.IsZero() {
					t.Errorf("the head's workflow runs are %s; want its suite's one attempt, with its start", body)
				}
			}},
		{name: "a workflow run", class: "GET /repos/{owner}/{repo}/actions/runs/{run}", method: "GET", path: "/repos/acme/widgets/actions/runs/77", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				run := decode[struct {
					ID      int64  `json:"id"`
					Status  string `json:"status"`
					HeadSHA string `json:"head_sha"`
				}](t, body)
				if run.ID != 77 || run.Status != "completed" || !wholeSHA.MatchString(run.HeadSHA) {
					t.Errorf("run 77 answered %+v; want run 77, completed, at a whole sha", run)
				}
			}},
		{name: "a run's jobs", class: "GET /repos/{owner}/{repo}/actions/runs/{run}/jobs", method: "GET", path: "/repos/acme/widgets/actions/runs/77/jobs?filter=latest&per_page=100&page=1", token: "installation", status: 200,
			check: hasList("jobs")},
		{name: "a run's attempt", class: "GET /repos/{owner}/{repo}/actions/runs/{run}/attempts/{attempt}", method: "GET", path: "/repos/acme/widgets/actions/runs/77/attempts/2", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				run := decode[struct {
					ID         int64 `json:"id"`
					RunAttempt int   `json:"run_attempt"`
				}](t, body)
				if run.ID != 77 || run.RunAttempt != 2 {
					t.Errorf("attempt 2 of run 77 answered %+v", run)
				}
			}},
		{name: "an attempt's jobs", class: "GET /repos/{owner}/{repo}/actions/runs/{run}/attempts/{attempt}/jobs", method: "GET", path: "/repos/acme/widgets/actions/runs/77/attempts/2/jobs?per_page=100&page=1", token: "installation", status: 200,
			check: hasList("jobs")},
		{name: "a run's artifacts", class: "GET /repos/{owner}/{repo}/actions/runs/{run}/artifacts", method: "GET", path: "/repos/acme/widgets/actions/runs/77/artifacts?per_page=100&page=1", token: "installation", status: 200,
			check: hasList("artifacts")},
		{name: "a workflow job", class: "GET /repos/{owner}/{repo}/actions/jobs/{job}", method: "GET", path: "/repos/acme/widgets/actions/jobs/88", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				job := decode[struct {
					ID         int64  `json:"id"`
					RunID      int64  `json:"run_id"`
					RunAttempt int    `json:"run_attempt"`
					HeadSHA    string `json:"head_sha"`
					Status     string `json:"status"`
				}](t, body)
				if job.ID != 88 || job.RunID <= 0 || job.RunAttempt != 1 || !wholeSHA.MatchString(job.HeadSHA) || job.Status != "completed" {
					t.Errorf("job 88 answered %+v; want job 88 of a run, attempt 1, completed, at a whole sha", job)
				}
			}},
		{name: "an artifact's download, of an artifact the fake holds none of", class: "GET /repos/{owner}/{repo}/actions/artifacts/{artifact}/zip", method: "GET", path: "/repos/acme/widgets/actions/artifacts/5/zip", token: "installation", status: 404},
		{name: "a run's force-cancel", class: "POST /repos/{owner}/{repo}/actions/runs/{run}/force-cancel", method: "POST", path: "/repos/acme/widgets/actions/runs/77/force-cancel", token: "installation", status: 202},
	}
	tokens := map[string]string{"installation": installation, "app_jwt": appJWT, "none": ""}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before := countsOf(t, base)
			response, body := call(t, row.method, base+row.path, cmp.Or(row.bearer, tokens[row.token]), row.body, row.header)
			if response.StatusCode != row.status {
				t.Fatalf("%s %s answered %d %s; want %d", row.method, row.path, response.StatusCode, body, row.status)
			}
			if row.check != nil {
				row.check(t, response.Header, body)
			}
			after := countsOf(t, base)
			if got := after.Requests[row.class][row.token] - before.Requests[row.class][row.token]; got != 1 {
				t.Errorf("the fake counted %d requests of %s with a %s token; want 1", got, row.class, row.token)
			}
			if got := total(after) - total(before); got != 1 {
				t.Errorf("the fake counted %d requests in all; want 1", got)
			}
		})
	}
	t.Run("each request the server's code sends", func(t *testing.T) {
		checked := map[string]bool{}
		for _, row := range rows {
			checked[row.class] = true
		}
		answered := map[string]bool{}
		for _, request := range serverRequests(t) {
			class := answeredAs(t, base, request, installation)
			switch {
			case class == "":
				t.Errorf("the server sends %s %s (%s), which the fake answers 501: no route names it", request.method, request.path, request.sites)
			case !checked[class]:
				t.Errorf("the fake answers the server's %s %s (%s) as %s, which no row of this test checks", request.method, request.path, request.sites, class)
			}
			answered[class] = true
		}
		for class := range checked {
			if !answered[class] {
				t.Errorf("a row checks %s, as which the fake answers no request the server's code sends", class)
			}
		}
	})
	t.Run("actual REST consumers", func(t *testing.T) {
		client := appClient(t, base)
		ctx := t.Context()
		token, err := client.RepositoryToken(ctx, "acme", "widgets")
		if err != nil {
			t.Fatalf("RepositoryToken over the fake: %v", err)
		}

		t.Run("installation catalog", func(t *testing.T) {
			if id, slug, err := client.AppIdentity(ctx); err != nil || id != 1 || slug != "githubfake" {
				t.Errorf("AppIdentity read %d %q, %v; want 1 githubfake", id, slug, err)
			}
			installations, err := client.ReadInstallations(ctx)
			if err != nil {
				t.Fatalf("ReadInstallations over the fake: %v", err)
			}
			var accounts []string
			for _, installation := range installations {
				accounts = append(accounts, installation.AccountLogin)
				if installation.ID <= 0 || installation.AppID != 1 || installation.AppSlug != "githubfake" || !installation.Live() ||
					installation.Granted["contents"] != "read" || installation.Granted["actions"] != "write" || installation.Granted["pull_requests"] != "write" {
					t.Errorf("ReadInstallations read %+v; want the live fake App with contents read, actions and pull_requests write", installation)
				}
				names, err := client.ReadInstallationRepositoriesByID(ctx, installation.ID)
				if err != nil {
					t.Fatalf("ReadInstallationRepositoriesByID(%d): %v", installation.ID, err)
				}
				want := map[string][]string{"acme": {"acme/gadgets", "acme/widgets"}, "globex": {"globex/plant"}}[installation.AccountLogin]
				if !slices.Equal(names, want) {
					t.Errorf("ReadInstallationRepositoriesByID(%d) read %v; want %v", installation.ID, names, want)
				}
			}
			if !slices.Equal(accounts, []string{"acme", "globex"}) {
				t.Errorf("ReadInstallations read accounts %v; want [acme globex]", accounts)
			}
			if installed, err := client.Installed(ctx, "initech", "printer"); err != nil || installed {
				t.Errorf("Installed of an absent owner read %t, %v; want false", installed, err)
			}
		})

		t.Run("OAuth user", func(t *testing.T) {
			oauth := githuboauth.New("Iv1.githubfake", "secret", base, base)
			if user, err := oauth.User(ctx, userToken); err != nil || user.ID <= 0 || user.Login == "" {
				t.Errorf("User read %+v, %v; want a numeric id and a login", user, err)
			}
			if _, err := oauth.User(ctx, ""); !errors.Is(err, githuboauth.ErrRefused) {
				t.Errorf("User with no token: %v; want ErrRefused", err)
			}
		})

		t.Run("repository data", func(t *testing.T) {
			if repository, err := client.Repository(ctx, token, "acme", "widgets"); err != nil ||
				repository.FullName != "acme/widgets" || repository.DefaultBranch != "main" || repository.Fork {
				t.Errorf("Repository read %+v, %v; want acme/widgets on main, not a fork", repository, err)
			}
			if authority, err := client.RepositoryAuthorityREST(ctx, githubapp.InstallationCredential(token), "acme", "widgets"); err != nil ||
				authority.ID <= 0 || authority.Visibility != "PUBLIC" {
				t.Errorf("RepositoryAuthorityREST read %+v, %v; want a public repository with an id", authority, err)
			}
			if sha, err := client.Ref(ctx, token, "acme", "widgets", "main"); err != nil || !wholeSHA.MatchString(sha) {
				t.Errorf("Ref of main read %q, %v; want a whole commit", sha, err)
			}
			if sha, err := client.Branch(ctx, token, "acme", "widgets", "release/v1"); err != nil || !wholeSHA.MatchString(sha) {
				t.Errorf("Branch of release/v1 read %q, %v; want a whole commit", sha, err)
			}
			if commit, err := client.GitCommit(ctx, token, "acme", "widgets", headSHA); err != nil || !wholeSHA.MatchString(commit.Tree) ||
				commit.Message != "Commit "+headSHA || len(commit.Parents) != 0 || !commit.CommittedAt.IsZero() {
				t.Errorf("GitCommit read %+v, %v; want the commit's root tree and message, with no parents or committer date", commit, err)
			}
			if dir, err := client.Dir(ctx, token, "acme", "widgets", headSHA, "docs/notes", notes.IsNote); err != nil ||
				!wholeSHA.MatchString(dir.SHA) || len(dir.Files) != 0 {
				t.Errorf("Dir read %+v, %v; want an empty tree with a whole sha", dir, err)
			}
			listing := githubapp.Dir{Files: []githubapp.DirFile{{Name: "a.md", Path: "docs/notes/a.md", SHA: headSHA}}}
			files, err := client.DirFiles(ctx, token, "acme", "widgets", listing)
			if content, found := files["a.md"]; err != nil || len(files) != 1 || !found || len(content) != 0 {
				t.Errorf("DirFiles read %v, %v; want a.md decoded from an empty base64 blob", files, err)
			}
			if content, err := client.File(ctx, token, "acme", "widgets", headSHA, "docs/notes/a.md"); err != nil || len(content) != 0 {
				t.Errorf("File read %q, %v; want an empty base64 file", content, err)
			}
		})

		t.Run("comment identity", func(t *testing.T) {
			before := time.Now().UTC()
			comment, err := client.CreateIssueComment(ctx, token, "acme", "widgets", 7, "closing")
			if err != nil {
				t.Fatalf("CreateIssueComment over the fake: %v", err)
			}
			if comment.ID <= 0 || comment.Body != "closing" || comment.UserLogin != "githubfake[bot]" || comment.AppID != 1 ||
				comment.CreatedAt.Before(before) || comment.CreatedAt.After(time.Now()) ||
				comment.HTMLURL != "https://github.com/acme/widgets/pull/7#issuecomment-"+strconv.FormatInt(comment.ID, 10) {
				t.Errorf("CreateIssueComment read %+v; want the posted comment, its URL and creation time, authored by githubfake[bot] through App 1", comment)
			}
		})

		t.Run("pull request merge answers", func(t *testing.T) {
			commit, err := client.SquashMergePullRequest(ctx, token, "acme", "widgets", 7, headSHA, "")
			if err != nil || !wholeSHA.MatchString(commit) {
				t.Fatalf("SquashMergePullRequest read %q, %v; want a whole merge commit", commit, err)
			}
			request, err := client.MergePullRequestAsync(ctx, token, "acme", "widgets", 7, headSHA)
			if err != nil || request == "" {
				t.Fatalf("MergePullRequestAsync read %q, %v; want a request id", request, err)
			}
			if state, err := client.MergeRequestStatus(ctx, token, "acme", "widgets", 7, request); err != nil ||
				state.Status != "merged" || state.SHA != commit || state.Message != "" {
				t.Errorf("MergeRequestStatus read %+v, %v; want merged at %s with no message", state, err, commit)
			}
			if labels, err := client.AddIssueLabel(ctx, token, "acme", "widgets", 7, "merge-window:held"); err != nil ||
				!slices.Equal(labels, []string{"merge-window:held"}) {
				t.Errorf("AddIssueLabel read %v, %v; want [merge-window:held]", labels, err)
			}
			if labels, err := client.RemoveIssueLabel(ctx, token, "acme", "widgets", 7, "merge-window:held"); err != nil || len(labels) != 0 {
				t.Errorf("RemoveIssueLabel read %v, %v; want no labels", labels, err)
			}
		})

		t.Run("check run answers", func(t *testing.T) {
			if run, err := client.CheckRun(ctx, token, "acme", "widgets", 42); err != nil ||
				run.ID != 42 || run.Name != "check" || run.AppID != 1 || !wholeSHA.MatchString(run.HeadSHA) {
				t.Errorf("CheckRun read %+v, %v; want run 42 named check, of App 1, at a whole commit", run, err)
			}
			if id, err := client.CreateCheckRun(ctx, token, "acme", "widgets", githubapp.CheckRunPost{
				Name: "merge-window", HeadSHA: headSHA, Status: "in_progress",
			}); err != nil || id <= 0 {
				t.Errorf("CreateCheckRun read %d, %v; want a positive run id", id, err)
			}
			runs, err := client.CommitCheckRuns(ctx, token, "acme", "widgets", headSHA, 10, nil)
			if err != nil || len(runs) != 5 {
				t.Fatalf("CommitCheckRuns read %d runs, %v; want the sample's 5 runs", len(runs), err)
			}
			for _, run := range runs {
				if run.GetID() <= 0 || run.GetName() == "" || run.GetHeadSHA() != headSHA || run.GetStatus() != "completed" ||
					run.GetConclusion() != "success" || run.GetApp().GetID() != 15368 || run.GetCheckSuite().GetID() <= 0 ||
					run.GetStartedAt().IsZero() || run.GetCompletedAt().IsZero() {
					t.Errorf("CommitCheckRuns read %+v; want a completed successful GitHub Actions run at the head, with its suite and times", run)
				}
			}
			if messages, err := client.CheckRunAnnotationMessages(ctx, token, "acme", "widgets", 42); err != nil || len(messages) != 0 {
				t.Errorf("CheckRunAnnotationMessages read %v, %v; want no annotations", messages, err)
			}
		})

		t.Run("workflow reads", func(t *testing.T) {
			if path, err := client.WorkflowPath(ctx, token, "acme", "widgets", "ci.yaml"); err != nil || path != ".github/workflows/ci.yaml" {
				t.Errorf("WorkflowPath read %q, %v; want .github/workflows/ci.yaml", path, err)
			}
			run, err := delivery.FetchWorkflowRun(ctx, clock.Real(), client, "acme", "widgets", 77)
			if err != nil {
				t.Fatalf("FetchWorkflowRun over the fake: %v", err)
			}
			started := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			if run.RunID != 77 || run.RunAttempt == nil || *run.RunAttempt != 1 || !wholeSHA.MatchString(run.HeadSHA) ||
				run.Path != ".github/workflows/ci.yaml" || run.Status != "completed" || run.Conclusion == nil || *run.Conclusion != "success" ||
				run.Repository != "acme/widgets" || run.HeadBranch == nil || *run.HeadBranch != "main" || run.Event == nil || *run.Event != "push" ||
				!run.StartedAt.Equal(started) || !run.HeadCommitAt.Equal(started) || run.CompletedAt == nil || !run.CompletedAt.Equal(started.Add(10*time.Minute)) {
				t.Errorf("FetchWorkflowRun read %+v; want completed successful attempt 1 of run 77, for ci.yaml on acme/widgets main, with its start and completion times", run)
			}
			runs, err := delivery.ListWorkflowEventRuns(ctx, client, "acme", "widgets", "ci.yaml", "push", started, started.Add(24*time.Hour))
			if err != nil || len(runs) != 0 {
				t.Errorf("ListWorkflowEventRuns read %v, %v; want no workflow runs in the listing", runs, err)
			}
			if jobs, whole, err := delivery.ListWorkflowRunJobs(ctx, clock.Real(), client, "acme", "widgets", 77); err != nil || !whole || len(jobs) != 0 {
				t.Errorf("ListWorkflowRunJobs read %v, whole %t, %v; want a whole empty listing", jobs, whole, err)
			}
			if jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, clock.Real(), client, "acme", "widgets", 77, 2); err != nil || len(jobs) != 0 {
				t.Errorf("ListWorkflowRunAttemptJobs read %v, %v; want no jobs", jobs, err)
			}
			if artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, clock.Real(), client, "acme", "widgets", 77, ""); err != nil || len(artifacts) != 0 {
				t.Errorf("ListWorkflowRunArtifacts read %v, %v; want no artifacts", artifacts, err)
			}
		})

		t.Run("CI repair objects", func(t *testing.T) {
			database := storetest.Open(t)
			readAt := time.Now().UTC()
			var raws []cievents.Raw
			for _, object := range []lanerepair.Object{
				{Kind: contracts.GithubWorkflowRun, Repo: "acme/widgets", ID: 77},
				{Kind: contracts.GithubWorkflowRun, Repo: "acme/widgets", ID: 77, Attempt: 2},
				{Kind: contracts.GithubWorkflowJob, Repo: "acme/widgets", ID: 88},
			} {
				answers, err := cievents.Readers()[object.Kind](ctx, client, token, object)
				if err != nil {
					t.Fatalf("the CI repair read %+v: %v", object, err)
				}
				for _, answer := range answers {
					envelope := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
						Kind: answer.Kind, Repo: object.Repo, ObjectID: answer.ID, Attempt: object.Attempt,
						Reason: contracts.RepairOverdue, BoundaryEpoch: backfillEpoch, ReadAt: readAt,
						Status: answer.Status, Phase: answer.Phase, Body: answer.Body,
					})
					data, err := json.Marshal(envelope)
					if err != nil {
						t.Fatal(err)
					}
					raws = append(raws, cievents.Raw{Subject: envelope.Topic, Data: data, StreamEpoch: backfillEpoch, StreamSeq: uint64(len(raws) + 1), PublishedAt: readAt})
				}
			}
			cieventstest.Apply(t, database.Pool, raws...)
			started := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			for _, attempt := range []int{1, 2} {
				var repository, sha, path, event, branch, status, conclusion string
				var began, updated time.Time
				if err := database.Pool.QueryRow(ctx, `select repo, head_sha, path, event, head_branch, status, conclusion, run_started_at, updated_at
					from ci_workflow_runs where run_id = 77 and run_attempt = $1`, attempt).
					Scan(&repository, &sha, &path, &event, &branch, &status, &conclusion, &began, &updated); err != nil {
					t.Fatalf("read the CI repair's stored attempt %d of run 77: %v", attempt, err)
				}
				if repository != "acme/widgets" || !wholeSHA.MatchString(sha) || path != ".github/workflows/ci.yaml" ||
					event != "push" || branch != "main" || status != "completed" || conclusion != "success" ||
					!began.Equal(started) || !updated.Equal(started.Add(10*time.Minute)) {
					t.Errorf("the CI repair stored attempt %d as %s %s %s %s %s %s %s %s %s; want the completed successful ci.yaml push on acme/widgets main, with its head and times",
						attempt, repository, sha, path, event, branch, status, conclusion, began, updated)
				}
			}
			var run int64
			var attempt int
			var sha, status, conclusion string
			var began, completed time.Time
			if err := database.Pool.QueryRow(ctx, `select run_id, run_attempt, head_sha, status, conclusion, started_at, completed_at
				from ci_workflow_jobs where job_id = 88`).Scan(&run, &attempt, &sha, &status, &conclusion, &began, &completed); err != nil {
				t.Fatalf("read the CI repair's stored job 88: %v", err)
			}
			if run != 88 || attempt != 1 || !wholeSHA.MatchString(sha) || status != "completed" || conclusion != "success" ||
				!began.Equal(started) || !completed.Equal(started.Add(10*time.Minute)) {
				t.Errorf("the CI repair stored job 88 as run %d attempt %d at %s, %s %s, %s to %s; want run 88 attempt 1, completed with success, with its head and times",
					run, attempt, sha, status, conclusion, began, completed)
			}
		})
	})
}

var notTheAPIBase = map[string]string{
	"internal/dispatch/githuboauth.Client.token": "the account link's token exchange goes to the GitHub web origin " +
		"(DISPATCH_GITHUB_WEB_ORIGIN), which the load stack leaves at github.com",
}

var unreadSites = map[string]string{
	"internal/dispatch/githubapp.Client.ArtifactZip": "the artifact's download from the storage URL GitHub's redirect " +
		"names, off the API base; the fake lists no artifact and answers each download 404, so it names no storage",
	"cmd/dispatch.ciBackfillRun.readHead": "a head's check runs, check suites and workflow runs (GET " +
		"/repos/{owner}/{repo}/commits/{sha}/check-runs, .../commits/{sha}/check-suites and .../actions/runs?head_sha=), " +
		"each path made by the func of its backfillLists row, a value the reading does not follow; the fake answers all three",
	"internal/dispatch/api.checkStatesCIAt":               ciRecordRead,
	"internal/dispatch/api.server.requireCIAbsence":       ciRecordRead,
	"internal/dispatch/delivery.CIIntake.recordWindow":    ciRecordRead,
	"internal/dispatch/delivery.WindowReconcile.readPull": ciRecordRead,
}

const ciRecordRead = "no GitHub route: it reads Dispatch's CI record from Postgres through cievents.Reader's " +
	"Read(ctx, repo, sha), an interface method the reading matches by name to githubapp.Client.Read(ctx, token, path), " +
	"so it takes the head's sha for a path"

var wholeRepositoryHoles = map[string]string{
	"cmd/dispatch.openMergeBotWriter": "each repository the merge bot writes to (DISPATCH_MERGE_BOT_MODES), whose " +
		"whole name brokertokens.readRepository joins to /repos/ at GET /repos/{owner}/{name}",
	"cmd/dispatch.startupState.startGitHubLoops": "each repository of the merge window's CI gate " +
		"(DISPATCH_MERGE_WINDOW_CI_GATE), which newMergeWindowLabels hands to brokertokens.Probe and whose whole " +
		"name brokertokens.readRepository joins to /repos/ at GET /repos/{owner}/{name}",
}

const proxyREST = "internal/dispatch/githubapi.proxyREST"

type serverRequest struct {
	method, path, sites string
}

func serverRequests(t *testing.T) []serverRequest {
	t.Helper()
	reading := readingOf(t)
	for _, problem := range reading.problems {
		t.Errorf("the reading of the server's code: %s", problem)
	}
	for fn, at := range reading.unread {
		if _, ok := unreadSites[fn]; !ok {
			t.Errorf("%s sends a request whose path the reading of the server's code cannot read (%v): make it readable, or name the function in unreadSites with why", fn, at)
		}
	}
	for fn := range unreadSites {
		if _, ok := reading.unread[fn]; !ok {
			t.Errorf("unreadSites names %s, which sends no request whose path the reading cannot read", fn)
		}
	}
	seen := map[string]bool{}
	var requests []serverRequest
	for _, c := range reading.calls {
		own := false
		for _, s := range c.sites {
			fn, _, _ := strings.Cut(s, " at ")
			if _, aside := notTheAPIBase[fn]; aside {
				seen[fn] = true
				continue
			}
			if fn == proxyREST {
				seen[fn] = true
				for _, path := range reading.proxyReads {
					requests = append(requests, serverRequest{method: c.method, path: path, sites: s})
				}
				continue
			}
			if rest, ok := strings.CutPrefix(c.path, "/repos/{}"); ok && wholeRepositoryHoles[fn] != "" {
				seen[fn] = true
				requests = append(requests, serverRequest{method: c.method, path: "/repos/7/7" + strings.ReplaceAll(rest, "{}", "7"), sites: s})
				continue
			}
			own = true
		}
		if own {
			requests = append(requests, serverRequest{method: c.method, path: strings.ReplaceAll(c.path, "{}", "7"), sites: strings.Join(c.sites, ", ")})
		}
	}
	for fn := range notTheAPIBase {
		if !seen[fn] {
			t.Errorf("notTheAPIBase names %s, which sends no request the reading of the server's code finds", fn)
		}
	}
	for fn := range wholeRepositoryHoles {
		if !seen[fn] {
			t.Errorf("wholeRepositoryHoles names %s, which sends no request under /repos/ whose next segment it fills", fn)
		}
	}
	if !seen[proxyREST] || len(reading.proxyReads) == 0 {
		t.Errorf("%s sends no request the reading of the server's code finds, or its pattern names no read (%v)", proxyREST, reading.proxyReads)
	}
	if len(requests) == 0 {
		t.Fatal("UNKNOWN: the reading of the server's code found no request")
	}
	return requests
}

func answeredAs(t *testing.T, base string, request serverRequest, token string) string {
	t.Helper()
	var body any
	switch {
	case request.path == "/graphql":
		body = map[string]string{"query": "{ rateLimit { cost } }"}
	case request.method == http.MethodPost || request.method == http.MethodPatch:
		body = map[string]any{}
	}
	before := countsOf(t, base)
	call(t, request.method, base+request.path, token, body, nil)
	after := countsOf(t, base)
	for class, byToken := range after.Requests {
		if sum(byToken) > sum(before.Requests[class]) {
			return class
		}
	}
	return ""
}

func sum(byToken map[string]int) int {
	n := 0
	for _, count := range byToken {
		n += count
	}
	return n
}

func total(counts githubfake.Counts) int {
	sum := counts.Unhandled
	for _, byToken := range counts.Requests {
		for _, count := range byToken {
			sum += count
		}
	}
	return sum
}

var linkPart = regexp.MustCompile(`<([^>]+)>; rel="([a-z]+)"`)

func linkPages(t *testing.T, base, link string) map[string]string {
	t.Helper()
	pages := map[string]string{}
	for _, part := range linkPart.FindAllStringSubmatch(link, -1) {
		if !strings.HasPrefix(part[1], base+"/") {
			t.Errorf("the %s link %q is not under the fake's URL %s", part[2], part[1], base)
		}
		parsed, err := url.Parse(part[1])
		if err != nil {
			t.Fatalf("the %s link %q: %v", part[2], part[1], err)
		}
		pages[part[2]] = parsed.Query().Get("page")
	}
	return pages
}

func emptyList(t *testing.T, _ http.Header, body []byte) {
	t.Helper()
	if list := decode[[]json.RawMessage](t, body); list == nil || len(list) != 0 {
		t.Errorf("answered %s; want an empty list", body)
	}
}

func hasList(key string) func(t *testing.T, header http.Header, body []byte) {
	return func(t *testing.T, _ http.Header, body []byte) {
		t.Helper()
		answer := decode[map[string]json.RawMessage](t, body)
		if _, ok := answer["total_count"]; !ok && key != "statuses" {
			t.Errorf("answered %s; want a total_count", body)
		}
		if list := decode[[]json.RawMessage](t, answer[key]); list == nil {
			t.Errorf("answered %s; want a list under %s", body, key)
		}
	}
}

// Each answer waits as long as a read of its endpoint class took in the sample; a class with no
// sample of its own waits as the repository read did; and -latency 0 answers with no wait: the
// fake's own handling of each request, timed without the network, takes no more than 50ms. It
// runs beside no other test, since it bounds the fake's answers on the wall clock, which tests
// beside it would slow.
func TestTheFakeDelaysByItsSample(t *testing.T) {
	oneSecond := sampleOf(map[string]time.Duration{"repository": time.Second, "pull_request": 0}, 1)
	waits := []struct {
		name, path string
		atLeast    bool
	}{
		{"a repository read", "/repos/acme/widgets", true},
		{"a read with no sample of its own", "/rate_limit", true},
		{"a pull request read", "/repos/acme/widgets/pulls/7", false},
	}
	base := serve(t, githubfake.Options{Latency: githubfake.LatencySample, Sample: oneSecond})
	for _, wait := range waits {
		t.Run(wait.name, func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			response, body := call(t, http.MethodGet, base+wait.path, "", nil, nil)
			took := time.Since(began)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", wait.path, response.StatusCode, body)
			}
			if wait.atLeast && took < time.Second {
				t.Errorf("GET %s answered in %v; want at least the sample's 1s", wait.path, took)
			}
			if !wait.atLeast && took >= time.Second {
				t.Errorf("GET %s answered in %v; want under 1s, as its own sample took no time", wait.path, took)
			}
		})
	}
	t.Run("-latency 0", func(t *testing.T) {
		t.Parallel()
		command, err := githubfake.ParseCommand(t.Context(), []string{"-latency", "0", "-repos", "acme/widgets"})
		if err != nil {
			t.Fatalf("ParseCommand: %v", err)
		}
		command.Options.Sample = oneSecond
		fake, err := githubfake.New(command.Options)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		for _, wait := range waits {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, wait.path, nil).WithContext(t.Context())
			began := time.Now()
			fake.ServeHTTP(recorder, request)
			if took := time.Since(began); took > 50*time.Millisecond {
				t.Errorf("with -latency 0, the fake took %v to answer GET %s; want no more than 50ms", took, wait.path)
			}
			if recorder.Code != http.StatusOK {
				t.Errorf("GET %s answered %d %s", wait.path, recorder.Code, recorder.Body)
			}
		}
	})
}

// Each request the fake counts leaves a line in its log that ties it to its caller and holds no text
// of the copy: a repository and a commit are numbers, in the order in which each first comes.
func TestTheFakeLogsEachRequestItCountsAndNoNameOfTheCopy(t *testing.T) {
	t.Parallel()
	const first, second = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	var log bytes.Buffer
	fake, err := githubfake.New(githubfake.Options{Repositories: repositories, Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 1), Log: &log})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	token := mint(t, server.URL, "acme/widgets")
	log.Reset()
	response, _ := call(t, http.MethodGet, server.URL+"/repos/globex/plant", token, nil, nil)
	unchanged := http.Header{"If-None-Match": {response.Header.Get("ETag")}}
	began := time.Now()
	for _, request := range []struct {
		path, token string
		header      http.Header
	}{
		{"/repos/globex/plant", token, unchanged},
		{"/repos/ACME/Widgets/installation", appJWT, nil},
		{"/repos/stranger/things/installation", appJWT, nil},
		{"/repos/acme/unlisted", token, nil},
		{"/repos/acme/widgets/commits/" + first + "/pulls?per_page=100", token, nil},
		{"/repos/acme/widgets/compare/main..." + second + "?per_page=1&page=2", token, nil},
		{"/repos/acme/widgets/compare/release%2Fnext..." + first, token, nil},
		{"/repos/acme/widgets/compare/" + second + "..." + first, token, nil},
		{"/repos/acme/widgets/commits/release", token, nil},
		{"/repos/acme/widgets/git/ref/heads/release/next", token, nil},
		{"/rate_limit", token, nil},
	} {
		call(t, http.MethodGet, server.URL+request.path, request.token, nil, request.header)
	}
	ended := time.Now()
	counts := countsOf(t, server.URL)
	want := []string{
		"GET /repos/{owner}/{repo} 200 installation repository=2 held=true commit=0",
		"GET /repos/{owner}/{repo} 304 installation repository=2 held=true commit=0",
		"GET /repos/{owner}/{repo}/installation 200 app_jwt repository=1 held=true commit=0",
		"GET /repos/{owner}/{repo}/installation 404 app_jwt repository=3 held=false commit=0",
		"GET /repos/{owner}/{repo} 200 installation repository=4 held=false commit=0",
		"GET /repos/{owner}/{repo}/commits/{sha}/pulls 200 installation repository=1 held=true commit=1",
		"GET /repos/{owner}/{repo}/compare/{default_branch}...{sha} 200 installation repository=1 held=true commit=2",
		"GET /repos/{owner}/{repo}/compare/{branch}...{sha} 200 installation repository=1 held=true commit=1",
		"GET /repos/{owner}/{repo}/compare/{sha}...{sha} 200 installation repository=1 held=true commit=1",
		"GET /repos/{owner}/{repo}/commits/{ref} 200 installation repository=1 held=true commit=0",
		"GET /repos/{owner}/{repo}/git/ref/heads/{branch} 200 installation repository=1 held=true commit=0",
		"GET /rate_limit 200 installation repository=0 held=false commit=0",
	}
	var got []string
	for index, line := range strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n") {
		rest, logged := strings.CutPrefix(line, "githubfake: request ")
		fields := strings.SplitN(rest, " ", 3)
		if !logged || len(fields) != 3 {
			t.Fatalf("the fake logged %q; want its time, its caller's address and the request", line)
		}
		at, err := time.Parse(time.RFC3339Nano, fields[0])
		if err != nil || at.Location() != time.UTC || index > 0 && (at.Before(began) || at.After(ended)) {
			t.Errorf("the line %q names the time %s (%v); want one in UTC from %s to %s", line, fields[0], err, began.UTC(), ended.UTC())
		}
		if host, port, err := net.SplitHostPort(fields[1]); err != nil || host != "127.0.0.1" || port == "" {
			t.Errorf("the line %q names the caller %q; want its address and port", line, fields[1])
		}
		got = append(got, fields[2])
	}
	if !slices.Equal(got, want) {
		t.Errorf("the fake logged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var about []string
	for _, a := range counts.CommitAnswers {
		if a.From != "127.0.0.1" || a.At.Before(began) || a.At.After(ended) {
			t.Errorf("the fake lists the answer %+v; want its caller's address and a time from %s to %s", a, began.UTC(), ended.UTC())
		}
		about = append(about, a.Kind)
	}
	if want := []string{githubfake.CommitPulls, githubfake.CommitCompare, githubfake.CommitCompare, githubfake.CommitCompare}; !slices.Equal(about, want) {
		t.Errorf("the fake lists the answers %q about a commit's pull requests or its comparison; want %q", about, want)
	}
	if counted := total(counts); counted != len(want)+2 {
		t.Errorf("the fake counted %d requests; want the %d it logged and the 2 of the mint before them", counted, len(want))
	}
}

// On a copy of production the fake's log may hold counts, kinds and ids only. So a made-up word in
// an owner, a repository, a branch, a file, a method, a query and a merge comes out in no line of the
// log and in no error the fake returns, and the line for a request it cannot answer names the
// method, the path's shape, the status and the place in the query.
func TestTheFakesLogAndItsErrorsHoldNoTextOfTheCopy(t *testing.T) {
	t.Parallel()
	const word, repository = "plover", "plover-works/plover-ledger"
	holdsNone := func(what, text string) {
		t.Helper()
		if strings.Contains(strings.ToLower(text), word) {
			t.Errorf("%s: %q holds %q, text of the copy", what, text, word)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- githubfake.Serve(ctx, githubfake.Command{Listen: "127.0.0.1:0", Options: githubfake.Options{
			Repositories: []string{repository, "plover-works/teams", "teams/pulls"}, Latency: githubfake.LatencyNone,
			Heads: []githubfake.Head{{Repository: repository, Number: 7, SHA: headSHA, State: "open", IssueKey: "PLOVER-7"}},
		}}, writer)
		_ = writer.Close()
	}()
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		for scanner := bufio.NewScanner(reader); scanner.Scan(); {
			lines <- scanner.Text()
		}
	}()
	next := func(what string) string {
		t.Helper()
		select {
		case line := <-lines:
			holdsNone(what, line)
			return line
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the fake wrote no line", what)
			return ""
		}
	}

	first := next("the first line")
	address := regexp.MustCompile(`listening on (127\.0\.0\.1:[0-9]+)`).FindStringSubmatch(first)
	if address == nil {
		t.Fatalf("the first line %q names no address", first)
	}
	if want := "githubfake: listening on " + address[1] + ", latency 0, installations 2, repositories 3, heads 1"; first != want {
		t.Errorf("the first line is\n%s\nwant\n%s", first, want)
	}
	base := "http://" + address[1]

	for _, row := range []struct{ method, path, want string }{
		{http.MethodGet, "/repos/" + repository + "/teams", "GET /repos/{owner}/{repo}/teams"},
		{http.MethodGet, "/repos/" + repository + "/teams?name=plover", "GET /repos/{owner}/{repo}/teams"},
		{http.MethodDelete, "/repos/" + repository, "DELETE /repos/{owner}/{repo}"},
		{http.MethodDelete, "/repos/plo%76er-works/plover%2Fledger", "DELETE /repos/{owner}/{repo}"},
		{http.MethodGet, "/repos/teams/pulls/pulls/7/requested_reviewers", "GET /repos/{owner}/{repo}/pulls/{number}/requested_reviewers"},
		{http.MethodDelete, "/repos/" + repository + "/contents/docs/plover.md", "DELETE /repos/{owner}/{repo}/contents/{path}"},
		{http.MethodDelete, "/repos/" + repository + "/git/refs/heads/plover/teams", "DELETE /repos/{owner}/{repo}/git/refs/heads/{branch}"},
		{http.MethodGet, "/repos/" + repository + "/plover/7", "GET /repos/{owner}/{repo}/{other}/{other}"},
		{http.MethodGet, "/repos/" + repository + "/", "GET /repos/{owner}/{repo}/"},
		{http.MethodGet, "/orgs/plover-works/teams/plover-crew/members", "GET /orgs/{org}/teams/{team_slug}/members"},
		{http.MethodGet, "/users/plover/repos", "GET /users/{username}/repos"},
		{http.MethodGet, "/plover/teams", "GET /{other}/{other}"},
		{"PLOVER", "/repos/" + repository, "{method} /repos/{owner}/{repo}"},
	} {
		what := row.method + " " + row.path
		if response, body := call(t, row.method, base+row.path, appJWT, nil, nil); response.StatusCode != http.StatusNotImplemented {
			t.Fatalf("%s answered %d %s; want 501", what, response.StatusCode, body)
		}
		if line, want := next(what), "githubfake: no handler for "+row.want+" 501"; line != want {
			t.Errorf("%s is logged as\n%s\nwant\n%s", what, line, want)
		}
	}

	for _, row := range []struct{ query, from, want string }{
		{`mutation plover { plover }`, `mutation`, "a query it cannot read: an operation other than query"},
		{`{ rateLimit { cost } } plover`, `plover`, "a query it cannot read: text after the operation"},
		{`{ repository(owner "plover") { id } }`, `"plover`, `a query it cannot read: no ":" where one belongs`},
		{`{ "plover" }`, `"plover`, "a query it cannot read: no name where one belongs"},
		{`{ repository(owner: "plover) { id } }`, `"plover`, "a query it cannot read: a string with no end"},
		{`{ repository(owner: "plover\q") { id } }`, `"plover`, "a query it cannot read: a string that does not decode"},
		{`{ ...plover }`, `plover`, "a query it cannot read: a fragment spread"},
		{`{ plover @include(if: true) { id } }`, `@`, "a query it cannot read: a directive"},
		{`{ teams: plover { login } }`, `plover`, "a query it cannot answer: a field that Query does not hold"},
		{`{ ... on Plover { id } }`, `Plover`, "a query it cannot answer: a fragment on a type that the fake does not hold"},
		{`{ plover: rateLimit }`, `rateLimit`, "a query it cannot answer: a field of Query with no selection"},
		{`{ plover: rateLimit { cost { plover } } }`, `cost`, "a query it cannot answer: a selection of a scalar field of RateLimit"},
	} {
		if response, body := call(t, http.MethodPost, base+"/graphql", appJWT, map[string]string{"query": row.query}, nil); response.StatusCode != http.StatusNotImplemented {
			t.Fatalf("the query %s answered %d %s; want 501", row.query, response.StatusCode, body)
		}
		want := fmt.Sprintf("githubfake: no handler for POST /graphql 501: %s, at byte %d of the query with SHA-256 %s", row.want, strings.Index(row.query, row.from), sha256Hex(row.query))
		if line := next(row.query); line != want {
			t.Errorf("the query %s is logged as\n%s\nwant\n%s", row.query, line, want)
		}
	}
	call(t, http.MethodPost, base+"/graphql", appJWT, word, nil)
	if line, want := next("a body that is a string"), "githubfake: no handler for POST /graphql 501: a body that is no GraphQL request"; line != want {
		t.Errorf("a body that is a string is logged as\n%s\nwant\n%s", line, want)
	}

	for _, row := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/repos/" + repository + "/contents/docs/plover.md", nil},
		{http.MethodGet, "/repos/" + repository + "/branches/plover/teams", nil},
		{http.MethodGet, "/repos/" + repository + "/compare/main...plover", nil},
		{http.MethodPut, githubfake.LimitsPath, map[string]int{"core": 100}},
		{http.MethodPost, githubfake.CIMadePath, nil},
	} {
		if response, body := call(t, row.method, base+row.path, appJWT, row.body, nil); response.StatusCode != http.StatusOK {
			t.Errorf("%s %s answered %d %s; want 200", row.method, row.path, response.StatusCode, body)
		}
		next(row.method + " " + row.path)
	}

	if response, body := call(t, http.MethodPost, base+githubfake.MergesPath, "", map[string]string{"merged_at": word}, nil); response.StatusCode != http.StatusBadRequest {
		t.Errorf("a merge at no time answered %d %s; want 400", response.StatusCode, body)
	} else {
		holdsNone("the answer to a merge at no time", string(body))
	}
	tell := func(base string, merge githubfake.Merge) error {
		return githubfake.TellMerge(t.Context(), testClient, base, merge)
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	_, unowned := githubfake.New(githubfake.Options{Repositories: []string{word}, Latency: githubfake.LatencyNone})
	_, listed := githubfake.ParseCommand(t.Context(), []string{"-repos", "acme/widgets," + word})
	_, extra := githubfake.ParseCommand(t.Context(), []string{"-repos", "acme/widgets", repository})
	now := time.Now()
	for what, err := range map[string]error{
		"a fake of a repository without an owner": unowned,
		"-repos with an entry without an owner":   listed,
		"an argument after the flags":             extra,
		"a merge in no repository":                tell(base, githubfake.Merge{Repository: word, Number: 7, Author: word, MergedAt: now}),
		"a merge of no pull request":              tell(base, githubfake.Merge{Repository: repository, Author: word, MergedAt: now}),
		"a merge by nobody":                       tell(base, githubfake.Merge{Repository: repository, Number: 7, MergedAt: now}),
		"a merge at no time":                      tell(base, githubfake.Merge{Repository: repository, Number: 7, Author: word}),
		"a merge told to a fake that is gone":     tell(gone.URL, githubfake.Merge{Repository: repository, Number: 7, Author: word, MergedAt: now}),
	} {
		if err == nil {
			t.Errorf("%s was taken; want an error", what)
			continue
		}
		holdsNone(what, err.Error())
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("Serve ended with %v; want nil once its context ended", err)
	}
	for line := range lines {
		t.Errorf("the fake wrote the line %q for no request", line)
	}
}

// A request no route names, and a GraphQL query of a field the fake does not hold, are answered
// 501 with the fake's message and counted unhandled, so an endpoint the table missed shows in the
// first run as a count, not as nothing; and no request the server's code sends is one of them.
func TestTheFakeAnswersAPathItDoesNotKnowWith501AndCountsItUnhandled(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	fake, err := githubfake.New(githubfake.Options{Repositories: repositories, Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 1), Log: &log})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/repos/acme/widgets/teams", nil},
		{http.MethodDelete, "/repos/acme/widgets", nil},
		{http.MethodPost, "/graphql", map[string]string{"query": "{ viewer { login } }"}},
	} {
		response, body := call(t, request.method, server.URL+request.path, appJWT, request.body, nil)
		if response.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s %s answered %d; want 501", request.method, request.path, response.StatusCode)
		}
		if message := decode[struct {
			Message string `json:"message"`
		}](t, body).Message; message != "githubfake: no handler" {
			t.Errorf("%s %s answered the message %q; want \"githubfake: no handler\"", request.method, request.path, message)
		}
	}
	counts := countsOf(t, server.URL)
	if counts.Unhandled != 3 {
		t.Errorf("the fake counted %d unhandled requests; want 3", counts.Unhandled)
	}
	if total(counts) != 3 {
		t.Errorf("the fake counted %v; want the three requests as unhandled alone", counts.Requests)
	}
	if !strings.Contains(log.String(), "DELETE /repos/{owner}/{repo} 501\n") || !strings.Contains(log.String(), "a field that Query does not hold, at byte 2 ") {
		t.Errorf("the fake logged %q; want each unhandled request named, the query by the place of the field it does not hold", log.String())
	}
	for _, request := range serverRequests(t) {
		log.Reset()
		if class := answeredAs(t, server.URL, request, appJWT); class == "" {
			t.Errorf("the server's %s %s (%s) is answered 501 and counted unhandled: %s", request.method, request.path, request.sites, strings.TrimSpace(log.String()))
		}
	}
	if counts := countsOf(t, server.URL); counts.Unhandled != 3 {
		t.Errorf("after the server's requests the fake counted %d unhandled requests; want the 3 it does not know", counts.Unhandled)
	}
}

// The server's counter (githubrate.Counter) counts only an answer that names its counter in
// X-RateLimit-Resource, for an installation token it registered, and charges neither GET
// /rate_limit nor a 304. The fake answers so for each installation token, with production's
// limits and a window of one hour from its start, and its own budget counts agree with the
// counter's.
func TestTheFakeAnswersTheHeadersTheServersCounterCounts(t *testing.T) {
	t.Parallel()
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 1)})
	installation := mint(t, base, "acme/widgets")
	counter := githubrate.NewCounter()
	counter.Register(installation, "acme")
	client := &http.Client{Transport: counter.Transport(base, testTransport)}
	ctx := githubrate.WithCaller(t.Context(), "results")

	send := func(method, path, etag string, body any) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			encoded, _ := json.Marshal(body)
			reader = bytes.NewReader(encoded)
		}
		request, err := http.NewRequestWithContext(ctx, method, base+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+installation)
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = response.Body.Close() }()
		read, _ := io.ReadAll(response.Body)
		return response, read
	}
	first, _ := send(http.MethodGet, "/repos/acme/widgets", "", nil)
	second, _ := send(http.MethodGet, "/repos/acme/widgets/pulls/7", "", nil)
	query, _ := send(http.MethodPost, "/graphql", "", map[string]string{"query": "{ rateLimit { cost } }"})
	if _, body := send(http.MethodGet, "/rate_limit", "", nil); !bytes.Contains(body, []byte(`"used":2`)) {
		t.Errorf("GET /rate_limit answered %s; want the core counter's 2 used", body)
	}
	etag := first.Header.Get("ETag")
	if notModified, _ := send(http.MethodGet, "/repos/acme/widgets", etag, nil); etag == "" || notModified.StatusCode != http.StatusNotModified {
		t.Errorf("a read naming the ETag %q of an unchanged answer was answered %d; want 304", etag, notModified.StatusCode)
	}

	started := countsOf(t, base).Started
	reset := strconv.FormatInt(started.Add(time.Hour).Unix(), 10)
	for _, answer := range []struct {
		name     string
		response *http.Response
		resource string
		used     string
		limit    string
	}{
		{"the first core read", first, "core", "1", "15000"},
		{"the second core read", second, "core", "2", "15000"},
		{"the query", query, "graphql", "1", "12500"},
	} {
		header := answer.response.Header
		limit, _ := strconv.Atoi(answer.limit)
		used, _ := strconv.Atoi(answer.used)
		if header.Get("X-RateLimit-Resource") != answer.resource || header.Get("X-RateLimit-Used") != answer.used ||
			header.Get("X-RateLimit-Limit") != answer.limit || header.Get("X-RateLimit-Remaining") != strconv.Itoa(limit-used) ||
			header.Get("X-RateLimit-Reset") != reset {
			t.Errorf("%s answered X-RateLimit-* %v; want resource %s, used %s of %s, reset %s",
				answer.name, header, answer.resource, answer.used, answer.limit, reset)
		}
	}

	core, graphql := counter.Own("acme")
	if core["results"] != 2 || graphql["results"] != 1 {
		t.Errorf("the server's counter counted core %v and graphql %v; want 2 core and 1 graphql under results", core, graphql)
	}
	budgets := countsOf(t, base).Installations["inst-1"]
	if budgets.Core.Charged != 2 || budgets.GraphQL.Charged != 1 || budgets.Core.Limit != 15000 || budgets.GraphQL.Limit != 12500 {
		t.Errorf("the fake charged inst-1 %+v; want 2 core of 15000 and 1 graphql of 12500, as the counter counted", budgets)
	}
	if len(budgets.Core.Windows) != 1 || budgets.Core.Windows[0].Used != 2 || !budgets.Core.Windows[0].Reset.Equal(started.Add(time.Hour)) {
		t.Errorf("inst-1's core windows are %+v; want one window of an hour from the start, with 2 used", budgets.Core.Windows)
	}
}

// A head's check runs are drawn from the sample's check-run counts with the head's sha as the
// seed, so the copy's seed and the fake agree on them and each read of a head answers the same
// runs.
func TestAHeadAnswersTheSameRunsOnEachRead(t *testing.T) {
	t.Parallel()
	sample := sampleOf(nil, 2, 3, 5, 7, 11, 13, 17, 19)
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sample})
	installation := mint(t, base, "acme/widgets")
	type run struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
	}
	read := func(sha string) (int, []run) {
		t.Helper()
		response, body := call(t, http.MethodGet, base+"/repos/acme/widgets/commits/"+sha+"/check-runs?filter=all&per_page=100", installation, nil, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("the check runs of %s answered %d %s", sha, response.StatusCode, body)
		}
		page := decode[struct {
			TotalCount int   `json:"total_count"`
			CheckRuns  []run `json:"check_runs"`
		}](t, body)
		return page.TotalCount, page.CheckRuns
	}
	counts := map[int]bool{}
	for number := range 40 {
		sha := githubfake.HeadSHA("acme/widgets", number)
		count, runs := read(sha)
		again, rerun := read(sha)
		if count != again || !slices.Equal(runs, rerun) {
			t.Fatalf("head %s answered %d runs, then %d different runs", sha, count, again)
		}
		if !slices.Contains([]int{2, 3, 5, 7, 11, 13, 17, 19}, count) || len(runs) != count {
			t.Errorf("head %s has %d runs listing %d; want a count the sample holds, listed whole", sha, count, len(runs))
		}
		if seeded := sample.CheckRunCount(sha); seeded != count {
			t.Errorf("head %s answers %d runs where the seed reads %d", sha, count, seeded)
		}
		counts[count] = true
	}
	if len(counts) < 2 {
		t.Errorf("40 heads all answered %v runs; want the counts drawn from the sample by each head", counts)
	}
}

// `loadgen github-fake` is ParseCommand then Serve: it serves the fake on -listen, names the
// address it took in its first log line, serves an installation for each owner of -repos, and
// stops serving when its context ends. It refuses an argument line it cannot serve.
func TestTheCommandServesTheFakeUntilItsContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		command, err := githubfake.ParseCommand(ctx, []string{"-listen", "127.0.0.1:0", "-latency", "0", "-repos", "acme/widgets,globex/plant"})
		if err == nil {
			err = githubfake.Serve(ctx, command, writer)
		}
		done <- err
		_ = writer.Close()
	}()
	lines := bufio.NewReader(reader)
	first, err := lines.ReadString('\n')
	if err != nil {
		t.Fatalf("Serve wrote no line: %v (it returned %v)", err, <-done)
	}
	go func() { _, _ = io.Copy(io.Discard, lines) }()
	address := regexp.MustCompile(`listening on (127\.0\.0\.1:[0-9]+)`).FindStringSubmatch(first)
	if address == nil {
		t.Fatalf("Serve's first line %q names no address it listens on", first)
	}
	served := "http://" + address[1]
	counts := countsOf(t, served)
	if len(counts.Installations) != 2 {
		t.Errorf("the command's fake serves the installations %v; want one for each owner of -repos", counts.Installations)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve ended with %v; want nil once its context ended", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve still serves 10s after its context ended")
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-latency", "sample"}, {"-latency", "fast", "-repos", "acme/widgets"}, {"-repos", "acme"},
		{"-repos", "acme/widgets", "-pg-file", filepath.Join(t.TempDir(), "absent")}, {"-repos", "acme/widgets", "-pg-file", empty},
	} {
		if _, err := githubfake.ParseCommand(t.Context(), args); err == nil {
			t.Errorf("ParseCommand(%q) took it; want a refusal: no -repos, a -latency other than sample or 0, a repository that is not owner/name, or a -pg-file it cannot read", args)
		}
	}
}

func sha256Hex(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

func syntheticPricingCommand(t *testing.T, table string) githubfake.Command {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic-graphql-costs.json")
	if err := os.WriteFile(path, []byte(table), 0o600); err != nil {
		t.Fatal(err)
	}
	command, err := githubfake.ParseCommand(t.Context(), []string{"-repos", "acme/widgets", "-latency", "0", "-graphql-costs", path})
	if err != nil {
		t.Fatalf("ParseCommand with a SYNTHETIC cost table: %v", err)
	}
	command.Options.Sample = sampleOf(nil, 1)
	return command
}

type pricingSnapshot struct {
	TableSHA256 string         `json:"table_sha256"`
	Formula     string         `json:"formula"`
	Priced      map[string]int `json:"priced"`
	Unpriced    map[string]int `json:"unpriced"`
}

func pricingOf(t *testing.T, base string) pricingSnapshot {
	t.Helper()
	response, body := call(t, http.MethodGet, base+githubfake.CountsPath, "", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d %s", githubfake.CountsPath, response.StatusCode, body)
	}
	counts := decode[struct {
		Pricing *pricingSnapshot `json:"graphql_pricing"`
	}](t, body)
	if counts.Pricing == nil {
		t.Fatalf("counts %s hold no graphql_pricing object", body)
	}
	return *counts.Pricing
}

func TestGraphQLPricingCommandRejectsInvalidTables(t *testing.T) {
	t.Parallel()
	valid := fmt.Sprintf(`{"kind":"SYNTHETIC.repository","query_sha256":%q,"cost":7,"source":"SYNTHETIC test fixture, not a GitHub measurement"}`, sha256Hex("{ rateLimit { cost } }"))
	_ = syntheticPricingCommand(t, "["+valid+"]")
	for _, row := range []struct {
		name, table string
	}{
		{"malformed", "["},
		{"object", "{}"},
		{"null", "null"},
		{"empty", ""},
		{"trailing JSON", "[" + valid + "] []"},
		{"trailing garbage", "[" + valid + "] trailing"},
		{"missing kind", "[" + strings.Replace(valid, `"kind":"SYNTHETIC.repository",`, "", 1) + "]"},
		{"blank kind", "[" + strings.Replace(valid, "SYNTHETIC.repository", " ", 1) + "]"},
		{"missing hash", "[" + strings.Replace(valid, `"query_sha256":"`+sha256Hex("{ rateLimit { cost } }")+`",`, "", 1) + "]"},
		{"uppercase hash", "[" + strings.Replace(valid, sha256Hex("{ rateLimit { cost } }"), strings.ToUpper(sha256Hex("{ rateLimit { cost } }")), 1) + "]"},
		{"short hash", "[" + strings.Replace(valid, sha256Hex("{ rateLimit { cost } }"), "abc", 1) + "]"},
		{"nonhex hash", "[" + strings.Replace(valid, sha256Hex("{ rateLimit { cost } }"), strings.Repeat("g", 64), 1) + "]"},
		{"missing cost", "[" + strings.Replace(valid, `"cost":7,`, "", 1) + "]"},
		{"zero cost", "[" + strings.Replace(valid, `"cost":7`, `"cost":0`, 1) + "]"},
		{"negative cost", "[" + strings.Replace(valid, `"cost":7`, `"cost":-1`, 1) + "]"},
		{"fractional cost", "[" + strings.Replace(valid, `"cost":7`, `"cost":1.5`, 1) + "]"},
		{"string cost", "[" + strings.Replace(valid, `"cost":7`, `"cost":"7"`, 1) + "]"},
		{"missing source", "[" + strings.Replace(valid, `,"source":"SYNTHETIC test fixture, not a GitHub measurement"`, "", 1) + "]"},
		{"blank source", "[" + strings.Replace(valid, "SYNTHETIC test fixture, not a GitHub measurement", " ", 1) + "]"},
		{"nonobject variables", "[" + strings.TrimSuffix(valid, "}") + `,"variables":[]}]`},
		{"duplicate", "[" + valid + "," + valid + "]"},
		{"reordered variable keys", "[" + strings.TrimSuffix(valid, "}") + `,"variables":{"owner":"acme","page":2}},` + strings.TrimSuffix(valid, "}") + `,"variables":{"page":2,"owner":"acme"}}]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "synthetic-invalid-costs.json")
			if err := os.WriteFile(path, []byte(row.table), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := githubfake.ParseCommand(t.Context(), []string{"-repos", "acme/widgets", "-latency", "0", "-graphql-costs", path}); err == nil || !strings.Contains(err.Error(), "-graphql-costs") {
				t.Errorf("ParseCommand with %s returned %v; want a -graphql-costs refusal", row.table, err)
			}
		})
	}
	for _, path := range []string{filepath.Join(t.TempDir(), "absent"), t.TempDir()} {
		if _, err := githubfake.ParseCommand(t.Context(), []string{"-repos", "acme/widgets", "-graphql-costs", path}); err == nil || !strings.Contains(err.Error(), "-graphql-costs") {
			t.Errorf("ParseCommand with unreadable %s returned %v; want a -graphql-costs refusal", path, err)
		}
	}
}

func TestGraphQLPricingNewRejectsInvalidEntries(t *testing.T) {
	t.Parallel()
	valid := map[string]any{
		"kind": "SYNTHETIC.repository", "query_sha256": sha256Hex("{ rateLimit { cost } }"),
		"cost": 7, "source": "SYNTHETIC test fixture, not a GitHub measurement",
	}
	optionsOf := func(entries []map[string]any) githubfake.Options {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"GraphQLCosts": entries})
		if err != nil {
			t.Fatal(err)
		}
		options := githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 1)}
		if err := json.Unmarshal(raw, &options); err != nil {
			t.Fatal(err)
		}
		return options
	}
	if _, err := githubfake.New(optionsOf([]map[string]any{valid})); err != nil {
		t.Fatalf("New refused the valid SYNTHETIC table: %v", err)
	}
	for _, row := range []struct {
		field string
		value any
	}{
		{"kind", ""}, {"kind", " "}, {"query_sha256", ""}, {"query_sha256", strings.Repeat("A", 64)},
		{"query_sha256", "abc"}, {"query_sha256", strings.Repeat("g", 64)}, {"cost", 0}, {"cost", -1}, {"source", ""}, {"source", " "},
	} {
		entry := maps.Clone(valid)
		entry[row.field] = row.value
		if _, err := githubfake.New(optionsOf([]map[string]any{entry})); err == nil {
			t.Errorf("New took %s=%v; want an invalid GraphQL cost refusal", row.field, row.value)
		}
	}
	if _, err := githubfake.New(optionsOf([]map[string]any{valid, maps.Clone(valid)})); err == nil {
		t.Error("New took two identical GraphQL cost entries")
	}
}

func TestGraphQLPricingDistinguishesNoTableFromEmptyTable(t *testing.T) {
	t.Parallel()
	const query = "{ rateLimit { cost } }"
	canonical := fmt.Sprintf(`[{"kind":"SYNTHETIC.repository","query_sha256":%q,"cost":7,"source":"SYNTHETIC test fixture, not a GitHub measurement"}]`, sha256Hex(query))
	direct := githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 1)}
	if err := json.Unmarshal([]byte(`{"GraphQLCosts":`+canonical+`}`), &direct); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name    string
		options githubfake.Options
		hash    string
		cost    int
	}{
		{"no file", githubfake.Options{Latency: githubfake.LatencyNone, Sample: sampleOf(nil, 1)}, "", 1},
		{"explicit empty file", syntheticPricingCommand(t, " [ ]\n").Options, sha256Hex(" [ ]\n"), 1},
		{"direct ordered table", direct, sha256Hex(canonical), 7},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := serve(t, row.options)
			before := pricingOf(t, base)
			if before.TableSHA256 != row.hash || len(before.Priced) != 0 || len(before.Unpriced) != 0 {
				t.Errorf("initial pricing %+v; want hash %q and no requests", before, row.hash)
			}
			response, body := call(t, http.MethodPost, base+"/graphql", "", map[string]string{"query": query}, nil)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("query answered %d %s", response.StatusCode, body)
			}
			answered := decode[struct {
				Data struct {
					RateLimit struct{ Cost int } `json:"rateLimit"`
				} `json:"data"`
			}](t, body)
			if answered.Data.RateLimit.Cost != row.cost {
				t.Errorf("rateLimit.cost = %d; want %d", answered.Data.RateLimit.Cost, row.cost)
			}
			after := pricingOf(t, base)
			if row.cost == 1 && (after.Unpriced[sha256Hex(query)] != 1 || len(after.Priced) != 0) {
				t.Errorf("unpriced query counted %+v; want one unpriced fingerprint", after)
			}
			if row.cost == 7 && (after.Priced["SYNTHETIC.repository"] != 1 || len(after.Unpriced) != 0) {
				t.Errorf("priced query counted %+v; want one priced kind", after)
			}
		})
	}
}
