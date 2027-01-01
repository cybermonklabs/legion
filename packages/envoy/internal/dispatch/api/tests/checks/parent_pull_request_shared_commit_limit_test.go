//go:build testhooks

// A current pull request and a former parent head at the same commit share one answer.
package checks_test

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds checks that the fork's
// current #60 does not overwrite the answer from the parent's verified fallback at the same SHA.
func TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds(t *testing.T) {
	t.Parallel()
	r := newParentFormerRig(t, false)
	id := r.fallbackOf(t, "pn", "written now")
	parentFormerPush(t, r.CheckStatesRig, parentFormerParent, r.attributed)
	apitest.WriteHead(t, r.Database, parentFormerFork, 60, apitest.EachHeadH1, "open", r.Issue)
	check := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pn")
	if stands := check.PassStands; stands.Answer != model.PassStandsYes || !slices.Contains(stands.Results, id) {
		t.Errorf("the named read at %.7s answers %q with results %v, want yes on the fallback %s the parent's record verified",
			apitest.EachHeadH1, stands.Answer, stands.Results, id)
	}
}

const sharedCommitForkPull = 90

func newSharedCommitAbsenceRig(t *testing.T, listener bool) (*parentAbsenceRig, *githubtest.Counter) {
	t.Helper()
	var records *parentAbsenceRecords
	var settler apitest.SettlerServerOptions
	if listener {
		records = &parentAbsenceRecords{}
		settler.CiRecords = records
	}
	checks := apitest.CheckStatesBlock("unit", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI runs the unit job.")
	rig := testserver.NewCheckStatesRigOf(t, checks, apitest.CheckStatesRigOptions{}, settler, nil)
	github := githubtest.NewCounter(t, githubtest.Spec{Handle: parentAbsenceGitHub(rig).ServeHTTP})
	options := testserver.TestServerOptions{Store: rig.Database}
	options.App = &auth.AppConfig{ClientID: "Iv1.route", PEM: apitest.FixtureAppPEM(t)}
	options.GithubAPIBase = github.URL()
	options.StagedCI, options.CiRecords = listener, settler.CiRecords
	route, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	r := &parentAbsenceRig{
		parentMatrixRig: &parentMatrixRig{CheckStatesRig: rig, route: route},
		records:         records,
	}
	r.seedParentHead(t, matrixShape{headRepo: matrixFork}, matrixHolder{issueRepo: matrixFork})
	if listener {
		r.records.set(parentAbsenceState(matrixParent))
	} else {
		r.Ci.Webhook(matrixParent, apitest.EachHeadH1, "lint", 911, "completed", "success", apitest.CiRunCompletedAt)
	}
	return r, github
}

func recordSharedCommitForkJob(r *parentAbsenceRig, status, conclusion string) {
	const runID = 922
	job := parentAbsenceRun(apitest.CheckStatesJob, conclusion)
	job.CheckRunID, job.Status = runID, status
	if status == "in_progress" {
		job.CompletedAt, job.ObservedAt = "", apitest.CiRunStartedAt
	}
	if r.records == nil {
		r.Ci.Webhook(matrixFork, apitest.EachHeadH1, apitest.CheckStatesJob, runID, status, conclusion, job.ObservedAt)
		return
	}
	record := parentAbsenceState(matrixFork, job)
	record.Number = strconv.Itoa(sharedCommitForkPull)
	record.SettledHash = record.Hash()
	r.records.set(record)
}

func writeSharedCommitFallback(t *testing.T, r *parentAbsenceRig) string {
	t.Helper()
	response := r.recordFallbackOf(t, "unit")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the pass verified by the sole parent record at %.7s: status=%d body=%s, want 201",
			apitest.EachHeadH1, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
}

func TestSharedCommitCIAbsenceChecksTheForksOwnRecord(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		for _, scenario := range []struct {
			name       string
			status     string
			conclusion string
			wantPass   bool
			wantWrite  int
		}{
			{"fork_failure", "completed", "failure", false, http.StatusConflict},
			{"fork_in_progress", "in_progress", "", false, http.StatusConflict},
			{"fork_record_missing", "", "", true, http.StatusCreated},
		} {
			t.Run(mode.name+"/"+scenario.name, func(t *testing.T) {
				t.Parallel()
				r, github := newSharedCommitAbsenceRig(t, mode.listener)
				writeSharedCommitFallback(t, r)
				apitest.WriteHead(t, r.Database, matrixFork, sharedCommitForkPull, apitest.EachHeadH1, "open", r.Issue)
				if scenario.status != "" {
					recordSharedCommitForkJob(r, scenario.status, scenario.conclusion)
				}
				beforeProviderCalls := len(github.Requests())
				response := r.recordFallbackOf(t, "unit")
				if response.Code != scenario.wantWrite {
					t.Errorf("write a new pass at %.7s: status=%d body=%s, want %d",
						apitest.EachHeadH1, response.Code, response.Body.String(), scenario.wantWrite)
				} else if scenario.wantWrite == http.StatusConflict {
					if code, _ := testserver.RefusalOf(t, response); code != "CHECK_PROVED_BY_CI" {
						t.Errorf("write a new pass at %.7s: refusal=%q, want CHECK_PROVED_BY_CI", apitest.EachHeadH1, code)
					}
				}
				named := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "unit").PassStands
				if (named.Answer == model.PassStandsYes) != scenario.wantPass {
					t.Errorf("named results at %.7s answer %+v, want yes=%t", apitest.EachHeadH1, named, scenario.wantPass)
				}
				ordinary := apitest.CheckOf(t, apitest.ReadResults(t, r.route, r.Issue), "unit").PassStands
				if (ordinary.Answer == model.PassStandsYes) != scenario.wantPass {
					t.Errorf("ordinary results for the issue answer %+v, want yes=%t", ordinary, scenario.wantPass)
				}
				for _, request := range github.Requests()[beforeProviderCalls:] {
					switch request.Path {
					case "/repos/" + matrixFork + "/installation",
						"/repos/" + matrixFork + "/commits/" + apitest.EachHeadH1 + "/check-runs":
						t.Errorf("the writer or results reads added a fork GitHub request: %s %s (query %q)",
							request.Method, request.Path, request.Query)
					}
				}
				r.settle(t)
				row, held := apitest.PublishedRow(t, r.Database, r.Issue, matrixFork, apitest.EachHeadH1, "unit")
				if !held || (row.State == model.PassStandsYes) != scenario.wantPass {
					t.Errorf("settled state at %s@%.7s is %+v (held %t), want a row with yes=%t",
						matrixFork, apitest.EachHeadH1, row, held, scenario.wantPass)
				}
			})
		}
	}
}

