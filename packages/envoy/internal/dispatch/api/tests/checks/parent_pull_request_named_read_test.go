//go:build testhooks

// The results route's read of a named commit (?at=) that is the head of an installed parent's pull
// request whose head is a fork's commit answers a check whose ci_repo names the parent as its read
// naming no commit does: the CI result derived from the parent's record, and a CI-absent fallback
// that record allows, stand there; a recorded pass naming the fork stands nowhere (review round 1,
// finding 4). Main named that head by the parent, so such a result stood at the named commit.
package checks_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// parentNamedStands is the pass_stands of check on the results route, read naming no commit
// (unnamed) and naming the head, eachHeadH1 (named).
func parentNamedStands(t *testing.T, r *parentAbsenceRig, check string) (unnamed, named displaymodel.CheckPassStands) {
	t.Helper()
	return apitest.CheckOf(t, apitest.ReadResults(t, r.route, r.Issue), check).PassStands,
		apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), check).PassStands
}

// wantParentNamedControl requires ro, whose recorded pass names the fork, to stand at neither read.
func wantParentNamedControl(t *testing.T, r *parentAbsenceRig) {
	t.Helper()
	unnamed, named := parentNamedStands(t, r, "ro")
	if unnamed.Answer != model.PassStandsNo || named.Answer != model.PassStandsNo {
		t.Errorf("control: ro's recorded pass naming the fork stands %+v at the read naming no commit and %+v at the read at the head, want no at both",
			unnamed, named)
	}
}

// TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead: the tester's
// CI-absent pass of pa, whose ci_repo names the parent, at the head of the installed parent's pull
// request the issue links, where the parent's record proves the job absent, stands at the results
// route's read naming the head as at its read naming no commit: written now under the fork, and
// stored before the roll under the parent. In both CI servings.
//
// Control: ro, whose recorded pass names the fork, stands at neither read.
//
// Mutants: the named read stands no CI-absent result under the parent's ci_repo
// (M-NamedReadDropsFallback), or stands a recorded pass there too (M-NamedReadStandsARecordedPass).
func TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		for _, row := range []string{"written now", "recorded as the parent's before the roll"} {
			t.Run(mode.name+"/"+row, func(t *testing.T) {
				t.Parallel()
				r := newParentAbsenceRig(t, mode.listener)
				var id string
				if row == "written now" {
					response := r.recordFallback(t)
					if response.Code != http.StatusCreated {
						t.Fatalf("the tester's pass where the parent's record proves the job absent: status=%d body=%s, want 201",
							response.Code, response.Body.String())
					}
					id = apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
				} else {
					id = storedParentAbsence(t, r.CheckStatesRig, "pa", apitest.EachHeadH1, matrixParent)
				}
				storedResult(t, r.CheckStatesRig, "ro", "tester", "pass", apitest.EachHeadH1, matrixFork)
				unnamed, named := parentNamedStands(t, r, "pa")
				if unnamed.Answer != model.PassStandsYes {
					t.Errorf("pa's fallback %s stands %+v at the read naming no commit, want yes", id, unnamed)
				}
				if named.Answer != model.PassStandsYes || !slices.Contains(named.Results, id) {
					t.Errorf("pa's fallback %s stands %+v at the read at the head, want yes on it, as at the read naming no commit", id, named)
				}
				wantParentNamedControl(t, r)
			})
		}
	}
}

