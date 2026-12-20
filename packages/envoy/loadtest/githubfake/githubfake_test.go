package githubfake_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"maps"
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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// appJWT stands for the App's JSON Web Token: the fake reads a bearer with two dots as one and
// checks no signature.
const appJWT = "header.payload.signature"

// userToken stands for a person's user access token, as a GitHub account link holds one: GitHub
// begins it ghu_.
const userToken = "ghu_notasecrettoken"

// headSHA is a whole commit sha the server reads check runs and pull requests of.
const headSHA = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

var wholeSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// repositories are the copy's repositories the tests serve: two owners, so two installations.
var repositories = []string{"acme/widgets", "acme/gadgets", "globex/plant"}

// sampleOf is a latency sample in which every read of each named endpoint class took the given
// time, and each check-runs read found the given count of check runs.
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

// serve starts a fake on options and returns its URL; it is closed when the test ends.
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

// testTransport is the tests' own: an httptest server's Close closes the idle connections of
// http.DefaultTransport, which breaks a request a test beside it has in flight.
var testTransport = http.DefaultTransport.(*http.Transport).Clone()

var testClient = &http.Client{Transport: testTransport}

// call sends one request with token as its bearer ("" sends none) and reads the whole answer.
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

// decode decodes a JSON answer into a value of T.
func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

// countsOf reads the fake's counts as the judge reads them, over HTTP.
func countsOf(t *testing.T, base string) githubfake.Counts {
	t.Helper()
	response, body := call(t, http.MethodGet, base+githubfake.CountsPath, "", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d %s", githubfake.CountsPath, response.StatusCode, body)
	}
	return decode[githubfake.Counts](t, body)
}

// installationOf is the id of the installation the fake serves for owner/repo, as the server
// finds it.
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

// mint mints an installation token of the installation covering repository, as the server does.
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

