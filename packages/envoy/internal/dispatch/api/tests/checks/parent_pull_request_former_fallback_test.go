//go:build testhooks

// The results route's read of a commit that was the head of an installed parent's pull request
// whose head is a fork's commit, and that a push has since replaced (a former head of the pull
// request's open lifetime), stands a CI-absent pass of a check whose ci_repo names the parent,
// recorded at that commit while the listener's record of the parent's pull request there proved the
// check's job absent: the read verifies the absence in that record, which the listener keeps at the
// commit, as main did (review round 4, finding 3). Main named the former head by the parent, so its
// read admitted the head under that ci_repo and verified the result in the parent's record.
//
// The file uses only main's test surface, so it compiles and passes on main (ef9cbf33) alone. A row
// of this branch also holds its head's repository (pull_request_heads.head_repo, which main lacks);
// the file sets it where the column exists, so the row is main's installed-parent shape on main and
// this branch's on the branch.
package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	parentFormerFork   = "acme/widgets"
	parentFormerParent = "acme-upstream/widgets"
)

// parentFormerChecks holds pf, a check CI proves whose ci_repo names the parent; pn, a check CI proves
// with no ci_repo (review of 49e9b5cf, finding 2); and po, a check CI does not prove whose ci_repo
// names the parent: the control, whose recorded pass names the fork.
var parentFormerChecks = apitest.CheckStatesBlock("pf", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+parentFormerParent+`"`, "The parent runs the unit job.") + "\n" +
	apitest.CheckStatesBlock("pn", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs.") + "\n" +
	apitest.CheckStatesBlock("po", apitest.CiCheckOrdinary+` ci_repo="`+parentFormerParent+`"`, "The tester reads the parent's change.")

// parentFormerRecords is the listener's CI record of each repository's pull request #70 at
// eachHeadH1, by repository; the listener holds no record of any other pull request or commit.
type parentFormerRecords struct {
	mu     sync.Mutex
	states map[string]cirecord.State
}

func (r *parentFormerRecords) Head(_ context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if number != "70" || sha != apitest.EachHeadH1 {
		return cirecord.State{}, false, nil
	}
	state, held := r.states[strings.ToLower(owner+"/"+repo)]
	return state, held, nil
}

// set holds, as the listener's settled record of repo's pull request #70 at eachHeadH1, lint's
// success (run 911, the run that shows a pull_request workflow ran there) and, where conclusion is
// not empty, checkStatesJob's run with that conclusion (the fork's is run 902, the parent's run
// 912), every run completed in suite 100 of a pull_request workflow. An empty conclusion proves the
// job absent there.
func (r *parentFormerRecords) set(repo, conclusion string) {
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
		job.CheckRunID = 912
		if repo == parentFormerFork {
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

// drop removes the listener's record of repo's pull request #70 at eachHeadH1.
func (r *parentFormerRecords) drop(repo string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.states, strings.ToLower(repo))
}

// parentFormerGitHub is GitHub as the results route's server reads it before the switch: the App is
// installed on every repository, each pull request is the one the rig's database holds, and each
// commit lists no check run.
func parentFormerGitHub(rig *testserver.CheckStatesRig) *http.ServeMux {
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
	return mux
}

// parentFormerRig is an issue of the fork, read before the CI serving switch, that holds the
// installed parent's pull request #70 open at eachHeadH1, the fork's commit: attributed to it
// (attributed is its issue_key) or linked from it (an external link of the issue; attributed is
// empty). The results route (route, which also writes results) reads records as the listener's CI
// record, whose record of the parent's pull request at the head proves pf's job absent and whose
// record of the fork's holds the job's success, run 902.
type parentFormerRig struct {
	*testserver.CheckStatesRig
	records    *parentFormerRecords
	route      http.Handler
	attributed string
}

func newParentFormerRig(t *testing.T, attributed bool) *parentFormerRig {
	t.Helper()
	records := &parentFormerRecords{}
	rig := testserver.NewCheckStatesRigOf(t, parentFormerChecks, apitest.CheckStatesRigOptions{}, apitest.SettlerServerOptions{CiRecords: records}, nil)
	github := githubtest.NewCounter(t, githubtest.Spec{Handle: parentFormerGitHub(rig).ServeHTTP})
	options := testserver.TestServerOptions{Store: rig.Database}
	options.App = &auth.AppConfig{ClientID: "Iv1.route", PEM: apitest.FixtureAppPEM(t)}
	options.GithubAPIBase = github.URL()
	options.StagedCI, options.CiRecords = true, records
	route, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	r := &parentFormerRig{CheckStatesRig: rig, records: records, route: route}
	testserver.SetDefaultRepository(t, rig.Handler, apitest.CiJobProject, parentFormerFork)
	if attributed {
		r.attributed = rig.Issue
	} else {
		rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			rig.Issue, "https://github.com/"+parentFormerParent+"/pull/70")
	}
	apitest.WriteHead(t, rig.Database, parentFormerParent, 70, apitest.EachHeadH1, "open", r.attributed)
	var headRepo bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from information_schema.columns
		where table_schema = current_schema() and table_name = 'pull_request_heads' and column_name = 'head_repo')`).Scan(&headRepo); err != nil {
		t.Fatalf("ask whether pull_request_heads holds head_repo: %v", err)
	}
	if headRepo {
		rig.Exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`,
			parentFormerFork, parentFormerParent)
	}
	records.set(parentFormerParent, "")
	records.set(parentFormerFork, "success")
	return r
}

