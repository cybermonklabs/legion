package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	repositoryOwner      = "owner@example.com"
	repositoryMember     = "member@example.com"
	repositoryOutsider   = "outsider@example.com"
	repositoryRestricted = "restricted@example.com"

	repositoryCommit = "0123456789abcdef0123456789abcdef01234567"
	repositoryActor  = `'{"kind":"user","id":"owner@example.com"}'`
)

type repositoryHold struct{ entered, released chan struct{} }

func newRepositoryHold() *repositoryHold {
	return &repositoryHold{entered: make(chan struct{}), released: make(chan struct{})}
}

func (h *repositoryHold) wait() {
	close(h.entered)
	<-h.released
}

// awaited returns once the member's read waits on h. A read that answers without that wait ends the test there, and not
// at the test binary's deadline.
func (h *repositoryHold) awaited(t *testing.T, on string, served <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the wait on "+on, "the member's read", served, func() (struct{}, bool) {
		select {
		case <-h.entered:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
}

type repositoryGitHub struct {
	uninstalled, suspended, unminted, absent bool
	// pulls are the numbers that GitHub's issue path answers as pull requests.
	pulls []int

	mu            sync.Mutex
	installations map[string]int
	asked         []string
	holdAt        string
	hold          *repositoryHold
}

func (g *repositoryGitHub) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	g.mu.Lock()
	g.asked = append(g.asked, r.Method+" "+path)
	var hold *repositoryHold
	if g.hold != nil && strings.HasSuffix(path, g.holdAt) {
		hold, g.hold = g.hold, nil
	}
	g.mu.Unlock()
	if hold != nil {
		hold.wait()
	}
	repository, lookup := strings.CutSuffix(path, "/installation")
	switch {
	case lookup && g.uninstalled:
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	case lookup:
		installation := map[string]any{"id": g.installationOf(repository), "app_slug": "dispatch-test",
			"permissions": map[string]string{"pull_requests": "read", "checks": "read", "actions": "read"}}
		if g.suspended {
			installation["suspended_at"] = "2026-12-01T00:00:00Z"
		}
		_ = json.NewEncoder(w).Encode(installation)
	case g.unminted && strings.HasSuffix(path, "/access_tokens"):
		http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
	case strings.HasSuffix(path, "/access_tokens"):
		var mint struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&mint)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_" + strings.ReplaceAll(path, "/", "_"),
			"expires_at": time.Now().Add(time.Hour), "permissions": mint.Permissions})
	// The absent answers are GitHub's own bytes: a hidden item's reads are compared with what the proxy
	// makes of them.
	case g.absent && strings.HasSuffix(path, "/check-runs"):
		_, commit, _ := strings.Cut(strings.TrimSuffix(path, "/check-runs"), "/commits/")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprintf(w, `{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/checks/runs#list-check-runs-for-a-git-reference","status":"422"}`, commit)
	case g.absent && strings.HasSuffix(path, "/actions/runs"):
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
	case g.absent:
		documentation := "https://docs.github.com/rest/issues/issues#get-an-issue"
		if strings.Contains(path, "/pulls/") {
			documentation = "https://docs.github.com/rest/pulls/pulls#get-a-pull-request"
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"message":"Not Found","documentation_url":%q,"status":"404"}`, documentation)
	case strings.HasSuffix(path, "/check-runs"):
		fmt.Fprint(w, `{"check_runs":[{"id":1,"name":"build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":2}}]}`)
	case strings.HasSuffix(path, "/actions/runs"):
		fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"check_suite_id":2,"event":"push","path":".github/workflows/ci.yml"}]}`)
	default:
		item := map[string]any{"state": "open", "title": "GitHub's " + path}
		address := strings.TrimPrefix(strings.Replace(path, "/pulls/", "/pull/", 1), "/repos")
		if slices.ContainsFunc(g.pulls, func(number int) bool { return strings.HasSuffix(path, fmt.Sprintf("/issues/%d", number)) }) {
			address = strings.Replace(address, "/issues/", "/pull/", 1)
			item["pull_request"] = map[string]string{"html_url": "https://github.com" + address}
		}
		item["html_url"] = "https://github.com" + address
		_ = json.NewEncoder(w).Encode(item)
	}
}

// Each repository is on an installation of its own, so a repository's first read is cold: it finds no
// installation and no token that another repository's read left behind.
func (g *repositoryGitHub) installationOf(repository string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, held := g.installations[repository]; !held {
		g.installations[repository] = len(g.installations) + 1
	}
	return g.installations[repository]
}

func (g *repositoryGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.asked...)
}

func (g *repositoryGitHub) content() []string {
	return slices.DeleteFunc(g.requests(), func(asked string) bool {
		return strings.HasSuffix(asked, "/installation") || strings.HasSuffix(asked, "/access_tokens")
	})
}

func (g *repositoryGitHub) holdNext(suffix string) *repositoryHold {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holdAt, g.hold = suffix, newRepositoryHold()
	return g.hold
}

type repositoryFacts struct {
	mu    sync.Mutex
	asked int
	hold  *repositoryHold
}

func (f *repositoryFacts) PullRequest(_ context.Context, repository string, _ int) (githubapi.PullRequest, bool, error) {
	f.mu.Lock()
	f.asked++
	hold := f.hold
	f.hold = nil
	f.mu.Unlock()
	if hold != nil {
		hold.wait()
	}
	return githubapi.PullRequest{Head: githubapi.PullRequestHead{SHA: repositoryCommit}, State: "open", Title: "stored of " + repository}, true, nil
}

func (f *repositoryFacts) Head(context.Context, string, string) (githubapi.Head, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return githubapi.Head{
		CheckRuns:    []githubapi.CheckRun{{ID: 9, Name: "stored build", Status: "completed"}},
		WorkflowRuns: []githubapi.WorkflowRun{{CheckSuiteID: 9, Event: "push", Path: ".github/workflows/stored.yml"}},
	}, true, nil
}

func (f *repositoryFacts) RepositoryName(context.Context, int64) (string, bool, error) {
	return "", false, nil
}

func (f *repositoryFacts) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

func (f *repositoryFacts) holdNext() *repositoryHold {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = newRepositoryHold()
	return f.hold
}

type repositoryRig struct {
	database, requests *store.Store
	github             *repositoryGitHub
	handler, missing   http.Handler
}

func newRepositoryRig(t *testing.T) *repositoryRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &repositoryRig{database: database, requests: storetest.Request(t, database),
		github: &repositoryGitHub{installations: map[string]int{}}}
	rig.handler = rig.router(t, rig.github, nil)
	rig.missing = rig.router(t, &repositoryGitHub{uninstalled: true}, nil)
	return rig
}

func (r *repositoryRig) router(t *testing.T, github *repositoryGitHub, facts githubapi.Facts) http.Handler {
	t.Helper()
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: r.database, Events: broker})
	t.Cleanup(func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	people := peoplestore.NewPgPeopleStore(r.database.Pool, testSigningKey, nil)
	options := AppContextOptions{
		SigningKey:  testSigningKey,
		People:      people,
		Identity:    identity.HeaderIdentity{People: people},
		Store:       r.requests,
		System:      r.database,
		Docs:        documents,
		Events:      broker,
		Lifetime:    t.Context(),
		GitHubFacts: facts,
	}
	if github != nil {
		_, key := githubtest.Key(t)
		options.App = &auth.AppConfig{ClientID: "Iv1.repositories", PEM: key}
		options.GitHubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: github.serve})
	}
	ctx, err := BuildAppContext(options)
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	handler, background := New(ctx, roles.All)
	cleanupRouterBackground(t, background)
	return handler
}

func (r *repositoryRig) exec(t *testing.T, statements string, args ...any) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), statements, args...); err != nil {
		t.Fatalf("write the fixture: %v\n%s", err, statements)
	}
}

func (r *repositoryRig) project(t *testing.T, key, visibility string, listed ...string) {
	t.Helper()
	r.exec(t, `insert into projects (key, name, default_assignee, owner, visibility) values ($1, 'A project', $2, $2, $3)`, key, repositoryOwner, visibility)
	for _, person := range listed {
		r.exec(t, `insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, `+repositoryActor+`)`, key, person)
	}
}

func (r *repositoryRig) privateDefault(t *testing.T, key, repository string) {
	t.Helper()
	r.project(t, key, "private", repositoryMember)
	r.exec(t, `update projects set default_repo = $2 where key = $1`, key, repository)
}

