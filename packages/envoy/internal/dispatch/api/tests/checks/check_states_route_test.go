//go:build testhooks

// Compare published check states with the results route at the same open heads.
package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func newRouteServer(t *testing.T, rig *testserver.CheckStatesRig) http.Handler {
	t.Helper()
	handler, _ := newRouteServerServed(t, rig)
	return handler
}

func newRouteServerServed(t *testing.T, rig *testserver.CheckStatesRig) (http.Handler, *api.ServerForTest) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"diverged"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		number, _ := strconv.Atoi(r.PathValue("number"))
		var state, head string
		err := rig.Database.Pool.QueryRow(r.Context(),
			`select state, head_sha from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`, repo, number).Scan(&state, &head)
		if errors.Is(err, pgx.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		payload := map[string]any{"number": number, "state": "open", "merged": state == "merged", "head": map[string]any{"sha": head, "ref": "legion/work"},
			"base": map[string]any{"ref": "main"}}
		if state != "open" {
			payload["state"] = "closed"
		}
		body, _ := json.Marshal(payload)
		_, _ = w.Write(body)
	})
	upstream := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: rig.Database,
		App:   &auth.AppConfig{ClientID: "Iv1.route", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: upstream.URL(),
	})
	testserver.ProbeGitHubOf(t, served, "acme/widgets")
	t.Cleanup(func() { apitest.RequireNoCIReadOfGitHub(t, upstream, "the results route's reads") })
	return handler, served
}

type routeGitHub struct {
	mu       sync.Mutex
	runs     map[string][]map[string]any
	database *store.Store
}

func (g *routeGitHub) Set(repo, sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[strings.ToLower(repo)+"@"+sha] = runs
}

func newLegacyRouteServer(t *testing.T, rig *testserver.CheckStatesRig) (http.Handler, *routeGitHub) {
	t.Helper()
	github := &routeGitHub{runs: map[string][]map[string]any{}, database: rig.Database}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"status":"diverged"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		number, _ := strconv.Atoi(r.PathValue("number"))
		var state, head string
		err := github.database.Pool.QueryRow(r.Context(),
			`select state, head_sha from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`, repo, number).Scan(&state, &head)
		if errors.Is(err, pgx.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		payload := map[string]any{"number": number, "state": "open", "merged": state == "merged", "head": map[string]any{"sha": head, "ref": "legion/work"},
			"base": map[string]any{"ref": "main"}}
		if state != "open" {
			payload["state"] = "closed"
		}
		body, _ := json.Marshal(payload)
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		key := strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo")) + "@" + r.PathValue("sha")
		github.mu.Lock()
		runs := github.runs[key]
		github.mu.Unlock()
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			runs = nil
		}
		body, _ := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
		_, _ = w.Write(body)
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: rig.Database,
		App:   &auth.AppConfig{ClientID: "Iv1.route", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: upstream,
		StagedCI: true, CiRecords: rig.Listener.Reader,
	})
	return handler, github
}

func routeSubjects(t *testing.T, handler http.Handler, issue, check, ownRepo string) map[string]stateAt {
	t.Helper()
	read := apitest.EachHeadRead(t, handler, issue, check, "")
	subjects := map[string]stateAt{}
	for _, subject := range read.PassStands.Subjects {
		repo := strings.ToLower(subject.Basis.Repo)
		if repo == "" {
			repo = ownRepo
		}
		got := stateAt{state: subject.Answer, reason: subject.Reason, roles: subject.Roles}
		if len(subject.CI) > 0 && string(subject.CI) != "null" {
			var ci struct {
				Case string `json:"case"`
			}
			if err := json.Unmarshal(subject.CI, &ci); err != nil {
				t.Fatalf("decode the ci of %s at %s: %v", check, subject.Basis.Commit, err)
			}
			got.ciCase = ci.Case
		}
		subjects[repo+"@"+subject.Basis.Commit] = got
	}
	return subjects
}

type stateAt struct {
	state, reason, ciCase string
	roles                 []string
}

func (s stateAt) String() string {
	return fmt.Sprintf("%s/%s ci_case %q roles %v", s.state, s.reason, s.ciCase, s.roles)
}

func (s stateAt) same(other stateAt) bool {
	return s.state == other.state && s.reason == other.reason && s.ciCase == other.ciCase && delivery.SameStringSetForTest(s.roles, other.roles)
}