// The results route must use the writer's and settler's choice of fork listener key.
// Keeping the newest learned pull request's number reads the missing #71 record.
func TestResultsReadUsesTheForkListenerRecordChosenByTheWriterAndSettler(t *testing.T) {
	t.Parallel()
	const check = "unit"
	verification := apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs.")
	r := newParentAbsenceRigOf(t, true, verification, false, false)
	apitest.WriteHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, "open", "")
	r.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		r.Issue, "https://github.com/"+matrixParent+"/pull/71")
	r.Exec(t, `update pull_request_heads
		set head_ref = 'fix', head_repo = $1, head_repo_id = 4242, read_via = $1,
			checked_at = now() - (71 - number) * interval '1 second',
			event_at = now() - (71 - number) * interval '1 second'
		where repo = $2 and number in (70, 71)`, matrixFork, matrixParent)

	response := r.recordFallbackOf(t, check)
	if response.Code != http.StatusCreated {
		t.Fatalf("write the tester's pass with the job absent at %s#70: status=%d body=%s, want 201",
			matrixFork, response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	var repo *string
	var absent bool
	if err := r.Database.Pool.QueryRow(t.Context(), `select commit_repo, ci_absent from check_results where id = $1::uuid`, id).
		Scan(&repo, &absent); err != nil {
		t.Fatalf("read the stored result %s: %v", id, err)
	}
	if repo == nil || *repo != matrixFork || !absent {
		t.Fatalf("result %s is stored with commit_repo %v and ci_absent %t, want %q and true", id, repo, absent, matrixFork)
	}

	r.settle(t)
	if row, held := apitest.PublishedRow(t, r.Database, r.Issue, matrixFork, apitest.EachHeadH1, check); !held ||
		row.State != "yes" || !slices.Equal(row.Roles, []string{"tester"}) {
		t.Errorf("the settler publishes %+v at %s (held %t), want yes from the tester", row, apitest.EachHeadH1, held)
	}

	unnamed := apitest.CheckOf(t, apitest.ReadResults(t, r.route, r.Issue), check)
	counts := slices.ContainsFunc(unnamed.PassStands.Subjects, func(subject model.PassStandsSubject) bool {
		return slices.Contains(subject.Results, id)
	})
	if unnamed.PassStands.Answer != model.PassStandsYes || !counts {
		t.Errorf("GET results without at answers %+v with CI %+v, want yes on result %s from %s#70",
			unnamed.PassStands, unnamed.CI, id, matrixFork)
	}
	named := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), check)
	if named.PassStands.Answer != model.PassStandsYes || !slices.Contains(named.PassStands.Results, id) {
		t.Errorf("GET results?at=%s answers %+v with CI %+v, want yes on result %s from %s#70",
			apitest.EachHeadH1, named.PassStands, named.CI, id, matrixFork)
	}
}

// TestAParentScopedCIResultStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead: the parent's
// record holds a success of pa's job at the head of the installed parent's pull request the issue
// links, and the fork's holds a success too. The CI result Dispatch derives from the parent's
// record, the record pa reads, stands at the results route's read naming the head as at its read
// naming no commit. Dispatch's own CI serving.
//
// Control: ro, whose recorded pass names the fork, stands at neither read.
//
// Mutant: the named read stands no derived CI result under the parent's ci_repo
// (M-NamedReadDropsCIResult).
func TestAParentScopedCIResultStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead(t *testing.T) {
	t.Parallel()
	r := newParentAbsenceRig(t, false)
	r.Ci.Webhook(matrixParent, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	storedResult(t, r.CheckStatesRig, "ro", "tester", "pass", apitest.EachHeadH1, matrixFork)
	unnamed, named := parentNamedStands(t, r, "pa")
	if unnamed.Answer != model.PassStandsYes || !slices.Contains(unnamed.Roles, core.CiResultRoleForTest) {
		t.Errorf("pa stands %+v at the read naming no commit, want yes on the parent's CI", unnamed)
	}
	if named.Answer != model.PassStandsYes || !slices.Contains(named.Roles, core.CiResultRoleForTest) {
		t.Errorf("pa stands %+v at the read at the head, want yes on the parent's CI, as at the read naming no commit", named)
	}
	wantParentNamedControl(t, r)
}

// TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtAFormerHeadAsAtTheHead: the tester's
// CI-absent pass of pa at the head of the installed parent's pull request the issue links, where
// the parent's record proves the job absent, stands at the results route's read naming that commit
// after a push moved the pull request to eachHeadH2, as while it was the head: the commit is a former
// head of the pull request's open lifetime, the read admits it under pa's ci_repo and verifies the
// result in the parent's record, which keeps its facts at the commit. Written now under the fork,
// and stored before the roll under the parent. In both CI servings: Dispatch's own record, and the
// listener's (parent_pull_request_former_fallback_test.go reads the listener's on main as well).
//
// Controls: ro, whose recorded pass names the fork, stands nowhere at the read; and once the
// parent's record holds a counted failure of the job at the commit (run 912), pa's fallback stands
// nowhere there.
//
// Mutants: M-FormerHeadUnadmitted, M-FormerHeadLegacyKeyUnread (stored before the roll) and
// M-FormerHeadStandsNowhere.
func TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtAFormerHeadAsAtTheHead(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		for _, row := range []string{"written now", "recorded as the parent's before the roll"} {
			t.Run(mode.name+"/"+row, func(t *testing.T) {
				t.Parallel()
				r := newParentAbsenceRig(t, mode.listener)
				var id string
				if row == "written now" {
					response := r.recordFallback(t)
					if response.Code != http.StatusCreated {
						t.Fatalf("the tester's pass where the parent's record proves the job absent: status=%d body=%s, want 201",
							response.Code, response.Body.String())
					}
					id = apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
				} else {
					id = storedParentAbsence(t, r.CheckStatesRig, "pa", apitest.EachHeadH1, matrixParent)
				}
				storedResult(t, r.CheckStatesRig, "ro", "tester", "pass", apitest.EachHeadH1, matrixFork)
				parentFormerPush(t, r.CheckStatesRig, matrixParent, "")
				read := readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1)
				if named := apitest.CheckOf(t, read, "pa").PassStands; named.Answer != model.PassStandsYes || !slices.Contains(named.Results, id) {
					t.Errorf("pa's fallback %s stands %+v at the read at the former head, want yes on it, as at the head", id, named)
				}
				if ro := apitest.CheckOf(t, read, "ro").PassStands; ro.Answer != model.PassStandsNo {
					t.Errorf("control: ro's recorded pass naming the fork stands %+v at the read at the former head, want no", ro)
				}
				r.failParent()
				if failed := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pa").PassStands; failed.Answer == model.PassStandsYes ||
					slices.Contains(failed.Results, id) {
					t.Errorf("control: once the parent's record holds a counted failure, pa's fallback %s stands %+v at the read at the former head, want it to stand nowhere",
						id, failed)
				}
			})
		}
	}
}

