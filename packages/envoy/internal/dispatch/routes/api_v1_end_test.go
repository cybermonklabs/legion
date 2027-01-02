package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/testexec"
)

const v2IndexLink = `</api/v2>; rel="successor-version"`

type apiV1Request struct {
	what, method, path, login string
	status                    int
	link                      string
}

var apiV1Requests = []apiV1Request{
	{"a route", http.MethodGet, "/api/v1/events/log", "alice", http.StatusOK, `</api/v2/events>; rel="successor-version"`},
	{"an unknown path", http.MethodGet, "/api/v1/no-such-route", "", http.StatusGone, v2IndexLink},
}

func serveAt(handler http.Handler, method, path string) *httptest.ResponseRecorder {
	return serveAs(handler, "", method, path)
}

func serveAs(handler http.Handler, login, method, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(method, "http://dispatch.test"+path, nil)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	handler.ServeHTTP(response, request)
	return response
}

func serveAPage(handler http.Handler, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://dispatch.test"+path, nil)
	request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-earlier.js")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestAV1AnswerCarriesItsDeprecationAndSuccessor(t *testing.T) {
	t.Parallel()
	if !apiV1DeprecatedAt.Equal(apiV1DeprecatedAt.UTC().Truncate(24 * time.Hour)) {
		t.Fatalf("apiV1DeprecatedAt = %v, want 00:00Z of a day", apiV1DeprecatedAt)
	}
	deprecation := "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)
	database := storetest.Open(t)
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.Store = database
		options.TestHooks = everyRouteHooks()
	})
	for _, request := range apiV1Requests {
		response := serveAs(handler, request.login, request.method, request.path)
		if response.Code != request.status || response.Header().Get("Deprecation") != deprecation ||
			!slices.Equal(response.Header().Values("Link"), []string{request.link}) {
			t.Errorf("%s: %s %s answered %d with Deprecation %q and Link %q; want %d with %q and %q",
				request.what, request.method, request.path, response.Code, response.Header().Get("Deprecation"),
				response.Header().Values("Link"), request.status, deprecation, request.link)
		}
	}
	for _, path := range []string{"/api/v2/block-schema", "/api/v2/no-such-route"} {
		requireNoAPIV1Headers(t, path, serveAt(handler, http.MethodGet, path).Header())
	}
}