// parentFormerRows is how the tester's CI-absent pass of pf at eachHeadH1 came to be stored.
var parentFormerRows = []string{"written now", "stored as the parent's before the roll"}

// fallback stores the tester's CI-absent pass of pf at eachHeadH1 as row says (fallbackOf), and po's
// recorded pass there naming the fork; it returns the id of pf's.
func (r *parentFormerRig) fallback(t *testing.T, row string) string {
	t.Helper()
	storedResult(t, r.CheckStatesRig, "po", "tester", "pass", apitest.EachHeadH1, parentFormerFork)
	return r.fallbackOf(t, "pf", row)
}

// fallbackOf stores the tester's CI-absent pass of check at eachHeadH1 as row says and returns its id.
// Written now, it is written through the results route, which verifies the job's absence in the
// parent's record (commit_repo the parent on main and the fork on this branch); stored before the
// roll, it is the row main's writer stored, under the parent.
func (r *parentFormerRig) fallbackOf(t *testing.T, check, row string) string {
	t.Helper()
	if row == "written now" {
		response := testserver.RecordResult(t, r.route, r.Issue, apitest.ResultBody(check, "pass", apitest.EachHeadH1, map[string]any{"role": "tester"}))
		if response.Code != http.StatusCreated {
			t.Fatalf("the tester's pass of %s where the parent's record proves the job absent: status=%d body=%s, want 201",
				check, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	}
	var id string
	if err := r.Database.Pool.QueryRow(t.Context(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor, commit_repo, ci_absent)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'pass', 0,
			'{"kind":"user","id":"alice"}'::jsonb, $4, true
		from document_blocks where artifact_id = $3::uuid and block_id = $5
		returning id::text`,
		r.Issue, apitest.EachHeadH1, r.Verification, parentFormerParent, check).Scan(&id); err != nil {
		t.Fatalf("store the tester's CI-absent pass of %s under the parent: %v", check, err)
	}
	return id
}

// parentFormerPush delivers the synchronize event of repo's pull request #70 from eachHeadH1 to
// eachHeadH2, newer than the row, as attributed to issue (empty for a linked pull request), and
// requires the row at eachHeadH2 and the former head the event records: eachHeadH1, in the pull
// request's open lifetime.
func parentFormerPush(t *testing.T, rig *testserver.CheckStatesRig, repo, issue string) {
	t.Helper()
	pushHead(t, rig.Database, repo, 70, apitest.EachHeadH1, eachHeadH2, issue, time.Now().Add(time.Hour))
	var formers int
	var head string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from pull_request_former_heads f where lower(f.repo) = lower($1) and f.number = 70 and f.head_sha = $2),
		(select h.head_sha from pull_request_heads h where lower(h.repo) = lower($1) and h.number = 70)`,
		repo, apitest.EachHeadH1).Scan(&formers, &head); err != nil {
		t.Fatalf("read %s#70 after its synchronize event: %v", repo, err)
	}
	if formers != 1 || head != eachHeadH2 {
		t.Fatalf("after its synchronize event %s#70 is at %.7s with %d former head rows at %.7s, want at %.7s with one",
			repo, head, formers, apitest.EachHeadH1, eachHeadH2)
	}
}

var parentFormerHolders = []struct {
	name       string
	attributed bool
}{{"attributed", true}, {"linked", false}}

// wantParentFormerControl requires po, whose recorded pass names the fork, to stand nowhere at read.
func wantParentFormerControl(t *testing.T, read apitest.IssueResults) {
	t.Helper()
	if stands := apitest.CheckOf(t, read, "po").PassStands; stands.Answer != model.PassStandsNo {
		t.Errorf("control: po's recorded pass naming the fork stands %+v at the read at the former head, want no", stands)
	}
}

// TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtAFormerHeadWhereTheParentsListenerRecordProvesTheJobAbsent:
// before the CI serving switch, the tester's CI-absent pass of pf, whose ci_repo names the parent, at
// eachHeadH1, the head of the installed parent's pull request #70 whose head is the fork's commit,
// where the listener's record of the parent's pull request proves the job absent, stands at the
// results route's read naming eachHeadH1 after a push moved the pull request to eachHeadH2: the read
// admits the former head under pf's ci_repo and verifies the result in the parent's record, which
// the listener keeps at eachHeadH1, as main did. The pass is written through the results route, or
// stored before the roll under the parent; the issue holds the pull request attributed or linked.
//
// Control: po's recorded pass, which names the fork, stands nowhere at the read.
//
// Mutants: the read admits no former head keyed under the fork by its pull request's row under the
// parent (M-FormerHeadUnadmitted), or admits one only by a result stored under the fork
// (M-FormerHeadLegacyKeyUnread); the named read stands no result at an admitted former head
// (M-FormerHeadStandsNowhere).
func TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtAFormerHeadWhereTheParentsListenerRecordProvesTheJobAbsent(t *testing.T) {
	t.Parallel()
	for _, holder := range parentFormerHolders {
		for _, row := range parentFormerRows {
			t.Run(holder.name+"/"+row, func(t *testing.T) {
				t.Parallel()
				r := newParentFormerRig(t, holder.attributed)
				id := r.fallback(t, row)
				parentFormerPush(t, r.CheckStatesRig, parentFormerParent, r.attributed)
				read := readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1)
				if stands := apitest.CheckOf(t, read, "pf").PassStands; stands.Answer != model.PassStandsYes || !slices.Contains(stands.Results, id) {
					t.Errorf("pf's fallback %s stands %+v at the read at the former head %.7s, want yes on it, as on main", id, stands, apitest.EachHeadH1)
				}
				wantParentFormerControl(t, read)
			})
		}
	}
}

// TestAParentScopedFallbackAtAFormerHeadStandsOnlyWhereTheParentsListenerRecordStillProvesTheJobAbsent:
// at the results route's read naming eachHeadH1, a former head as above, pf's fallback, written
// while the parent's record proved the job absent, stands nowhere once the listener holds no record
// of the parent's pull request there, nor once the parent's record holds a counted failure of the
// job (run 912): the read verifies the fallback in the parent's record, not the fork's, which holds
// the job's success. These controls pass on main, on the reviewed head and on this branch.
func TestAParentScopedFallbackAtAFormerHeadStandsOnlyWhereTheParentsListenerRecordStillProvesTheJobAbsent(t *testing.T) {
	t.Parallel()
	for _, holder := range parentFormerHolders {
		for _, change := range []string{"the parent's record is gone", "the parent's record holds a counted failure"} {
			t.Run(holder.name+"/"+change, func(t *testing.T) {
				t.Parallel()
				r := newParentFormerRig(t, holder.attributed)
				id := r.fallback(t, "written now")
				parentFormerPush(t, r.CheckStatesRig, parentFormerParent, r.attributed)
				if change == "the parent's record is gone" {
					r.records.drop(parentFormerParent)
				} else {
					r.records.set(parentFormerParent, "failure")
				}
				read := readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1)
				if stands := apitest.CheckOf(t, read, "pf").PassStands; stands.Answer == model.PassStandsYes || slices.Contains(stands.Results, id) {
					t.Errorf("control: once %s, pf's fallback %s stands %+v at the read at the former head %.7s, want it to stand nowhere",
						change, id, stands, apitest.EachHeadH1)
				}
				wantParentFormerControl(t, read)
			})
		}
	}
}

