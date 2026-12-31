//go:build testhooks

package ciresults_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/checkstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	finalHead = "3333333333333333333333333333333333333333"
)

func requireBranchCheck(t *testing.T, phase string, check displaymodel.CheckBlock, bases, subjects []string, answer, reason string) {
	t.Helper()
	var compared, tested []string
	for _, basis := range check.ComparedWith {
		compared = append(compared, basis.Commit)
	}
	for _, subject := range check.PassStands.Subjects {
		tested = append(tested, subject.Basis.Commit)
	}
	slices.Sort(compared)
	slices.Sort(tested)
	if !slices.Equal(compared, bases) || !slices.Equal(tested, subjects) || check.ComparedNothing != reason ||
		check.PassStands.Answer != answer || check.PassStands.Reason != reason {
		t.Errorf("%s, check %s: compared %v (%q), subjects %+v, pass_stands %q (%q); want compared %v (%q), subjects at %v, pass_stands %q (%q)",
			phase, check.BlockID, compared, check.ComparedNothing, check.PassStands.Subjects, check.PassStands.Answer, check.PassStands.Reason, bases, reason, subjects, answer, reason)
	}
}

func TestACheckOfAPartIsComparedWithTheHeadsOfItsBranches(t *testing.T) {
	t.Parallel()
	text := apitest.CiCheckBlock("part", `branches="`+checkstest.PartRef+`"`) + "\n" + apitest.CiCheckBlock("whole", "")
	rig := testserver.NewCheckStatesRig(t, text)
	heads := apitest.HeadRuleRig{Database: rig.Database, Issue: rig.Issue}
	checkstest.WriteBranchCheckHead(t, heads, 1, checkstest.PartRef, checkstest.CiJobCommit, nil)
	checkstest.WriteBranchCheckHead(t, heads, 2, checkstest.WholeIssueRef, ciJobHead, nil)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "part", "tester", "pass", checkstest.CiJobCommit)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "whole", "tester", "pass", ciJobHead)
	events := testserver.SettleOwed(t, rig)

	partCommits := []string{checkstest.CiJobCommit}
	wholeHead := []string{ciJobHead}
	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "both pull requests open", apitest.CheckOf(t, read, "part"), partCommits, partCommits, "yes", "")
	requireBranchCheck(t, "both pull requests open", apitest.CheckOf(t, read, "whole"), wholeHead, wholeHead, "yes", "")
	for _, want := range []struct{ check, head, otherHead string }{
		{"part", checkstest.CiJobCommit, ciJobHead},
		{"whole", ciJobHead, checkstest.CiJobCommit},
	} {
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, want.head, want.check); !held || row.State != model.PassStandsYes {
			t.Errorf("both pull requests open: %s at %s has state %q (present %t), want yes", want.check, want.head, row.State, held)
		}
		if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, want.otherHead, want.check); held {
			t.Errorf("both pull requests open: %s at %s has state %q/%q, want no state", want.check, want.otherHead, row.State, row.Reason)
		}
	}
	t.Run("state events while both pull requests are open", func(t *testing.T) {
		states := slices.DeleteFunc(events, func(event apitest.CheckStatesEvent) bool { return event.Check() == "" })
		checkstest.WantEventSet(t, "the two passes", states,
			apitest.StateWant{Check: "part", Head: checkstest.CiJobCommit, State: "yes", Reason: ""}, apitest.StateWant{Check: "whole", Head: ciJobHead, State: "yes", Reason: ""})
		for _, event := range states {
			if event.Issue != rig.Issue || event.Payload.Repo != apitest.CiJobRepository {
				t.Errorf("state event %s, want issue %s in %s", event.Line(), rig.Issue, apitest.CiJobRepository)
			}
		}
	})

	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	checkstest.WriteBranchCheckHead(t, heads, 1, checkstest.PartRef, checkstest.CiJobCommit, &partMerged)
	read = apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "part merged", apitest.CheckOf(t, read, "part"), partCommits, partCommits, "yes", "")
	requireBranchCheck(t, "part merged", apitest.CheckOf(t, read, "whole"), wholeHead, wholeHead, "yes", "")

	wholeMerged := partMerged.Add(time.Hour)
	checkstest.WriteBranchCheckHead(t, heads, 2, checkstest.WholeIssueRef, finalHead, &wholeMerged)
	read = apitest.ReadResults(t, rig.Handler, rig.Issue)
	for _, want := range []struct {
		check, head, answer, reason string
		number                      int
	}{
		{"part", checkstest.CiJobCommit, model.PassStandsYes, "", 1},
		{"whole", finalHead, model.PassStandsNo, model.PassSubjectReasonNoResult, 2},
	} {
		check := apitest.CheckOf(t, read, want.check)
		bases, subjects := check.ComparedWith, check.PassStands.Subjects
		if len(bases) != 1 || bases[0].Commit != want.head || !bases[0].Merged ||
			bases[0].PullRequest == nil || *bases[0].PullRequest != want.number ||
			len(subjects) != 1 || subjects[0].Basis.Commit != want.head || !subjects[0].Basis.Merged ||
			subjects[0].Basis.PullRequest == nil || *subjects[0].Basis.PullRequest != want.number ||
			subjects[0].Answer != want.answer || subjects[0].Reason != want.reason {
			t.Errorf("both merged without a new result: %s compares with %+v and has subjects %+v, want only merged pull request #%d at %s with %q/%q",
				want.check, bases, subjects, want.number, want.head, want.answer, want.reason)
		}
	}

	t.Run("a fresh pass at the whole pull request's final head", func(t *testing.T) {
		testserver.RecordStored(t, rig.Handler, rig.Issue, "whole", finalHead)
		read := apitest.ReadResults(t, rig.Handler, rig.Issue)
		requireBranchCheck(t, "both pull requests merged", apitest.CheckOf(t, read, "part"), partCommits, partCommits, "yes", "")
		whole := apitest.CheckOf(t, read, "whole")
		requireBranchCheck(t, "both pull requests merged", whole, []string{finalHead}, []string{finalHead}, "yes", "")
		if len(whole.PassStands.Subjects) == 1 && whole.PassStands.Subjects[0].Answer != model.PassStandsYes {
			t.Errorf("whole's final head answer = %q, want yes", whole.PassStands.Subjects[0].Answer)
		}
	})

	t.Run("repository-qualified branches", checkQualifiedBranchesAcrossRepositories)
}

