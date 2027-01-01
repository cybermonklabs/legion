//go:build testhooks

// A CI-absent fallback is verified, stands and is superseded in the CI record its check reads at
// the head of an installed parent's pull request whose head is a fork's commit: for a check with no
// ci_repo, the parent's record where the CI serving's record of the parent holds a fact of the
// commit (Dispatch's own record knows the commit, or the listener holds a record of the parent's
// pull request there), and else the fork's (SelectCIRecords). Main named that head by the parent, so it
// stored such a fallback under the parent; that result keeps its key where the check reads the
// parent's record, and stands nowhere where it reads the fork's. The results route finds a
// supersession marked under either key through the same lookup the settler reads.
package checks_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// parentAbsenceNoRepoChecks holds na and nf, two checks CI proves that name no ci_repo: na holds the
// result under test, and nf the control.
var parentAbsenceNoRepoChecks = apitest.CheckStatesBlock("na", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs.") + "\n" +
	apitest.CheckStatesBlock("nf", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs again.")

// parentAbsenceAbsent is a check whose CI record proves its job absent and holds no fallback it
// counts there, at every reader.
var parentAbsenceAbsent = matrixAnswers{
	route:   "subject " + stateLine(stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseAbsent}),
	settler: "state " + stateLine(stateAt{state: "no", reason: "no_result", ciCase: checkkit.CiCaseAbsent}),
	gate:    "failing",
}

// wantParentAbsenceChecks settles r's issue and reads it at every reader: each check of want must
// answer its want.
func wantParentAbsenceChecks(t *testing.T, r *parentAbsenceRig, when string, want map[string]matrixAnswers) {
	t.Helper()
	r.settle(t)
	got := r.readAll(t)
	for check, answer := range want {
		if got[check] != answer {
			t.Errorf("%s: %s reads %+v, want %+v", when, check, got[check], answer)
		}
	}
}

// TestAFallbackOfACheckWithNoCIRepoRecordedAsTheParentsBeforeTheRollKeepsItsKeyWhereTheCheckReadsTheParentsRecord:
// main named the head of the installed parent's pull request the issue links by the parent, so it
// stored the tester's CI-absent pass of na, a check with no ci_repo, there with commit_repo the
// parent. Where the CI serving's record of the parent holds a fact of the commit, na reads the
// parent's record at the head, as main read it; the result keeps its standing there: the results
// route, the settler and the gate count it while that record proves the job absent, though the
// fork's holds a success. A counted failure of the job in the parent's record then supersedes it
// under the parent's key, as main marked it, and each reader answers the failure. In both CI
// servings: Dispatch's own, whose record of the parent knows the commit, and the listener's before
// the switch, which holds a record of the parent's pull request at the head.
//
// Control: nf, whose fallback names the fork, counts and is superseded alike.
//
// Mutants: the settler does not carry the result to the fork (M-SettlerRecordKeyNotCarried); the
// results route carries only under a parent's ci_repo (M-RouteCarriesOnlyUnderAScope); the
// supersession is marked under the fork's key alone (M-SupersededUnderTheForkAlone); the results
// route asks no parent's listener record for a fact (M-RouteListenerFactUnread); the settler does not
// (M-SettlerListenerFactUnread).
func TestAFallbackOfACheckWithNoCIRepoRecordedAsTheParentsBeforeTheRollKeepsItsKeyWhereTheCheckReadsTheParentsRecord(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r := newParentAbsenceRigOf(t, mode.listener, parentAbsenceNoRepoChecks, true, true)
			id := storedParentAbsence(t, r.CheckStatesRig, "na", apitest.EachHeadH1, matrixParent)
			control := storedParentAbsence(t, r.CheckStatesRig, "nf", apitest.EachHeadH1, matrixFork)
			wantParentAbsenceChecks(t, r, "while the parent's record holds no run of the job",
				map[string]matrixAnswers{"na": parentAbsenceCounted, "nf": parentAbsenceCounted})

			r.failParent()
			wantParentAbsenceChecks(t, r, "after the parent's counted failure",
				map[string]matrixAnswers{"na": parentAbsenceFailed, "nf": parentAbsenceFailed})
			wantParentAbsenceSuperseded(t, r, id)
			wantParentAbsenceSuperseded(t, r, control)
		})
	}
}

