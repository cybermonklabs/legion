package githubapi

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var fakeGitHubBase = regexp.MustCompile(`http://[^/ ]+/[A-Z0-9]+/`)

func TestEachRefusalOfTheProxyAnswersItsExactBytes(t *testing.T) {
	const pull = "repos/acme/web/pulls/7"
	for _, tc := range []struct {
		name         string
		method, path string
		noAppKey     bool
		github       func(fake *fakeGitHub)
		status       int
		header, sent string
		body         string
	}{
		{
			name: "a write", method: http.MethodPost, path: pull,
			status: http.StatusMethodNotAllowed, header: "Allow", sent: "GET",
			body: `{"code":"METHOD_NOT_ALLOWED","error":"the GitHub proxy reads only: use GET"}`,
		},
		{
			name: "a path outside the reads", path: "repos/acme/web/contents/.env",
			status: http.StatusNotFound,
			body:   `{"code":"GITHUB_PATH_REFUSED","error":"the GitHub proxy reads a pull request, an issue, a commit's check runs or a commit's workflow runs only"}`,
		},
		{
			name: "a repository without the App", path: "repos/acme/elsewhere/pulls/7",
			status: http.StatusNotFound,
			body:   `{"code":"GITHUB_APP_NOT_INSTALLED","error":"the GitHub App is not installed on acme/elsewhere"}`,
		},
		{
			name: "a repository whose installation is suspended", path: pull,
			github: func(fake *fakeGitHub) { fake.suspended = true },
			status: http.StatusNotFound,
			body:   `{"code":"GITHUB_APP_NOT_INSTALLED","error":"the GitHub App installation on acme/web is suspended"}`,
		},
		{
			name: "a server without an App key", path: pull, noAppKey: true,
			status: http.StatusServiceUnavailable,
			body:   `{"code":"GITHUB_TOKEN_UNAVAILABLE","error":"the GitHub App is not configured"}`,
		},
		{
			name: "a token GitHub did not mint", path: pull,
			github: func(fake *fakeGitHub) {
				fake.mint = func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `<b>Server & Error</b>`)
				}
			},
			status: http.StatusBadGateway,
			body: `{"code":"GITHUB_UPSTREAM","error":"GitHub installation token: POST http://github.test/app/installations/11/access_tokens: ` +
				`status 500: \u003cb\u003eServer \u0026 Error\u003c/b\u003e"}`,
		},
		{
			name: "a read GitHub answers 504", path: pull,
			github: func(fake *fakeGitHub) {
				fake.read = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGatewayTimeout) }
			},
			status: http.StatusBadGateway,
			body:   `{"code":"GITHUB_UPSTREAM","error":"GitHub answered 504"}`,
		},
		{
			name: "a read GitHub does not answer", path: pull,
			github: func(fake *fakeGitHub) {
				fake.read = func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
			},
			status: http.StatusBadGateway,
			body:   `{"code":"GITHUB_UPSTREAM","error":"GitHub read failed"}`,
		},
		{
			name: "a read whose answer is over the size limit", path: pull,
			github: func(fake *fakeGitHub) { fake.read = answering(strings.Repeat("x", proxyResponseLimit+1)) },
			status: http.StatusBadGateway,
			body:   `{"code":"GITHUB_UPSTREAM","error":"GitHub response body of GET /repos/{owner}/{repo}/pulls/{id} exceeds the 1048576-byte limit"}`,
		},
		{
			name: "check runs that do not decode", path: "repos/acme/web/commits/" + headSHA + "/check-runs",
			github: func(fake *fakeGitHub) { fake.read = answering(`{`) },
			status: http.StatusBadGateway,
			body:   `{"code":"GITHUB_UPSTREAM","error":"GitHub answered the check runs with a body that does not decode"}`,
		},
		{
			name: "workflow runs that do not decode", path: "repos/acme/web/actions/runs?head_sha=" + headSHA,
			github: func(fake *fakeGitHub) { fake.read = answering(`{`) },
			status: http.StatusBadGateway,
			body:   `{"code":"GITHUB_UPSTREAM","error":"GitHub answered the workflow runs with a body that does not decode"}`,
		},
		{
			name: "a rate limit", path: pull,
			github: func(fake *fakeGitHub) {
				fake.read = (&limitedAnswer{http.StatusTooManyRequests, http.Header{"Retry-After": {"7"}}}).handle
			},
			status: http.StatusServiceUnavailable, header: "Retry-After", sent: "7",
			body: `{"code":"GITHUB_RATE_LIMITED","error":"GitHub rate-limited the App; retry after 7s"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, fake := newProxyRig(t)
			if tc.github != nil {
				tc.github(fake)
			}
			if tc.noAppKey {
				client = nil
			}
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			response := proxy(client, method, "/api/github/rest/"+tc.path)
			got := fakeGitHubBase.ReplaceAllString(response.Body.String(), "http://github.test/")
			if response.Code != tc.status || got != tc.body+"\n" {
				t.Errorf("answered %d %q, want %d %q", response.Code, got, tc.status, tc.body+"\n")
			}
			if contentType := response.Header().Get("Content-Type"); contentType != "application/json" {
				t.Errorf("Content-Type %q, want application/json", contentType)
			}
			if tc.header != "" && response.Header().Get(tc.header) != tc.sent {
				t.Errorf("%s %q, want %q", tc.header, response.Header().Get(tc.header), tc.sent)
			}
		})
	}
}
