//go:build testhooks

package checks_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const failedReadRepo = "acme/widgets"

var (
	resultsCanary         = apitest.PlantedCanary()
	resultsUpstreamCanary = "upstream-only diagnostic: " + resultsCanary
)

const (
	failedReadBeforeMerge = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
		"The server records a result against a check.\n" +
		":::\n"
	failedReadDefaultBranch = ":::check{#k1 when=\"default_branch\"}\n" +
		"The trunk answers at the merged commit.\n" +
		":::\n"
)

const (
	commitPullsRoute = "GET /repos/{owner}/{repo}/commits/{sha}/pulls"
	pullCommitsRoute = "GET /repos/{owner}/{repo}/pulls/{number}/commits"
	repositoryRoute  = "GET /repos/" + failedReadRepo
	compareRoute     = "GET /repos/" + failedReadRepo + "/compare/{basehead}"
	pullRequestRoute = "GET /repos/" + failedReadRepo + "/pulls/{number}"
)

type failedReadRig struct {
	handler  http.Handler
	database *store.Store
	issue    string
	gitHub   *failingGitHub
}

type failingGitHub struct {
	fails  atomic.Pointer[gitHubFailure]
	failed atomic.Bool
	pullOf atomic.Pointer[string]
}

type gitHubFailure struct {
	pattern string
	status  int
}

type failedReadPlant func(t *testing.T, rig failedReadRig) planted

type planted struct {
	what  string
	fired func(*testing.T) bool
}