func readRepository(handler http.Handler, method, person, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://dispatch.test"+githubapi.Prefix+target, nil)
	if person != "" {
		request.Header.Set("X-Dispatch-User", person)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func (r *repositoryRig) read(person, target string) *httptest.ResponseRecorder {
	return readRepository(r.handler, http.MethodGet, person, target)
}

// The answer wanted is not written here: it is what a server whose App is installed nowhere answers
// the owner, who sees every project, so no gate has a part in it.
func (r *repositoryRig) wantMissing(t *testing.T, what string, got *httptest.ResponseRecorder, target string) {
	t.Helper()
	missing := readRepository(r.missing, http.MethodGet, repositoryOwner, target)
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"GITHUB_APP_NOT_INSTALLED"`) {
		t.Fatalf("the control's %s answered %d %s, want 404 GITHUB_APP_NOT_INSTALLED", target, missing.Code, missing.Body.String())
	}
	r.wantSame(t, what, got, missing, target)
}

func (r *repositoryRig) wantSame(t *testing.T, what string, got, want *httptest.ResponseRecorder, target string) {
	t.Helper()
	if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
		t.Errorf("%s: GET %s answered %d %v %s, want what it answers where there is no such thing, %d %v %s", what, target,
			got.Code, got.Header(), got.Body.String(), want.Code, want.Header(), want.Body.String())
	}
}

func (r *repositoryRig) wantHidden(t *testing.T, what, target string) {
	t.Helper()
	before := len(r.github.requests())
	r.wantMissing(t, what, r.read(repositoryOutsider, target), target)
	if asked := r.github.requests()[before:]; len(asked) != 0 {
		t.Errorf("%s: GET %s asked GitHub %q, want nothing", what, target, asked)
	}
}

// withheldRuns is in the answer for a withheld commit's workflow runs, which is a 200 as GitHub's own is.
const withheldRuns = `"total_count":0`

func (r *repositoryRig) wantRead(t *testing.T, what, person, target string) string {
	t.Helper()
	got := r.read(person, target)
	if got.Code != http.StatusOK || got.Header().Get(githubapi.SourceHeader) != githubapi.SourceGitHub || strings.Contains(got.Body.String(), withheldRuns) {
		t.Errorf("%s: GET %s as %s answered %d %v %s, want GitHub's 200", what, target, person, got.Code, got.Header(), got.Body.String())
	}
	return got.Body.String()
}

// The member sees the naming project and is answered through that same link, so a link counted as a
// use and not as a readable one fails here too.
func (r *repositoryRig) wantOnlyTheMemberAnswered(t *testing.T, targets ...string) {
	t.Helper()
	for _, target := range targets {
		r.wantHidden(t, "before any reader's read", target)
	}
	answers := make(map[string]string, len(targets))
	for _, target := range targets {
		answers[target] = r.wantRead(t, "after a hidden reader's refusal", repositoryMember, target)
	}
	for _, target := range targets {
		r.wantHidden(t, "after a member's read", target)
		if kept := r.wantRead(t, "after both", repositoryMember, target); kept != answers[target] {
			t.Errorf("a refusal changed the member's GET %s from %s to %s", target, answers[target], kept)
		}
	}
}

func repositoryPull(repository string) string { return "repos/" + repository + "/pulls/7" }

func repositoryReads(repository string) []string {
	return []string{
		repositoryPull(repository),
		"repos/" + repository + "/issues/7",
		"repos/" + repository + "/commits/" + repositoryCommit + "/check-runs?per_page=100",
		"repos/" + repository + "/actions/runs?head_sha=" + repositoryCommit,
	}
}

func repositoryIssue(project string, number int, repository string) string {
	return fmt.Sprintf(`insert into issues (key, project_key, number, title, status, repo, created_by, rank)
		values ('%[1]s-%[2]d', '%[1]s', %[2]d, 'An issue', 'todo', nullif('%[3]s', ''), %[4]s, 'U%[2]d');`, project, number, repository, repositoryActor)
}

// Two hex digits repeated: no two numbers below 256 share a prefix, so an abbreviated commit names one
// number's head alone.
func repositoryHeadSHA(number int) string { return strings.Repeat(fmt.Sprintf("%02x", number), 20) }

func repositoryHead(repository string, number int, state, issue, readVia string) string {
	return fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, state, issue_key, read_via)
		values ('%s', %d, '%s', '%s', nullif('%s', ''), nullif('%s', ''));`, repository, number, repositoryHeadSHA(number), state, issue, readVia)
}

func repositoryDelivery(repository string, number int, issue string) string {
	return fmt.Sprintf(`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key)
		values ('%s', %d, 'Merged', 'https://example.test/pull/%[2]d', 'alice', now(), '%[3]s');`, repository, number, issue)
}

func repositoryAttributed(number int, issue, source, branchNames string) string {
	return fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, head_ref, url, state, issue_key, attribution_source)
		values ('Acme/Shared', %[1]d, '%[2]s', '%[3]s-work', 'https://github.com/Acme/Shared/pull/%[1]d', 'open', '%[4]s', '%[5]s');`,
		number, repositoryHeadSHA(number), strings.ToLower(branchNames), issue, source)
}

// A merged pull request's delivery row stores all its own words as read: every input is set, and an empty one says
// that it names nothing. So nothing here is unread, and only its attribution, its links, the issue the branch names and
// the GitHub issues the body cites can hold the pull request.
func repositoryMerged(number int, issue, source, branchNames string, cites ...int) string {
	cited := make([]string, len(cites))
	for index, githubIssue := range cites {
		cited[index] = fmt.Sprintf("https://github.com/acme/shared/issues/%d", githubIssue)
	}
	return fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, url, state, merged_at, issue_key, attribution_source,
			commit_keys_head, commit_keys_base, commit_keys, commit_trailer_keys, commit_keys_version)
		values ('Acme/Shared', %[1]d, '%[2]s', '%[3]s-work', 'main', 'https://github.com/Acme/Shared/pull/%[1]d', 'merged', now(), nullif('%[4]s', ''), '%[5]s',
			'%[2]s', 'main', '{}', '{}', %[8]d);
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key, attribution_head_repo,
			attribution_title_keys, attribution_title_only_keys, attribution_body_trailer_keys, attribution_commit_keys, attribution_commit_trailer_keys,
			attribution_branch_keys, attribution_cited_issues)
		values ('Acme/Shared', %[1]d, 'Merged', 'https://github.com/Acme/Shared/pull/%[1]d', 'alice', now(), nullif('%[4]s', ''), 'acme/shared',
			'{}', '{}', '{}', '{}', '{}', '{%[6]s}', '{%[7]s}');`,
		number, repositoryHeadSHA(number), strings.ToLower(branchNames), issue, source, branchNames, strings.Join(cited, ","), attributiontext.Version)
}

// Attribution takes an issue's link to the pull request before it asks for the commit messages, so
// an issue that only a commit names can go unread. Dispatch's own refresh writes this row, and the
// row holds what the commits name exactly where the refresh asked for them.
func (r *repositoryRig) refreshCommitOnly(t *testing.T, number int, commitNames string) {
	t.Helper()
	read := r.refresh(t, number, commitNames+": the hidden work")
	var holds bool
	if err := r.database.Pool.QueryRow(t.Context(), `
		select num_nonnulls(commit_keys_head, commit_keys_base, commit_keys, commit_trailer_keys, commit_keys_version) > 0
		from pull_request_heads
		where repo = 'Acme/Shared' and number = $1 and issue_key = 'PUBLIC-1' and attribution_source = 'external_link'
			and attribution_complete and read_inputs_digest <> ''`, number).Scan(&holds); err != nil {
		t.Fatalf("read #%d as a complete read that a link decided: %v", number, err)
	}
	if holds != read {
		t.Fatalf("the refresh read the commits: %t, and the row holds what they name: %t", read, holds)
	}
}