func wantBoth(t *testing.T, what string, rig *testserver.CheckStatesRig, route http.Handler, check, repo, head, ownRepo string, want stateAt) {
	t.Helper()
	wantBothSubjects(t, what, rig, routeSubjects(t, route, rig.Issue, check, ownRepo), check, repo, head, want)
}

func wantBothSubjects(t *testing.T, what string, rig *testserver.CheckStatesRig, subjects map[string]stateAt, check, repo, head string, want stateAt) {
	t.Helper()
	subject, held := subjects[repo+"@"+head]
	if !held {
		t.Fatalf("%s: the results route names no subject of %s at %s@%.7s", what, check, repo, head)
	}
	if !subject.same(want) {
		t.Fatalf("%s: the results route answers %s at %s@%.7s %s, want %s", what, check, repo, head, subject, want)
	}
	wantPublished(t, what, rig, check, repo, head, want)
}

func wantPublished(t *testing.T, what string, rig *testserver.CheckStatesRig, check, repo, head string, want stateAt) {
	t.Helper()
	row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, repo, head, check)
	if !held {
		t.Fatalf("%s: the settler publishes no state of %s at %s@%.7s", what, check, repo, head)
	}
	if got := (stateAt{row.State, row.Reason, row.CiCase, row.Roles}); !got.same(want) {
		t.Fatalf("%s: the settler published %s at %s@%.7s %s, want %s", what, check, repo, head, got, want)
	}
}

var (
	routeYes      = stateAt{state: "yes", roles: []string{"tester"}}
	routeNoResult = stateAt{state: "no", reason: "no_result"}
)