func TestReviewTheNamedReadTakesTheParentsFailureOverTheForksSuccess(t *testing.T) {
	t.Parallel()
	for _, scope := range []struct{ name, attributes string }{
		{"ci_repo names the parent", ` ci_repo="` + matrixParent + `"`},
		{"no ci_repo", ""},
	} {
		for _, branch := range []struct {
			name, attributes, unnamedReason string
		}{
			{"applicable branch", "", ""},
			{"another branch", ` branches="release/other"`, model.ReasonNoPullRequestOnBranches},
		} {
			for _, holder := range matrixHolders[:2] {
				t.Run(scope.name+"/"+branch.name+"/"+holder.name, func(t *testing.T) {
					t.Parallel()
					attributes := apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `"` + scope.attributes + branch.attributes
					r := newParentMatrixRig(t, apitest.CheckStatesBlock("pa", attributes, "CI builds the server."))
					r.seedParentHead(t, matrixShapes[0], holder)
					r.Ci.Webhook(matrixParent, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "failure", apitest.CiRunCompletedAt)
					r.Ci.Webhook(matrixFork, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
					unnamed := apitest.CheckOf(t, apitest.ReadResults(t, r.route, r.Issue), "pa").PassStands
					named := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pa")
					if unnamed.Answer != model.PassStandsNo ||
						branch.unnamedReason != "" && unnamed.Reason != branch.unnamedReason {
						t.Errorf("control: the read naming no commit stands %+v, want no with reason %q", unnamed, branch.unnamedReason)
					}
					if named.PassStands.Answer != model.PassStandsNo || slices.Contains(named.PassStands.Roles, core.CiResultRoleForTest) ||
						named.CI == nil || named.CI.State != model.CIStateFail || named.CI.Result != "ci-run:901" {
						t.Errorf("the read naming the head stands %+v with CI %+v, want no on the parent's failed run 901", named.PassStands, named.CI)
					}
				})
			}
		}
	}
}

func TestTheGatesReadAtAPriorCommitKeepsTheBranchFilter(t *testing.T) {
	t.Parallel()
	const attributes = apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `" ci_repo="` + matrixParent + `"`
	verification := apitest.CheckStatesBlock("excluded", attributes+` branches="release/other"`, "CI builds the other branch.") + "\n" +
		apitest.CheckStatesBlock("applies", attributes+` branches="`+matrixFork+`:fix"`, "CI builds the fix branch.")
	r := newParentMatrixRig(t, verification)
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	r.Ci.Webhook(matrixParent, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "failure", apitest.CiRunCompletedAt)
	control := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "excluded").CI
	if control == nil || control.State != model.CIStateFail || control.Result != "ci-run:901" {
		t.Fatalf("the named results route answers CI %+v, want the parent's failed run 901", control)
	}
	body, _, err := api.ServerReadIssueChecksForTest(r.served, t.Context(), r.Issue, apitest.EachHeadH1, false, &checkkit.CiGate{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	results := apitest.IssueResults{Checks: body.Checks}
	ci := apitest.CheckOf(t, results, "excluded").CI
	if ci == nil || ci.State != model.CIStateUnread || ci.Result != "" {
		t.Errorf("the gate's prior-commit read answers CI %+v, want unread with no run from the excluded branch", ci)
	}
	applies := apitest.CheckOf(t, results, "applies").CI
	if applies == nil || applies.State != model.CIStateFail || applies.Result != "ci-run:901" {
		t.Errorf("the gate's prior-commit read on the applicable branch answers CI %+v, want the parent's failed run 901", applies)
	}
}

func TestScopedCIRecordDoesNotFallBackToAnotherRepository(t *testing.T) {
	t.Parallel()
	head := delivery.NewestHead{Repo: matrixFork, Number: 70, HeadSHA: apitest.EachHeadH1}
	for _, tc := range []struct{ scope, want string }{
		{matrixParent, ""},
		{matrixFork, matrixFork},
		{"", matrixFork},
	} {
		got, err := checkkit.CiRecordHeadsOfForTest(t.Context(), head, tc.scope, displaymodel.CheckBlock{})
		if err != nil || got.Repo != tc.want {
			t.Errorf("no candidate with ci_repo %q: repository %q, err=%v, want %q", tc.scope, got.Repo, err, tc.want)
		}
		choices := checkkit.SelectCIRecords(head, tc.scope, []delivery.NewestHead{head}, nil, nil, nil)
		if tc.want == "" {
			if len(choices) != 0 {
				t.Errorf("nonmatching candidate with ci_repo %q: chose %+v, want no record", tc.scope, choices)
			}
		} else if len(choices) != 1 || choices[0].Repo != tc.want {
			t.Errorf("nonmatching candidate with ci_repo %q: chose %+v, want %q", tc.scope, choices, tc.want)
		}
	}
}

func TestSelectCIRecordsPrefersApplyingCurrentRowsThenLowestNumber(t *testing.T) {
	t.Parallel()
	fork := delivery.NewestHead{Repo: "acme/widgets", Number: 5, HeadSHA: "h1"}
	parent := delivery.NewestHead{Repo: "acme-upstream/widgets", HeadRepo: "acme/widgets", Number: 70, HeadSHA: "h1"}
	other := delivery.NewestHead{Repo: "acme/third", Number: 3, HeadSHA: "h1"}
	a := delivery.NewestHead{Repo: "a/x", Number: 5, HeadSHA: "h1"}
	b := delivery.NewestHead{Repo: "b/x", Number: 5, HeadSHA: "h1"}
	isParent := func(row delivery.NewestHead) bool { return row.Number == 70 }
	for _, tc := range []struct {
		name             string
		rows             []delivery.NewestHead
		scope            string
		applies, current func(delivery.NewestHead) bool
		want             delivery.NewestHead
	}{
		{"lowest number", []delivery.NewestHead{parent, fork}, "", nil, nil, fork},
		{"only applicable row", []delivery.NewestHead{fork, parent}, "", isParent, nil, parent},
		{"parent scope", []delivery.NewestHead{other, parent}, parent.Repo, nil, nil, parent},
		{"fork scope", []delivery.NewestHead{other, parent}, fork.Repo, nil, nil, parent},
		{"current before former", []delivery.NewestHead{fork, parent}, "", nil, isParent, parent},
		{"byte order breaks ties", []delivery.NewestHead{b, a}, "", nil, nil, a},
		{"none applicable", []delivery.NewestHead{fork, parent}, "", func(delivery.NewestHead) bool { return false }, nil, delivery.NewestHead{}},
		{"none in scope", []delivery.NewestHead{fork}, other.Repo, nil, nil, delivery.NewestHead{}},
	} {
		choices := checkkit.SelectCIRecords(tc.rows[0], tc.scope, tc.rows, tc.applies, tc.current, nil)
		var first delivery.NewestHead
		if len(choices) > 0 && len(choices[0].Rows) > 0 {
			first = choices[0].Rows[0]
		}
		if first != tc.want {
			t.Errorf("%s: selected row %+v, want %+v", tc.name, first, tc.want)
		}
	}
}

func siblingListenerRecord(repo string, jobs ...cirecord.Check) cirecord.State {
	state := parentAbsenceState(repo, jobs...)
	state.Number = "71"
	state.SettledHash = state.Hash()
	return state
}

func seedOtherForkAtSharedCommit(t *testing.T, r *parentAbsenceRig) {
	t.Helper()
	apitest.WriteHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, "open", "")
	r.Exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = 4243
		where repo = $2 and number = 71`, matrixThird, matrixParent)
	r.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		r.Issue, "https://github.com/"+matrixParent+"/pull/71")
	r.records.set(siblingListenerRecord(matrixParent))
}

func TestResultsReadBranchChecksShareTheWholeParentListenerRecord(t *testing.T) {
	t.Parallel()
	const attributes = apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `" ci_repo="` + matrixParent + `"`
	verification := apitest.CheckStatesBlock("first", attributes+` branches="`+matrixFork+`:fix"`, "CI builds the first fork's fix.") + "\n" +
		apitest.CheckStatesBlock("second", attributes+` branches="`+matrixThird+`:fix"`, "CI builds the second fork's fix.")
	r := newParentAbsenceRigOf(t, true, verification, true, false)
	seedOtherForkAtSharedCommit(t, r)
	passes := []struct {
		check, id string
		number    int
	}{
		{"first", storedParentAbsence(t, r.CheckStatesRig, "first", apitest.EachHeadH1, matrixFork), 70},
		{"second", storedParentAbsence(t, r.CheckStatesRig, "second", apitest.EachHeadH1, matrixThird), 71},
	}
	control := apitest.ReadResults(t, r.route, r.Issue)
	for _, pass := range passes {
		stands := apitest.CheckOf(t, control, pass.check).PassStands
		if len(stands.Subjects) != 1 {
			t.Fatalf("control: %s has subjects %+v, want only #%d", pass.check, stands.Subjects, pass.number)
		}
		subject := stands.Subjects[0]
		if subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != pass.number || subject.Answer != model.PassStandsYes ||
			!slices.Contains(subject.Results, pass.id) {
			t.Fatalf("control: %s's subject %+v must stand at #%d on fallback %s", pass.check, subject, pass.number, pass.id)
		}
	}

	for _, failed := range []string{"71", "70"} {
		first, second := parentAbsenceState(matrixParent), siblingListenerRecord(matrixParent)
		if failed == "71" {
			second = siblingListenerRecord(matrixParent, parentAbsenceJob("failure"))
		} else {
			first = parentAbsenceState(matrixParent, parentAbsenceJob("failure"))
		}
		r.records.set(first)
		r.records.set(second)
		read := apitest.ReadResults(t, r.route, r.Issue)
		for _, pass := range passes {
			stands := apitest.CheckOf(t, read, pass.check).PassStands
			if len(stands.Subjects) != 1 {
				t.Fatalf("with failure at #%s, %s has subjects %+v, want only #%d", failed, pass.check, stands.Subjects, pass.number)
			}
			subject := stands.Subjects[0]
			if subject.Answer != model.PassStandsNo || slices.Contains(subject.Results, pass.id) ||
				subject.CI == nil || subject.CI.State != model.CIStateFail || subject.CI.Result != "ci-run:912" {
				t.Errorf("with failure at #%s, %s stands %+v with CI %+v, want no on failed run 912", failed, pass.check, subject, subject.CI)
			}
		}
	}
}

func TestResultsReadAtCommitCountsAFormerSiblingInTheParentListenerRecord(t *testing.T) {
	t.Parallel()
	r := newParentAbsenceRig(t, true)
	seedOtherForkAtSharedCommit(t, r)
	id := storedParentAbsence(t, r.CheckStatesRig, "pa", apitest.EachHeadH1, matrixParent)
	pushHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, eachHeadH2, "", time.Now().Add(time.Hour))
	var former bool
	if err := r.Database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from pull_request_former_heads f join pull_request_heads h using (repo, number)
		where f.repo = $1 and f.number = 71 and f.head_sha = $2 and h.head_sha = $3 and h.head_repo = $4)`,
		matrixParent, apitest.EachHeadH1, eachHeadH2, matrixThird).Scan(&former); err != nil || !former {
		t.Fatalf("control: #71 must be a former head of %s at %s and now at %s: found=%v err=%v", matrixThird, apitest.EachHeadH1, eachHeadH2, former, err)
	}
	control := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pa").PassStands
	if control.Answer != model.PassStandsYes || !slices.Contains(control.Results, id) {
		t.Fatalf("control: pa stands %+v, want its fallback %s to stand while both records prove absence", control, id)
	}

	r.records.set(siblingListenerRecord(matrixParent, parentAbsenceJob("failure")))
	check := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), "pa")
	if check.PassStands.Answer != model.PassStandsNo || slices.Contains(check.PassStands.Results, id) ||
		check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:912" {
		t.Errorf("pa stands %+v with CI %+v, want no on former #71's failed run 912", check.PassStands, check.CI)
	}
}

// Filtering by branches before choosing the writer's CI record makes it read the missing
// fork record. The named results read uses the installed parent's record, which proves absence.
func TestCIAbsenceWriterUsesTheSameParentRecordAsTheNamedResultsRead(t *testing.T) {
	t.Parallel()
	const check = "build"
	const attributes = apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `" branches="fix"`
	records := &parentAbsenceRecords{}
	records.set(parentAbsenceState(matrixParent))

	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock(check, attributes, "CI builds the fix branch."))
	options := testserver.TestServerOptions{Store: rig.Database}
	options.StagedCI, options.CiRecords = true, records
	route, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	r := &parentMatrixRig{CheckStatesRig: rig, route: route}
	r.seedParentHead(t, matrixShapes[0], matrixHolders[1])
	apitest.WriteHead(t, r.Database, matrixFork, 80, apitest.EachHeadH1, "open", r.Issue)
	r.Exec(t, `update pull_request_heads set head_ref = 'fix' where repo = $1 and number = 80`, matrixFork)

	stored := storedParentAbsence(t, rig, check, apitest.EachHeadH1, matrixFork)
	named := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), check)
	if named.PassStands.Answer != model.PassStandsYes || !slices.Contains(named.PassStands.Results, stored) {
		t.Fatalf("GET results?at=%s answers %+v with CI %+v, want yes on stored pass %s from %s#70",
			apitest.EachHeadH1, named.PassStands, named.CI, stored, matrixParent)
	}

	response := testserver.RecordResult(t, r.route, r.Issue, apitest.ResultBody(check, "pass", apitest.EachHeadH1, map[string]any{"role": "tester"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("POST results at %s: status=%d body=%s, want 201 using %s#70 as the named read does",
			apitest.EachHeadH1, response.Code, response.Body.String(), matrixParent)
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	var absent bool
	if err := r.Database.Pool.QueryRow(t.Context(),
		`select ci_absent from check_results where id = $1::uuid and commit_repo = $2`, id, matrixFork).
		Scan(&absent); err != nil || !absent {
		t.Fatalf("new result %s was not stored as CI-absent under %s: ci_absent=%t err=%v", id, matrixFork, absent, err)
	}
	if named := apitest.CheckOf(t, readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1), check); named.PassStands.Answer != model.PassStandsYes ||
		!slices.Contains(named.PassStands.Results, id) {
		t.Errorf("GET results?at=%s after POST answers %+v with CI %+v, want yes on newly written pass %s",
			apitest.EachHeadH1, named.PassStands, named.CI, id)
	}
}

// A counted failure in a second fork listener record can veto a fallback even when the
// preferred pull request's record proves the job absent.
func TestAForkListenerSiblingFailureVetoesCIAbsence(t *testing.T) {
	t.Parallel()
	const check = "unit"
	r := newForkListenerSiblingRig(t, check)
	control := r.recordFallbackOf(t, check)
	if control.Code != http.StatusCreated {
		t.Fatalf("with the job absent at %s#70 and no record at #71: status=%d body=%s, want 201",
			matrixFork, control.Code, control.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, control).Result.ID
	r.records.set(siblingListenerRecord(matrixFork, parentAbsenceJob("failure")))
	response := r.recordFallbackOf(t, check)
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
		t.Errorf("with counted failure 912 at %s#71: status=%d body=%s, want 409 CHECK_PROVED_BY_CI",
			matrixFork, response.Code, response.Body.String())
	}
	var count int
	if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from check_results
		where issue_key = $1 and check_artifact_id = $2::uuid and check_block_id = $3 and commit_sha = $4`,
		r.Issue, r.Verification, check, apitest.EachHeadH1).Scan(&count); err != nil || count != 1 {
		t.Errorf("stored result count is %d (err=%v), want only the original pass %s", count, err, id)
	}

	for _, read := range []struct {
		name    string
		results apitest.IssueResults
	}{
		{"without at", apitest.ReadResults(t, r.route, r.Issue)},
		{"with at", readResultsAt(t, r.route, r.Issue, apitest.EachHeadH1)},
	} {
		got := apitest.CheckOf(t, read.results, check)
		if got.PassStands.Answer != model.PassStandsNo || got.CI == nil || got.CI.State != model.CIStateFail || got.CI.Result != "ci-run:912" {
			t.Errorf("GET results %s answers %+v with CI %+v, want no on failed run 912", read.name, got.PassStands, got.CI)
		}
	}
}

func TestAPassingForkListenerSiblingLeavesTheCanonicalFallbackStanding(t *testing.T) {
	t.Parallel()
	const check = "unit"
	r := newForkListenerSiblingRig(t, check)
	response := r.recordFallbackOf(t, check)
	if response.Code != http.StatusCreated {
		t.Fatalf("with no record at %s#71: status=%d body=%s, want 201", matrixFork, response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	for _, sibling := range []string{"missing", "passing"} {
		if sibling == "passing" {
			r.records.set(siblingListenerRecord(matrixFork, parentAbsenceJob("success")))
		}
		ordinary, named := parentNamedStands(t, r, check)
		if named.Answer != model.PassStandsYes || !slices.Equal(named.Results, []string{id}) {
			t.Errorf("with a %s #71 record, named answer %+v must stand on %s from #70", sibling, named, id)
		}
		if ordinary.Answer != model.PassStandsYes || len(ordinary.Subjects) != 2 {
			t.Errorf("with a %s #71 record, ordinary answer %+v must have two passing subjects", sibling, ordinary)
		}
		for _, subject := range ordinary.Subjects {
			if subject.Answer != model.PassStandsYes || !slices.Equal(subject.Results, []string{id}) {
				t.Errorf("with a %s #71 record, ordinary subject %+v must stand on %s from #70", sibling, subject, id)
			}
		}
	}
}

func newForkListenerSiblingRig(t *testing.T, check string) *parentAbsenceRig {
	t.Helper()
	verification := apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs.")
	r := newParentAbsenceRigOf(t, true, verification, false, false)
	apitest.WriteHead(t, r.Database, matrixParent, 71, apitest.EachHeadH1, "open", "")
	r.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		r.Issue, "https://github.com/"+matrixParent+"/pull/71")
	r.Exec(t, `update pull_request_heads
		set head_ref = 'fix', head_repo = $1, head_repo_id = 4242, read_via = $1,
			checked_at = now() - (71 - number) * interval '1 second',
			event_at = now() - (71 - number) * interval '1 second'
		where repo = $2 and number in (70, 71)`, matrixFork, matrixParent)
	return r
}
