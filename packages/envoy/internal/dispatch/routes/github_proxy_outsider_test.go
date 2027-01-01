//go:build testhooks

package routes

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/githubfacts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapi"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

const (
	proxyListed   = "listed@d.example"
	proxyOutside  = "outside@d.example"
	proxyNoCommit = "9999999999999999999999999999999999999999"
)

var proxyTitles = map[int]string{
	801: "narwhal export", 802: "plum jam", 803: "wombat import", 804: "fig repair", 805: "cherry index", 806: "ocelot sweep",
	807: "tapir report", 808: "tapir branch", 809: "quince report", 810: "serval audit", 811: "dingo audit",
	812: "UTF-8 and HUB-99 in medlar names", 813: "VAULT-99: civet draft", 814: "gharial delivery", 815: "VAULT-1: civet patch", 816: "gharial branch",
	817: "VAULT-1: civet report", 818: "gharial draft", 819: "HUB-1: quince draft", 820: "heron draft",
	822: "okapi report", 823: "tanager draft", 824: "VAULT-1: numbat report", 825: "siskin report", 826: "VAULT-1: tamarin draft",
	834: "markhor files", 835: "kowari comment", 836: "tuatara review", 837: "zebu slash", 838: "dugong issue", 839: "potoroo query", 840: "bilby clone",
	901: "lemur import", 902: "lemur report", 903: "medlar report", 904: "medlar branch", 905: "gharial import", 906: "medlar link", 907: "VAULT-1: jerboa draft",
	908: "VAULT-1: caracal draft", 918: "medlar files", 919: "medlar comment",
}

var proxyIssueTitles = map[int]string{823: "VAULT-1: tanager draft"}

var proxyPullBranches = map[int]string{818: "vault-1-gharial", 819: "hub-1-quince"}

const (
	proxyUnreadPull  = 820
	proxyTransferred = 821
)

var proxyIssuesAlone = []int{809, 824, 825}

var proxyRenamed = map[string]string{"acme/old-web": "acme/web", "acme/old-vault": "acme/vault"}

func proxyGitHub(t *testing.T) (*auth.AppConfig, string) {
	t.Helper()
	answer := func(w http.ResponseWriter, status int, body string) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}
	numbered := func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		repository := r.PathValue("owner") + "/" + r.PathValue("repo")
		if now, renamed := proxyRenamed[repository]; renamed {
			repository = now
			if number == proxyTransferred {
				number = 825
			}
		}
		title, ok := proxyTitles[number]
		asPull := strings.Contains(r.URL.Path, "/pulls/")
		if asPull && number == proxyUnreadPull {
			answer(w, http.StatusBadGateway, `{"message":"Server Error"}`)
			return
		}
		if !ok || asPull && slices.Contains(proxyIssuesAlone, number) {
			documentation := "issues/issues#get-an-issue"
			if asPull {
				documentation = "pulls/pulls#get-a-pull-request"
			}
			answer(w, http.StatusNotFound, `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/`+documentation+`","status":"404"}`)
			return
		}
		kind := fmt.Sprintf(`"repository_url":"https://api.github.com/repos/%s"`, repository)
		if asPull {
			kind = fmt.Sprintf(`"head":{"ref":%q},"base":{"repo":{"full_name":%q}}`, proxyPullBranches[number], repository)
		} else if !slices.Contains(proxyIssuesAlone, number) {
			kind += `,"pull_request":{}`
			title = cmp.Or(proxyIssueTitles[number], title)
		}
		answer(w, http.StatusOK, fmt.Sprintf(`{"number":%d,"state":"open","title":"GitHub's %s",%s}`, number, title, kind))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("repo") == "none" {
			answer(w, http.StatusNotFound, `{"message":"Not Found","status":"404"}`)
			return
		}
		answer(w, http.StatusOK, `{"id":77,"app_slug":"test-app","permissions":{"pull_requests":"read","checks":"read","actions":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusCreated, fmt.Sprintf(`{"token":"ghs_proxy","expires_at":%q,"permissions":{"pull_requests":"read","checks":"read","actions":"read"}}`,
			time.Now().Add(time.Hour).Format(time.RFC3339)))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", numbered)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}", numbered)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{commit}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		if commit := r.PathValue("commit"); strings.HasPrefix(commit, proxyNoCommit[:9]) {
			answer(w, http.StatusUnprocessableEntity, `{"message":"No commit found for SHA: `+commit+
				`","documentation_url":"https://docs.github.com/rest/checks/runs#list-check-runs-for-a-git-reference","status":"422"}`)
			return
		}
		answer(w, http.StatusOK, fmt.Sprintf(`{"check_runs":[{"id":1,"name":"the check of %s","status":"completed","conclusion":"failure"}]}`, r.PathValue("commit")))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("head_sha") == proxyNoCommit {
			answer(w, http.StatusOK, `{"total_count":0,"workflow_runs":[]}`)
			return
		}
		answer(w, http.StatusOK, fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"check_suite_id":1,"event":"push","path":"%s.yaml"}]}`, r.URL.Query().Get("head_sha")))
	})
	_, key := githubtest.Key(t)
	return &auth.AppConfig{ID: 4242, Slug: "test-app", ClientID: "Iv1.test", PEM: key}, githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func proxyExec(t *testing.T, database *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func seedProxyHead(t *testing.T, database *store.Store, number int, issue string, asFacts bool) {
	t.Helper()
	proxyExec(t, database, fmt.Sprintf("store the head of acme/web#%d", number), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title, url, event_at,
			checked_at, facts_at, pull_repository_id, pull_request_id)
		values ('acme/web', $1::integer, $2, 'feature', 'main', 'open', nullif($3, ''), $4, $5, now(), now(), case when $6 then now() end, 8, $1::integer)`,
		number, fmt.Sprintf("%040d", number), issue, proxyTitles[number], fmt.Sprintf("https://github.com/acme/web/pull/%d", number), asFacts)
}