// refresh has Dispatch read an open pull request with one commit from GitHub, and reports whether it asked for the
// commits by either of the two paths that could bring them.
func (r *repositoryRig) refresh(t *testing.T, number int, message string) bool {
	t.Helper()
	installed := &repositoryGitHub{installations: map[string]int{}}
	commits := fmt.Sprintf(`[{"sha":"%s","commit":{"message":%q,"author":{"date":"2026-12-01T00:00:00Z"}}}]`, repositoryHeadSHA(number), message)
	pull := fmt.Sprintf("/repos/Acme/Shared/pulls/%d", number)
	var asked atomic.Bool
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		switch path := req.URL.Path; {
		case path == pull:
			fmt.Fprintf(w, `{"number":%[1]d,"title":"Work","body":"Some work.","html_url":"https://github.com/Acme/Shared/pull/%[1]d","user":{"login":"octocat"},
				"state":"open","merged":false,"updated_at":"2026-12-01T00:00:00Z","head":{"ref":"work","sha":"%[2]s","repo":{"full_name":"Acme/Shared"}},
				"base":{"ref":"main","repo":{"full_name":"Acme/Shared"}}}`, number, repositoryHeadSHA(number))
		case path == pull+"/commits":
			asked.Store(true)
			fmt.Fprint(w, commits)
		case strings.Contains(path, "/compare/"):
			asked.Store(true)
			fmt.Fprintf(w, `{"total_commits":1,"commits":%s}`, commits)
		default:
			installed.serve(w, req)
		}
	}})
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.refresh", PEM: key}, base)
	if err != nil {
		t.Fatalf("build the refresh's client: %v", err)
	}
	if err := delivery.NewAttributor().RefreshPullRequestHead(t.Context(), r.database.Pool, client, nil, nil, "Acme/Shared", number, time.Now()); err != nil {
		t.Fatalf("refresh #%d: %v", number, err)
	}
	return asked.Load()
}

func repositoryLending(repository, lower, lender string) string {
	return fmt.Sprintf(`insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
		values ('%s', 1, '%s', 2, '%s', 3, 'main', now());`, repository, lower, lender)
}

func repositoryDeparture(repository, issue string) string {
	return fmt.Sprintf(`insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
		values ('%s', gen_random_uuid(), 9, 'head-9', '%s', 'own_failure', 1, '//pkg:test');`, repository, issue)
}

func repositoryStaging(repository, verdict, rank string) string {
	return fmt.Sprintf(`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict, ended_at)
		values ('%s', gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":9,"head":"head-9","rank":%s}]', '[]', '%s', now());`, repository, rank, verdict)
}

// A pull request's body can claim an issue only of the pull request's own repository, which that
// issue then names itself. So a claim that is a repository's one mention is always of another
// repository's issue.
func repositoryClaim(repository, head, issue string) string {
	return repositoryHead(repository, 5, "open", "", "") + fmt.Sprintf(`update issues set repo = 'acme/claimed-elsewhere' where key = '%[3]s';
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, '%[2]s', event_at, '%[3]s', true from pull_request_heads where repo = '%[1]s' and number = 5;`, repository, head, issue)
}

func repositoryClose(repository, issue string) string {
	return fmt.Sprintf(`insert into pull_request_closes (repo, number, issue_key, rule, status, idle_since, entered_at)
		values ('%s', 5, '%s', 'idle', 'todo', now(), now());`, repository, issue)
}

func repositoryResult(repository, checkIssue, recordedFrom string) string {
	return fmt.Sprintf(`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select key, project_key, 'checks', 'checks', 'doc', %[4]s from issues where key = '%[2]s';
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, actor, commit_repo)
		select '%[3]s', '%[2]s', id, 'c1', 1, repeat('0', 64), 'tester', repeat('a', 40), 'pass', %[4]s, '%[1]s'
		from artifacts where issue_key = '%[2]s' and slug = 'checks';`, repository, checkIssue, recordedFrom, repositoryActor)
}