func TestAnAPIV1AddressNoRouteServesSaysWhereToGo(t *testing.T) {
	t.Parallel()
	handler, _ := newTestRouter(t)
	ended := func(what, method, path, use string) {
		t.Helper()
		response := serveAt(handler, method, path)
		body := requireCodedRefusal(t, what, response, http.StatusGone, "API_V1_ENDED")
		if start := "Dispatch does not serve " + method + " " + path + ". If you typed this path or a script holds it, use " + use; !strings.HasPrefix(body.Error, start) || body.Hint != "GET /api/v2" {
			t.Errorf("%s: %s %s answered %s, want an error that starts with %q and hint GET /api/v2", what, method, path, response.Body.String(), start)
		}
		if kept := response.Header().Get("Cache-Control"); kept != "no-store" {
			t.Errorf("%s: %s %s answered with Cache-Control %q, want no-store: a browser that keeps the 410 goes on reading it from a server that has the route", what, method, path, kept)
		}
	}
	for _, request := range []struct{ what, method, path string }{
		{"a path no route ever had", http.MethodGet, "/api/v1/no-such-route"},
		{"a write to such a path", http.MethodPost, "/api/v1/no-such-route"},
		{"a method gone from a path that has another", http.MethodDelete, "/api/v1/events/log"},
		{"a path below a route", http.MethodGet, "/api/v1/events/log/x"},
		{"the ended list of broadcasts", http.MethodGet, "/api/v1/broadcasts"},
		{"the ended read of one broadcast", http.MethodGet, "/api/v1/broadcasts/5a660655-04ad-4ce0-8a9b-93dd03c412b7"},
		{"an issue's attestations, which /api/v2 lists", http.MethodGet, "/api/v1/issues/CORE-1/attestations"},
		{"a lens, which /api/v2 takes", http.MethodPost, "/api/v1/issues/CORE-1/lenses"},
		{"a new priority, which /api/v2 takes", http.MethodPost, "/api/v1/priorities"},
		{"a method no build awaits on an awaited path", http.MethodPatch, "/api/v1/comments/5a660655-04ad-4ce0-8a9b-93dd03c412b7/direct-replies"},
		{"the old write of the delivery settings", http.MethodPut, "/api/v1/settings/delivery"},
		{"the old write of the new-issue settings", http.MethodPut, "/api/v1/settings/new-issue"},
		{"the old removal of the new-issue settings", http.MethodDelete, "/api/v1/settings/new-issue"},
		{"an ask's rewrite", http.MethodPost, "/api/v1/asks/5a660655-04ad-4ce0-8a9b-93dd03c412b7/rewrites"},
		{"an ask's rewrite with instructions", http.MethodPost, "/api/v1/asks/5a660655-04ad-4ce0-8a9b-93dd03c412b7/instructed-rewrites"},
		{"the draft of an ask's rewrite", http.MethodGet, "/api/v1/asks/5a660655-04ad-4ce0-8a9b-93dd03c412b7/rewrites/stream"},
		{"the count of asks waiting on a person", http.MethodGet, "/api/v1/me/asks/waiting-count"},
		{"an ask's snooze", http.MethodPut, "/api/v1/me/asks/5a660655-04ad-4ce0-8a9b-93dd03c412b7/snooze"},
		{"the end of an ask's snooze", http.MethodDelete, "/api/v1/me/asks/5a660655-04ad-4ce0-8a9b-93dd03c412b7/snooze"},
		{"a broadcast's send", http.MethodPost, "/api/v1/broadcasts"},
	} {
		ended(request.what, request.method, request.path, "")
	}
	for _, request := range []struct{ what, method, path, use string }{
		{"the list of the credentials a person granted", http.MethodGet, "/api/v1/credential-grants", "GET /api/v2/credential-grants"},
		{"the revoke of such a credential", http.MethodPost, "/api/v1/credential-grants/grant-1/revoke", "DELETE /api/v2/credential-grants/{id}"},
		{"the lookup of a machine login's code", http.MethodPost, "/api/v1/credential-requests/machine-lookup", "POST /api/v2/machine-login-lookups"},
		{"the denial of a credential request", http.MethodPost, "/api/v1/credential-requests/record-1/deny", "PUT /api/v2/credential-requests/{id}/state"},
		{"the dismissal of a credential request", http.MethodPost, "/api/v1/credential-requests/record-1/dismiss", "PUT /api/v2/credential-requests/{id}/state"},
		{"what the secrets broker offers", http.MethodGet, "/api/v1/credentials/capabilities", "GET /api/v2/settings/credential-broker"},
		{"the list of a person's agent tokens", http.MethodGet, "/api/v1/me/agent-tokens", "GET /api/v2/me/agent-tokens"},
		{"the mint of an agent token", http.MethodPost, "/api/v1/me/agent-tokens", "POST /api/v2/me/agent-tokens"},
		{"the change of an agent token", http.MethodPatch, "/api/v1/me/agent-tokens/5a660655-04ad-4ce0-8a9b-93dd03c412b7", "PATCH /api/v2/me/agent-tokens/5a660655-04ad-4ce0-8a9b-93dd03c412b7"},
		{"the revoke of an agent token", http.MethodDelete, "/api/v1/me/agent-tokens/5a660655-04ad-4ce0-8a9b-93dd03c412b7", "DELETE /api/v2/tokens/{id}"},
		{"the list of people with their names", http.MethodGet, "/api/v1/people", "GET /api/v2/users"},
		{"the list of people by login", http.MethodGet, "/api/v1/users", "GET /api/v2/users"},
		{"lines of a file on GitHub", http.MethodGet, "/api/v1/repositories/acme/widgets/snippet", "GET /api/v2/snippets"},
		{"the list of every project's architecture sources", http.MethodGet, "/api/v1/settings/architecture-sources", "GET /api/v2/projects/{key}/architecture-sources"},
		{"the list of a person's sign-ins", http.MethodGet, "/api/v1/signins", "GET /api/v2/me/signins"},
		{"the revoke of a sign-in", http.MethodPost, "/api/v1/signins/signin-1/revoke", "DELETE /api/v2/me/signins/{id}"},
		{"the revoke of a machine login", http.MethodPost, "/api/v1/machine-logins/login-1/revoke", "DELETE /api/v2/machine-logins/{id}"},
		{"how much of the corpus search covers", http.MethodGet, "/api/v1/search/coverage", "GET /api/v2/search-coverage"},
		{"the related-item check of a query, whose path still takes a body", http.MethodGet, "/api/v1/projects/CORE/related", "POST /api/v2/projects/{key}/related-searches"},
		{"one issue's Legion state, which /api/v2 answers", http.MethodGet, "/api/v1/issues/CORE-1/legion", "GET /api/v2/issues/{key}?include=legion"},
	} {
		ended(request.what, request.method, request.path, request.use+" in its place. GET /api/v2 lists every route. ")
	}
	for _, awaited := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/agents/s-alpha/comments"},
		{http.MethodPost, "/api/v1/agents/s-alpha/comments"},
		{http.MethodPut, "/api/v1/comments/5a660655-04ad-4ce0-8a9b-93dd03c412b7/deliveries/1/state"},
		{http.MethodPost, "/api/v1/comments/5a660655-04ad-4ce0-8a9b-93dd03c412b7/direct-replies"},
	} {
		call := awaited.method + " " + awaited.path
		response := serveAt(handler, awaited.method, awaited.path)
		if body := requireCodedRefusal(t, call, response, http.StatusNotFound, "NOT_FOUND"); body.Error != "no route for "+call {
			t.Errorf("%s answered %s, want the 404 its clients send again", call, response.Body.String())
		}
	}
	const v2Path = "/api/v2/no-such-route"
	v2 := serveAt(handler, http.MethodGet, v2Path)
	if body := requireCodedRefusal(t, "an unknown /api/v2 path", v2, http.StatusNotFound, "NO_ROUTE"); body.Error != "no route for GET "+v2Path || body.Hint != "GET /api/v2 lists every route" {
		t.Errorf("GET %s answered %s, want its no-route answer", v2Path, v2.Body.String())
	}
}