func setProxyVisibility(t *testing.T, database *store.Store, project, visibility string) {
	t.Helper()
	broker, by := events.NewBroker(), model.Actor{Kind: "user", ID: proxyListed}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the switch of %s: %v", project, err)
	}
	defer tx.Rollback(t.Context())
	if _, _, err := access.SetOwner(t.Context(), tx, broker, project, proxyListed, by); err != nil {
		t.Fatalf("give %s its owner: %v", project, err)
	}
	if _, _, err := access.SetVisibility(t.Context(), tx, broker, project, visibility, by); err != nil {
		t.Fatalf("make %s %s: %v", project, visibility, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the switch of %s: %v", project, err)
	}
}

type proxyRead struct{ path, source string }

func (read proxyRead) String() string {
	if read.source == "" {
		return read.path
	}
	return read.path + " from " + read.source
}

// TestTheGitHubProxyReadsAPullRequestOfAPrivateProjectAsMissing: VAULT is private and names one of
// two full members. A pull request whose stored head or whose delivery names an issue of VAULT's,
// though the other of the two may name one of HUB's, is a 404 to the other member, with no word of its
// title: as the store answers it or as GitHub does, by its number under pulls or under issues, with
// the repository in capitals or the number behind a zero, and after the listed member's read has left
// GitHub's answer in the proxy's cache. So are the check runs at a commit that was its head before. A
// pull request of HUB's and its former head, one of no issue, one whose head is not stored and one that
// does not exist answer both members the bytes they answered before VAULT turned private, and so does
// each of VAULT's to the listed member.
func TestTheGitHubProxyReadsAPullRequestOfAPrivateProjectAsMissing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	app, base := proxyGitHub(t)
	handler := storeRouterWith(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
		return identity.HeaderIdentity{People: people}
	}, func(options *AppContextOptions) {
		options.App, options.GitHubAPIBase, options.GitHubFacts = app, base, githubfacts.Store{DB: database.Pool}
	})
	send := func(method, target, body, login string, header http.Header) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "http://dispatch.test"+target, strings.NewReader(body))
		maps.Copy(request.Header, header)
		request.Header.Set("X-Dispatch-User", login)
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, login := range []string{proxyListed, proxyOutside} {
		proxyExec(t, database, "make "+login+" a full member", `insert into people (email, member_kind) values ($1, 'full')`, login)
	}
	for project, title := range map[string]string{"HUB": "Plum harvest", "VAULT": "Quokka ledger"} {
		if created := send(http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":%q}`, project, project), proxyListed, nil); created.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", project, created.Code, created.Body)
		}
		if created := send(http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":%q}`, project, title), proxyListed, nil); created.Code != http.StatusCreated {
			t.Fatalf("file %s's issue: %d %s", project, created.Code, created.Body)
		}
	}
	seedProxyHead(t, database, 801, "VAULT-1", true)
	seedProxyHead(t, database, 802, "HUB-1", true)
	seedProxyHead(t, database, 803, "VAULT-1", false)
	seedProxyHead(t, database, 804, "", true)
	seedProxyHead(t, database, 806, "", true)
	seedProxyHead(t, database, 810, "HUB-1", true)
	seedProxyHead(t, database, 811, "VAULT-1", true)
	merged := time.Now().UTC()
	for number, issue := range map[int]string{806: "VAULT-1", 810: "VAULT-1", 811: "HUB-1"} {
		if err := delivery.UpsertPullRequest(t.Context(), database.Pool, delivery.DeliveryPullRequest{Repo: "acme/web", Number: number, Title: proxyTitles[number],
			URL: fmt.Sprintf("https://github.com/acme/web/pull/%d", number), Author: "octocat", CreatedAt: &merged, MergedAt: &merged, IssueKey: &issue}); err != nil {
			t.Fatalf("store the delivery of acme/web#%d: %v", number, err)
		}
	}
	formerHead := map[int]string{801: "beef" + strings.Repeat("1", 36), 802: "beef" + strings.Repeat("2", 36)}
	for number, commit := range formerHead {
		proxyExec(t, database, fmt.Sprintf("store a former head of acme/web#%d", number),
			`insert into pull_request_former_heads (repo, number, head_sha) values ('acme/web', $1, $2)`, number, commit)
	}

	hidden := []proxyRead{
		{"repos/acme/web/pulls/801", ""},
		{"repos/Acme/WEB/pulls/801", ""},
		{"repos/acme/web/pulls/0801", ""},
		{"repos/acme/web/pulls/801", githubapi.SourceGitHub},
		{"repos/acme/web/issues/801", ""},
		{"repos/acme/web/pulls/803", ""},
		{"repos/acme/web/pulls/806", ""},
		{"repos/acme/web/pulls/810", ""},
		{"repos/acme/web/pulls/811", ""},
		{"repos/acme/web/commits/" + formerHead[801] + "/check-runs", ""},
	}
	open := []proxyRead{
		{"repos/acme/web/pulls/802", ""},
		{"repos/acme/web/pulls/802", githubapi.SourceGitHub},
		{"repos/acme/web/issues/802", ""},
		{"repos/acme/web/pulls/804", ""},
		{"repos/acme/web/pulls/805", ""},
		{"repos/acme/web/pulls/999", ""},
		{"repos/acme/web/commits/" + formerHead[802] + "/check-runs", ""},
	}
	answers := func(login string, reads []proxyRead) map[proxyRead]string {
		got := map[proxyRead]string{}
		for _, read := range reads {
			header := http.Header{}
			if read.source != "" {
				header.Set(githubapi.SourceHeader, read.source)
			}
			response := send(http.MethodGet, githubapi.Prefix+read.path, "", login, header)
			got[read] = fmt.Sprintf("%d %s %s %s", response.Code, response.Header().Get(githubapi.SourceHeader), response.Header().Get("Content-Type"), response.Body)
		}
		return got
	}
	requireSame := func(what string, got, want map[proxyRead]string) {
		t.Helper()
		for read, answer := range got {
			if answer != want[read] {
				t.Errorf("%s: %s answers %q, want %q", what, read, answer, want[read])
			}
		}
	}

	before := answers(proxyListed, slices.Concat(hidden, open))
	for read, answer := range before {
		if missing := read.path == "repos/acme/web/pulls/999"; strings.HasPrefix(answer, "200 ") == missing {
			t.Errorf("before VAULT is private: %s answers %q", read, answer)
		}
	}
	requireSame("the other member before VAULT is private", answers(proxyOutside, slices.Concat(hidden, open)), before)

	setProxyVisibility(t, database, "VAULT", model.ProjectPrivate)
	requireSame("the listed member once VAULT is private", answers(proxyListed, slices.Concat(hidden, open)), before)
	requireSame("the outsider once VAULT is private", answers(proxyOutside, open), before)
	outside := answers(proxyOutside, hidden)
	for _, read := range hidden {
		answer := outside[read]
		if missing := answer[:4]; missing != "404 " && missing != "422 " || slices.ContainsFunc([]string{"narwhal", "wombat", "ocelot", "serval", "dingo", "the check of", "VAULT"}, func(word string) bool { return strings.Contains(answer, word) }) {
			t.Errorf("the outsider's read of %s, VAULT's, answers %q, want GitHub's 404 or 422 without a word of it", read, answer)
		}
	}

	setProxyVisibility(t, database, "VAULT", model.ProjectPublic)
	requireSame("the outsider once VAULT is public again", answers(proxyOutside, slices.Concat(hidden, open)), before)
}