// TestTheSettlersStateAtEachOpenHeadIsTheResultsRoutesSubjectState: at each open head the state
// the settler publishes is the results route's subject there, wherever the two rules agree, both
// reading CI from Dispatch's CI record, with the settler's stand-in for GitHub asked nothing and
// the route's asked no CI read:
//
//   - checks no CI job runs, with a pass, a fail and a pass beside a fail;
//   - a pass in the issue's own repository at a commit a linked pull request of another repository
//     shares counts at both while the own pull request is open there; once it closes unmerged,
//     or pushes away from the commit, the linked head reads no for no_result (a former head is no
//     basis of an open one's result), and a fail left at the commit beside the linked repository's
//     pass is unknown for pass_and_fail there; once it merges there, its merged head stays a basis
//     and the linked head keeps yes, with nothing published at the merged head;
//   - an issue whose parent chain loops resolves to no repository, and a pass at a head of another
//     repository counts there by its commit alone;
//   - of two blocks naming one job, the one holding a recorded fail is decided by it and the other
//     by CI;
//   - every conclusion the event's cases list, at one repository's head;
//   - two repositories at one commit, a success in one beside a failure in the other: unknown for
//     pass_and_fail at both.
//
// Where the two differ, each answers its own: a conclusion the event's cases do not list fails at
// both, the route keeping GitHub's word as its case and the settler naming it failure; and a head
// whose own run has not concluded beside another repository's result at the commit is
// TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHead's. It fails where no settler stores
// a state: it compares the states stored, not their events, so a settler that appends no
// check.state_changed passes it.
func TestTheSettlersStateAtEachOpenHeadIsTheResultsRoutesSubjectState(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/gadgets"
	link := func(t *testing.T, rig *testserver.CheckStatesRig, repo string, number int) {
		t.Helper()
		rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			rig.Issue, "https://github.com/"+repo+"/pull/"+strconv.Itoa(number))
	}
	ownRig := func(t *testing.T, verification string) *testserver.CheckStatesRig {
		t.Helper()
		rig := testserver.NewCheckStatesRig(t, verification)
		rig.Exec(t, `update projects set default_repo = $1 where key = $2`, own, apitest.CiJobProject)
		return rig
	}

	t.Run("checks no CI job runs", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesTwoChecks)
		route := newRouteServer(t, rig)
		apitest.WriteHead(t, rig.Database, own, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, own, 71, eachHeadH3, "open", rig.Issue)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "tester", "fail", apitest.EachHeadH1)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH3)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "fail", eachHeadH3)
		testserver.SettleOwed(t, rig)
		wantBoth(t, "a pass", rig, route, "k1", own, apitest.EachHeadH1, own, routeYes)
		wantBoth(t, "a fail", rig, route, "k2", own, apitest.EachHeadH1, own, stateAt{state: "no", reason: "fail"})
		wantBoth(t, "a pass beside a fail", rig, route, "k1", own, eachHeadH3, own, stateAt{state: "unknown", reason: "pass_and_fail"})
		wantBoth(t, "nothing", rig, route, "k2", own, eachHeadH3, own, routeNoResult)
	})

	twoRepositories := func(t *testing.T) (*testserver.CheckStatesRig, http.Handler) {
		t.Helper()
		rig := ownRig(t, apitest.CheckStatesTwoChecks)
		route := newRouteServer(t, rig)
		pushHead(t, rig.Database, own, 70, "", apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(0))
		link(t, rig, linked, 71)
		pushHead(t, rig.Database, linked, 71, "", apitest.EachHeadH1, "", apitest.FormerSecond(0))
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
		testserver.SettleOwed(t, rig)
		wantBoth(t, "a pass in the own repository while both are open", rig, route, "k1", own, apitest.EachHeadH1, own, routeYes)
		wantBoth(t, "a pass in the own repository while both are open", rig, route, "k1", linked, apitest.EachHeadH1, own, routeYes)
		return rig, route
	}
	t.Run("a pass at a commit two repositories share, once the own pull request closes unmerged", func(t *testing.T) {
		t.Parallel()
		rig, route := twoRepositories(t)
		apitest.WriteHeadOf(t, rig.Database, own, 70, rig.Issue, apitest.PrEventOf("closed", apitest.EachHeadH1, 10))
		testserver.SettleOwed(t, rig)
		wantBoth(t, "#70 closed unmerged", rig, route, "k1", linked, apitest.EachHeadH1, own, routeNoResult)
	})
	t.Run("a pass at a commit two repositories share, once the own pull request pushes away", func(t *testing.T) {
		t.Parallel()
		rig, route := twoRepositories(t)
		pushHead(t, rig.Database, own, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, apitest.FormerSecond(10))
		testserver.SettleOwed(t, rig)
		wantBoth(t, "#70 pushed to H2", rig, route, "k1", linked, apitest.EachHeadH1, own, routeNoResult)
		wantPublished(t, "#70 pushed to H2", rig, "k1", own, apitest.EachHeadH1, routeYes)
		storedResult(t, rig, "k1", "tester", "fail", apitest.EachHeadH1, "")
		storedResult(t, rig, "k2", "tester", "pass", apitest.EachHeadH1, linked)
		storedResult(t, rig, "k2", "tester", "fail", apitest.EachHeadH1, "")
		testserver.SettleOwed(t, rig)
		wantBoth(t, "a fail left in the own repository beside the linked repository's pass", rig, route, "k2", linked, apitest.EachHeadH1, own,
			stateAt{state: "unknown", reason: "pass_and_fail"})
	})
	t.Run("a pass at a commit two repositories share, once the own pull request merges there", func(t *testing.T) {
		t.Parallel()
		rig, route := twoRepositories(t)
		apitest.WriteHeadOf(t, rig.Database, own, 70, rig.Issue, apitest.PrEventOf("merged", apitest.EachHeadH1, 10))
		events := testserver.SettleOwed(t, rig)
		wantBoth(t, "#70 merged at H1", rig, route, "k1", linked, apitest.EachHeadH1, own, routeYes)
		if at := eventsAt(events, own, apitest.EachHeadH1); len(at) != 0 {
			t.Fatalf("the merge published %v at the merged head, want nothing", apitest.EventLines(at))
		}
	})

	t.Run("an issue whose parent chain loops", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesTwoChecks)
		route := newRouteServer(t, rig)
		other := rig.FileIssue(t, "Its parent")
		apitest.WriteHead(t, rig.Database, linked, 70, apitest.EachHeadH1, "open", rig.Issue)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
		rig.Exec(t, `update issues set parent_key = $2 where key = $1`, rig.Issue, other)
		rig.Exec(t, `update issues set parent_key = $2 where key = $1`, other, rig.Issue)
		if _, err := refs.IssueRepository(context.Background(), rig.Database.Pool, rig.Issue); err == nil {
			t.Fatalf("the repository of %s resolved through a loop, want the lookup refused", rig.Issue)
		}
		testserver.SettleOwed(t, rig)
		wantBoth(t, "a pass at a head of another repository", rig, route, "k1", linked, apitest.EachHeadH1, linked, routeYes)
	})

	t.Run("two blocks that name one job", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesBlock("k-recorded", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit tests pass.")+"\n"+
			apitest.CheckStatesBlock("k-sibling", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit tests pass, again."))
		route := newRouteServer(t, rig)
		apitest.WriteHead(t, rig.Database, own, 70, apitest.EachHeadH1, "open", rig.Issue)
		storedResult(t, rig, "k-recorded", "tester", "fail", apitest.EachHeadH1, "")
		rig.Ci.Webhook(own, apitest.EachHeadH1, apitest.CheckStatesJob, 900, "completed", "success", apitest.CiRunCompletedAt)
		testserver.SettleOwed(t, rig)
		wantBoth(t, "the block holding a recorded fail", rig, route, "k-recorded", own, apitest.EachHeadH1, own, stateAt{state: "no", reason: "fail"})
		wantBoth(t, "its sibling", rig, route, "k-sibling", own, apitest.EachHeadH1, own, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
	})

	conclusions := []struct {
		status, conclusion string
		want               stateAt
	}{
		{"queued", "", stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseNotCompletedForTest}},
		{"in_progress", "", stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseNotCompletedForTest}},
		{"completed", "success", stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}}},
		{"completed", "neutral", stateAt{state: "no", reason: "no_result", ciCase: "neutral"}},
		{"completed", "skipped", stateAt{state: "no", reason: "no_result", ciCase: "skipped"}},
		{"completed", "cancelled", stateAt{state: "no", reason: "no_result", ciCase: "cancelled"}},
		{"completed", "failure", stateAt{state: "no", reason: "fail", ciCase: "failure"}},
		{"completed", "timed_out", stateAt{state: "no", reason: "fail", ciCase: "timed_out"}},
		{"completed", "action_required", stateAt{state: "no", reason: "fail", ciCase: "action_required"}},
		{"completed", "startup_failure", stateAt{state: "no", reason: "fail", ciCase: "startup_failure"}},
		{"completed", "stale", stateAt{state: "no", reason: "fail", ciCase: "stale"}},
	}
	t.Run("every conclusion the event's cases list, at one repository's head", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesWithCI)
		route := newRouteServer(t, rig)
		for index, run := range conclusions {
			sha := fmt.Sprintf("%040d", 800+index)
			number := 80 + index
			apitest.WriteHead(t, rig.Database, own, number, sha, "open", rig.Issue)
			observed := ""
			if run.status == "completed" {
				observed = apitest.CiRunCompletedAt
			}
			rig.Ci.Webhook(own, sha, apitest.CheckStatesJob, int64(8000+index), run.status, run.conclusion, observed)
		}
		testserver.SettleOwed(t, rig)
		subjects := routeSubjects(t, route, rig.Issue, "k3", own)
		for index, run := range conclusions {
			wantBothSubjects(t, "a run "+run.status+" "+run.conclusion, rig, subjects, "k3", own, fmt.Sprintf("%040d", 800+index), run.want)
		}
	})

	t.Run("two repositories at one commit, a success beside a failure", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesWithCI)
		route := newRouteServer(t, rig)
		apitest.WriteHead(t, rig.Database, own, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, linked, 70, apitest.EachHeadH1, "open", rig.Issue)
		rig.Ci.Webhook(own, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		rig.Ci.Webhook(linked, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)
		testserver.SettleOwed(t, rig)
		subjects := routeSubjects(t, route, rig.Issue, "k3", own)
		for _, repo := range []string{own, linked} {
			subject := subjects[repo+"@"+apitest.EachHeadH1]
			if subject.state != "unknown" || subject.reason != "pass_and_fail" {
				t.Fatalf("the results route answers k3 at %s %s/%s, want unknown/pass_and_fail", repo, subject.state, subject.reason)
			}
			row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, repo, apitest.EachHeadH1, "k3")
			if !held || row.State != "unknown" || row.Reason != "pass_and_fail" {
				t.Fatalf("the settler published k3 at %s %s/%s (held %v), want unknown/pass_and_fail", repo, row.State, row.Reason, held)
			}
		}
	})

	t.Run("a conclusion the event's cases do not list", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesWithCI)
		route := newRouteServer(t, rig)
		apitest.WriteHead(t, rig.Database, own, 70, apitest.EachHeadH1, "open", rig.Issue)
		rig.Ci.Webhook(own, apitest.EachHeadH1, apitest.CheckStatesJob, 903, "completed", "a_conclusion_github_adds_later", apitest.CiRunCompletedAt)
		testserver.SettleOwed(t, rig)
		subject := routeSubjects(t, route, rig.Issue, "k3", own)[own+"@"+apitest.EachHeadH1]
		if subject.state != "no" || subject.reason != "fail" || subject.ciCase != "a_conclusion_github_adds_later" {
			t.Fatalf("the results route answers k3 %s/%s ci_case %q, want no/fail with GitHub's own word", subject.state, subject.reason, subject.ciCase)
		}
		wantPublished(t, "a conclusion the event's cases do not list", rig, "k3", own, apitest.EachHeadH1, stateAt{state: "no", reason: "fail", ciCase: "failure"})
	})
}

