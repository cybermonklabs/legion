//go:build testhooks

package checks_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	namedCIMergedHead = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
	namedCIOpenHead   = "b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7"
	namedCIBareCommit = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
)

func TestACheckCIProvesReadAtANamedCommitAnswersFromTheRunsThere(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESNA", "acme/widgets", "A check CI proves read at a merged head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	apitest.WriteHead(t, database, "acme/widgets", 70, namedCIMergedHead, "merged", issue.Key)
	apitest.WriteHead(t, database, "acme/widgets", 71, namedCIOpenHead, "open", issue.Key)
	github.Deliver(t, "acme/widgets", namedCIMergedHead, apitest.CompletedRun(61, "go-checks", "success"))

	atMerged := func(t *testing.T, what string) {
		t.Helper()
		c1 := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, namedCIMergedHead), "c1")
		stands := c1.PassStands
		if stands.Answer != model.PassStandsYes || stands.Reason != "" || !slices.Equal(stands.Roles, []string{"ci"}) ||
			!slices.Equal(stands.Results, []string{"ci-run:61"}) || stands.Commit != namedCIMergedHead {
			t.Fatalf("%s: c1 at A reads %+v, want yes from ci with ci-run:61 at %s", what, stands, namedCIMergedHead)
		}
		if c1.CI == nil || c1.CI.State != model.CIStatePass || c1.CI.Commit != namedCIMergedHead || c1.CI.Repo != "acme/widgets" || c1.CI.Result != "ci-run:61" {
			t.Fatalf("%s: c1's ci at A is %+v, want the pass of ci-run:61 read at %s in acme/widgets", what, c1.CI, namedCIMergedHead)
		}
		github.requireNoCIRead(t, what+": the read at A")
	}

	subjects := ciEachHeadRead(t, handler, issue.Key)
	ciEachHeadWants(t, "B unread, read with no commit", subjects, namedCIOpenHead, "unknown", "read_failed")
	if subject, named := subjects[namedCIMergedHead]; named {
		t.Fatalf("a read naming no commit names a subject at A, %+v, want none: A is no head it selects", subject)
	}
	github.requireNoCIRead(t, "a read naming no commit")
	atMerged(t, "B unread")

	github.Deliver(t, "acme/widgets", namedCIOpenHead, apitest.CompletedRun(62, "go-checks", "failure"))
	ciEachHeadWants(t, "B failed, read with no commit", ciEachHeadRead(t, handler, issue.Key), namedCIOpenHead, "no", "fail")
	atMerged(t, "B failed")

	github.Deliver(t, "acme/widgets", namedCIOpenHead, apitest.CompletedRun(64, "go-checks", "success"))

	t.Run("a named commit that heads no pull request", func(t *testing.T) {
		ciEachHeadWants(t, "B passed, read with no commit", ciEachHeadRead(t, handler, issue.Key), namedCIOpenHead, "yes", "")
		github.Deliver(t, "acme/widgets", namedCIBareCommit, apitest.CompletedRun(65, "go-checks", "success"))
		c1 := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, namedCIBareCommit), "c1")
		if stands := c1.PassStands; stands.Answer != model.PassStandsNo || stands.Reason != model.PassStandsReasonNoResult || len(stands.Results) != 0 {
			t.Fatalf("c1 at C, a commit no pull request heads, reads %+v beside B's pass, want no/no_result", stands)
		}
		if c1.CI == nil || c1.CI.State != model.CIStateNoResult || c1.CI.Case != core.CiCaseNotDerivedAtForTest || c1.CI.Commit != namedCIBareCommit {
			t.Fatalf("c1's ci at C is %+v, want not_derived_at at %s: Dispatch reads no run at a commit that heads no pull request", c1.CI, namedCIBareCommit)
		}
		github.requireNoCIRead(t, "the read at C")
	})

	t.Run("a named commit that is a head the read selects", func(t *testing.T) {
		stands := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, namedCIOpenHead), "c1").PassStands
		if stands.Answer != model.PassStandsYes || !slices.Equal(stands.Results, []string{"ci-run:64"}) || stands.Commit != namedCIOpenHead {
			t.Fatalf("c1 at B reads %+v, want yes with ci-run:64 at %s", stands, namedCIOpenHead)
		}
		github.requireNoCIRead(t, "the read at B, a head it selects")
	})

	t.Run("a fail at the named commit", func(t *testing.T) {
		github.Deliver(t, "acme/widgets", namedCIMergedHead, apitest.CompletedRun(63, "go-checks", "failure"))
		stands := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, namedCIMergedHead), "c1").PassStands
		if stands.Answer != model.PassStandsNo || stands.Reason != model.PassStandsReasonFail ||
			!slices.Equal(stands.Results, []string{"ci-run:63"}) || stands.Commit != namedCIMergedHead {
			t.Fatalf("c1 at A, whose run failed, reads %+v, want no/fail with ci-run:63 at %s", stands, namedCIMergedHead)
		}
	})
}