// A repository that only projects hidden from the reader name answers as one the App is not installed
// on, before GitHub is asked for an installation, a token or content, and whatever another reader
// has already put in the proxy's cache.
func TestGitHubProxyEnforcesViewerRepositories(t *testing.T) {
	t.Parallel()
	rig := newRepositoryRig(t)
	rig.github.pulls = []int{70}

	t.Run("every path the proxy serves", func(t *testing.T) {
		rig.privateDefault(t, "HPATHS", "acme/by-path")
		rig.wantOnlyTheMemberAnswered(t, repositoryReads("acme/by-path")...)
	})

	// HAPART is private and lists nobody, so where one of its issues names a repository beside another
	// project's issue, that project's readers see the repository through their own issue alone. An unread
	// pull request of such a repository stays hidden from them (besideHidden), so they read its checks.
	rig.project(t, "HAPART", "private")
	rig.exec(t, repositoryIssue("HAPART", 1, ""))
	for _, named := range []struct {
		by, project, requested, link string
		besideHidden                 bool
	}{
		{"the default of a project with no issue", "HDEFAULT", "Acme/By-Default",
			`update projects set default_repo = 'acme/by-default' where key = 'HDEFAULT'`, false},
		{"an architecture source", "HARCH", "acme/by-architecture",
			`insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
				values ('HARCH', 'Acme/By-Architecture.git', 'main', 1, ` + repositoryActor + `)`, false},
		{"a disabled architecture source", "HARCHOFF", "acme/by-disabled-architecture",
			`insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
				values ('HARCHOFF', 'acme/by-disabled-architecture', 'main', false, 1, ` + repositoryActor + `)`, false},
		{"a spec source", "HSPEC", "ACME/by-spec.git",
			`insert into spec_sources (project_key, repo, branch, created_by) values ('HSPEC', 'acme/by-spec', 'main', ` + repositoryActor + `)`, false},
		{"a disabled spec source", "HSPECOFF", "acme/by-disabled-spec",
			`insert into spec_sources (project_key, repo, branch, enabled, created_by)
				values ('HSPECOFF', 'acme/by-disabled-spec', 'main', false, ` + repositoryActor + `)`, false},
		{"an open issue", "HOPEN", "acme/By-Issue", repositoryIssue("HOPEN", 1, "acme/by-issue"), false},
		{"a closed issue", "HCLOSED", "acme/by-closed-issue", repositoryIssue("HCLOSED", 1, "Acme/By-Closed-Issue") +
			`update issues set status = 'done', closed_at = now() where key = 'HCLOSED-1'`, false},
		{"an open pull request attributed to an issue", "HPROPEN", "acme/by-open-head",
			repositoryIssue("HPROPEN", 1, "") + repositoryHead("Acme/By-Open-Head", 5, "open", "HPROPEN-1", ""), false},
		{"a closed pull request attributed to an issue", "HPRCLOSED", "acme/by-closed-head",
			repositoryIssue("HPRCLOSED", 1, "") + repositoryHead("Acme/By-Closed-Head", 5, "closed", "HPRCLOSED-1", ""), false},
		{"a merged pull request attributed to an issue", "HPRMERGED", "acme/by-merged-head",
			repositoryIssue("HPRMERGED", 1, "") + repositoryHead("Acme/By-Merged-Head", 5, "merged", "HPRMERGED-1", ""), false},
		{"a parent's pull request read through a fork", "HUPSTREAM", "upstream/by-parent",
			repositoryIssue("HUPSTREAM", 1, "") + repositoryHead("Upstream/By-Parent", 5, "open", "HUPSTREAM-1", "acme/another-fork"), false},
		{"the fork a parent's pull request was read through", "HFORK", "acme/by-fork",
			repositoryIssue("HFORK", 1, "") + repositoryHead("Upstream/Another-Parent", 5, "closed", "HFORK-1", "Acme/By-Fork"), false},
		{"a delivery pull request with no stored head", "HMERGED", "acme/by-merged",
			repositoryIssue("HMERGED", 1, "") + repositoryDelivery("Acme/By-Merged", 6, "HMERGED-1"), false},
		{"a delivery pull request whose head's attribution is incomplete and names nobody", "HBESIDE", "acme/by-delivery-beside-head",
			repositoryIssue("HBESIDE", 1, "") + repositoryDelivery("Acme/By-Delivery-Beside-Head", 6, "HBESIDE-1") +
				repositoryHead("Acme/By-Delivery-Beside-Head", 6, "open", "", "") +
				`update pull_request_heads set attribution_complete = false where repo = 'Acme/By-Delivery-Beside-Head'`, false},
		{"a pull request an issue links", "HLINK", "acme/by-link",
			repositoryIssue("HLINK", 1, "") + `insert into issue_external_links (issue_key, url, kind)
				values ('HLINK-1', 'https://GitHub.com/Acme/By-Link/pull/8', 'url')`, false},
		{"the GitHub issue an issue was imported from", "HIMPORT", "acme/by-import",
			repositoryIssue("HIMPORT", 1, "") + `insert into issue_external_links (issue_key, url, kind)
				values ('HIMPORT-1', 'https://github.com/acme/by-import/issues/8', 'github_issue')`, false},
		// A later write of the issue's links that names no kind stores the same link as a url.
		{"a GitHub issue linked under no kind of its own", "HISSUEURL", "acme/by-issue-url",
			repositoryIssue("HISSUEURL", 1, "") + `insert into issue_external_links (issue_key, url, kind)
				values ('HISSUEURL-1', 'https://GitHub.com/Acme/By-Issue-Url/issues/8', 'url')`, false},
		{"a link to its home page", "HHOME", "acme/by-home",
			repositoryIssue("HHOME", 1, "") + `insert into issue_external_links (issue_key, url, kind)
				values ('HHOME-1', 'https://GitHub.com/Acme/By-Home', 'url')`, false},
		{"a link to one of its commits", "HCOMMIT", "acme/by-commit",
			repositoryIssue("HCOMMIT", 1, "") + `insert into issue_external_links (issue_key, url, kind)
				values ('HCOMMIT-1', 'https://github.com/acme/by-commit/commit/` + repositoryCommit + `', 'url')`, false},
		{"a link to one of its branches", "HTREE", "acme/by-branch",
			repositoryIssue("HTREE", 1, "") + `insert into issue_external_links (issue_key, url, kind)
				values ('HTREE-1', 'https://github.com/acme/by-branch/tree/main', 'url')`, false},
		{"the lower layer of a stack lending", "HLOWER", "acme/by-lower",
			repositoryIssue("HLOWER", 1, "") + repositoryLending("Acme/By-Lower", "HLOWER-1", "HAPART-1"), true},
		{"the lender of a stack lending", "HLENDER", "acme/by-lender",
			repositoryIssue("HLENDER", 1, "") + repositoryLending("Acme/By-Lender", "HAPART-1", "HLENDER-1"), true},
		{"a departure its issue was not told of", "HLEFT", "acme/by-departure",
			repositoryIssue("HLEFT", 1, "") + repositoryDeparture("Acme/By-Departure", "HLEFT-1"), false},
		{"an untold member of a staging with an unknown verdict", "HUNKNOWN", "acme/by-unknown",
			repositoryIssue("HUNKNOWN", 1, "") + repositoryStaging("Acme/By-Unknown", "unknown", `{"issue_key":"HUNKNOWN-1"}`), false},
		{"an untold member of a stalled staging", "HSTALLED", "acme/by-stalled",
			repositoryIssue("HSTALLED", 1, "") + repositoryStaging("Acme/By-Stalled", "stalled", `{"issue_key":"HSTALLED-1"}`), false},
		{"an unfinished close of a pull request attributed to nobody", "HCLOSE", "acme/by-close",
			repositoryIssue("HCLOSE", 1, "") + repositoryHead("Acme/By-Close", 5, "open", "", "") + repositoryClose("Acme/By-Close", "HCLOSE-1"), false},
		{"an unfinished close of a pull request since attributed to another project's issue", "HRECLOSE", "acme/by-moved-close",
			repositoryIssue("HRECLOSE", 1, "") + repositoryHead("Acme/By-Moved-Close", 5, "open", "HAPART-1", "") + repositoryClose("Acme/By-Moved-Close", "HRECLOSE-1"), true},
		{"a refused close, which is tried again", "HREFUSED", "acme/by-refused-close",
			repositoryIssue("HREFUSED", 1, "") + repositoryHead("Acme/By-Refused-Close", 5, "open", "", "") + repositoryClose("Acme/By-Refused-Close", "HREFUSED-1") +
				`update pull_request_closes set refused_at = now() where repo = 'Acme/By-Refused-Close'`, false},
		{"the commit of a check's result, recorded from another project's issue", "HRESULT", "acme/by-result",
			repositoryIssue("HRESULT", 1, "") + repositoryResult("Acme/By-Result", "HRESULT-1", "HAPART-1"), false},
		{"the commit of a retracted check result", "HRETRACT", "acme/by-retracted-result",
			repositoryIssue("HRETRACT", 1, "") + repositoryResult("Acme/By-Retracted-Result", "HRETRACT-1", "HRETRACT-1") +
				`insert into check_result_retractions (result_id, reason, actor)
					select id, 'The run was wrong.', actor from check_results where commit_repo = 'Acme/By-Retracted-Result'`, false},
	} {
		t.Run("named by "+named.by, func(t *testing.T) {
			rig.project(t, named.project, "private", repositoryMember)
			rig.exec(t, named.link)
			if named.besideHidden {
				rig.wantOnlyTheMemberAnswered(t, "repos/"+named.requested+"/commits/"+repositoryCommit+"/check-runs?per_page=100")
				return
			}
			rig.wantOnlyTheMemberAnswered(t, repositoryPull(named.requested))
		})
	}

	for _, ended := range []struct{ link, project, repository, begin, end string }{
		{"a removed architecture source", "EARCH", "acme/ended-architecture",
			`insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
				values ('EARCH', 'acme/ended-architecture', 'main', 1, ` + repositoryActor + `)`,
			`delete from architecture_sources where project_key = 'EARCH'`},
		{"a lending the next pass replaced", "ELENT", "acme/ended-lending",
			repositoryIssue("ELENT", 1, "") + repositoryLending("acme/ended-lending", "ELENT-1", "HAPART-1"),
			`delete from merge_window_stack_lending where repo = 'acme/ended-lending'`},
		{"a departure its issue was told of", "ELEFT", "acme/ended-departure",
			repositoryIssue("ELEFT", 1, "") + repositoryDeparture("acme/ended-departure", "ELEFT-1"),
			`insert into merge_bot_tells (repo, number, head, staging)
				select repo, number, head, staging from merge_bot_staging_left where repo = 'acme/ended-departure'`},
		{"a staging member its issue was told of", "EMEMBER", "acme/ended-member",
			repositoryIssue("EMEMBER", 1, "") + repositoryStaging("acme/ended-member", "unknown", `{"issue_key":"EMEMBER-1"}`),
			`insert into merge_bot_tells (repo, number, head, staging)
				select repo, 9, 'head-9', id from merge_bot_stagings where repo = 'acme/ended-member'`},
		{"a close that was recorded closed", "ECLOSE", "acme/ended-close",
			repositoryIssue("ECLOSE", 1, "") + repositoryHead("acme/ended-close", 5, "open", "", "") + repositoryClose("acme/ended-close", "ECLOSE-1"),
			`update pull_request_closes set closed_at = now() where repo = 'acme/ended-close'`},
		{"a close that was dropped", "EDROP", "acme/ended-drop",
			repositoryIssue("EDROP", 1, "") + repositoryHead("acme/ended-drop", 5, "open", "", "") + repositoryClose("acme/ended-drop", "EDROP-1"),
			`update pull_request_closes set dropped_at = now() where repo = 'acme/ended-drop'`},
		{"a close whose pull request's head is gone", "EHEAD", "acme/ended-head",
			repositoryIssue("EHEAD", 1, "") + repositoryHead("acme/ended-head", 5, "open", "", "") + repositoryClose("acme/ended-head", "EHEAD-1"),
			`delete from pull_request_heads where repo = 'acme/ended-head'`},
		{"a check result that was deleted", "ERESULT", "acme/ended-result",
			repositoryIssue("ERESULT", 1, "") + repositoryResult("acme/ended-result", "ERESULT-1", "ERESULT-1"),
			`delete from check_results where commit_repo = 'acme/ended-result'`},
	} {
		t.Run("no longer named by "+ended.link, func(t *testing.T) {
			rig.project(t, ended.project, "private", repositoryMember)
			rig.exec(t, ended.begin)
			rig.wantHidden(t, "while the link stands", repositoryPull(ended.repository))
			rig.exec(t, ended.end)
			rig.wantRead(t, "once the link has ended", repositoryOutsider, repositoryPull(ended.repository))
		})
	}

	// Each of these stores a repository beside a project or an issue and links neither: alone it hides
	// the repository from nobody, and on a visible project it opens a hidden repository to nobody.
	for _, record := range []struct {
		name, suffix string
		of           func(project, repository string) string
	}{
		{"a queued attribution move", "MOVE", func(project, repository string) string {
			return fmt.Sprintf(`insert into pull_request_attribution_moves (repo, number, from_key, to_key, source)
				values ('%[2]s', 5, '%[1]s-1', '%[1]s-2', 'title')`, project, repository)
		}},
		{"the retired repository mapping", "MAPPED", func(project, repository string) string {
			return fmt.Sprintf(`insert into repo_projects (repo, project, created_by) values ('%s', '%s', %s)`, repository, project, repositoryActor)
		}},
		{"the rank a finished staging saved", "RANKED", func(project, repository string) string {
			return repositoryStaging(repository, "passed", fmt.Sprintf(
				`{"known":true,"has_issue":true,"issue_key":"%[1]s-1","project":"%[1]s","ranked":{"Effective":{"Issue":"%[1]s-2","Project":"%[1]s"}}}`, project))
		}},
		{"a lending whose other issue does not exist", "GONE", func(project, repository string) string {
			return repositoryLending(repository, project+"-1", "NOBODY-1")
		}},
		{"a body claim of another repository's issue", "CLAIM", func(project, repository string) string {
			return repositoryClaim(repository, repositoryHeadSHA(5), project+"-1")
		}},
		{"a body claim read at a head since replaced", "STALE", func(project, repository string) string {
			return repositoryClaim(repository, repositoryHeadSHA(6), project+"-1")
		}},
		{"an unfinished close of a pull request with no stored head", "UNJOINED", func(project, repository string) string {
			return repositoryClose(repository, project+"-1")
		}},
		{"a close recorded closed", "CLOSED", func(project, repository string) string {
			return repositoryHead(repository, 5, "closed", "", "") + repositoryClose(repository, project+"-1") +
				fmt.Sprintf(`update pull_request_closes set closed_at = now() where repo = '%s'`, repository)
		}},
	} {
		t.Run(record.name+" is no link", func(t *testing.T) {
			alone, hidden := "acme/alone-"+strings.ToLower(record.suffix), "acme/hidden-"+strings.ToLower(record.suffix)
			private, public := "V"+record.suffix, "G"+record.suffix
			rig.project(t, private, "private", repositoryMember)
			rig.exec(t, repositoryIssue(private, 1, "")+repositoryIssue(private, 2, "")+record.of(private, alone))
			rig.wantRead(t, "beside a hidden project's record alone", repositoryOutsider, repositoryPull(alone))

			rig.privateDefault(t, "D"+record.suffix, hidden)
			rig.project(t, public, "public")
			rig.exec(t, repositoryIssue(public, 1, "")+repositoryIssue(public, 2, "")+record.of(public, hidden))
			rig.wantHidden(t, "beside a visible project's record", repositoryPull(hidden))
		})
	}

	t.Run("a visible issue under the hidden issue that names it", func(t *testing.T) {
		rig.project(t, "HPARENT", "private", repositoryMember)
		rig.project(t, "CHILD", "public")
		rig.exec(t, repositoryIssue("HPARENT", 1, "acme/by-ancestor")+repositoryIssue("CHILD", 1, "")+
			`update issues set parent_key = 'HPARENT-1' where key = 'CHILD-1'`)
		rig.wantOnlyTheMemberAnswered(t, repositoryPull("acme/by-ancestor"))
	})

	t.Run("a repository a visible project names too", func(t *testing.T) {
		rig.project(t, "PUBLIC", "public")
		rig.exec(t, `update projects set default_repo = 'acme/shared' where key = 'PUBLIC'`)
		rig.privateDefault(t, "HSHARED", "acme/shared")
		rig.project(t, "OUTSIDER", "private", repositoryOutsider)
		rig.exec(t, `update projects set default_repo = 'acme/shared-private' where key = 'OUTSIDER'`)
		rig.privateDefault(t, "HSHARED2", "acme/shared-private")
		for _, repository := range []string{"acme/shared", "Acme/Shared-Private"} {
			items := []string{"repos/" + repository + "/pulls/70", "repos/" + repository + "/issues/70"}
			for _, target := range items {
				got := rig.read(repositoryOutsider, target)
				if got.Code != http.StatusNotFound || got.Header().Get(githubapi.SourceHeader) != githubapi.SourceGitHub {
					t.Errorf("an unread pull request of a shared repository: GET %s answered %d %v, want GitHub's own 404", target, got.Code, got.Header())
				}
			}
			rig.exec(t, strings.NewReplacer("Acme/Shared", repository, "acme/shared", strings.ToLower(repository)).Replace(repositoryMerged(70, "", "none", "")))
			for _, target := range append(items, repositoryReads(repository)[2:]...) {
				rig.wantRead(t, "a shared repository", repositoryOutsider, target)
			}
		}
	})

	t.Run("a repository no project names", func(t *testing.T) {
		targets := repositoryReads("acme/unused")
		answers := make(map[string]string, len(targets))
		for _, target := range targets {
			answers[target] = rig.wantRead(t, "an unused repository", repositoryOutsider, target)
		}
		rig.privateDefault(t, "HNEXT", "acme/unused-next")
		rig.privateDefault(t, "HOTHER", "other/unused")
		for _, target := range targets {
			if got := rig.wantRead(t, "beside an unrelated private project", repositoryOutsider, target); got != answers[target] {
				t.Errorf("an unrelated private project changed GET %s from %s to %s", target, answers[target], got)
			}
		}
		rig.wantRead(t, "an unused repository's first read beside an unrelated private project", repositoryOutsider, repositoryPull("acme/unused-first"))
	})

	t.Run("a repository the App is suspended on", func(t *testing.T) {
		rig.privateDefault(t, "HSUSPEND", "acme/suspended")
		github := &repositoryGitHub{suspended: true, installations: map[string]int{}}
		suspended := rig.router(t, github, nil)
		target := repositoryPull("acme/suspended")
		rig.wantMissing(t, "a hidden reader's first read", readRepository(suspended, http.MethodGet, repositoryOutsider, target), target)
		if asked := github.requests(); len(asked) != 0 {
			t.Errorf("the refusal asked GitHub %q, want nothing: the reader is refused before the App's grant is read", asked)
		}
		if got := readRepository(suspended, http.MethodGet, repositoryOwner, target); !strings.Contains(got.Body.String(), "is suspended") {
			t.Fatalf("the owner's read answered %d %s, want the suspended installation", got.Code, got.Body.String())
		}
		rig.wantMissing(t, "a hidden reader's read once the suspension is remembered", readRepository(suspended, http.MethodGet, repositoryOutsider, target), target)
	})

	t.Run("a stored answer", func(t *testing.T) {
		rig.privateDefault(t, "HSTORED", "acme/stored")
		facts := &repositoryFacts{}
		stored := rig.router(t, rig.github, facts)
		target := repositoryPull("acme/stored")
		before := len(rig.github.requests())
		rig.wantMissing(t, "a hidden reader's read of a stored pull request", readRepository(stored, http.MethodGet, repositoryOutsider, target), target)
		if asked := rig.github.requests()[before:]; len(asked) != 0 || facts.reads() != 0 {
			t.Errorf("the refusal asked GitHub %q and the stored facts %d times, want neither", asked, facts.reads())
		}
		if got := readRepository(stored, http.MethodGet, repositoryMember, target); got.Code != http.StatusOK || got.Header().Get(githubapi.SourceHeader) != githubapi.SourceStored {
			t.Errorf("the member's read answered %d %v %s, want the stored 200", got.Code, got.Header(), got.Body.String())
		}
	})
}