const bunThatChecksItsArguments = `#!/bin/sh
set -eux
printf %s "$3" >"${0%/*}/installed-in"
test $# -eq 5
test "$1 $2 $4" = "add --cwd --ignore-scripts"
test "${5##*@}" = latest
test -f "$3/package.json"
`

const bunThatAdds = bunThatChecksItsArguments + `
bin=$3/node_modules/${5%@*}/bin
mkdir -p "$bin"
printf '#!/bin/sh\necho "the newest dispatch ran: $*"\n' >"$bin/dispatch"
chmod 755 "$bin/dispatch"
echo "installed $5"
`

const bunThatFails = bunThatChecksItsArguments + `
echo "bun add v1.0.0"
echo "error: ConnectionRefused downloading package manifest" >&2
exit 1
`

func lastLineOfTheEndedAnswersCommand(t *testing.T, bun string, exitCode int) string {
	t.Helper()
	handler, _ := newTestRouter(t)
	const path = "/api/v1/reference-rows"
	body := requireCodedRefusal(t, "a gone route", serveAt(handler, http.MethodGet, path), http.StatusGone, "API_V1_ENDED")
	quoted := strings.Split(body.Error, "`")
	if len(quoted) != 3 {
		t.Fatalf("GET %s answered %q, want one command between backticks", path, body.Error)
	}
	own := testtmp.Without(t, "", " :")
	const kept = "a file whose name is the start of TMPDIR"
	beside, temporary := filepath.Join(own, "notes"), filepath.Join(own, "notes old")
	if err := errors.Join(os.WriteFile(beside, []byte(kept), 0o600), os.Mkdir(temporary, 0o700),
		testexec.WriteFile(filepath.Join(own, "bun"), []byte(bun), 0o755)); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	shell := exec.CommandContext(t.Context(), "sh", "-c", quoted[1])
	shell.Dir = t.TempDir()
	shell.Env = []string{"PATH=" + own + ":" + os.Getenv("PATH"), "TMPDIR=" + temporary}
	shell.Stdout, shell.Stderr = &stdout, &stderr
	err := shell.Run()
	if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
		t.Fatal(err)
	}
	t.Logf("%s\nstdout:\n%sstderr:\n%s", quoted[1], stdout.String(), stderr.String())
	if got := shell.ProcessState.ExitCode(); got != exitCode {
		t.Errorf("the command ended with exit code %d, want %d", got, exitCode)
	}
	if content, err := os.ReadFile(beside); err != nil || string(content) != kept {
		t.Errorf("%s holds %q (%v) after the command, want %q", beside, content, err, kept)
	}
	installedIn, err := os.ReadFile(filepath.Join(own, "installed-in"))
	if err != nil {
		t.Fatalf("the command gave bun no directory: %v", err)
	}
	if directory := string(installedIn); filepath.Dir(directory) == "/tmp" {
		t.Cleanup(func() { _ = os.RemoveAll(directory) })
	} else {
		t.Errorf("the command had bun install in %q, want a new directory in /tmp", directory)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	return lines[len(lines)-1]
}

