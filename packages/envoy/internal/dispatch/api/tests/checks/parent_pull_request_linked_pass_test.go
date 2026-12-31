//go:build testhooks

// An issue that resolves to a repository other than the parent, and explicitly links the installed
// parent's open pull request whose head is the fork's commit: the results writer records an
// ordinary pass there under the link (headRepositoryOther), commit_repo the parent, and main counted
// that pass at the parent's pull request in every reader, since main named the head of a row with
// no read_via by the parent. The results route, the check states settler and the merge gate count
// it there still (review of d975b356, finding 1), whether the check's ci_repo names the parent or
// the check has none.
//
// This file uses main's test surface alone (ef9cbf33), so the same test reads main's answers: each
// helper it calls is declared on main, and each name it declares is new on both trees.
package checks_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	linkedPassFork   = "acme/widgets"
	linkedPassParent = "acme-upstream/widgets"
	linkedPassThird  = "acme/third"
	linkedPassOther  = "acme/gadgets"
)

// linkedPassChecks holds lp, whose ci_repo names the parent (finding 1); ln, with no ci_repo; and two
// controls: lf, whose ci_repo names the parent, whose pass names the fork (review round 1, finding
// 4), and lo, with no ci_repo, whose pass names a repository of neither the pull request nor the
// issue.
var linkedPassChecks = apitest.CheckStatesBlock("lp", apitest.CiCheckOrdinary+` ci_repo="`+linkedPassParent+`"`, "The tester reads the parent's change.") + "\n" +
	apitest.CheckStatesBlock("ln", apitest.CiCheckOrdinary, "The tester reads the change.") + "\n" +
	apitest.CheckStatesBlock("lf", apitest.CiCheckOrdinary+` ci_repo="`+linkedPassParent+`"`, "The tester reads the parent's change again.") + "\n" +
	apitest.CheckStatesBlock("lo", apitest.CiCheckOrdinary, "The tester reads the change again.")

// linkedPassRig is a check states rig whose issue resolves to a repository other than the parent and
// links the parent's #70, open at eachHeadH1 (linkedPassHead). route is a server that holds GitHub,
// so the results writer resolves a result's commit repository there; passes is the id of the
// tester's pass of lp and of ln, each written through it.
type linkedPassRig struct {
	*testserver.CheckStatesRig
	route  http.Handler
	passes map[string]string
}

func newLinkedPassRig(t *testing.T, issueRepo string) *linkedPassRig {
	t.Helper()
	rig := testserver.NewCheckStatesRig(t, linkedPassChecks)
	testserver.SetDefaultRepository(t, rig.Handler, apitest.CiJobProject, issueRepo)
	rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		rig.Issue, "https://github.com/"+linkedPassParent+"/pull/70")
	linkedPassHead(t, rig, 70, "")
	r := &linkedPassRig{CheckStatesRig: rig, route: newRouteServer(t, rig), passes: map[string]string{}}
	for _, check := range []string{"lp", "ln"} {
		r.passes[check] = testserver.EachHeadResult(t, r.route, rig.Issue, check, "tester", "pass", apitest.EachHeadH1)
	}
	storedResult(t, rig, "lf", "tester", "pass", apitest.EachHeadH1, linkedPassFork)
	storedResult(t, rig, "lo", "tester", "pass", apitest.EachHeadH1, linkedPassOther)
	return r
}

// linkedPassHead stores the parent's pull request number, open at eachHeadH1, credited to issue (""
// for none), with read_via null: the row of a parent the App is installed on. Where the schema holds
// the head's repository (pull_request_heads.head_repo, which this branch adds), the row names the
// fork there, as this branch's writers store an installed parent's row from GitHub's head.repo.
// Main's schema has no such column, and main's writers store the same row without it.
func linkedPassHead(t *testing.T, rig *testserver.CheckStatesRig, number int, issue string) {
	t.Helper()
	apitest.WriteHead(t, rig.Database, linkedPassParent, number, apitest.EachHeadH1, "open", issue)
	var holdsHeadRepo bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from pg_catalog.pg_attribute
		where attrelid = 'pull_request_heads'::regclass and attname = 'head_repo' and not attisdropped)`).Scan(&holdsHeadRepo); err != nil {
		t.Fatalf("read whether pull_request_heads holds head_repo: %v", err)
	}
	if !holdsHeadRepo {
		t.Logf("pull_request_heads holds no head_repo: %s#%d is the row of main's writers", linkedPassParent, number)
		return
	}
	rig.Exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = $3`,
		linkedPassFork, linkedPassParent, number)
}