func TestTheSettlersCIStateAtEachOpenHeadIsTheResultsRoutesSubjectStateInLegacyMode(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/gadgets"
	ownRig := func(t *testing.T, verification string) *testserver.CheckStatesRig {
		t.Helper()
		rig := newCheckStatesRigWith(t, verification, apitest.CheckStatesRigOptions{})
		rig.Exec(t, `update projects set default_repo = $1 where key = $2`, own, apitest.CiJobProject)
		return rig
	}
	t.Run("two blocks that name one job", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesBlock("k-recorded", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit tests pass.")+"\n"+
			apitest.CheckStatesBlock("k-sibling", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit tests pass, again."))
		route, github := newLegacyRouteServer(t, rig)
		apitest.WriteHead(t, rig.Database, own, 70, apitest.EachHeadH1, "open", rig.Issue)
		storedResult(t, rig, "k-recorded", "tester", "fail", apitest.EachHeadH1, "")
		rig.Listener.Webhook("acme", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 900, "completed", "success", apitest.CiRunCompletedAt)
		github.Set(own, apitest.EachHeadH1, apitest.CompletedRun(900, apitest.CheckStatesJob, "success"))
		testserver.SettleOwed(t, rig)
		wantBoth(t, "the block holding a recorded fail", rig, route, "k-recorded", own, apitest.EachHeadH1, own, stateAt{state: "no", reason: "fail"})
		wantBoth(t, "its sibling", rig, route, "k-sibling", own, apitest.EachHeadH1, own, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
	})
	conclusions := []struct {
		status, conclusion string
		want               stateAt
	}{
		{"queued", "", stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseNotCompletedForTest}},
		{"in_progress", "", stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseNotCompletedForTest}},
		{"completed", "success", stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}}},
		{"completed", "neutral", stateAt{state: "no", reason: "no_result", ciCase: "neutral"}},
		{"completed", "skipped", stateAt{state: "no", reason: "no_result", ciCase: "skipped"}},
		{"completed", "cancelled", stateAt{state: "no", reason: "no_result", ciCase: "cancelled"}},
		{"completed", "failure", stateAt{state: "no", reason: "fail", ciCase: "failure"}},
		{"completed", "timed_out", stateAt{state: "no", reason: "fail", ciCase: "timed_out"}},
		{"completed", "action_required", stateAt{state: "no", reason: "fail", ciCase: "action_required"}},
		{"completed", "startup_failure", stateAt{state: "no", reason: "fail", ciCase: "startup_failure"}},
		{"completed", "stale", stateAt{state: "no", reason: "fail", ciCase: "stale"}},
	}
	t.Run("every conclusion the event's cases list, at one repository's head", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesWithCI)
		route, github := newLegacyRouteServer(t, rig)
		for index, run := range conclusions {
			sha := fmt.Sprintf("%040d", 800+index)
			number := 80 + index
			apitest.WriteHead(t, rig.Database, own, number, sha, "open", rig.Issue)
			observed := ""
			object := apitest.PendingRun(int64(8000+index), apitest.CheckStatesJob, run.status)
			if run.status == "completed" {
				observed = apitest.CiRunCompletedAt
				object = apitest.CompletedRun(int64(8000+index), apitest.CheckStatesJob, run.conclusion)
			}
			rig.Listener.Webhook("acme", "widgets", number, sha, apitest.CheckStatesJob, uint64(8000+index), run.status, run.conclusion, observed)
			github.Set(own, sha, object)
		}
		testserver.SettleOwed(t, rig)
		subjects := routeSubjects(t, route, rig.Issue, "k3", own)
		for index, run := range conclusions {
			wantBothSubjects(t, "a run "+run.status+" "+run.conclusion, rig, subjects, "k3", own, fmt.Sprintf("%040d", 800+index), run.want)
		}
	})
	t.Run("two repositories at one commit, a success beside a failure", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesWithCI)
		route, github := newLegacyRouteServer(t, rig)
		apitest.WriteHead(t, rig.Database, own, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, linked, 70, apitest.EachHeadH1, "open", rig.Issue)
		rig.Listener.Webhook("acme", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		rig.Listener.Webhook("acme", "gadgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)
		github.Set(own, apitest.EachHeadH1, apitest.CompletedRun(901, apitest.CheckStatesJob, "success"))
		github.Set(linked, apitest.EachHeadH1, apitest.CompletedRun(902, apitest.CheckStatesJob, "failure"))
		testserver.SettleOwed(t, rig)
		subjects := routeSubjects(t, route, rig.Issue, "k3", own)
		for _, repo := range []string{own, linked} {
			subject := subjects[repo+"@"+apitest.EachHeadH1]
			if subject.state != "unknown" || subject.reason != "pass_and_fail" {
				t.Fatalf("the results route answers k3 at %s %s/%s, want unknown/pass_and_fail", repo, subject.state, subject.reason)
			}
			row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, repo, apitest.EachHeadH1, "k3")
			if !held || row.State != "unknown" || row.Reason != "pass_and_fail" {
				t.Fatalf("the settler published k3 at %s %s/%s (held %v), want unknown/pass_and_fail", repo, row.State, row.Reason, held)
			}
		}
	})
	t.Run("a conclusion the event's cases do not list", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, apitest.CheckStatesWithCI)
		route, github := newLegacyRouteServer(t, rig)
		apitest.WriteHead(t, rig.Database, own, 70, apitest.EachHeadH1, "open", rig.Issue)
		rig.Listener.Webhook("acme", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 903, "completed", "a_conclusion_github_adds_later", apitest.CiRunCompletedAt)
		github.Set(own, apitest.EachHeadH1, apitest.CompletedRun(903, apitest.CheckStatesJob, "a_conclusion_github_adds_later"))
		testserver.SettleOwed(t, rig)
		subject := routeSubjects(t, route, rig.Issue, "k3", own)[own+"@"+apitest.EachHeadH1]
		if subject.state != "no" || subject.reason != "fail" || subject.ciCase != "a_conclusion_github_adds_later" {
			t.Fatalf("the results route answers k3 %s/%s ci_case %q, want no/fail with GitHub's own word", subject.state, subject.reason, subject.ciCase)
		}
		wantPublished(t, "a conclusion the event's cases do not list", rig, "k3", own, apitest.EachHeadH1, stateAt{state: "no", reason: "fail", ciCase: "failure"})
	})
}