func TestTheEndedAnswersCommandPrintsThePathOfADispatchThatRuns(t *testing.T) {
	t.Parallel()
	path := lastLineOfTheEndedAnswersCommand(t, bunThatAdds, 0)
	second := exec.CommandContext(t.Context(), "sh", "-c", path+" api --path /api/v2/me")
	second.Dir = t.TempDir()
	output, err := second.CombinedOutput()
	if want := "the newest dispatch ran: api --path /api/v2/me\n"; err != nil || string(output) != want {
		t.Errorf("a second shell that calls %q printed %q (%v), want %q", path, output, err, want)
	}
}

func TestTheEndedAnswersCommandPrintsNoPathWhereBunAddFails(t *testing.T) {
	t.Parallel()
	if last := lastLineOfTheEndedAnswersCommand(t, bunThatFails, 1); strings.Contains(last, "/") {
		t.Errorf("the last line is %q, want no path where bun installed nothing", last)
	}
}

func TestAPageThatCallsAnEndedAPIV1AddressIsToldToReload(t *testing.T) {
	t.Parallel()
	handler, _ := newTestRouter(t)
	const ended = "/api/v1/no-such-route"
	program := requireCodedRefusal(t, "a program", serveAt(handler, http.MethodPost, ended), http.StatusGone, "API_V1_ENDED")
	page := requireCodedRefusal(t, "a page", serveAPage(handler, http.MethodPost, ended), http.StatusGone, "API_V1_ENDED")
	if page.Hint != program.Error {
		t.Errorf("POST %s gave a page the hint %q, want what a program reads in error: %q", ended, page.Hint, program.Error)
	}
	const awaited = "/api/v1/agents/s-alpha/comments"
	if body := requireCodedRefusal(t, "a page at an awaited address", serveAPage(handler, http.MethodGet, awaited), http.StatusNotFound, "NOT_FOUND"); body.Error != "no route for GET "+awaited {
		t.Errorf("a page at an awaited address got %q, want the 404 that a client sends again", body.Error)
	}
}

func TestAnEncodedSlashMovesNoPathIntoOrOutOfAPIV1(t *testing.T) {
	t.Parallel()
	handler, _ := newTestRouter(t)
	const under = "/api/v1/no-such-route/..%2F..%2Fv2/x"
	ended := serveAt(handler, http.MethodGet, under)
	requireCodedRefusal(t, under, ended, http.StatusGone, "API_V1_ENDED")
	if link := ended.Header().Values("Link"); !slices.Equal(link, []string{v2IndexLink}) {
		t.Errorf("GET %s carries Link %q, want the Link to /api/v2", under, link)
	}
	const outside = "/api%2Fv1/no-such-route"
	unserved := serveAt(handler, http.MethodGet, outside)
	requireCodedRefusal(t, outside, unserved, http.StatusNotFound, "NOT_FOUND")
	requireNoAPIV1Headers(t, outside, unserved.Header())
}