// linkedPassState is the one state the settler publishes of check at eachHeadH1, and the repository
// it publishes it at: the fork on this branch, which names the head by its commit repository, and
// the parent on main. held is false where it publishes none, or more than one.
func linkedPassState(t *testing.T, r *linkedPassRig, check string) (repo string, state stateAt, held bool) {
	t.Helper()
	return linkedPassStateAt(t, r, check, apitest.EachHeadH1)
}

// linkedPassStateAt is linkedPassState at head.
func linkedPassStateAt(t *testing.T, r *linkedPassRig, check, head string) (repo string, state stateAt, held bool) {
	t.Helper()
	rows, err := r.Database.Pool.Query(t.Context(), `select repo, state, reason, roles, ci_case from check_states
		where issue_key = $1 and head_sha = $2 and check_block_id = $3`, r.Issue, head, check)
	if err != nil {
		t.Fatalf("read the published states of %s at %.7s: %v", check, head, err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		if err := rows.Scan(&repo, &state.state, &state.reason, &state.roles, &state.ciCase); err != nil {
			t.Fatalf("read the published states of %s at %.7s: %v", check, head, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the published states of %s at %.7s: %v", check, head, err)
	}
	return repo, state, count == 1
}

// TestAnOrdinaryPassTheWriterRecordsAtALinkedInstalledParentsHeadStandsAtEveryReader: the tester's
// pass of lp (ci_repo the parent) and of ln (no ci_repo), written through the results writer at the
// head of the installed parent's pull request the issue links, is stored with commit_repo the
// parent, and stands at the parent's #70 in the results route's read naming no commit and its read
// at the head (?at=), in the state the settler publishes at the head, and at the merge gate's read
// of #70, as on main. The issue resolves to the fork, or to a third repository.
//
// Controls: lf's pass, naming the fork under a ci_repo of the parent, stands at none of the four
// (review round 1, finding 4); lo's pass, naming another repository, stands at neither the route's
// read naming no commit nor the published state. The gate's answer for lo, and for a row of the
// parent the issue does not link at the same head, is this branch's alone (main's gate counted any
// result at its commit): parent_pull_request_linked_pass_gate_test.go.
//
// Mutants: the route's read naming no commit compares the pass with the fork alone
// (M-LinkedRouteDrops), the settler does (M-LinkedSettlerDrops), the gate does (M-LinkedGateDrops),
// or the predicate takes a pass naming any repository (M-LinkedAnyCommitRepo).
func TestAnOrdinaryPassTheWriterRecordsAtALinkedInstalledParentsHeadStandsAtEveryReader(t *testing.T) {
	t.Parallel()
	for _, issueRepo := range []string{linkedPassFork, linkedPassThird} {
		t.Run("the issue resolves to "+issueRepo, func(t *testing.T) {
			t.Parallel()
			r := newLinkedPassRig(t, issueRepo)
			for check, id := range r.passes {
				stored := "none"
				if repo := apitest.StoredCommitRepo(t, r.Database, displaymodel.CheckResult{ID: id}); repo != nil {
					stored = *repo
				}
				if !strings.EqualFold(stored, linkedPassParent) {
					t.Fatalf("the writer stored %s's pass %s with commit_repo %s, want %s: the issue links the parent's pull request at the head",
						check, id, stored, linkedPassParent)
				}
			}
			r.Owe(t, r.Issue)
			testserver.SettleOwed(t, r.CheckStatesRig)
			gate, err := apiMoveDelivery.NewGateReader(*api.ServerDepsForTest(r.Served), nil).ResultsAt(t.Context(), r.Issue, apitest.EachHeadH1, linkedPassParent, "main", 70)
			if err != nil || !gate.Read {
				t.Fatalf("the gate's read of %s#70 at %.7s: %+v, %v; want read results", linkedPassParent, apitest.EachHeadH1, gate, err)
			}
			for _, tc := range []struct {
				check  string
				stands bool
			}{{"lp", true}, {"ln", true}, {"lf", false}, {"lo", false}} {
				unnamed := apitest.EachHeadRead(t, r.route, r.Issue, tc.check, "")
				subject := apitest.EachHeadAt(t, unnamed, apitest.EachHeadH1)
				number := 0
				if subject.Basis.PullRequest != nil {
					number = *subject.Basis.PullRequest
				}
				if !strings.EqualFold(subject.Basis.Repo, linkedPassParent) || number != 70 {
					t.Errorf("%s: the route's subject at %.7s is %s#%d, want %s#70", tc.check, apitest.EachHeadH1, subject.Basis.Repo, number, linkedPassParent)
				}
				repo, published, held := linkedPassState(t, r, tc.check)
				if !tc.stands {
					if unnamed.PassStands.Answer != "no" || subject.Answer != "no" || subject.Reason != "no_result" {
						t.Errorf("control %s: the route's read naming no commit answers %q, the subject %q/%q; want no for no_result",
							tc.check, unnamed.PassStands.Answer, subject.Answer, subject.Reason)
					}
					if !held || !published.same(routeNoResult) {
						t.Errorf("control %s: the settler publishes %s at %s (held %v), want %s", tc.check, published, repo, held, routeNoResult)
					}
					continue
				}
				id := r.passes[tc.check]
				if unnamed.PassStands.Answer != "yes" || subject.Answer != "yes" || !slices.Contains(subject.Results, id) {
					t.Errorf("%s: the route's read naming no commit answers %q, the subject %q with results %v; want the pass %s standing at %s#70",
						tc.check, unnamed.PassStands.Answer, subject.Answer, subject.Results, id, linkedPassParent)
				}
				if named := apitest.EachHeadRead(t, r.route, r.Issue, tc.check, apitest.EachHeadH1); named.PassStands.Answer != "yes" {
					t.Errorf("%s: the route's read at %.7s answers %q, want yes", tc.check, apitest.EachHeadH1, named.PassStands.Answer)
				}
				if !held || !published.same(routeYes) {
					t.Errorf("%s: the settler publishes %s at %s (held %v), want %s", tc.check, published, repo, held, routeYes)
				}
				if slices.Contains(gate.Failing, tc.check) {
					t.Errorf("%s: the gate lists it failing at %s#70 (%v), want the pass standing", tc.check, linkedPassParent, gate.Failing)
				}
			}
			if named := apitest.EachHeadRead(t, r.route, r.Issue, "lf", apitest.EachHeadH1); named.PassStands.Answer != "no" {
				t.Errorf("control lf: the route's read at %.7s answers %q, want no", apitest.EachHeadH1, named.PassStands.Answer)
			}
			if !slices.Contains(gate.Failing, "lf") {
				t.Errorf("control lf: the gate does not list it failing at %s#70 (%v), want its pass naming the fork standing nowhere", linkedPassParent, gate.Failing)
			}
		})
	}
}

// TestAnOrdinaryLinkedPassKeepsItsStandingAtTheFormerHeadOfTheLinkedParentsPullRequest: the parent's
// #70, which the issue links, moves from eachHeadH1 to eachHeadH2 while it stays open. The state the
// settler publishes at eachHeadH1, now a former head of #70, keeps the tester's pass of lp (ci_repo
// the parent) and of ln (no ci_repo) that the results writer recorded there under the link, as on
// main, whose former subject is the parent at eachHeadH1 (review of 49e9b5cf, finding 4). At
// eachHeadH2 neither pass stands, until the tester records one there.
//
// Controls: lf's pass naming the fork under a ci_repo of the parent and lo's naming another
// repository stand at neither head; lp's own pass at eachHeadH2 stands there.
//
// Mutant: the former head's state compares the pass with the fork alone (M-LinkedFormerDrops).
func TestAnOrdinaryLinkedPassKeepsItsStandingAtTheFormerHeadOfTheLinkedParentsPullRequest(t *testing.T) {
	t.Parallel()
	for _, issueRepo := range []string{linkedPassFork, linkedPassThird} {
		t.Run("the issue resolves to "+issueRepo, func(t *testing.T) {
			t.Parallel()
			r := newLinkedPassRig(t, issueRepo)
			apitest.WriteHead(t, r.Database, linkedPassParent, 70, eachHeadH2, "open", "")
			r.Exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`,
				linkedPassParent, apitest.EachHeadH1)
			r.Owe(t, r.Issue)
			testserver.SettleOwed(t, r.CheckStatesRig)
			want := func(stage, check, head string, state stateAt) {
				t.Helper()
				if repo, got, held := linkedPassStateAt(t, r, check, head); !held || !got.same(state) {
					t.Errorf("%s: the settler publishes %s at %.7s as %s at %s (held %v), want %s", stage, check, head, got, repo, held, state)
				}
			}
			for check, stands := range map[string]bool{"lp": true, "ln": true, "lf": false, "lo": false} {
				state := routeNoResult
				if stands {
					state = routeYes
				}
				want("after the move", check, apitest.EachHeadH1, state)
				want("after the move", check, eachHeadH2, routeNoResult)
			}
			testserver.EachHeadResult(t, r.route, r.Issue, "lp", "tester", "pass", eachHeadH2)
			r.Owe(t, r.Issue)
			testserver.SettleOwed(t, r.CheckStatesRig)
			want("control, lp's own pass at the new head", "lp", eachHeadH2, routeYes)
			want("lp's pass at the new head", "lp", apitest.EachHeadH1, routeYes)
			want("lp's pass at the new head", "ln", eachHeadH2, routeNoResult)
		})
	}
}

// linkedPassStandsAt is whether any state the settler publishes of check at head is yes, whatever
// repository it publishes it at: the parent on main, which names a former head of the parent's pull
// request by the parent, and the fork on this branch. The reads is how many states it publishes.
func linkedPassStandsAt(t *testing.T, r *linkedPassRig, check, head string) (stands bool, reads int) {
	t.Helper()
	rows, err := r.Database.Pool.Query(t.Context(), `select state from check_states
		where issue_key = $1 and head_sha = $2 and check_block_id = $3`, r.Issue, head, check)
	if err != nil {
		t.Fatalf("read the published states of %s at %.7s: %v", check, head, err)
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			t.Fatalf("read the published states of %s at %.7s: %v", check, head, err)
		}
		reads++
		stands = stands || state == "yes"
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the published states of %s at %.7s: %v", check, head, err)
	}
	return stands, reads
}

// TestAForksOwnPullRequestAtTheSameCommitKeepsTheLinkedParentsFormerPassPublished: the parent's #70,
// which the issue links, moves from eachHeadH1 to eachHeadH2, and the fork opens its own #90 at
// eachHeadH1, attributed to the issue. The tester's pass of lp (ci_repo the parent) and of ln (no
// ci_repo), recorded at eachHeadH1 under the link, still stands in a published state at eachHeadH1,
// as on main, which keeps a former subject of the parent's pull request beside the fork's current
// one (review of 0b0561a4, blocker 3). The fork's own row at the same commit is no reason to drop
// it.
//
// Controls: lf's pass naming the fork under a ci_repo of the parent, and lo's naming another
// repository, stand in no published state at eachHeadH1; every check publishes at least one state
// there.
//
// Mutant: the former subject of a parent's pull request is dropped where a current row holds its
// commit (M-FormerSubjectMaskedByCurrent).
func TestAForksOwnPullRequestAtTheSameCommitKeepsTheLinkedParentsFormerPassPublished(t *testing.T) {
	t.Parallel()
	for _, issueRepo := range []string{linkedPassFork, linkedPassThird} {
		t.Run("the issue resolves to "+issueRepo, func(t *testing.T) {
			t.Parallel()
			r := newLinkedPassRig(t, issueRepo)
			apitest.WriteHead(t, r.Database, linkedPassParent, 70, eachHeadH2, "open", "")
			r.Exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`,
				linkedPassParent, apitest.EachHeadH1)
			apitest.WriteHead(t, r.Database, linkedPassFork, 90, apitest.EachHeadH1, "open", r.Issue)
			r.Owe(t, r.Issue)
			testserver.SettleOwed(t, r.CheckStatesRig)
			for check, want := range map[string]bool{"lp": true, "ln": true, "lf": false, "lo": false} {
				stands, reads := linkedPassStandsAt(t, r, check, apitest.EachHeadH1)
				switch {
				case reads == 0:
					t.Errorf("%s: the settler publishes no state at %.7s, want one at the fork's #90 or the parent's former head", check, apitest.EachHeadH1)
				case stands != want:
					t.Errorf("%s: the pass stands %v in the %d states the settler publishes at %.7s, want %v", check, stands, reads, apitest.EachHeadH1, want)
				}
			}
		})
	}
}