func TestAForksCountedFailureDisqualifiesAFallbackAtAFormerParentHead(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newSharedCommitAbsenceRig(t, mode.listener)
			id := writeSharedCommitFallback(t, r)
			parentFormerPush(t, r.CheckStatesRig, matrixParent, "")
			apitest.WriteHead(t, r.Database, matrixFork, sharedCommitForkPull, apitest.EachHeadH1, "open", r.Issue)
			recordSharedCommitForkJob(r, "completed", "failure")

			stands := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "unit").PassStands
			if stands.Answer == model.PassStandsYes || slices.Contains(stands.Results, id) {
				t.Errorf("named results at the parent's former head %.7s answer %+v, want the fork's failed run to disqualify fallback %s",
					apitest.EachHeadH1, stands, id)
			}
		})
	}
}

func TestAFormerForkFailureVetoesAnUnscopedFallbackAtACurrentParentHead(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name      string
		listener  bool
		fails     bool
		published stateAt
		postCode  int
	}{
		{"listener/verified_absence", true, false, routeYes, http.StatusCreated},
		{"listener/counted_failure", true, true, parentCIFail, http.StatusConflict},
		{"events/verified_absence", false, false, routeYes, http.StatusCreated},
		{"events/counted_failure", false, true, parentCIFail, http.StatusConflict},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newSharedCommitAbsenceRig(t, scenario.listener)
			id := writeSharedCommitFallback(t, r)
			apitest.WriteHead(t, r.Database, matrixFork, sharedCommitForkPull, apitest.EachHeadH1, "open", r.Issue)
			pushHead(t, r.Database, matrixFork, sharedCommitForkPull, apitest.EachHeadH1, eachHeadH2, r.Issue, time.Now().Add(time.Hour))
			switch {
			case scenario.fails:
				recordSharedCommitForkJob(r, "completed", "failure")
			case !scenario.listener:
				r.Ci.Webhook(matrixFork, apitest.EachHeadH1, "lint", 921, "completed", "success", apitest.CiRunCompletedAt)
			default:
				absent := parentAbsenceState(matrixFork)
				absent.Number = strconv.Itoa(sharedCommitForkPull)
				absent.SettledHash = absent.Hash()
				r.records.set(absent)
			}

			r.settle(t)
			row, held := apitest.PublishedRow(t, r.Database, r.Issue, matrixFork, apitest.EachHeadH1, "unit")
			if got := (stateAt{row.State, row.Reason, row.CiCase, row.Roles}); !held || !got.same(scenario.published) {
				t.Errorf("settled state for the current parent and former fork is %s (row present=%t), want %s", got, held, scenario.published)
			}

			stands := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "unit").PassStands
			if wantPass := !scenario.fails; (stands.Answer == model.PassStandsYes) != wantPass || slices.Contains(stands.Results, id) != wantPass {
				t.Errorf("GET results at %.7s answers %+v, want yes and fallback %s both present=%t", apitest.EachHeadH1, stands, id, wantPass)
			}
			response := r.recordFallbackOf(t, "unit")
			if response.Code != scenario.postCode {
				t.Errorf("POST result at %.7s: status=%d body=%s, want %d", apitest.EachHeadH1, response.Code, response.Body.String(), scenario.postCode)
			} else if scenario.fails {
				if code, _ := testserver.RefusalOf(t, response); code != "CHECK_PROVED_BY_CI" {
					t.Errorf("POST result at %.7s: refusal=%q, want CHECK_PROVED_BY_CI", apitest.EachHeadH1, code)
				}
			}
		})
	}
}