// In a repository the reader sees a project name, an item that belongs to an issue hidden from the
// reader answers as an item the repository does not hold, in the shape its own path gives one. The
// repository's installation and token may be asked for, since the reader sees the repository and every
// other item asks for them; the item may not, since GitHub would bring the item itself.
func TestGitHubProxyHidesAHiddenIssuesItemsInASharedRepository(t *testing.T) {
	t.Parallel()
	rig := newRepositoryRig(t)
	absent := rig.router(t, &repositoryGitHub{absent: true, installations: map[string]int{}}, nil)
	facts := &repositoryFacts{}
	stored := rig.router(t, rig.github, facts)
	rig.project(t, "PUBLIC", "public")
	rig.project(t, "HITEMS", "private", repositoryMember)
	rig.project(t, "AWAY", "public")
	former, linkedFormer := repositoryHeadSHA(20), repositoryHeadSHA(22)
	// Attribution reads an issue's link only where it is the pull request's exact address. So a link
	// that must leave stored attribution alone is spelled /pull/N/files.
	rig.exec(t, `update projects set default_repo = 'acme/shared' where key = 'PUBLIC';
		update projects set default_repo = 'acme/elsewhere' where key = 'HITEMS';
		update projects set default_repo = 'acme/away' where key = 'AWAY';`+
		repositoryIssue("PUBLIC", 1, "")+repositoryIssue("PUBLIC", 2, "")+repositoryIssue("AWAY", 1, "")+
		repositoryIssue("HITEMS", 1, "")+repositoryIssue("HITEMS", 2, "acme/shared")+
		repositoryMerged(7, "PUBLIC-1", "branch", "PUBLIC-1")+
		repositoryMerged(8, "", "none", "")+
		repositoryMerged(10, "HITEMS-1", "branch", "HITEMS-1")+
		repositoryDelivery("Acme/Shared", 11, "HITEMS-1")+
		repositoryMerged(14, "HITEMS-1", "branch", "HITEMS-1")+
		repositoryMerged(15, "PUBLIC-1", "branch", "PUBLIC-1")+
		repositoryMerged(17, "PUBLIC-1", "branch", "PUBLIC-1")+
		strings.ReplaceAll(repositoryMerged(18, "HITEMS-1", "branch", "HITEMS-1"), repositoryHeadSHA(18), repositoryHeadSHA(17))+
		repositoryMerged(21, "", "none", "")+
		repositoryMerged(23, "", "none", "")+
		repositoryMerged(24, "", "none", "")+
		// H is HITEMS-2, an issue of the shared repository, which is what lets a branch or a cited GitHub
		// issue choose it. The links that move these seven away from it are of issues the reader sees.
		repositoryMerged(41, "PUBLIC-1", "external_link", "HITEMS-2")+
		repositoryMerged(42, "PUBLIC-1", "external_link", "", 60)+
		repositoryMerged(43, "", "none", "HITEMS-2")+
		repositoryMerged(44, "", "none", "", 61)+
		repositoryMerged(45, "PUBLIC-1", "github_issue_link", "HITEMS-2", 62)+
		repositoryMerged(46, "PUBLIC-1", "github_issue_link", "", 64, 63)+
		repositoryAttributed(47, "PUBLIC-1", "external_link", "HITEMS-2")+
		`insert into pull_request_former_heads (repo, number, head_sha, event_at) values
			('Acme/Shared', 10, '`+former+`', now()),
			('Acme/Shared', 21, '`+linkedFormer+`', now());
		insert into issue_external_links (issue_key, url, kind) values
			('HITEMS-1', 'https://GitHub.com/Acme/Shared/pull/12', 'url'),
			('HITEMS-1', 'https://github.com/acme/shared/issues/13', 'github_issue'),
			('PUBLIC-1', 'https://github.com/acme/shared/pull/14/files', 'url'),
			('HITEMS-1', 'https://github.com/acme/shared/pull/15/files', 'url'),
			('HITEMS-1', 'https://github.com/acme/shared/pull/21/files', 'url'),
			('PUBLIC-1', 'https://github.com/acme/shared/pull/23/files', 'url'),
			('HITEMS-1', 'https://GitHub.com/ACME/Shared/issues/23', 'url'),
			('PUBLIC-1', 'https://github.com/acme/shared/pull/24/files', 'url'),
			('PUBLIC-2', 'https://github.com/acme/shared/issues/24', 'url'),
			('PUBLIC-1', 'https://github.com/acme/shared/issues/25', 'github_issue'),
			('HITEMS-1', 'https://GitHub.com/acme/shared/pull/25', 'url'),
			('PUBLIC-1', 'https://github.com/acme/shared/pull/41', 'url'),
			('PUBLIC-1', 'https://github.com/acme/shared/pull/42', 'url'),
			('AWAY-1', 'https://github.com/acme/shared/pull/43', 'url'),
			('AWAY-1', 'https://github.com/acme/shared/pull/44', 'url'),
			('PUBLIC-1', 'https://github.com/acme/shared/pull/47', 'url'),
			('PUBLIC-1', 'https://github.com/acme/shared/pull/48', 'url'),
			('PUBLIC-1', 'https://github.com/acme/shared/pull/49', 'url'),
			('HITEMS-2', 'https://github.com/acme/shared/issues/60', 'github_issue'),
			('HITEMS-2', 'https://github.com/acme/shared/issues/61', 'github_issue'),
			('PUBLIC-1', 'https://github.com/acme/shared/issues/62', 'github_issue'),
			('HITEMS-2', 'https://github.com/acme/shared/issues/63', 'github_issue'),
			('PUBLIC-1', 'https://github.com/acme/shared/issues/64', 'github_issue')`)
	rig.refreshCommitOnly(t, 48, "HITEMS-2")
	// 49 is that link-decided row without the five columns that keep what the commits name, so it stays
	// unread even if the refresh comes to read them.
	rig.exec(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, title, url, state, event_at, checked_at,
			issue_key, attribution_source, attribution_rule, attribution_complete, read_inputs_digest)
		select repo, 49, '`+repositoryHeadSHA(49)+`', head_ref, base_ref, title, 'https://github.com/Acme/Shared/pull/49', state, event_at, checked_at,
			issue_key, attribution_source, attribution_rule, attribution_complete, read_inputs_digest
		from pull_request_heads where repo = 'Acme/Shared' and number = 48`)

	const shared = "repos/acme/shared/"
	numbered := func(number int) []string {
		return []string{fmt.Sprintf("%spulls/%d", shared, number), fmt.Sprintf("%sissues/%d", shared, number)}
	}
	checkRunsOf := func(sha string) []string {
		return []string{shared + "commits/" + sha + "/check-runs?per_page=100", shared + "commits/" + sha[:7] + "/check-runs"}
	}
	workflowRunsOf := func(sha string) []string { return []string{shared + "actions/runs?head_sha=" + sha} }
	ofCommit := func(sha string) []string { return append(checkRunsOf(sha), workflowRunsOf(sha)...) }
	everyPath := func(number int) []string { return append(numbered(number), ofCommit(repositoryHeadSHA(number))...) }
	read := func(handler http.Handler, person, target, source string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+githubapi.Prefix+target, nil)
		request.Header.Set("X-Dispatch-User", person)
		request.Header.Set(githubapi.SourceHeader, source)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	wantAbsent := func(t *testing.T, what string, got *httptest.ResponseRecorder, target string) {
		t.Helper()
		missing := readRepository(absent, http.MethodGet, repositoryOwner, target)
		if missing.Header().Get(githubapi.SourceHeader) != githubapi.SourceGitHub {
			t.Fatalf("the control's %s answered %d %v %s, want GitHub's own answer", target, missing.Code, missing.Header(), missing.Body.String())
		}
		rig.wantSame(t, what, got, missing, target)
	}
	for _, item := range []struct {
		name    string
		targets []string
	}{
		{"an attributed pull request", everyPath(10)},
		{"its head, spelled in upper case", []string{
			shared + "commits/" + strings.ToUpper(repositoryHeadSHA(10)) + "/check-runs",
			shared + "actions/runs?head_sha=" + strings.ToUpper(repositoryHeadSHA(10)) + "&per_page=100&page=1",
		}},
		{"a head a push replaced", ofCommit(former)},
		{"an attributed pull request an issue the reader sees links too", everyPath(14)},
		{"a pull request of an issue the reader sees that a hidden issue links", everyPath(15)},
		{"a commit that heads a hidden and a visible pull request", ofCommit(repositoryHeadSHA(17))},
		{"a delivery pull request with no stored head", numbered(11)},
		{"a linked pull request with no stored head", numbered(12)},
		{"a pull request attributed to nobody, linked by an issue of another repository", numbered(21)},
		{"the check runs at that pull request's current head", checkRunsOf(repositoryHeadSHA(21))},
		{"the workflow runs at that pull request's current head", workflowRunsOf(repositoryHeadSHA(21))},
		{"the check runs at that pull request's former head", checkRunsOf(linkedFormer)},
		{"the workflow runs at that pull request's former head", workflowRunsOf(linkedFormer)},
		{"a pull request attributed to nobody, linked by a hidden and a visible issue", everyPath(23)},
		{"the GitHub issue an issue was imported from", numbered(13)},
		{"a GitHub issue linked by a hidden and a visible issue", numbered(25)},
		{"named by its branch, its attribution taken by an outsider's link", everyPath(41)},
		{"held through a GitHub issue it cites, its attribution taken by an outsider's link", everyPath(42)},
		{"named by its branch, its attribution erased by a link from another repository's issue", everyPath(43)},
		{"held through a GitHub issue it cites, its attribution erased by a link from another repository's issue", everyPath(44)},
		{"named by its branch, its attribution taken by an outsider's link to a GitHub issue it cites", everyPath(45)},
		{"held through a GitHub issue it cites, its attribution taken by an outsider's link to another it cites", everyPath(46)},
		{"open and named by its branch, its attribution taken by an outsider's link", everyPath(47)},
		{"named only by a commit, its attribution taken by an outsider's link", everyPath(48)},
		{"the same, stored with its commits unread", everyPath(49)},
	} {
		t.Run(item.name, func(t *testing.T) {
			for _, server := range []struct {
				answers, source, from string
				handler               http.Handler
			}{
				{"GitHub's answers", "", githubapi.SourceGitHub, rig.handler},
				{"stored answers", "", githubapi.SourceStored, stored},
				{"stored answers passed over for GitHub's", githubapi.SourceGitHub, githubapi.SourceGitHub, stored},
			} {
				for _, target := range item.targets {
					hidden := func(when string) {
						t.Helper()
						content, reads := len(rig.github.content()), facts.reads()
						wantAbsent(t, when+", of "+server.answers, read(server.handler, repositoryOutsider, target, server.source), target)
						if asked := rig.github.content()[content:]; len(asked) != 0 || facts.reads() != reads {
							t.Errorf("%s, of %s: GET %s asked GitHub %q and the stored facts %d times, want neither", when, server.answers, target, asked, facts.reads()-reads)
						}
					}
					hidden("before any reader's read")
					from := server.from
					if strings.Contains(target, "/issues/") {
						from = githubapi.SourceGitHub
					}
					if got := read(server.handler, repositoryMember, target, server.source); got.Code != http.StatusOK || got.Header().Get(githubapi.SourceHeader) != from || strings.Contains(got.Body.String(), withheldRuns) {
						t.Errorf("the member's GET %s, of %s, answered %d %v %s, want the %s 200", target, server.answers, got.Code, got.Header(), got.Body.String(), from)
					}
					hidden("after a member's read")
				}
			}
		})
	}

	t.Run("every other item", func(t *testing.T) {
		for _, item := range []struct {
			what    string
			targets []string
		}{
			{"a pull request of an issue the reader sees", everyPath(7)},
			{"a pull request attributed to nobody and linked by nobody", everyPath(8)},
			{"a GitHub issue that Dispatch does not know", numbered(9)[1:]},
			{"a commit that heads no pull request Dispatch knows", ofCommit(repositoryHeadSHA(9))},
			{"a pull request of an issue the reader sees, whose commit also heads a hidden one", numbered(17)},
			{"a pull request attributed to nobody that two issues the reader sees link", everyPath(24)},
		} {
			for _, target := range item.targets {
				rig.wantRead(t, item.what, repositoryOutsider, target)
			}
		}
	})

	// A hidden item that answered before the repository's own failure would be the one item of the
	// repository that does not report it.
	for _, failing := range []struct {
		name   string
		github *repositoryGitHub
	}{
		{"is not installed on", &repositoryGitHub{uninstalled: true}},
		{"is suspended on", &repositoryGitHub{suspended: true, installations: map[string]int{}}},
		{"gets no token for", &repositoryGitHub{unminted: true, installations: map[string]int{}}},
	} {
		t.Run("in a repository the App "+failing.name, func(t *testing.T) {
			handler := rig.router(t, failing.github, nil)
			for _, when := range []string{"first read", "read once the failure is known"} {
				for _, pair := range [][2]string{{everyPath(10)[0], everyPath(9)[0]}, {everyPath(10)[2], everyPath(9)[2]}} {
					hidden := readRepository(handler, http.MethodGet, repositoryOutsider, pair[0])
					other := readRepository(handler, http.MethodGet, repositoryOutsider, pair[1])
					if other.Code == http.StatusOK {
						t.Fatalf("the control's %s answered 200, want the repository's failure", pair[1])
					}
					rig.wantSame(t, "a hidden item's "+when, hidden, other, pair[0])
				}
			}
			if asked := failing.github.content(); len(asked) != 0 {
				t.Errorf("GitHub was asked for %q, want no item", asked)
			}
		})
	}

	for index, wait := range []struct {
		on, suffix   string
		readsContent bool
	}{
		{"the installation token", "/access_tokens", false},
		{"the stored facts", "", false},
		{"GitHub's answer", "/pulls/33", true},
	} {
		t.Run("access that ends during the wait for "+wait.on, func(t *testing.T) {
			project, number := fmt.Sprintf("HWAIT%d", index), 31+index
			rig.project(t, project, "private", repositoryMember)
			rig.exec(t, repositoryIssue(project, 1, "")+repositoryMerged(number, project+"-1", "branch", project+"-1"))
			github := &repositoryGitHub{installations: map[string]int{}}
			var waited githubapi.Facts
			var hold *repositoryHold
			if wait.suffix == "" {
				held := &repositoryFacts{}
				waited, hold = held, held.holdNext()
			} else {
				hold = github.holdNext(wait.suffix)
			}
			handler := rig.router(t, github, waited)
			release := sync.OnceFunc(func() { close(hold.released) })
			defer release()
			target := numbered(number)[0]
			served := make(chan *httptest.ResponseRecorder, 1)
			go func() { served <- readRepository(handler, http.MethodGet, repositoryMember, target) }()
			hold.awaited(t, wait.on, served)
			rig.exec(t, `delete from project_access where project_key = $1 and principal = $2`, project, repositoryMember)
			release()
			wantAbsent(t, "the member removed during the wait", testwait.Receive(t, "the removed member's answer", served), target)
			if asked := github.content(); (len(asked) != 0) != wait.readsContent {
				t.Errorf("GitHub was asked for %q once the wait ended, want the item read: %t", asked, wait.readsContent)
			}
			if got := readRepository(handler, http.MethodGet, repositoryOwner, target); got.Code != http.StatusOK {
				t.Errorf("the owner's read after the removed member's refusal answered %d %s, want 200", got.Code, got.Body.String())
			}
		})
	}
}

// A pull request that Dispatch stores without its words, or does not store, may name a hidden issue, and nobody knows
// it yet. So it answers as missing where a project hidden from the reader names the repository, until Dispatch has read
// its words. While every project is public, no reader is refused for it.
func TestGitHubProxyWithholdsUnreadPullRequestsOnlyWhereAHiddenProjectNamesTheRepository(t *testing.T) {
	t.Parallel()
	const unread, unattributed, unstored = 7, 8, 26
	rig := newRepositoryRig(t)
	rig.github.pulls = []int{unread, unattributed, unstored}
	absent := rig.router(t, &repositoryGitHub{absent: true, installations: map[string]int{}}, nil)
	rig.project(t, "PUBLIC", "public")
	rig.project(t, "OTHER", "public", repositoryMember)
	rig.exec(t, `update projects set default_repo = 'acme/shared' where key in ('PUBLIC', 'OTHER');`+
		repositoryIssue("PUBLIC", 1, "")+
		repositoryAttributed(unread, "PUBLIC-1", "branch", "PUBLIC-1")+
		repositoryHead("Acme/Shared", unattributed, "open", "", ""))
	paths := func(number int) []string {
		return []string{fmt.Sprintf("repos/acme/shared/pulls/%d", number), fmt.Sprintf("repos/acme/shared/issues/%d", number)}
	}
	stored := func(number int) []string {
		sha := repositoryHeadSHA(number)
		return append(paths(number), "repos/acme/shared/commits/"+sha+"/check-runs", "repos/acme/shared/actions/runs?head_sha="+sha)
	}
	everyItem := slices.Concat(stored(unread), stored(unattributed), paths(unstored))
	wantAbsent := func(t *testing.T, what, target string, wantAsked int) {
		t.Helper()
		content := len(rig.github.content())
		rig.wantSame(t, what, rig.read(repositoryOutsider, target), readRepository(absent, http.MethodGet, repositoryOwner, target), target)
		if asked := rig.github.content()[content:]; len(asked) != wantAsked {
			t.Errorf("%s: GET %s asked GitHub %q, want %d reads", what, target, asked, wantAsked)
		}
	}

	for _, target := range everyItem {
		for _, person := range []string{repositoryOutsider, repositoryMember} {
			rig.wantRead(t, "while every project is public", person, target)
		}
	}
	rig.exec(t, `update projects set visibility = 'private' where key = 'OTHER'`)
	for _, target := range slices.Concat(stored(unread), stored(unattributed), paths(unstored)[:1]) {
		wantAbsent(t, "a pull request whose words are unread", target, 0)
	}
	// GitHub alone can tell whether a number that Dispatch does not know is a pull request, so one read asks it. From
	// then on Dispatch knows, and asks nothing for a reader whom it refuses.
	wantAbsent(t, "a pull request that Dispatch does not store", paths(unstored)[1], 1)
	wantAbsent(t, "a pull request that Dispatch has seen and not read", paths(unstored)[1], 0)
	for _, target := range everyItem {
		rig.wantRead(t, "with a private project that the reader sees", repositoryMember, target)
	}
	if !rig.refresh(t, unstored, "the work") {
		t.Fatal("the refresh read no commits, so the words are still unread")
	}
	for _, target := range stored(unstored) {
		rig.wantRead(t, "once Dispatch has read its words", repositoryOutsider, target)
	}
}

// The function that reads what claims a pull request raises here, so any read of an item becomes an error.
func TestGitHubProxyReadsNoItemForAReaderFromWhomNothingIsHidden(t *testing.T) {
	t.Parallel()
	const stored = 7
	rig := newRepositoryRig(t)
	rig.github.pulls = []int{stored}
	rig.project(t, "PUBLIC", "public")
	rig.exec(t, `update projects set default_repo = 'acme/shared' where key = 'PUBLIC';`+
		repositoryIssue("PUBLIC", 1, "")+
		repositoryAttributed(stored, "PUBLIC-1", "branch", "PUBLIC-1")+`
		create or replace function public.pull_request_item_current_claims(p_repo text, p_number integer)
		returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, observed boolean)
		language plpgsql as $$ begin raise exception 'an item was read'; end $$;`)
	sha := repositoryHeadSHA(stored)
	targets := []string{
		fmt.Sprintf("repos/acme/shared/pulls/%d", stored), fmt.Sprintf("repos/acme/shared/issues/%d", stored),
		"repos/acme/shared/commits/" + sha + "/check-runs", "repos/acme/shared/actions/runs?head_sha=" + sha,
	}
	for _, target := range targets {
		rig.wantRead(t, "while every project is public", repositoryOutsider, target)
	}
	rig.project(t, "PRIVATE", "private", repositoryMember)
	for _, target := range targets {
		rig.wantRead(t, "with a private project that the reader sees", repositoryMember, target)
		if got := rig.read(repositoryOutsider, target); got.Code != http.StatusInternalServerError {
			t.Errorf("GET %s with a private project that the reader does not see answered %d %s, want the error of the item's read", target, got.Code, got.Body.String())
		}
	}
}

// A read notes a pull request that Dispatch does not store, so that its words are read. While another transaction stores its
// head, the read answers without the note, and the next one takes it.
func TestGitHubProxyAnswersBesideAnOpenWriteOfThePullRequest(t *testing.T) {
	t.Parallel()
	const unstored, target = 26, "repos/acme/shared/issues/26"
	rig := newRepositoryRig(t)
	rig.github.pulls = []int{unstored}
	absent := rig.router(t, &repositoryGitHub{absent: true, installations: map[string]int{}}, nil)
	rig.project(t, "PUBLIC", "public")
	rig.project(t, "OTHER", "private", repositoryMember)
	rig.exec(t, `update projects set default_repo = 'acme/shared' where key in ('PUBLIC', 'OTHER')`)
	wantAsked := func(what string, want int) {
		t.Helper()
		content := len(rig.github.content())
		rig.wantSame(t, what, rig.read(repositoryOutsider, target), readRepository(absent, http.MethodGet, repositoryOwner, target), target)
		if asked := rig.github.content()[content:]; len(asked) != want {
			t.Errorf("%s: GET %s asked GitHub %q, want %d reads", what, target, asked, want)
		}
	}
	open, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer open.Rollback(t.Context())
	if err := delivery.LockPullRequestHead(t.Context(), open, "acme/shared", unstored); err != nil {
		t.Fatal(err)
	}
	if _, err := open.Exec(t.Context(), repositoryHead("acme/shared", unstored, "open", "", "")); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	wantAsked("beside the open write", 1)
	// The server would end the wait for the other transaction after 30 seconds.
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the read beside the open write took %s, so it waited for that write", took)
	}
	if err := open.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantAsked("once the write has ended, with no note of the read beside it", 1)
	wantAsked("once a read has noted it", 0)
}

// Access that ends while a read waits decides that read's answer: what the wait brings is not
// published to a reader who no longer sees a project naming the repository, and a reader who still
// does is answered.
func TestGitHubProxyRechecksViewerRepositoriesAfterItsWaits(t *testing.T) {
	t.Parallel()
	rig := newRepositoryRig(t)
	facts := &repositoryFacts{}
	stored := rig.router(t, rig.github, facts)
	for _, wait := range []struct {
		name, project, repository string
		handler                   http.Handler
		hold                      func() *repositoryHold
		readsContent              bool
	}{
		{"the installation token", "WTOKEN", "acme/wait-token", rig.handler, func() *repositoryHold { return rig.github.holdNext("/access_tokens") }, false},
		{"the stored facts", "WFACTS", "acme/wait-facts", stored, facts.holdNext, false},
		{"GitHub's answer", "WREAD", "acme/wait-read", rig.handler, func() *repositoryHold { return rig.github.holdNext("/acme/wait-read/pulls/7") }, true},
	} {
		t.Run(wait.name, func(t *testing.T) {
			rig.privateDefault(t, wait.project, wait.repository)
			target := repositoryPull(wait.repository)
			hold := wait.hold()
			release := sync.OnceFunc(func() { close(hold.released) })
			defer release()
			served := make(chan *httptest.ResponseRecorder, 1)
			go func() { served <- readRepository(wait.handler, http.MethodGet, repositoryMember, target) }()
			hold.awaited(t, wait.name, served)
			rig.exec(t, `delete from project_access where project_key = $1 and principal = $2`, wait.project, repositoryMember)
			release()
			rig.wantMissing(t, "the member removed during the wait", testwait.Receive(t, "the removed member's answer", served), target)
			content := 0
			for _, asked := range rig.github.requests() {
				if asked == "GET /"+target {
					content++
				}
			}
			if (content > 0) != wait.readsContent {
				t.Errorf("GitHub was asked for the pull request %d times once the wait ended, want it read: %t", content, wait.readsContent)
			}
			if got := readRepository(wait.handler, http.MethodGet, repositoryOwner, target); got.Code != http.StatusOK {
				t.Errorf("the owner's read after the removed member's refusal answered %d %s, want 200", got.Code, got.Body.String())
			}
		})
	}
}

// The proxy's own refusals, of the caller, the method, the path and an App with no key, answer as they
// do for any repository: which projects name one is asked after them.
func TestGitHubProxyRefusesBeforeItReadsWhoNamesARepository(t *testing.T) {
	t.Parallel()
	rig := newRepositoryRig(t)
	rig.privateDefault(t, "HIDDEN", "acme/hidden")
	rig.exec(t, `insert into people (email, member_kind) values ($1, 'restricted')`, repositoryRestricted)
	keyless := rig.router(t, nil, nil)
	pull := repositoryPull("acme/hidden")
	for _, refusal := range []struct {
		name, method, person, target string
		handler                      http.Handler
		status                       int
		code                         string
	}{
		{"no person", http.MethodGet, "", pull, rig.handler, http.StatusUnauthorized, "NO_IDENTITY"},
		{"a restricted member", http.MethodGet, repositoryRestricted, pull, rig.handler, http.StatusForbidden, "RESTRICTED_MEMBER"},
		{"a write", http.MethodPost, repositoryOutsider, pull, rig.handler, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED"},
		{"a path the proxy does not serve", http.MethodGet, repositoryOutsider, pull + "/files", rig.handler, http.StatusNotFound, "GITHUB_PATH_REFUSED"},
		{"a query the path does not take", http.MethodGet, repositoryOutsider, pull + "?per_page=100", rig.handler, http.StatusNotFound, "GITHUB_PATH_REFUSED"},
		{"a name GitHub gives no repository", http.MethodGet, repositoryOutsider, repositoryPull("acme/.git"), rig.handler, http.StatusNotFound, "GITHUB_PATH_REFUSED"},
		{"an App with no key, hidden from the reader", http.MethodGet, repositoryOutsider, pull, keyless, http.StatusServiceUnavailable, "GITHUB_TOKEN_UNAVAILABLE"},
		{"an App with no key, seen by the reader", http.MethodGet, repositoryOwner, pull, keyless, http.StatusServiceUnavailable, "GITHUB_TOKEN_UNAVAILABLE"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			got := readRepository(refusal.handler, refusal.method, refusal.person, refusal.target)
			if got.Code != refusal.status || !strings.Contains(got.Body.String(), `"code":"`+refusal.code+`"`) {
				t.Errorf("answered %d %s, want %d %s", got.Code, got.Body.String(), refusal.status, refusal.code)
			}
		})
	}
	if asked := rig.github.requests(); len(asked) != 0 {
		t.Errorf("the refusals asked GitHub %q, want nothing", asked)
	}
}