// TestAnUnscopedFallbackAtAFormerHeadIsVerifiedInTheParentsRetainedListenerRecord: pn, whose
// ci_check names the job and which has no ci_repo, holds the tester's CI-absent pass at eachHeadH1,
// the head of the installed parent's pull request #70 whose head is the fork's commit, where the
// listener's record of the parent's pull request proves the job absent. After a push moves #70 to
// eachHeadH2, the results route's read naming eachHeadH1 verifies the pass in the parent's record,
// which the listener keeps at eachHeadH1, as main did, whose former subject is the parent's (review
// of 49e9b5cf, finding 2): the same pass stands while that record proves the job absent, and stands
// nowhere once a counted failure of the job (run 912) replaces the absence there. The fork's record
// holds the job's success (run 902) throughout and decides neither answer. The pass is written
// through the results route (the fork's key on this branch) or stored before the roll under the
// parent (main's key); the issue holds the pull request attributed or linked.
//
// Control: the counted parent failure; the pass stands nowhere there.
//
// Mutants: the read admits the former head of a check with no ci_repo by the fork alone
// (M-FormerUnscopedBareFork), or reads the record of an admitted parent row at a former head without
// asking whether the parent's record holds a fact of the commit (M-FormerRowNoFact).
func TestAnUnscopedFallbackAtAFormerHeadIsVerifiedInTheParentsRetainedListenerRecord(t *testing.T) {
	t.Parallel()
	for _, holder := range parentFormerHolders {
		for _, row := range parentFormerRows {
			for _, failed := range []bool{false, true} {
				name := holder.name + "/" + row + "/the parent's record proves the job absent"
				if failed {
					name = holder.name + "/" + row + "/the parent's record holds a counted failure"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					r := newParentFormerRig(t, holder.attributed)
					id := r.fallbackOf(t, "pn", row)
					parentFormerPush(t, r.CheckStatesRig, parentFormerParent, r.attributed)
					if failed {
						r.records.set(parentFormerParent, "failure")
					}
					stands := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pn").PassStands
					switch {
					case !failed && (stands.Answer != model.PassStandsYes || !slices.Contains(stands.Results, id)):
						t.Errorf("pn's fallback %s stands %+v at the read at the former head %.7s, want yes on it, as on main", id, stands, apitest.EachHeadH1)
					case failed && (stands.Answer == model.PassStandsYes || slices.Contains(stands.Results, id)):
						t.Errorf("control: once the parent's record holds a counted failure, pn stands %+v at the read at the former head %.7s, want neither yes nor its fallback %s",
							stands, apitest.EachHeadH1, id)
					}
				})
			}
		}
	}
}