//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAFailedReadOfAResultsReadLogsItsFieldsAndNotItsText(t *testing.T) {
	for _, row := range []struct {
		name, verification, logs string
		plant                    failedReadPlant
	}{
		{"the pull request heads of the check's issue", failedReadBeforeMerge,
			"dispatch: read the pull request heads of a check's issue", plantFailedHeadsOfIssue},
		{"the commits another process read through", failedReadBeforeMerge,
			"dispatch: read which result commits' pull requests a read of any process stored",
			plantFailedRead("commit_pull_reads", "answered and not_before > $1 and sha = any($2)")},
		{"whether pull request deliveries arrive", failedReadBeforeMerge,
			"dispatch: read whether GitHub's pull request deliveries arrive",
			plantFailedRead("applied_deliveries", "applied_at > now() - $3::interval")},
		{"the record that a commit's pull requests are stored", failedReadBeforeMerge,
			"dispatch: record for every process that a result commit's pull requests are stored",
			plantFailedInsert("commit_pull_reads")},
		{"GitHub's pull requests of the result's commit", failedReadBeforeMerge,
			"dispatch: GitHub did not answer the pull requests of a result's commit",
			failGitHub(commitPullsRoute, http.StatusInternalServerError)},
		{"the stored pull request heads of the result's commit", failedReadBeforeMerge,
			"dispatch: read the stored pull request heads of a commit",
			withUnattributedHead(plantFailedRead("pull_request_heads", "bool_or(not h.attribution_complete and h.issue_key is distinct from asked.issue_key)"))},
		{"the store of the pull requests GitHub named", failedReadBeforeMerge,
			"dispatch: store the pull requests GitHub named for a result's commit", plantFailedHeadStore},
		{"the merges of the check's issue", failedReadDefaultBranch,
			"dispatch: read the merges of a result's issue",
			plantFailedRead("pull_request_heads", "where h.issue_key = $1 and h.state = 'merged' and h.read_via is null")},
		{"the pull requests the issue links", failedReadDefaultBranch,
			"dispatch: read linked repositories for merged work",
			plantFailedRead("issue_external_links", "select repo, number from linked_pulls order by url")},
		{"the landing of the branch the issue merged into", failedReadDefaultBranch,
			"dispatch: read the landing of a branch",
			withMergedHead("integration/x", apitest.IntegrationCommit,
				plantFailedRead("pull_request_heads", "and h.head_ref = $2 and h.state = 'merged'"))},
		{"the stored answer whether the landing's head holds the merge", failedReadDefaultBranch,
			"dispatch: read whether a commit holds a merge",
			withLanding(plantFailedRead("commit_holds", "select holds from commit_holds where repo = lower($1)"))},
		{"GitHub's comparison of the landing's head with the merge", failedReadDefaultBranch,
			"dispatch: ask whether a commit holds a merge",
			withLanding(failGitHub(compareRoute, http.StatusBadGateway))},
		{"the record of the answer whether the landing's head holds the merge", failedReadDefaultBranch,
			"dispatch: record whether a commit holds a merge", withLanding(plantFailedInsert("commit_holds"))},
		{"the refresh of a merge with no merge commit", failedReadDefaultBranch,
			"dispatch: refresh a merged pull request a results read orders",
			withMergedHead("main", "", failGitHub(pullRequestRoute, http.StatusInternalServerError))},
		{"the read of a refreshed merge", failedReadDefaultBranch,
			"dispatch: read a refreshed merged pull request",
			withMergedHead("main", "", plantFailedRead("pull_request_heads", "and h.number = $2 and h.state = 'merged'"))},
		{"the stored answer whether the commit is on the branch", failedReadDefaultBranch,
			"dispatch: read a commit's branch answer",
			plantFailedRead("branch_commits", "select on_branch, checked_at from branch_commits")},
		{"GitHub's comparison of the commit with the branch", failedReadDefaultBranch,
			"dispatch: ask whether a commit is on a branch", failGitHub(compareRoute, http.StatusInternalServerError)},
		{"the record of the branch answer", failedReadDefaultBranch,
			"dispatch: record a commit's branch answer", plantFailedInsert("branch_commits")},
		{"GitHub's default branch of the repository", failedReadDefaultBranch,
			"dispatch: read the default branch of a repository", failGitHub(repositoryRoute, http.StatusInternalServerError)},
	} {
		t.Run(row.name, func(t *testing.T) {
			gitHub := new(failingGitHub)
			logged := apitest.CaptureDebugLog(t)
			options := testserver.ResultsGitHubOptions(t, map[string]bool{failedReadRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" }, gitHub.routes()...)
			options.Logger = slog.Default()
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "LOGF", failedReadRepo, "Read the results while one read fails")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", row.verification)
			if recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body)
			}
			testserver.ForgetCommitPullReads(t, served)
			(*api.ServerBranchesForTest(served)) = delivery.Branches{}
			apitest.SeedExec(t, database, "forget the branch answers", `delete from branch_commits`)
			plant := row.plant(t, failedReadRig{handler: handler, database: database, issue: issue.Key, gitHub: gitHub})

			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
			requireFieldsLoggedAndNotText(t, plant, logged.String(), row.logs, response.Body.String())
		})
	}
}

func requireFieldsLoggedAndNotText(t *testing.T, plant planted, logged, message, answer string) {
	t.Helper()
	if !plant.fired(t) {
		t.Fatalf("the plant %s did not fire: no statement or request of the read met it", plant.what)
	}
	fields := false
	for line := range strings.Lines(logged) {
		if strings.Contains(line, resultsCanary) || strings.Contains(line, "upstream-only diagnostic") {
			t.Errorf("a log line holds the failed read's text: %s", line)
		}
		fields = fields || strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, "error_types=") && strings.Contains(line, "site=")
	}
	if strings.Contains(answer, resultsCanary) || strings.Contains(answer, "upstream-only diagnostic") {
		t.Errorf("the request answered the failed read's text: %s", answer)
	}
	if !fields {
		t.Errorf("no line %q holds the fields of the failed read's error:\n%s", message, logged)
	}
}