// endpointRow is one endpoint the server calls: the request, the token class it carries, the
// class the fake counts it under, the status it answers and what of the answer the server reads.
// bearer, where set, is the bearer the request carries in place of its token class's.
type endpointRow struct {
	name   string
	class  string
	method string
	path   string
	token  string // a token class: githubfake.TokenInstallation, TokenAppJWT, TokenUser, TokenUnknown or TokenNone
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
			check: hasList("check_suites")},
		{name: "a head's commit statuses", class: "GET /repos/{owner}/{repo}/commits/{sha}/status", method: "GET",
			path: "/repos/acme/widgets/commits/" + headSHA + "/status?per_page=100&page=1", token: "installation", status: 200,
			check: hasList("statuses")},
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
		{name: "a branch's rules", class: "GET /repos/{owner}/{repo}/rules/branches/{branch}", method: "GET", path: "/repos/acme/widgets/rules/branches/main?per_page=100&page=1", token: "installation", status: 200, check: emptyList},
		{name: "a pull request", class: "GET /repos/{owner}/{repo}/pulls/{number}", method: "GET", path: "/repos/acme/widgets/pulls/7", token: "installation", status: 200,
			check: func(t *testing.T, _ http.Header, body []byte) {
				pull := decode[struct {
					Number int    `json:"number"`
					State  string `json:"state"`
					Head   struct {
						SHA string `json:"sha"`
					} `json:"head"`
				}](t, body)
				// The sha1 of "acme/widgets#7": the head the seed writes for that pull request.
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
		{name: "a workflow's runs", class: "GET /repos/{owner}/{repo}/actions/workflows/{workflow}/runs", method: "GET",
			path: "/repos/acme/widgets/actions/workflows/ci.yaml/runs?created=2026-12-01T00:00:00Z..2026-12-02T00:00:00Z&per_page=100&page=1", token: "installation", status: 200,
			check: hasList("workflow_runs")},
		{name: "a commit's workflow runs", class: "GET /repos/{owner}/{repo}/actions/runs", method: "GET", path: "/repos/acme/widgets/actions/runs?head_sha=" + headSHA, token: "installation", status: 200,
			check: hasList("workflow_runs")},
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
		{name: "a repository's artifacts of a name", class: "GET /repos/{owner}/{repo}/actions/artifacts", method: "GET", path: "/repos/acme/widgets/actions/artifacts?name=spec-report&per_page=100&page=1", token: "installation", status: 200,
			check: hasList("artifacts")},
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
}

// notTheAPIBase are the functions of the server whose requests the reading of its code finds that
// go to another origin than the API base the fake stands for, with why.
var notTheAPIBase = map[string]string{
	"internal/dispatch/githuboauth.Client.token": "the account link's token exchange goes to the GitHub web origin " +
		"(DISPATCH_GITHUB_WEB_ORIGIN), which the load stack leaves at github.com",
}

// unreadSites are the functions of the server that send a request whose path the reading of its
// code cannot read, with why the fake answers none of them.
var unreadSites = map[string]string{
	"internal/dispatch/githubapp.Client.ArtifactZip": "the artifact's download from the storage URL GitHub's redirect " +
		"names, off the API base; the fake lists no artifact and answers each download 404, so it names no storage",
}

// wholeRepositoryHoles are the functions of the server that fill the hole after /repos/ of a
// request's path with a repository's whole name, owner/name, with where it comes from. The
// reading of the code reads each hole as one segment, so it reads such a path as /repos/{},
// which the fake answers 501; the request sends the name as two segments, which the fake
// answers. Any other request read as /repos/{} is answered as one segment, and fails the test by
// its site.
var wholeRepositoryHoles = map[string]string{
	"cmd/dispatch.openMergeBotWriter": "each repository the merge bot writes to (DISPATCH_MERGE_BOT_MODES), whose " +
		"whole name brokertokens.readRepository joins to /repos/ at GET /repos/{owner}/{name}",
}

// proxyREST is the function of the server that sends the path the web app asks for, which the
// reading of its code cannot read: its paths are the reads the proxy's pattern allows
// (serverReading.proxyReads).
const proxyREST = "internal/dispatch/githubapi.proxyREST"

// serverRequest is one request the server's code sends, made concrete: its method, a path of the
// path the code makes with each segment it fills at run time 7, and the places that make it.
type serverRequest struct {
	method, path, sites string
}

// serverRequests is each request the server's code sends to the fake's origin (servercode_test.go
// reads them), with the proxy's reads for proxyREST. It fails t where the reading met a request
// whose method or path it cannot read and no table names, where a table names a function the
// reading does not find, and where proxyREST sends no request.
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

// answeredAs sends request to the fake at base with token, a body where its method takes one, and
// a query GraphQL's path answers, and is the endpoint class the fake counted it under: "" where
// it counted it unhandled.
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

// linkPart is one link of a Link header: its URL and its rel.
var linkPart = regexp.MustCompile(`<([^>]+)>; rel="([a-z]+)"`)

// linkPages is the page each link of a Link header names, by its rel. Each URL must be under
// base, as the server's client follows only a link under its own API base.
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

// hasList is the check of an answer that holds the list member under key and its total_count.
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
// fake's own handling of each request, timed without the network, takes no more than 50ms.
func TestTheFakeDelaysByItsSample(t *testing.T) {
	t.Parallel()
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
		command, err := githubfake.ParseCommand([]string{"-latency", "0", "-repos", "acme/widgets"})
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
	if !strings.Contains(log.String(), "DELETE /repos/acme/widgets") || !strings.Contains(log.String(), "Query.viewer") {
		t.Errorf("the fake logged %q; want each unhandled request named, the query by the field it does not hold", log.String())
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
	client := &http.Client{Transport: counter.Transport(testTransport)}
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

// HeadCheckRuns is the runs the fake answers for a head, field for field, so the seed of the copy
// of intake's record holds the runs a read of GitHub would have found.
func TestTheHeadsCheckRunsAreTheRunsTheFakeAnswers(t *testing.T) {
	t.Parallel()
	sample := sampleOf(nil, 3, 4)
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sample})
	installation := mint(t, base, "acme/widgets")
	type answered struct {
		ID          int64     `json:"id"`
		Name        string    `json:"name"`
		Status      string    `json:"status"`
		Conclusion  string    `json:"conclusion"`
		StartedAt   time.Time `json:"started_at"`
		CompletedAt time.Time `json:"completed_at"`
		DetailsURL  string    `json:"details_url"`
		CheckSuite  struct {
			ID int64 `json:"id"`
		} `json:"check_suite"`
		App struct {
			ID   int64  `json:"id"`
			Slug string `json:"slug"`
		} `json:"app"`
		Output struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
		} `json:"output"`
	}
	for number := range 6 {
		sha := githubfake.HeadSHA("acme/widgets", number)
		response, body := call(t, http.MethodGet, base+"/repos/acme/widgets/commits/"+sha+"/check-runs?per_page=100", installation, nil, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("the check runs of %s answered %d %s", sha, response.StatusCode, body)
		}
		runs := decode[struct {
			CheckRuns []answered `json:"check_runs"`
		}](t, body).CheckRuns
		built := sample.HeadCheckRuns("acme/widgets", sha)
		if len(built) != len(runs) || len(runs) == 0 {
			t.Fatalf("head %s: HeadCheckRuns gives %d runs where the fake answers %d", sha, len(built), len(runs))
		}
		for i, run := range runs {
			b := built[i]
			if b.ID != run.ID || b.Name != run.Name || b.Status != run.Status || b.Conclusion != run.Conclusion ||
				!b.StartedAt.Equal(run.StartedAt) || !b.CompletedAt.Equal(run.CompletedAt) || b.URL != run.DetailsURL ||
				b.CheckSuiteID != run.CheckSuite.ID || b.AppID != run.App.ID || b.AppSlug != run.App.Slug ||
				b.Title != run.Output.Title || b.Summary != run.Output.Summary {
				t.Errorf("head %s run %d: HeadCheckRuns gives %+v where the fake answers %+v", sha, i, b, run)
			}
		}
	}
}