const namedCISharedHead = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"

func TestEachRepositoryWhosePullRequestHeadsANamedCommitIsReadThere(t *testing.T) {
	t.Parallel()
	passAndFail := displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonPassAndFail,
		Results: []string{"ci-run:81", "ci-run:82"}, Commit: namedCISharedHead}
	for _, each := range []struct {
		name, project, widgets, infra string
		verdicts                      map[string]string
		want                          displaymodel.CheckPassStands
	}{
		{name: "an open head beside a merged one", project: "RESNB", widgets: "open", infra: "failure",
			verdicts: map[string]string{"ci-run:81": "pass", "ci-run:82": "fail"}, want: passAndFail},
		{name: "two merged heads beside an open one at another commit", project: "RESNC", widgets: "merged", infra: "failure",
			verdicts: map[string]string{"ci-run:81": "pass", "ci-run:82": "fail"}, want: passAndFail},
		{name: "a pass beside a head the record holds no row of", project: "RESNE", widgets: "open",
			verdicts: map[string]string{"ci-run:81": "pass"},
			want:     displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			github := newCIEachHeadGitHub()
			handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
			issue := testserver.IssueInRepository(t, handler, each.project, "acme/widgets", "A named commit two repositories head")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
			apitest.WriteHead(t, database, "acme/widgets", 70, namedCISharedHead, each.widgets, issue.Key)
			apitest.WriteHead(t, database, "acme/infra", 9, namedCISharedHead, "merged", issue.Key)
			if each.widgets == "merged" {
				apitest.WriteHead(t, database, "acme/widgets", 71, namedCIOpenHead, "open", issue.Key)
				github.Deliver(t, "acme/widgets", namedCIOpenHead, apitest.CompletedRun(83, "go-checks", "success"))
			}
			github.Deliver(t, "acme/widgets", namedCISharedHead, apitest.CompletedRun(81, "go-checks", "success"))
			if each.infra != "" {
				github.Deliver(t, "acme/infra", namedCISharedHead, apitest.CompletedRun(82, "go-checks", each.infra))
			}

			c1 := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, namedCISharedHead), "c1")
			github.requireNoCIRead(t, "the read at S")
			if ci := c1.CI; each.widgets == "open" && (ci == nil || ci.State != model.CIStatePass || ci.Repo != "acme/widgets" || ci.Result != "ci-run:81") {
				t.Fatalf("c1's ci at S is %+v, want the pass of ci-run:81 read in acme/widgets, the first head at S", ci)
			}
			verdicts := map[string]string{}
			for _, result := range c1.Results {
				if result.CommitSHA == namedCISharedHead {
					verdicts[result.ID] = result.Verdict
				}
			}
			if !maps.Equal(verdicts, each.verdicts) {
				t.Fatalf("c1 holds the results %v at S, want %v", verdicts, each.verdicts)
			}
			if stands := c1.PassStands; stands.Answer != each.want.Answer || stands.Reason != each.want.Reason ||
				!slices.Equal(stands.Results, each.want.Results) || stands.Commit != each.want.Commit {
				t.Fatalf("c1 at S reads %+v, want %s for %s, naming %v at %q", stands, each.want.Answer, each.want.Reason, each.want.Results, each.want.Commit)
			}
			if want := each.want.Reason == model.PassStandsReasonReadFailed; c1.CIUnread != want {
				t.Errorf("c1 at S reads ci_unread %t, want %t", c1.CIUnread, want)
			}
		})
	}
}