func TestARouteAwaitingItsV2RouteCarriesDeprecationAndLinksV2(t *testing.T) {
	t.Parallel()
	deprecation := "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)
	handler, _ := newTestRouter(t)
	const path = "/api/v1/projects/CORE/spec-sources"
	sent := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+path, nil)
	sent.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, sent)
	requireCodedRefusal(t, "GET "+path, response, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
	if response.Header().Get("Deprecation") != deprecation || !slices.Equal(response.Header().Values("Link"), []string{v2IndexLink}) {
		t.Errorf("GET %s answered %d with Deprecation %q and Link %q; want %q and the Link to /api/v2",
			path, response.Code, response.Header().Get("Deprecation"), response.Header().Values("Link"), deprecation)
	}
}

func TestAV1AnswerTheDrainReplacesCarriesItsDeprecationAndSuccessor(t *testing.T) {
	t.Parallel()
	handler, _ := newTestRouter(t)
	request := httptest.NewRequest(http.MethodPost, "http://dispatch.test/api/v1/issues/CORE-1/comments?q=%00", bytes.NewReader(make([]byte, 2<<20)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	requireCodedRefusal(t, "a /api/v1 write past its body limit", response, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
	deprecation := "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)
	link := []string{`</api/v2/issues/CORE-1/comments>; rel="successor-version"`}
	if response.Header().Get("Deprecation") != deprecation || !slices.Equal(response.Header().Values("Link"), link) {
		t.Errorf("the 413 carries Deprecation %q and Link %q; want %q and %q",
			response.Header().Get("Deprecation"), response.Header().Values("Link"), deprecation, link)
	}
}

func requireNoAPIV1Headers(t *testing.T, path string, headers http.Header) {
	t.Helper()
	if got := headers.Values("Deprecation"); len(got) != 0 {
		t.Errorf("GET %s has Deprecation %q, want none", path, got)
	}
	for _, link := range headers.Values("Link") {
		if strings.Contains(link, `; rel="successor-version"`) {
			t.Errorf("GET %s has a successor-version Link %q, want none", path, link)
		}
	}
}

//nolint:paralleltest // captureAccessLog replaces the default logger and accesslog output.
func TestAnAPIV1AddressNoRouteServesWritesAnAccessLogLine(t *testing.T) {
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) { options.TestHooks = everyRouteHooks() })
	for _, request := range []struct{ method, path, logged string }{
		{http.MethodGet, "/api/v1/no-such-route", "/api/v1/{name}"},
		{http.MethodDelete, "/api/v1/events/log", "/api/v1/events/log"},
	} {
		call := fmt.Sprintf("%s %s", request.method, request.path)
		logged := captureAccessLog(t)
		sent := httptest.NewRequest(request.method, "http://dispatch.test"+request.path, nil)
		sent.Header.Set("User-Agent", "legacy-client/1.0")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sent)
		if response.Code != http.StatusGone {
			t.Fatalf("%s answered %d %s, want 410", call, response.Code, response.Body.String())
		}
		lines := routeLines(logged, unmatchedRoute)
		if len(lines) != 1 {
			t.Fatalf("%s wrote %d access-log lines under route %s, want one; the log holds %q", call, len(lines), unmatchedRoute, logged.String())
		}
		var line struct {
			Method    string `json:"method"`
			Path      string `json:"path"`
			Status    int    `json:"status"`
			Address   string `json:"address"`
			UserAgent string `json:"user_agent"`
		}
		if err := json.Unmarshal([]byte(lines[0]), &line); err != nil {
			t.Fatalf("%s: access-log line %q does not read as its members, the status a number: %v", call, lines[0], err)
		}
		if line.Method != request.method || line.Path != request.logged || line.Status != http.StatusGone || line.Address != "192.0.2.1" || line.UserAgent != "legacy-client/1.0" {
			t.Errorf("%s: access-log line %q, want the method, path %s, 410, address 192.0.2.1 and user_agent legacy-client/1.0", call, lines[0], request.logged)
		}
	}
}