// TestAFallbackOfACheckWithNoCIRepoRecordedAsTheParentsBeforeTheRollStandsNowhereWhereTheCheckReadsTheForksRecord:
// where na, a check with no ci_repo, reads the fork's CI record at the head (after the switch,
// where Dispatch's own record of the parent does not know the commit), the tester's CI-absent pass
// main stored there under the parent stands at no reader, though the fork's record proves the job
// absent: Dispatch never verified the absence in the record na reads, and main counted a fallback
// only under the repository whose record it read (results_ci.go:293 and check_states_ci.go:137 at
// ffe6ad47). Before the switch an installed parent's pull request reads the parent's listener key,
// held or not (parent_pull_request_missing_listener_test.go), so no listener mode reads the fork's.
//
// Control: nf, whose fallback names the fork, counts at every reader.
//
// Mutants: the results route carries the result by the pull request's key, not by the record the
// check reads (M-RouteCarriesByThePullRequest); the settler does so (M-SettlerCarriesByThePullRequest).
func TestAFallbackOfACheckWithNoCIRepoRecordedAsTheParentsBeforeTheRollStandsNowhereWhereTheCheckReadsTheForksRecord(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes[:1] {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r := newParentAbsenceRigOf(t, mode.listener, parentAbsenceNoRepoChecks, false, false)
			storedParentAbsence(t, r.CheckStatesRig, "na", apitest.EachHeadH1, matrixParent)
			storedParentAbsence(t, r.CheckStatesRig, "nf", apitest.EachHeadH1, matrixFork)
			wantParentAbsenceChecks(t, r, "while the fork's record proves the job absent",
				map[string]matrixAnswers{"na": parentAbsenceAbsent, "nf": parentAbsenceCounted})
		})
	}
}

// TestAFallbackOfACheckWithNoCIRepoAtAnInstalledParentsHeadIsVerifiedInTheRecordTheCheckReads: the
// tester's pass of na, a check with no ci_repo, at the head of the installed parent's pull request
// is verified in the CI record na reads there. Where the CI serving's record of the parent holds a
// fact of the commit, that is the parent's record, as main read it: it proves the job absent, so
// the pass is written, CI-absent under the fork, though the fork's record holds a success; every
// reader counts it, a counted failure in the parent's record supersedes it, and a new pass is
// refused. In both CI servings.
//
// Control: the pass is refused where the parent's record cannot prove the job absent. In event
// serving the parent holds no fact of the commit, so na reads the fork's record, whose success
// refuses it; before the switch the row is the installed parent's, so na reads the parent's own
// record, whose success refuses it there. Both answer 409 CHECK_PROVED_BY_CI.
//
// Mutants: the writer reads the commit repository's record alone (M-WriterReadsTheCommitRecord), or
// asks no parent for a fact of the commit (M-WriterAsksNoParentForAFact), or reads no stored row to
// name the installed parent (M-WriterInstalledFactUnread).
func TestAFallbackOfACheckWithNoCIRepoAtAnInstalledParentsHeadIsVerifiedInTheRecordTheCheckReads(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r := newParentAbsenceRigOf(t, mode.listener, parentAbsenceNoRepoChecks, true, true)
			response := r.recordFallbackOf(t, "na")
			if response.Code != http.StatusCreated {
				t.Fatalf("the tester's pass where the parent's record, which na reads, proves the job absent: status=%d body=%s, want 201",
					response.Code, response.Body.String())
			}
			id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
			var repo *string
			var absent bool
			if err := r.Database.Pool.QueryRow(t.Context(), `select commit_repo, ci_absent from check_results where id = $1::uuid`, id).
				Scan(&repo, &absent); err != nil {
				t.Fatalf("read result %s: %v", id, err)
			}
			if repo == nil || *repo != matrixFork || !absent {
				t.Errorf("result %s is stored with commit_repo %v and ci_absent %t, want %q and true", id, repo, absent, matrixFork)
			}
			wantParentAbsenceChecks(t, r, "while the parent's record holds no run of the job", map[string]matrixAnswers{"na": parentAbsenceCounted})

			r.failParent()
			wantParentAbsenceChecks(t, r, "after the parent's counted failure", map[string]matrixAnswers{"na": parentAbsenceFailed})
			wantParentAbsenceSuperseded(t, r, id)
			response = r.recordFallbackOf(t, "na")
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
				t.Errorf("a new pass after the parent's counted failure: status=%d body=%s, want 409 CHECK_PROVED_BY_CI",
					response.Code, response.Body.String())
			}
		})
		t.Run(mode.name+", control", func(t *testing.T) {
			t.Parallel()
			r := newParentAbsenceRigOf(t, mode.listener, parentAbsenceNoRepoChecks, false, true)
			response := r.recordFallbackOf(t, "na")
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
				t.Errorf("control, the tester's pass where the fork's record, which na reads, holds the job's success: status=%d body=%s, want 409 CHECK_PROVED_BY_CI",
					response.Code, response.Body.String())
			}
		})
	}
}