const namedCILinkedHead = "e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7"

func TestANamedCommitOnlyALinkedMergedPullRequestHeadsIsReadThere(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESND", "acme/widgets", "A check CI proves read at a linked merged head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	apitest.LinkPullRequests(t, handler, issue.Key, "https://github.com/acme/infra/pull/9")
	apitest.WriteHead(t, database, "acme/infra", 9, namedCILinkedHead, "merged", "")
	github.Deliver(t, "acme/infra", namedCILinkedHead, apitest.CompletedRun(84, "go-checks", "success"))
	github.Deliver(t, "acme/widgets", namedCILinkedHead, apitest.CompletedRun(85, "go-checks", "failure"))

	c1 := apitest.CheckOf(t, readResultsAt(t, handler, issue.Key, namedCILinkedHead), "c1")
	if c1.CI == nil || c1.CI.State != model.CIStatePass || c1.CI.Commit != namedCILinkedHead || c1.CI.Repo != "acme/infra" || c1.CI.Result != "ci-run:84" {
		t.Fatalf("c1's ci at L is %+v, want the pass of ci-run:84 read at %s in acme/infra, never no_head", c1.CI, namedCILinkedHead)
	}
	if stands := c1.PassStands; stands.Answer != model.PassStandsYes || !slices.Equal(stands.Roles, []string{"ci"}) ||
		!slices.Equal(stands.Results, []string{"ci-run:84"}) || stands.Commit != namedCILinkedHead {
		t.Fatalf("c1 at L reads %+v, want yes from ci with ci-run:84 at %s", stands, namedCILinkedHead)
	}
	github.requireNoCIRead(t, "the read at L")
}

func TestANamedHeadKeepsEachCIRepositorysUnorderedMergeCausesSeparate(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "own scope first", true: "linked scope first"}[reverse], func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, "SCOPE", nil)
				checks := []string{
					apitest.CiCheckBlock("own", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="go-test" ci_repo="`+parityRepo+`"`),
					apitest.CiCheckBlock("linked", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="go-test" ci_repo="`+parityLinkedRepo+`"`),
				}
				if reverse {
					slices.Reverse(checks)
				}
				rig.Upload(t, checks[0]+"\n"+checks[1])
				for _, row := range []struct {
					repo   string
					number int
					head   string
				}{
					{parityRepo, 61, apitest.HeadCommit}, {parityRepo, 62, unheadedCommit},
					{parityLinkedRepo, 71, apitest.NewHeadCommit}, {parityLinkedRepo, 72, pastHeadCommit},
				} {
					storeIssueMerge(t, rig.stack.rig.Database, row.repo, rig.issue,
						issueMerge{row.number, row.head, "work", "main", row.head, true, false, 0})
				}
				if _, err := rig.stack.rig.Database.Pool.Exec(t.Context(), `update pull_request_heads
					set merged_at = null where (repo = $1 and number = 62) or (repo = $2 and number = 72)`,
					parityRepo, parityLinkedRepo); err != nil {
					t.Fatal(err)
				}
				mark := rig.logged.Len()
				read, _ := rig.ReadAt(t, caller, unheadedCommit, "the named-head read of two independently unordered scopes")
				lines := logtest.JSONLines(t, rig.logged.String()[mark:])
				id := rig.logID(t, lines)
				for _, check := range []string{"own", "linked"} {
					if ci := apitest.CheckOf(t, read, check).CI; ci == nil || ci.State != model.CIStateUnread || ci.Case != core.CiCaseReadFailedForTest {
						t.Errorf("%s CI is %+v, want unread for read_failed", check, ci)
					}
				}
				wantCauseOnceFor(t, lines, id, causeWant{dependencyMergedPull,
					map[string]any{"repo": parityRepo, "number": float64(62)}, noMergeTimeCause}, "own")
				wantCauseOnceFor(t, lines, id, causeWant{dependencyMergedPull,
					map[string]any{"repo": parityLinkedRepo, "number": float64(72)}, noMergeTimeCause}, "linked")
			})
		})
	}
}
