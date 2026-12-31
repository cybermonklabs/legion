//go:build testhooks

// Before the CI serving switch, a check CI proves that names no ci_repo reads, at the head of an
// installed parent's pull request whose head is a fork's commit, the listener's record of the
// parent's pull request even where the listener holds none: main named that head by the parent (its
// row's read_via is null), so the settler answers unread, the merge gate answers the check undecided
// and depends on the parent's record key, and the results writer refuses a fallback for want of
// the parent's evidence (review round 5, finding 1). At an uninstalled parent's pull request
// (read_via the fork) the check reads the fork's record, as main read it.
//
// The file uses only main's test surface, so it compiles and passes on main (ef9cbf33) alone. A row
// of this branch also holds its head's repository (pull_request_heads.head_repo, which main lacks);
// the file sets it where the column exists. Main publishes a check's state under the subject it
// names, the parent, and this branch under the fork, so the file reads it under either key.
package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	missingParentFork   = "acme/widgets"
	missingParentParent = "acme-upstream/widgets"
)

// missingParentChecks holds mk, a check CI proves that names no ci_repo.
var missingParentChecks = apitest.CheckStatesBlock("mk", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs.")

// missingParentRecords is the listener's CI record of each repository's pull request #70 at
// eachHeadH1, by repository; the listener holds no other record.
type missingParentRecords struct {
	mu     sync.Mutex
	states map[string]cirecord.State
}

func (r *missingParentRecords) Head(_ context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if number != "70" || sha != apitest.EachHeadH1 {
		return cirecord.State{}, false, nil
	}
	state, held := r.states[strings.ToLower(owner+"/"+repo)]
	return state, held, nil
}

// set holds, as the listener's settled record of repo's pull request #70 at eachHeadH1, lint's
// success (run 911) and, where conclusion is not empty, checkStatesJob's run with that conclusion
// (run 902 in the fork, 901 in the parent), every run completed in suite 100 of a pull_request
// workflow. An empty conclusion proves the job absent there.
func (r *missingParentRecords) set(repo, conclusion string) {
	owner, name, _ := strings.Cut(repo, "/")
	run := func(check, conclusion string) cirecord.Check {
		return cirecord.Check{Name: check, AppID: contracts.GithubActionsAppID, SuiteID: "100", Status: "completed",
			Conclusion: conclusion, StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt}
	}
	lint := run("lint", "success")
	lint.CheckRunID = 911
	state := cirecord.State{Owner: owner, Repo: name, Number: "70", SHA: apitest.EachHeadH1, RunsWhole: true,
		Checks: map[string]cirecord.Check{"lint": lint}, SuiteFacts: apitest.BridgeSuiteFacts()}
	if conclusion != "" {
		job := run(apitest.CheckStatesJob, conclusion)
		job.CheckRunID = 901
		if repo == missingParentFork {
			job.CheckRunID = 902
		}
		state.Checks[apitest.CheckStatesJob] = job
	}
	state.SettledHash = state.Hash()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states == nil {
		r.states = map[string]cirecord.State{}
	}
	r.states[strings.ToLower(repo)] = state
}

// missingParentGitHub is GitHub as the results route's server reads it before the switch: the App
// is installed on every repository and each commit lists no check run.
func missingParentGitHub() *http.ServeMux {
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
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"diverged"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"number":70,"state":"open","merged":false,"head":{"sha":%q,"ref":"legion/work"},"base":{"ref":"main"}}`, apitest.EachHeadH1)
	})
	return mux
}

// missingParentRig is an issue of the fork, read before the CI serving switch, linking the parent's
// pull request #70 open at eachHeadH1, the fork's commit. The settler, the results route (route,
// which also writes results) and the merge gate (gate) read records as the listener's CI record.
type missingParentRig struct {
	*testserver.CheckStatesRig
	records *missingParentRecords
	route   http.Handler
	gate    *apiMoveDelivery.GateReader
}

// newMissingParentRig seeds the row as installed (readVia "", head_repo the fork where the column
// exists) or as uninstalled (readVia the fork).
func newMissingParentRig(t *testing.T, readVia string) *missingParentRig {
	t.Helper()
	records := &missingParentRecords{}
	rig := testserver.NewCheckStatesRigOf(t, missingParentChecks, apitest.CheckStatesRigOptions{}, apitest.SettlerServerOptions{CiRecords: records}, nil)
	github := githubtest.NewCounter(t, githubtest.Spec{Handle: missingParentGitHub().ServeHTTP})
	options := testserver.TestServerOptions{Store: rig.Database}
	options.App = &auth.AppConfig{ClientID: "Iv1.route", PEM: apitest.FixtureAppPEM(t)}
	options.GithubAPIBase = github.URL()
	options.StagedCI, options.CiRecords = true, records
	route, _, deps, _ := testserver.NewRegisteredTestServer(t, options)
	r := &missingParentRig{CheckStatesRig: rig, records: records, route: route, gate: apiMoveDelivery.NewGateReader(deps, nil)}
	testserver.SetDefaultRepository(t, rig.Handler, apitest.CiJobProject, missingParentFork)
	rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		rig.Issue, "https://github.com/"+missingParentParent+"/pull/70")
	apitest.WriteHead(t, rig.Database, missingParentParent, 70, apitest.EachHeadH1, "open", "")
	if readVia != "" {
		// An uninstalled row main reads through the fork: main holds it by attribution, not by the
		// issue's link (its linked arm asks read_via IS NULL), so the settler and the results writer
		// see a head of the issue there, as the unscoped listener control seeds it.
		rig.Exec(t, `update pull_request_heads set read_via = $1, issue_key = $2 where repo = $3 and number = 70`,
			readVia, rig.Issue, missingParentParent)
		rig.Exec(t, `delete from issue_external_links where issue_key = $1`, rig.Issue)
		return r
	}
	var headRepo bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from information_schema.columns
		where table_schema = current_schema() and table_name = 'pull_request_heads' and column_name = 'head_repo')`).Scan(&headRepo); err != nil {
		t.Fatalf("ask whether pull_request_heads holds head_repo: %v", err)
	}
	if headRepo {
		rig.Exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`,
			missingParentFork, missingParentParent)
	}
	return r
}

// published is the state the settler published for mk at eachHeadH1, under the fork or the parent,
// as "state/reason", or "none".
func (r *missingParentRig) published(t *testing.T) string {
	t.Helper()
	r.Owe(t, r.Issue)
	testserver.SettleOwed(t, r.CheckStatesRig)
	for _, repo := range []string{missingParentFork, missingParentParent} {
		if row, held := apitest.PublishedRow(t, r.Database, r.Issue, repo, apitest.EachHeadH1, "mk"); held {
			return row.State + "/" + row.Reason
		}
	}
	return "none"
}

var (
	missingParentKey = cirecord.RevisionKey("acme-upstream", "widgets", "70", apitest.EachHeadH1)
	missingForkKey   = cirecord.RevisionKey("acme", "widgets", "70", apitest.EachHeadH1)
)

// TestAnUnscopedCheckReadsTheInstalledParentsListenerKeyWhereTheListenerHoldsNoRecordOfIt: before
// the CI serving switch, the listener holds the fork's success of mk's job at eachHeadH1 and no
// record of the installed parent's pull request #70 there. mk, which names no ci_repo, reads the
// parent's key, as main did: the merge gate for the parent's #70 answers it failing and undecided,
// with the parent's key among the record keys the merge window re-reads, and the settler publishes
// it unknown, not the fork's success. Once the listener holds the parent's success there, and
// nothing else changes, the gate answers mk passing.
//
// Control: at the uninstalled parent's pull request (read_via the fork), mk reads the fork's record:
// the gate passes it with the fork's key and the settler publishes yes.
//
// Mutant: the read of a parent's fact asks whether the listener holds a record of the parent
// (M-ParentFactFromTheRecord).
func TestAnUnscopedCheckReadsTheInstalledParentsListenerKeyWhereTheListenerHoldsNoRecordOfIt(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct{ name, readVia string }{{"installed", ""}, {"uninstalled", missingParentFork}} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			r := newMissingParentRig(t, shape.readVia)
			r.records.set(missingParentFork, "success")
			results, err := r.gate.ResultsAt(t.Context(), r.Issue, apitest.EachHeadH1, missingParentParent, "main", 70)
			if err != nil {
				t.Fatalf("the gate's read of %s#70: %v", missingParentParent, err)
			}
			published := r.published(t)
			if shape.readVia != "" {
				if slices.Contains(results.Failing, "mk") || !slices.Contains(results.RecordKeys, missingForkKey) {
					t.Errorf("control: the gate answers %+v, want mk passing on the fork's record with its key %s", results, missingForkKey)
				}
				if !strings.HasPrefix(published, "yes/") {
					t.Errorf("control: the settler publishes mk %q, want yes on the fork's record", published)
				}
				return
			}
			if !slices.Contains(results.Failing, "mk") || !slices.Contains(results.RecordUndecided, "mk") ||
				!slices.Contains(results.RecordKeys, missingParentKey) {
				t.Errorf("the gate answers %+v, want mk failing and undecided on the parent's missing record, with its key %s among the record keys",
					results, missingParentKey)
			}
			if strings.HasPrefix(published, "yes/") || published == "none" {
				t.Errorf("the settler publishes mk %q, want it unread on the parent's missing record, not the fork's success", published)
			}
			r.records.set(missingParentParent, "success")
			again, err := r.gate.ResultsAt(t.Context(), r.Issue, apitest.EachHeadH1, missingParentParent, "main", 70)
			if err != nil || slices.Contains(again.Failing, "mk") || !slices.Contains(again.RecordKeys, missingParentKey) {
				t.Errorf("once the parent's record holds the job's success, the gate answers %+v, %v; want mk passing with the parent's key", again, err)
			}
		})
	}
}

// TestAnUnscopedChecksFallbackIsRefusedWhereTheListenerHoldsNoRecordOfTheInstalledParent: before
// the CI serving switch, the fork's record proves mk's job absent at eachHeadH1 and the listener
// holds no record of the installed parent's pull request #70 there. The tester's pass of mk is
// refused for want of the parent's evidence, as main refused it.
//
// Control: at the uninstalled parent's pull request (read_via the fork), the pass is written,
// verified in the fork's record.
//
// Mutant: M-ParentFactFromTheRecord.
func TestAnUnscopedChecksFallbackIsRefusedWhereTheListenerHoldsNoRecordOfTheInstalledParent(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name, readVia string
		want          int
	}{{"installed", "", http.StatusConflict}, {"uninstalled", missingParentFork, http.StatusCreated}} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			r := newMissingParentRig(t, shape.readVia)
			r.records.set(missingParentFork, "")
			response := testserver.RecordResult(t, r.route, r.Issue, apitest.ResultBody("mk", "pass", apitest.EachHeadH1, map[string]any{"role": "tester"}))
			if response.Code != shape.want {
				t.Errorf("the tester's pass of mk where the fork's record proves the job absent and the parent's is missing: status=%d body=%s, want %d",
					response.Code, response.Body.String(), shape.want)
			}
		})
	}
}