// parentLookupChecks holds pa and pk, two checks CI proves whose ci_repo names the parent, each
// with branches.
func parentLookupChecks(branches string) string {
	return apitest.CheckStatesBlock("pa", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixParent+`"`+branches, "The parent runs the unit job.") + "\n" +
		apitest.CheckStatesBlock("pk", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`" ci_repo="`+matrixParent+`"`+branches, "The parent runs the unit job again.")
}

// TestTheResultsRouteFindsAFallbackSupersededUnderTheParentsKeyThroughItsLookup: the tester's
// CI-absent pass of pa, whose ci_repo names the parent, stored under the parent before the roll at
// the head of the installed parent's pull request, is marked superseded by the parent's run under
// the parent's key after the results route loaded it, so only the route's lookup of marked results
// (ciSupersessionReads) can show the mark. The route reads pa as superseded there: unread, with no
// standing pass. Where the result was recorded at the check's words now, and where it was recorded
// at an older version whose words are the same. The listener's serving, whose read of the record
// comes after the route loads the results.
//
// Control: pk's pass, stored under the fork and marked under the fork's key alike, reads superseded.
//
// Mutant: the lookup asks the fork's key alone (M-LookupAsksTheForkAlone).
func TestTheResultsRouteFindsAFallbackSupersededUnderTheParentsKeyThroughItsLookup(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, recorded string }{
		{"at the check's words now", ""},
		{"at an older version whose words are the same", ` branches="older"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newParentAbsenceRigOf(t, true, parentLookupChecks(row.recorded), true, false)
			id := storedParentAbsence(t, r.CheckStatesRig, "pa", apitest.EachHeadH1, matrixParent)
			control := storedParentAbsence(t, r.CheckStatesRig, "pk", apitest.EachHeadH1, matrixFork)
			if row.recorded != "" {
				r.Upload(t, r.Issue, parentLookupChecks(""))
			}
			var once sync.Once
			r.records.armBeforeRead(func(ctx context.Context) {
				once.Do(func() {
					if _, err := r.Database.Pool.Exec(ctx, `update check_results set ci_superseded = $3, ci_superseding_run_id = 912
						where id in ($1::uuid, $2::uuid)`, id, control, int16(checkkit.CiSupersededFailureForTest)); err != nil {
						t.Errorf("mark the results superseded: %v", err)
					}
				})
			})
			read := apitest.ReadResults(t, r.route, r.Issue)
			r.records.armBeforeRead(nil)
			for _, block := range []string{"pa", "pk"} {
				check := apitest.CheckOf(t, read, block)
				if check.CI == nil || check.CI.State != model.CIStateUnread || !strings.Contains(check.CI.Detail, "superseded the agent's result") ||
					check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("%s: a result marked superseded after the route loaded it reads CI=%+v standing=%+v, want unread and no standing pass",
						block, check.CI, check.PassStands)
				}
			}
		})
	}
}