func (g *failingGitHub) routes() []apitest.GitHubRoute {
	return []apitest.GitHubRoute{
		g.Route(commitPullsRoute, func(w http.ResponseWriter, r *http.Request) {
			if issue := g.pullOf.Load(); issue != nil {
				fmt.Fprint(w, apitest.OpenPullAt(91, *issue)(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")))
				return
			}
			fmt.Fprint(w, `[]`)
		}),
		g.Route(pullCommitsRoute, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[]`) }),
		g.Route(repositoryRoute, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, failedReadRepo)
		}),
		g.Route(compareRoute, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"status":"diverged"}`) }),
		g.Route(pullRequestRoute, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}),
	}
}

func (g *failingGitHub) Route(pattern string, answer http.HandlerFunc) apitest.GitHubRoute {
	return apitest.GitHubRoute{Pattern: pattern, Handler: func(w http.ResponseWriter, r *http.Request) {
		if fails := g.fails.Load(); fails != nil && fails.pattern == pattern {
			g.failed.Store(true)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(fails.status)
			fmt.Fprintf(w, `{"error":%q,"message":%q}`, resultsCanary, resultsUpstreamCanary)
			return
		}
		answer(w, r)
	}}
}

func failGitHub(pattern string, status int) failedReadPlant {
	return func(_ *testing.T, rig failedReadRig) planted {
		rig.gitHub.fails.Store(&gitHubFailure{pattern: pattern, status: status})
		return planted{
			what:  fmt.Sprintf("GitHub's %d to %s", status, pattern),
			fired: func(*testing.T) bool { return rig.gitHub.failed.Load() },
		}
	}
}

func withMergedHead(base, merge string, plant failedReadPlant) failedReadPlant {
	return func(t *testing.T, rig failedReadRig) planted {
		if merge == "" {
			apitest.WriteHeadOnBase(t, rig.database, failedReadRepo, 43, apitest.NewHeadCommit, "merged", rig.issue, base)
		} else {
			apitest.WriteKnownMergeOnBase(t, rig.database, failedReadRepo, 43, apitest.NewHeadCommit, rig.issue, base, merge)
		}
		return plant(t, rig)
	}
}

// withUnattributedHead stores a head at the result's commit, because the planted function of a joined table runs for a matching
// row alone.
func withUnattributedHead(plant failedReadPlant) failedReadPlant {
	return func(t *testing.T, rig failedReadRig) planted {
		storeUnattributedHead(t, rig.database, 44, apitest.HeadCommit)
		return plant(t, rig)
	}
}

func withLanding(plant failedReadPlant) failedReadPlant {
	return withMergedHead("integration/x", apitest.IntegrationCommit, func(t *testing.T, rig failedReadRig) planted {
		writeKnownBranchLanding(t, rig.database, 143, "integration/x", "main", apitest.StrayCommit, apitest.MergeCommit)
		return plant(t, rig)
	})
}

func plantFailedRead(table, statement string) failedReadPlant {
	return func(t *testing.T, rig failedReadRig) planted {
		what := fmt.Sprintf("a failing read of %s at %q", table, statement)
		apitest.SeedExec(t, rig.database, what, fmt.Sprintf(`
			alter table %[1]s rename to planted_%[1]s;
			create sequence planted_%[1]s_read_fired;
			create function planted_%[1]s_read() returns boolean language plpgsql stable as $$
			begin
				if strpos(current_query(), '%[2]s') > 0 then
					perform nextval('planted_%[1]s_read_fired');
					raise exception using message = '%[3]s';
				end if;
				return true;
			end;
			$$;
			create view %[1]s as select * from planted_%[1]s where planted_%[1]s_read();`,
			table, strings.ReplaceAll(statement, "'", "''"), resultsUpstreamCanary))
		return firedBySequence(rig, what, "planted_"+table+"_read_fired")
	}
}