func TestAForksCountedFailureSupersedesAFallbackStoredUnderItsParent(t *testing.T) {
	t.Parallel()
	r, _ := newSharedCommitAbsenceRig(t, true)
	id := storedParentAbsence(t, r.CheckStatesRig, "unit", apitest.EachHeadH1, matrixParent)
	before := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "unit").PassStands
	if before.Answer != model.PassStandsYes || !slices.Contains(before.Results, id) {
		t.Fatalf("before the fork's failure the named read answers %+v, want yes from parent-keyed fallback %s", before, id)
	}

	apitest.WriteHead(t, r.Database, matrixFork, sharedCommitForkPull, apitest.EachHeadH1, "open", r.Issue)
	recordSharedCommitForkJob(r, "completed", "failure")
	r.settle(t)

	var state, reason, ciCase, ciResult string
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select state, reason, ci_case, coalesce(ci_result_id, '')
		from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'unit'`,
		r.Issue, matrixFork, apitest.EachHeadH1).Scan(&state, &reason, &ciCase, &ciResult); err != nil {
		t.Fatalf("read the settled check at %s@%.7s: %v", matrixFork, apitest.EachHeadH1, err)
	}
	if state != "no" || reason != "fail" || ciCase != "failure" || ciResult != "ci-run:922" {
		t.Errorf("the settler published %q/%q/%q from %q, want no/fail/failure from ci-run:922", state, reason, ciCase, ciResult)
	}

	r.records.mu.Lock()
	delete(r.records.states, parentAbsenceKey("acme", "widgets", strconv.Itoa(sharedCommitForkPull), apitest.EachHeadH1))
	r.records.mu.Unlock()

	var repo string
	var superseded int16
	var run int64
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select coalesce(commit_repo, ''), ci_superseded, ci_superseding_run_id
		from check_results where id = $1::uuid and ci_absent and commit_sha = $2`, id, apitest.EachHeadH1).
		Scan(&repo, &superseded, &run); err != nil {
		t.Fatalf("read the stored authority of fallback %s: %v", id, err)
	}
	if repo != matrixParent || superseded != int16(checkkit.CiSupersededFailureForTest) || run != 922 {
		t.Errorf("fallback %s is stored under %q with supersession %d from run %d, want %s with failure from run 922",
			id, repo, superseded, run, matrixParent)
	}
	after := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "unit").PassStands
	if after.Answer == model.PassStandsYes || slices.Contains(after.Results, id) {
		t.Errorf("after the fork's record is removed the named read answers %+v, want fallback %s to stay disqualified", after, id)
	}
}

func TestTheSettlerAsksAWholeReadOnlyForThePrimaryForkPullRequest(t *testing.T) {
	t.Parallel()
	const forkPull = 5
	records := &parentAbsenceRecords{}
	checks := apitest.CheckStatesBlock("unit", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI runs the unit job.")
	rig := testserver.NewCheckStatesRigOf(t, checks, apitest.CheckStatesRigOptions{}, apitest.SettlerServerOptions{CiRecords: records}, nil)
	r := &parentMatrixRig{CheckStatesRig: rig}
	r.seedParentHead(t, matrixShape{headRepo: matrixFork, readVia: matrixFork}, matrixHolder{issueRepo: matrixFork, attributed: true})
	apitest.WriteHead(t, r.Database, matrixFork, forkPull, apitest.EachHeadH1, "open", r.Issue)
	partial := parentAbsenceState(matrixFork)
	partial.Number = strconv.Itoa(forkPull)
	partial.RunsWhole, partial.SettledHash = false, ""
	records.set(partial)

	r.settle(t)
	for _, want := range []struct {
		repo   string
		number int
		sha    string
		asks   int64
	}{
		{matrixFork, forkPull, apitest.EachHeadH1, 1},
		{matrixParent, 70, "", 0},
	} {
		var sha string
		var asks int64
		if err := r.Database.Pool.QueryRow(t.Context(), `
			select coalesce(ci_read_whole_sha, ''), ci_read_whole_asks
			from pull_request_heads where repo = $1 and number = $2`, want.repo, want.number).
			Scan(&sha, &asks); err != nil {
			t.Fatalf("read whole-read requests on %s#%d: %v", want.repo, want.number, err)
		}
		if sha != want.sha || asks != want.asks {
			t.Errorf("%s#%d holds a whole-read request for %q with %d asks, want %q and %d",
				want.repo, want.number, sha, asks, want.sha, want.asks)
		}
	}
}