//nolint:paralleltest // captureDebugLog replaces the default logger and accesslog output.
func TestTheGitHubProxyWritesNoErrorLineWhenTheReadDeadlineEndsItsSightRead(t *testing.T) {
	database := storetest.Open(t)
	app, base := proxyGitHub(t)
	handler := storeRouterWith(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
		return identity.HeaderIdentity{People: people}
	}, func(options *AppContextOptions) { options.App, options.GitHubAPIBase = app, base })
	for _, login := range []string{proxyListed, proxyOutside} {
		proxyExec(t, database, "make "+login+" a full member", `insert into people (email, member_kind) values ($1, 'full')`, login)
	}
	proxyExec(t, database, "create VAULT", `insert into projects (key, name, default_assignee) values ('VAULT', 'Vault', $1)`, proxyListed)
	setProxyVisibility(t, database, "VAULT", model.ProjectPrivate)
	fake := clocktest.New(time.Now())
	onceWaitedFor(t, database, "pull_request_heads in access exclusive mode", func() { fake.Advance(time.Hour) })
	logged := captureDebugLog(t)
	request := httptest.NewRequest(http.MethodGet, gitHubProxyRead, nil)
	request.Header.Set("X-Dispatch-User", proxyOutside)
	response, written, line := proxyReadLines(t, logged, httpanswer.Wrap(handler, httpanswer.Options{Clock: fake}), request)
	carries(t, line, "status=503", "cut=read_deadline")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "REQUEST_TIMEOUT") {
		t.Errorf("a read whose sight check the deadline ends answered %d %s, want 503 REQUEST_TIMEOUT", response.Code, response.Body)
	}
	if faults := linesHolding(written, " level=ERROR "); len(faults) != 0 {
		t.Errorf("the read deadline wrote ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
}