func plantFailedInsert(table string) failedReadPlant {
	return func(t *testing.T, rig failedReadRig) planted {
		what := "a failing write of " + table
		apitest.SeedExec(t, rig.database, what, fmt.Sprintf(`
			create sequence planted_%[1]s_insert_fired;
			create function planted_%[1]s_insert() returns trigger language plpgsql as $$
			begin
				perform nextval('planted_%[1]s_insert_fired');
				raise exception using message = '%[2]s';
			end;
			$$;
			create trigger planted_%[1]s_insert before insert on %[1]s
				for each row execute function planted_%[1]s_insert();`, table, resultsUpstreamCanary))
		return firedBySequence(rig, what, "planted_"+table+"_insert_fired")
	}
}

func plantFailedHeadsOfIssue(t *testing.T, rig failedReadRig) planted {
	apitest.WriteHeadOf(t, rig.database, failedReadRepo, 70, rig.issue, apitest.PrEventOf("opened", apitest.NewHeadCommit, 0))
	const what = "a failing read of the heads of an issue"
	apitest.SeedExec(t, rig.database, what, fmt.Sprintf(`
		create sequence planted_heads_of_issue_fired;
		create or replace function pull_request_head_in_repo(p_repo text, p_number integer) returns boolean
		language plpgsql stable as $$
		begin
			perform nextval('planted_heads_of_issue_fired');
			raise exception using message = '%s';
		end;
		$$;`, resultsUpstreamCanary))
	return firedBySequence(rig, what, "planted_heads_of_issue_fired")
}

func plantFailedHeadStore(t *testing.T, rig failedReadRig) planted {
	rig.gitHub.pullOf.Store(&rig.issue)
	return plantFailedInsert("pull_request_heads")(t, rig)
}

func firedBySequence(rig failedReadRig, what, sequence string) planted {
	return planted{what: what, fired: func(t *testing.T) bool {
		t.Helper()
		var fired bool
		if err := rig.database.Pool.QueryRow(t.Context(), "select is_called from "+sequence).Scan(&fired); err != nil {
			t.Fatalf("read whether %s fired: %v", what, err)
		}
		return fired
	}}
}

// A record whose linked-repository read GitHub failed is refused 502 GITHUB_UNREADABLE on /api/v1
// and /api/v2 in Dispatch's own words: GitHub's message, which can hold whatever GitHub echoed,
// reaches neither the answer nor the API's log, and the log records the code, the operation and
// the error's fields.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestALinkedReadGitHubFailedNamesNoneOfGitHubsWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfAFailedLinkedRead"
	linkedCommit := strings.Repeat("9f", 20)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			logged := apitest.CaptureDebugLog(t)
			linked := &apitest.LinkedGitHub{
				Held:         map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
				Pulls:        map[string]string{"acme/tools#7": "open"},
				Erroring:     []string{"acme/tools"},
				ErrorMessage: "Server Error: " + canary,
			}
			handler, _ := testserver.LinkedRepositoriesGitHub(t, linked)
			issue := testserver.IssueInRepository(t, handler, "RELC", "acme/widgets", "A linked read GitHub failed").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")

			path := "/api/" + version + "/issues/" + issue + "/results"
			recorded := apitest.DispatchRequest(t, handler, http.MethodPost, path, apitest.ResultBody("k1", "pass", linkedCommit, nil), "alice")
			if code, _ := testserver.RefusalOf(t, recorded); recorded.Code != http.StatusBadGateway || code != "GITHUB_UNREADABLE" {
				t.Fatalf("POST %s: status=%d body=%s, want 502 GITHUB_UNREADABLE", path, recorded.Code, recorded.Body.String())
			}
			if strings.Contains(recorded.Body.String(), canary) {
				t.Errorf("the refusal names GitHub's words: %s", recorded.Body.String())
			}
			logs := logged.String()
			if strings.Contains(logs, canary) {
				t.Errorf("the API's log names GitHub's words: %s", logs)
			}
			apitest.RequireConversionLog(t, logs, "", "dispatch: GitHub could not say whether a linked repository holds a recorded result's commit",
				apicode.GitHubUnreadable.Name(), []string{"POST /api/" + version + "/issues/{key}/results"})
		})
	}
}