func TestResultsKeepAKnownForkOffTheTargetsBranches(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	text := apitest.CiCheckBlock("p1", `branches="`+checkstest.PartRef+`"`) + "\n" + apitest.CiCheckBlock("w1", "")
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	checkstest.WriteBranchCheckHead(t, rig, 1, checkstest.PartRef, checkstest.CiJobCommit, nil)
	checkstest.WriteBranchCheckHead(t, rig, 2, checkstest.PartRef, ciJobHead, nil)
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $1, false from pull_request_heads where repo = $2 and number = 2`,
		rig.Issue, apitest.CiJobRepository); err != nil {
		t.Fatal(err)
	}
	testserver.RecordStored(t, rig.Handler, rig.Issue, "p1", checkstest.CiJobCommit)
	testserver.RecordStored(t, rig.Handler, rig.Issue, "w1", ciJobHead)

	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "in-repo", apitest.CheckOf(t, read, "p1"), []string{checkstest.CiJobCommit}, []string{checkstest.CiJobCommit}, "yes", "")
	requireBranchCheck(t, "fork", apitest.CheckOf(t, read, "w1"), []string{ciJobHead}, []string{ciJobHead}, "yes", "")
}

func TestACheckThatNamesNoBranchComparesWithThePullRequestsOnUnnamedBranches(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	text := apitest.CiCheckBlock("part", `branches="`+checkstest.PartRef+`"`) + "\n" + apitest.CiCheckBlock("whole", "")
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	checkstest.WriteBranchCheckHead(t, rig, 1, checkstest.PartRef, checkstest.CiJobCommit, nil)
	checkstest.WriteBranchCheckHead(t, rig, 2, checkstest.WholeIssueRef, ciJobHead, nil)
	checkstest.WriteBranchCheckHead(t, rig, 3, "legion/ACME-1-other", checkstest.EachHeadH3, nil)
	testserver.RecordStored(t, rig.Handler, rig.Issue, "whole", ciJobHead)
	testserver.RecordStored(t, rig.Handler, rig.Issue, "whole", checkstest.EachHeadH3)

	unnamed := []string{checkstest.EachHeadH3, ciJobHead}
	slices.Sort(unnamed)
	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "all open", apitest.CheckOf(t, read, "whole"), unnamed, unnamed, "yes", "")

	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	checkstest.WriteBranchCheckHead(t, rig, 1, checkstest.PartRef, checkstest.CiJobCommit, &partMerged)
	read = apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "named branch merged", apitest.CheckOf(t, read, "whole"), unnamed, unnamed, "yes", "")

	wholeMerged := partMerged.Add(time.Hour)
	checkstest.WriteBranchCheckHead(t, rig, 2, checkstest.WholeIssueRef, ciJobHead, &wholeMerged)
	read = apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "one unnamed branch merged", apitest.CheckOf(t, read, "whole"), unnamed, []string{checkstest.EachHeadH3}, "yes", "")
}

func TestACheckThatNamesNoBranchWhosePullRequestsAreAllOnNamedBranchesComparesWithNothing(t *testing.T) {
	t.Parallel()
	text := apitest.CiCheckBlock("part", `branches="`+checkstest.PartRef+`"`) + "\n" + apitest.CiCheckBlock("whole", "")
	withHead := testserver.NewHeadRuleRig(t)
	if w := apitest.UploadVerification(t, withHead.Handler, withHead.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	checkstest.WriteBranchCheckHead(t, withHead, 1, checkstest.PartRef, checkstest.CiJobCommit, nil)
	read := apitest.ReadResults(t, withHead.Handler, withHead.Issue)
	requireBranchCheck(t, "only a named branch", apitest.CheckOf(t, read, "whole"), nil, nil, "no", model.ReasonNoPullRequestOnBranches)

	noHead := testserver.NewHeadRuleRig(t)
	if w := apitest.UploadVerification(t, noHead.Handler, noHead.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	read = apitest.ReadResults(t, noHead.Handler, noHead.Issue)
	apitest.ComparedNothing(t, read, "whole", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
	whole := apitest.CheckOf(t, read, "whole")
	if whole.PassStands.Reason != "" || len(whole.PassStands.Subjects) != 0 {
		t.Errorf("no pull request: pass_stands = %+v, want no reason and no subjects", whole.PassStands)
	}
}

func TestBranchScopedChecksUseTheirHeadsAcrossRepositories(t *testing.T) {
	t.Parallel()
	const producer, consumer = "acme/widgets", "acme/infra"
	handler, database := testserver.ResultsGitHubAnswering(t, map[string]bool{producer: true, consumer: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "RESCOPE", producer, "One release in two repositories")
	const control = `negative_control="The check refuses a failed build."`
	verification := apitest.CiCheckBlock("producer", control+` branches="test/exact-boot"`) + "\n\n" +
		apitest.CiCheckBlock("consumer", control+` branches="boot-reader"`) + "\n\n" +
		apitest.CiCheckBlock("wrong", control+` branches="boot-reader"`)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	for _, head := range []delivery.PullRequestHead{
		{Repo: producer, Number: 70, HeadRef: "test/exact-boot", HeadSHA: apitest.EachHeadH1, URL: "https://github.com/acme/widgets/pull/70"},
		{Repo: consumer, Number: 9, HeadRef: "boot-reader", HeadSHA: checkstest.EachHeadH2, URL: "https://github.com/acme/infra/pull/9"},
	} {
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store %s head: %v", head.HeadRef, err)
		}
	}

	testserver.EachHeadResult(t, handler, issue.Key, "producer", "tester", "pass", apitest.EachHeadH1)
	testserver.EachHeadResult(t, handler, issue.Key, "consumer", "tester", "pass", checkstest.EachHeadH2)
	testserver.EachHeadResult(t, handler, issue.Key, "wrong", "tester", "pass", apitest.EachHeadH1)

	for _, row := range []struct{ id, commit string }{{"producer", apitest.EachHeadH1}, {"consumer", checkstest.EachHeadH2}} {
		check := apitest.EachHeadRead(t, handler, issue.Key, row.id, "")
		stands := check.PassStands
		if stands.Answer != "yes" || len(stands.Subjects) != 1 || stands.Subjects[0].Basis.Commit != row.commit {
			t.Errorf("%s: got %+v, want a standing pass only at %s", row.id, stands, row.commit)
		}
	}
	wrong := apitest.EachHeadRead(t, handler, issue.Key, "wrong", "")
	if wrong.PassStands.Answer != "no" || len(wrong.PassStands.Subjects) != 1 {
		t.Fatalf("the producer's recorded pass cannot qualify the consumer: %+v", wrong.PassStands)
	}
	apitest.EachHeadWants(t, "the consumer with only a producer pass", apitest.EachHeadAt(t, wrong, checkstest.EachHeadH2), "no", "no_result")
}

func TestAnOrdinaryCheckIntersectsItsRepositoryAndBranches(t *testing.T) {
	t.Parallel()
	const one, two = "acme/one", "acme/two"
	handler, database := testserver.ResultsGitHubAnswering(t, map[string]bool{one: true, two: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "SCOPE", one, "A part in one repository")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("part", `ci_repo="`+one+`" branches="`+checkstest.PartRef+`" run="Read the matching head."`)+"\n"+
			apitest.CiCheckBlock("foreign", `ci_repo="`+two+`" branches="`+checkstest.PartRef+`"`)+"\n"+
			apitest.CiCheckBlock("other", `ci_repo="`+one+`" branches="`+checkstest.WholeIssueRef+`"`))
	store := func(head delivery.PullRequestHead, mergedAt *time.Time) {
		t.Helper()
		head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", head.Repo, head.Number)
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if mergedAt != nil {
			head.State, head.MergedAt = "merged", mergedAt
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store head of %s#%d: %v", head.Repo, head.Number, err)
		}
	}
	foreign := delivery.PullRequestHead{Repo: two, Number: 1, HeadRef: checkstest.PartRef, HeadSHA: apitest.EachHeadH1}
	other := delivery.PullRequestHead{Repo: one, Number: 2, HeadRef: checkstest.WholeIssueRef, HeadSHA: checkstest.EachHeadH2}
	store(foreign, nil)
	store(other, nil)
	wrong := testserver.RecordStored(t, handler, issue.Key, "part", apitest.EachHeadH1)
	if repo := apitest.StoredCommitRepo(t, database, wrong); repo == nil || *repo != two {
		t.Fatalf("foreign result repository = %v, want %s", repo, two)
	}
	requireBranchCheck(t, "no head in the intersection", apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "part"),
		nil, nil, "no", model.ReasonNoPullRequestOnBranches)

	local := delivery.PullRequestHead{Repo: one, Number: 3, HeadRef: checkstest.PartRef, HeadSHA: apitest.EachHeadH1}
	store(local, nil)
	read := apitest.ReadResults(t, handler, issue.Key)
	part := apitest.CheckOf(t, read, "part")
	requireBranchCheck(t, "foreign result at the same SHA", part, []string{apitest.EachHeadH1}, []string{apitest.EachHeadH1}, "no", "")
	if part.CICheck != "" || part.CI != nil || part.CIRepo != one {
		t.Fatalf("ordinary scoped check = %+v, want repository scope without CI derivation", part)
	}
	if len(part.PassStands.Subjects) != 1 || part.PassStands.Subjects[0].Reason != model.PassSubjectReasonNoResult ||
		part.PassStands.Subjects[0].Basis.Repo != "" || part.PassStands.Subjects[0].Basis.PullRequest == nil ||
		*part.PassStands.Subjects[0].Basis.PullRequest != 3 {
		t.Fatalf("foreign result decided the local subject: %+v", part.PassStands)
	}
	apitest.StandsAt(t, read, "part", wrong.ID, "a foreign result at the local SHA", model.CommitOtherCommit, false)
	requireBranchCheck(t, "same branch in the other repository", apitest.CheckOf(t, read, "foreign"),
		[]string{apitest.EachHeadH1}, []string{apitest.EachHeadH1}, "no", "")
	foreignCheck := apitest.CheckOf(t, read, "foreign")
	if len(foreignCheck.ComparedWith) != 1 || foreignCheck.ComparedWith[0].Repo != two {
		t.Fatalf("repository scopes shared their comparison: %+v", foreignCheck.ComparedWith)
	}
	requireBranchCheck(t, "another branch in the scoped repository", apitest.CheckOf(t, read, "other"),
		[]string{checkstest.EachHeadH2}, []string{checkstest.EachHeadH2}, "no", "")

	right := testserver.RecordStored(t, handler, issue.Key, "part", apitest.EachHeadH1)
	if repo := apitest.StoredCommitRepo(t, database, right); repo != nil {
		t.Fatalf("local result repository = %q, want the issue's repository", *repo)
	}
	read = apitest.ReadResults(t, handler, issue.Key)
	requireBranchCheck(t, "local result at the matching head", apitest.CheckOf(t, read, "part"),
		[]string{apitest.EachHeadH1}, []string{apitest.EachHeadH1}, "yes", "")
	apitest.StandsAt(t, read, "part", right.ID, "the local result", model.CommitAtBasis, false)

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store(local, &merged)
	requireBranchCheck(t, "only excluded heads remain open", apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "part"),
		[]string{apitest.EachHeadH1}, []string{apitest.EachHeadH1}, "yes", "")
	localLater := delivery.PullRequestHead{Repo: one, Number: 4, HeadRef: checkstest.PartRef, HeadSHA: checkstest.EachHeadH3}
	mergedLater := merged.Add(time.Hour)
	store(localLater, &mergedLater)
	excludedLater := mergedLater.Add(time.Hour)
	store(other, &excludedLater)
	store(foreign, &excludedLater)
	read = apitest.ReadResults(t, handler, issue.Key)
	requireBranchCheck(t, "the last matching merge has no result", apitest.CheckOf(t, read, "part"),
		[]string{apitest.EachHeadH1, checkstest.EachHeadH3}, []string{checkstest.EachHeadH3}, "no", "")
	testserver.RecordStored(t, handler, issue.Key, "part", checkstest.EachHeadH3)
	read = apitest.ReadResults(t, handler, issue.Key)
	part = apitest.CheckOf(t, read, "part")
	requireBranchCheck(t, "the final head of the last matching merge", part,
		[]string{apitest.EachHeadH1, checkstest.EachHeadH3}, []string{checkstest.EachHeadH3}, "yes", "")
	if len(part.PassStands.Subjects) != 1 || !part.PassStands.Subjects[0].Basis.Merged {
		t.Fatalf("the final matching subject is not merged: %+v", part.PassStands.Subjects)
	}
}

func TestACheckThatNamesNoBranchSkipsOnlyPullRequestsOnBranchesNamedInItsScope(t *testing.T) {
	t.Parallel()
	const two = "acme/two"
	for _, tc := range []struct {
		name, scope, branch string
		names               bool
	}{
		{name: "an unqualified branch in its declared repository", scope: apitest.CiJobRepository, branch: checkstest.PartRef, names: true},
		{name: "a qualified branch in its declared repository", scope: apitest.CiJobRepository, branch: apitest.CiJobRepository + ":" + checkstest.PartRef, names: true},
		{name: "a qualified branch contradicts its declared repository", scope: apitest.CiJobRepository, branch: two + ":" + checkstest.PartRef},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.ResultsGitHubAnswering(t, map[string]bool{apitest.CiJobRepository: true, two: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			issue := testserver.IssueInRepository(t, handler, "SCOPE", apitest.CiJobRepository, "A named branch applies within its repository")
			rig := apitest.HeadRuleRig{Handler: handler, Database: database, Issue: issue.Key}
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("part", `ci_repo="`+tc.scope+`" branches="`+tc.branch+`"`)+"\n"+
					apitest.CiCheckBlock("foreign-whole", `ci_repo="`+two+`"`)+"\n"+
					apitest.CiCheckBlock("all", ""))
			checkstest.WriteBranchCheckHead(t, rig, 1, checkstest.WholeIssueRef, apitest.EachHeadH1, nil)
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: two, Number: 2, HeadRef: checkstest.PartRef, HeadSHA: checkstest.EachHeadH2, BaseRef: "main",
				IssueKey: &issue.Key, AttributionSource: "title", AttributionComplete: true, State: "open",
				URL: "https://github.com/" + two + "/pull/2",
			}); err != nil {
				t.Fatal(err)
			}
			testserver.RecordStored(t, handler, issue.Key, "foreign-whole", checkstest.EachHeadH2)
			testserver.RecordStored(t, handler, issue.Key, "all", apitest.EachHeadH1)
			testserver.RecordStored(t, handler, issue.Key, "all", checkstest.EachHeadH2)
			read := apitest.ReadResults(t, handler, issue.Key)
			requireBranchCheck(t, "a branch match outside the part's repository", apitest.CheckOf(t, read, "foreign-whole"),
				[]string{checkstest.EachHeadH2}, []string{checkstest.EachHeadH2}, "yes", "")
			requireBranchCheck(t, "no applicable part is open", apitest.CheckOf(t, read, "all"),
				[]string{apitest.EachHeadH1, checkstest.EachHeadH2}, []string{apitest.EachHeadH1, checkstest.EachHeadH2}, "yes", "")

			checkstest.WriteBranchCheckHead(t, rig, 3, checkstest.PartRef, checkstest.EachHeadH3, nil)
			testserver.RecordStored(t, handler, issue.Key, "all", checkstest.EachHeadH3)
			read = apitest.ReadResults(t, handler, issue.Key)
			requireBranchCheck(t, "the other repository still has no applicable part", apitest.CheckOf(t, read, "foreign-whole"),
				[]string{checkstest.EachHeadH2}, []string{checkstest.EachHeadH2}, "yes", "")
			if tc.names {
				requireBranchCheck(t, "a branch named in scope", apitest.CheckOf(t, read, "all"),
					[]string{apitest.EachHeadH1, checkstest.EachHeadH2}, []string{apitest.EachHeadH1, checkstest.EachHeadH2}, "yes", "")
			} else {
				requireBranchCheck(t, "the part's repository and qualified branch have no intersection", apitest.CheckOf(t, read, "all"),
					[]string{apitest.EachHeadH1, checkstest.EachHeadH2, checkstest.EachHeadH3}, []string{apitest.EachHeadH1, checkstest.EachHeadH2, checkstest.EachHeadH3}, "yes", "")
			}
		})
	}
}

// TestACheckNamingItsCIRepositorySkipsOnlyAPullRequestOnANamedBranchThere: check y names
// legion/KEY-y, and check R names acme/one in ci_repo and no branch, so R applies to the pull
// requests of acme/one on a branch no check names. With a pull request on legion/KEY-y open in
// acme/two and one on legion/KEY in acme/one, where R's CI run passed, R is compared with acme/one's
// head alone and its pass stands there (R3). Once a pull request on legion/KEY-y opens in acme/one,
// R still compares with acme/one's head on legion/KEY alone. R is a check CI proves, so its pass is
// the result its run at acme/one's head derived: Dispatch refuses a recorded result for such a check
// (refuseCheckProvedByCI). R's CI is read in Dispatch's CI record, and GitHub is asked for no CI.
func TestACheckNamingItsCIRepositorySkipsOnlyAPullRequestOnANamedBranchThere(t *testing.T) {
	t.Parallel()
	const one, two = "acme/one", "acme/two"
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{one: true, two: true}, github)
	issue := testserver.IssueInRepository(t, handler, "KEY", one, "A check CI proves in one repository beside a part in another")
	work, part := "legion/"+issue.Key, "legion/"+issue.Key+"-y"
	text := apitest.CiCheckBlock("r", apitest.CiCheckKept+` ci_repo="`+one+`"`) + "\n" +
		apitest.CiCheckBlock("ordinary", `ci_repo="`+one+`" run="Read the heads of this repository."`) + "\n" +
		apitest.CiCheckBlock("y", `branches="`+part+`"`)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)
	store := func(head delivery.PullRequestHead, mergedAt *time.Time) {
		t.Helper()
		head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", head.Repo, head.Number)
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if mergedAt != nil {
			head.State, head.MergedAt = "merged", mergedAt
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store head of %s#%d: %v", head.Repo, head.Number, err)
		}
	}
	partInTwo := delivery.PullRequestHead{Repo: two, Number: 1, HeadRef: part, HeadSHA: checkstest.EachHeadH2}
	store(delivery.PullRequestHead{Repo: one, Number: 1, HeadRef: work, HeadSHA: apitest.EachHeadH1}, nil)
	store(partInTwo, nil)
	github.Deliver(t, one, apitest.EachHeadH1, apitest.CompletedRun(61, apitest.CiCheckRun, "success"))
	github.Deliver(t, two, checkstest.EachHeadH2, apitest.CompletedRun(62, apitest.CiCheckRun, "failure"))
	testserver.RecordStored(t, handler, issue.Key, "ordinary", apitest.EachHeadH1)

	read := apitest.ReadResults(t, handler, issue.Key)
	headOfOne := []string{apitest.EachHeadH1}
	r := apitest.CheckOf(t, read, "r")
	requireBranchCheck(t, "the part open in acme/two", r, headOfOne, headOfOne, "yes", "")
	requireBranchCheck(t, "the ordinary check with the part open in acme/two", apitest.CheckOf(t, read, "ordinary"),
		headOfOne, headOfOne, "yes", "")
	if r.CI == nil || r.CI.Commit != apitest.EachHeadH1 || r.CI.Repo != one {
		t.Errorf("with the part open in acme/two, R's CI = %+v, want the read of acme/one's head %s", r.CI, apitest.EachHeadH1)
	}

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store(partInTwo, &merged)
	store(delivery.PullRequestHead{Repo: one, Number: 2, HeadRef: part, HeadSHA: checkstest.EachHeadH3}, nil)
	read = apitest.ReadResults(t, handler, issue.Key)
	r = apitest.CheckOf(t, read, "r")
	requireBranchCheck(t, "the part open in acme/one", r, headOfOne, headOfOne, "yes", "")
	requireBranchCheck(t, "the ordinary check with the part open in acme/one", apitest.CheckOf(t, read, "ordinary"),
		headOfOne, headOfOne, "yes", "")
	if r.CI == nil || r.CI.Commit != apitest.EachHeadH1 || r.CI.Repo != one {
		t.Errorf("with the part open in acme/one, R's CI = %+v, want the read of acme/one's head %s", r.CI, apitest.EachHeadH1)
	}
	github.requireNoCIRead(t, "the reads of R with the part open in acme/two and then in acme/one")
}

func checkQualifiedBranchesAcrossRepositories(t *testing.T) {
	const one, two = "acme/one", "acme/two"
	handler, database := testserver.ResultsGitHubAnswering(t, map[string]bool{one: true, two: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "KEY", one, "Parts in two repositories")
	x, c := "legion/"+issue.Key+"-x", "legion/"+issue.Key+"-c"
	text := apitest.CiCheckBlock("q", `branches="Acme/TWO:`+x+`"`) + "\n" +
		apitest.CiCheckBlock("c", `branches="`+c+`"`) + "\n" + apitest.CiCheckBlock("whole", "")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)

	heads := []delivery.PullRequestHead{
		{Repo: one, Number: 1, HeadRef: x, HeadSHA: apitest.EachHeadH1},
		{Repo: two, Number: 1, HeadRef: x, HeadSHA: checkstest.EachHeadH2},
		{Repo: two, Number: 2, HeadRef: c, HeadSHA: checkstest.EachHeadH3},
	}
	writeHead := func(head delivery.PullRequestHead, mergedAt *time.Time) {
		head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", head.Repo, head.Number)
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if mergedAt != nil {
			head.State, head.MergedAt = "merged", mergedAt
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store head of %s#%d: %v", head.Repo, head.Number, err)
		}
	}
	for _, head := range heads {
		writeHead(head, nil)
	}
	testserver.RecordStored(t, handler, issue.Key, "q", checkstest.EachHeadH2)
	testserver.RecordStored(t, handler, issue.Key, "c", apitest.EachHeadH1)
	testserver.RecordStored(t, handler, issue.Key, "whole", apitest.EachHeadH1)

	read := apitest.ReadResults(t, handler, issue.Key)
	qHead, cHead := []string{checkstest.EachHeadH2}, []string{checkstest.EachHeadH3}
	requireBranchCheck(t, "all pull requests open", apitest.CheckOf(t, read, "q"), qHead, qHead, "yes", "")
	consumer := apitest.CheckOf(t, read, "c")
	requireBranchCheck(t, "all pull requests open", consumer, cHead, cHead, "no", "")
	if len(consumer.PassStands.Subjects) == 1 && consumer.PassStands.Subjects[0].Reason != model.PassSubjectReasonNoResult {
		t.Errorf("C's head reason = %q, want no_result", consumer.PassStands.Subjects[0].Reason)
	}
	requireBranchCheck(t, "all pull requests open", apitest.CheckOf(t, read, "whole"), []string{apitest.EachHeadH1}, []string{apitest.EachHeadH1}, "yes", "")

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, head := range heads[1:] {
		writeHead(head, &merged)
	}
	read = apitest.ReadResults(t, handler, issue.Key)
	requireBranchCheck(t, "only the same-named branch in acme/one is open", apitest.CheckOf(t, read, "q"), qHead, qHead, "yes", "")
	requireBranchCheck(t, "only the same-named branch in acme/one is open", apitest.CheckOf(t, read, "whole"),
		[]string{apitest.EachHeadH1}, []string{apitest.EachHeadH1}, "yes", "")
}

func TestCheckBranchesSchemaServesNamesAndRefusesInvalidValues(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	checkstest.WriteBranchCheckHead(t, rig, 1, checkstest.WholeIssueRef, checkstest.CiJobCommit, nil)
	const qualified = "Acme/Other:release/part"
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, apitest.CiCheckBlock("part", `branches="`+checkstest.PartRef+`   `+qualified+`"`)); w.Code != http.StatusCreated {
		t.Fatalf("write valid branches: status %d: %s", w.Code, w.Body)
	}
	part := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "part")
	if !slices.Equal(part.Branches, []string{checkstest.PartRef, qualified}) {
		t.Errorf("branches = %q, want [%s %s]", part.Branches, checkstest.PartRef, qualified)
	}
	requireBranchCheck(t, "no matching pull request", part, nil, nil, "no", model.ReasonNoPullRequestOnBranches)

	for _, row := range []struct{ value, message string }{
		{"", "branches must name at least one branch"},
		{"   ", "branches must name at least one branch"},
		{checkstest.PartRef + " release/../broken", `invalid Git branch name "release/../broken"`},
		{"@", `invalid Git branch name "@"`},
		{"/one:main", `invalid repository-qualified branch "/one:main"`},
		{"acme/:main", `invalid repository-qualified branch "acme/:main"`},
		{"acme/one:", `invalid repository-qualified branch "acme/one:"`},
		{"acme/one:release/../broken", `invalid repository-qualified branch "acme/one:release/../broken"`},
		{"acme/widgets.git:main", `invalid repository-qualified branch "acme/widgets.git:main"`},
		{"Acme/Widgets.GIT:main", `invalid repository-qualified branch "Acme/Widgets.GIT:main"`},
	} {
		w := apitest.UploadVerification(t, rig.Handler, rig.Issue, apitest.CiCheckBlock("part", `branches="`+row.value+`"`))
		apitest.ExpectRefusal(t, fmt.Sprintf("write branches %q", row.value), w, http.StatusBadRequest, "INVALID_CHECK_BRANCHES", row.message)
	}
}

func TestAnIssueWhoseChecksNameNoBranchComparesEachCheckWithEachOpenHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	text := apitest.CiCheckBlock("first", "") + "\n" + apitest.CiCheckBlock("second", "")
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	checkstest.WriteBranchCheckHead(t, rig, 1, checkstest.PartRef, checkstest.CiJobCommit, nil)
	checkstest.WriteBranchCheckHead(t, rig, 2, checkstest.WholeIssueRef, ciJobHead, nil)
	for _, id := range []string{"first", "second"} {
		for _, commit := range []string{checkstest.CiJobCommit, ciJobHead} {
			testserver.RecordStored(t, rig.Handler, rig.Issue, id, commit)
		}
	}
	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	both := []string{checkstest.CiJobCommit, ciJobHead}
	for _, id := range []string{"first", "second"} {
		check := apitest.CheckOf(t, read, id)
		requireBranchCheck(t, "no checks name a branch", check, both, both, "yes", "")
		for _, subject := range check.PassStands.Subjects {
			if subject.Answer != "yes" || len(subject.Results) != 1 {
				t.Errorf("check %s subject at %s = %q with %v, want yes with one result", id, subject.Basis.Commit, subject.Answer, subject.Results)
			}
		}
	}
}

func TestACheckCIProvesUsesOnlyItsScopedSubjects(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{apitest.CiJobRepository: true}, github)
	issue := testserver.IssueInRepository(t, handler, "ACME", apitest.CiJobRepository, "CI checks a part and the work as a whole")
	rig := apitest.HeadRuleRig{Handler: handler, Database: database, Issue: issue.Key}
	text := apitest.CiCheckBlock("part", apitest.CiCheckKept+` branches="`+apitest.CiJobRepository+":"+checkstest.PartRef+`"`) + "\n" + apitest.CiCheckBlock("whole", apitest.CiCheckKept)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)
	checkstest.WriteBranchCheckHead(t, rig, 1, checkstest.PartRef, checkstest.CiJobCommit, nil)
	checkstest.WriteBranchCheckHead(t, rig, 2, checkstest.WholeIssueRef, ciJobHead, nil)
	github.Deliver(t, apitest.CiJobRepository, checkstest.CiJobCommit, apitest.CompletedRun(51, apitest.CiCheckRun, "success"))
	github.Deliver(t, apitest.CiJobRepository, ciJobHead, apitest.CompletedRun(52, apitest.CiCheckRun, "success"))

	read := apitest.ReadResults(t, handler, issue.Key)
	part, whole := apitest.CheckOf(t, read, "part"), apitest.CheckOf(t, read, "whole")
	if part.CI == nil || part.CI.Commit != checkstest.CiJobCommit || len(part.Results) != 1 || part.PassStands.Answer != "yes" {
		t.Errorf("part's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", part.CI, len(part.Results), part.PassStands.Answer, checkstest.CiJobCommit)
	}
	if whole.CI == nil || whole.CI.Commit != ciJobHead || len(whole.Results) != 1 || whole.PassStands.Answer != "yes" {
		t.Errorf("whole's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", whole.CI, len(whole.Results), whole.PassStands.Answer, ciJobHead)
	}

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	checkstest.WriteBranchCheckHead(t, rig, 1, checkstest.PartRef, checkstest.CiJobCommit, &merged)
	read = apitest.ReadResults(t, handler, issue.Key)
	for id, commit := range map[string]string{"part": checkstest.CiJobCommit, "whole": ciJobHead} {
		check := apitest.CheckOf(t, read, id)
		if check.CI == nil || check.CI.Commit != commit || len(check.Results) != 1 || check.PassStands.Answer != "yes" {
			t.Errorf("after the part merged, %s's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", id, check.CI, len(check.Results), check.PassStands.Answer, commit)
		}
	}
	github.requireNoCIRead(t, "the reads of the part and the whole")
}

func TestAFailedDiscoveryLeavesABranchCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	const (
		branchCheck = ":::check{#b1 surface=\"cli\" run=\"go test ./...\" branches=\"" + checkstest.PartRef + "\"}\nThe server records a result against a check.\n:::\n"
		branchPass  = "b1's pass at a commit no head names"
	)
	for _, row := range []struct {
		name                  string
		fails                 bool
		attempts              int
		nothing, pass, stands string
	}{
		{"control: the discovery answers, naming no pull request", false, 1, model.ReasonNoPullRequestOnBranches,
			model.PassStandsNo + " (" + model.ReasonNoPullRequestOnBranches + ")", model.CommitOtherCommit},
		{"commit-pulls answers 502 until its retries are spent", true, pageAttempts, model.ReasonReadFailed, notKnownPass, notKnownResult},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, caller := range discoveryCallers {
				t.Run(caller.who, func(t *testing.T) {
					rig := newDiscoveryRig(t, appKey, "FDR")
					rig.Upload(t, branchCheck)
					storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
					rig.Record(t, branchPass, "b1", "pass", unheadedCommit)
					if row.fails {
						rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
					}
					read, asked := rig.Read(t, caller, row.name)
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), row.attempts)
					if nothing := apitest.CheckOf(t, read, "b1").ComparedNothing; nothing != row.nothing {
						t.Errorf("b1 compares with nothing for %q, want %q", nothing, row.nothing)
					}
					wantComparedWith(t, read, "b1")
					rig.wantStands(t, read, "b1", branchPass, row.stands)
					wantPass(t, read, "b1", row.pass)
				})
			}
		})
	}
	for _, row := range []struct {
		name          string
		fails         bool
		attempts      int
		nothing, pass string
	}{
		{"unnamed check with answered discovery", false, 1, model.ReasonNoPullRequestOnBranches, model.PassStandsNo + " (" + model.ReasonNoPullRequestOnBranches + ")"},
		{"unnamed check with failed discovery", true, pageAttempts, model.ReasonReadFailed, notKnownPass},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, caller := range discoveryCallers {
				t.Run(caller.who, func(t *testing.T) {
					rig := newDiscoveryRig(t, appKey, "FDR")
					rig.Upload(t, apitest.CiCheckBlock("named", `branches="legion/work"`)+"\n"+apitest.CiCheckBlock("whole", ""))
					storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
					rig.Record(t, "whole pass", "whole", "pass", unheadedCommit)
					if row.fails {
						rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
					}
					read, asked := rig.Read(t, caller, row.name)
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), row.attempts)
					if nothing := apitest.CheckOf(t, read, "whole").ComparedNothing; nothing != row.nothing {
						t.Errorf("whole compares with nothing for %q, want %q", nothing, row.nothing)
					}
					wantComparedWith(t, read, "whole")
					wantPass(t, read, "whole", row.pass)
				})
			}
		})
	}
}