// `loadgen github-fake` is ParseCommand then Serve: it serves the fake on -listen, names the
// address it took in its first log line, lists the open heads of -heads as each repository's open
// pull requests, and stops serving when its context ends.
func TestTheCommandServesTheFakeUntilItsContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seeded := filepath.Join(t.TempDir(), "seeded-heads.json")
	if err := os.WriteFile(seeded, []byte(`{"multiple":1,"written":0,"heads":[
		{"repo":"acme/widgets","number":3,"sha":"x","state":"open","check_runs":0,"seeded":false},
		{"repo":"acme/widgets","number":4,"sha":"y","state":"merged","check_runs":0,"seeded":false},
		{"repo":"globex/plant","number":5,"sha":"z","state":"open","check_runs":0,"seeded":false}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		command, err := githubfake.ParseCommand([]string{"-listen", "127.0.0.1:0", "-latency", "0", "-repos", "acme/widgets,globex/plant", "-heads", seeded})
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
	_, body := call(t, http.MethodPost, served+"/graphql", "", map[string]string{
		"query": `{ repository(owner: "acme", name: "widgets") { pullRequests(states: OPEN, first: 100) { nodes { number headRefOid } } } }`,
	}, nil)
	open := decode[struct {
		Data struct {
			Repository struct {
				PullRequests struct {
					Nodes []struct {
						Number int    `json:"number"`
						Head   string `json:"headRefOid"`
					} `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		} `json:"data"`
	}](t, body).Data.Repository.PullRequests.Nodes
	if len(open) != 1 || open[0].Number != 3 || open[0].Head != githubfake.HeadSHA("acme/widgets", 3) {
		t.Errorf("acme/widgets lists the open pull requests %+v; want #3, its one open head of -heads, at its HeadSHA", open)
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
	broken := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-latency", "sample"}, {"-latency", "fast", "-repos", "acme/widgets"}, {"-repos", "acme"},
		{"-repos", "acme/widgets", "-heads", filepath.Join(t.TempDir(), "absent.json")}, {"-repos", "acme/widgets", "-heads", broken},
	} {
		if _, err := githubfake.ParseCommand(args); err == nil {
			t.Errorf("ParseCommand(%q) took it; want a refusal: no -repos, a -latency other than sample or 0, a repository that is not owner/name, or a -heads it cannot read", args)
		}
	}
}