// TestASettleMakesNoGitHubRequestWhereTheResultsReadReadsThrough: each path where the results
// read asks GitHub, settled with the settler's stand-in answering 500 and logging every request
// (the rig's cleanup fails on any): a result at a commit no stored head names, which the read
// reads through for its pull requests; a merged pull request, whose merge order the read reads; a
// linked pull request, whose state the read reads; an issue whose repository's default branch no
// read stored, with an after_merge check beside; and checks of both kinds, a check CI proves among
// them, whose runs both read from Dispatch's CI record. Each publishes from stored data alone. It
// fails at a settler that appends no check.state_changed.
func TestASettleMakesNoGitHubRequestWhereTheResultsReadReadsThrough(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI+"\n"+
		":::check{#k8 when=\"after_merge\" "+apitest.CiCheckOrdinary+"}\nProduction answers at the merged commit.\n:::\n")
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 60, eachHeadMerged, "merged", rig.Issue)
	rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/acme/gadgets/pull/71', 'url')`, rig.Issue)
	apitest.WriteHead(t, rig.Database, "acme/gadgets", 71, eachHeadH3, "open", "")
	storedResult(t, rig, "k1", "tester", "pass", eachHeadH4, "")
	storedResult(t, rig, "k2", "tester", "pass", eachHeadMerged, "")
	events := testserver.SettleOwed(t, rig)
	if len(eventsAt(events, apitest.CiJobRepository, apitest.EachHeadH1)) != 3 || len(eventsAt(events, "acme/gadgets", eachHeadH3)) != 3 {
		t.Fatalf("the settle published %v, want the three checks at each open head", apitest.EventLines(events))
	}
	if logged := rig.Github.Logged(); len(logged) != 0 {
		t.Fatalf("the settle asked GitHub %v, want nothing", logged)
	}
}