// TestAForksOwnPullRequestAtTheSameCommitKeepsTheVerifiedFormerParentFallback: after the installed
// parent's #70 moves from eachHeadH1 to eachHeadH2, the fork opens its own pull request at
// eachHeadH1, attributed to the issue, numbered above the parent's (#90) or below it (#60). The
// results route's read naming eachHeadH1 still stands the tester's CI-absent pass that the parent's
// retained record verifies, both for pf, whose ci_repo names the parent, and for pn, which has
// none, and for a pass written now (the fork's key) or stored before the roll under the parent
// (main's key). Main filters the fork's own row out of a parent-scoped read and keeps the parent's
// former head from the lifetime lookup, and its unscoped read deduplicates heads by the row's
// repository and answers at each row, so the bridged parent survives beside the fork's current row
// (review of 0b0561a4, blocker 2).
//
// The read holds one answer for each repository of a commit, so the two rows at eachHeadH1 share
// one: the fork's own number decides which head the derive loop writes last, and only the number
// below the parent's puts the fork's answer there. Both numbers are read, so the case does not rest
// on that order. What that one subject answers, which is where this branch differs from main's two
// subjects, is TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds, this branch's
// own.
//
// Control: po's recorded pass, which names the fork, stands nowhere.
//
// Mutants: the bridge-admitted former row loses its own record to a current row of another
// repository at the commit (M-FormerRowMaskedByCurrent), the bridged former row is dropped as a
// duplicate of the current row at the same commit (M-FormerHeadDedupedByCommitRepo), or the answer
// of the row whose record verified the fallback is written before the current row's and lost
// (M-FallbackRowAnswerOverwritten).
func TestAForksOwnPullRequestAtTheSameCommitKeepsTheVerifiedFormerParentFallback(t *testing.T) {
	t.Parallel()
	for _, check := range []string{"pf", "pn"} {
		for _, row := range parentFormerRows {
			for _, number := range []int{90, 60} {
				t.Run(fmt.Sprintf("%s/%s/the fork holds #%d", check, row, number), func(t *testing.T) {
					t.Parallel()
					r := newParentFormerRig(t, false)
					storedResult(t, r.CheckStatesRig, "po", "tester", "pass", apitest.EachHeadH1, parentFormerFork)
					id := r.fallbackOf(t, check, row)
					parentFormerPush(t, r.CheckStatesRig, parentFormerParent, r.attributed)
					apitest.WriteHead(t, r.Database, parentFormerFork, number, apitest.EachHeadH1, "open", r.Issue)
					read := readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1)
					if stands := apitest.CheckOf(t, read, check).PassStands; stands.Answer != model.PassStandsYes || !slices.Contains(stands.Results, id) {
						t.Errorf("%s's fallback %s stands %+v at the read at %.7s while the fork holds its own #%d there, want yes on it, as on main",
							check, id, stands, apitest.EachHeadH1, number)
					}
					wantParentFormerControl(t, read)
				})
			}
		}
	}
}
