//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	partRef       = "legion/ACME-1-p1"
	wholeIssueRef = "legion/ACME-1"
	finalHead     = "3333333333333333333333333333333333333333"
)

func writeBranchCheckHead(t *testing.T, rig apitest.HeadRuleRig, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	head := delivery.PullRequestHead{
		Repo: apitest.CiJobRepository, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main",
		IssueKey: &rig.Issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", apitest.CiJobRepository, number),
	}
	if mergedAt != nil {
		head.State, head.MergedAt = "merged", mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, head); err != nil {
		t.Fatalf("store %s head of PR #%d: %v", branch, number, err)
	}
}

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
	t.Run("part_first", func(t *testing.T) { checkBranchMergeOrder(t, []int{1, 2}) })
	t.Run("whole_first", func(t *testing.T) { checkBranchMergeOrder(t, []int{2, 1}) })
	t.Run("repository-qualified branches", checkQualifiedBranchesAcrossRepositories)
}

func checkBranchMergeOrder(t *testing.T, mergeOrder []int) {
	const repo = apitest.CiJobRepository
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	base := origin.SHA("main")
	h1 := origin.Commit(t, work, base, "Change the part", map[string]string{"part.txt": "part\n"})
	h2 := origin.Commit(t, work, base, "Change the rest", map[string]string{"whole.txt": "first\n"})
	h3 := origin.Commit(t, work, h2, "Update the rest", map[string]string{"whole.txt": "second\n"})
	git := func(args ...string) string { return origin.Git(t, work, args...) }
	for branch, head := range map[string]string{"main": base, partRef: h1, wholeIssueRef: h2} {
		origin.Git(t, origin.Repository(), "update-ref", "refs/heads/"+branch, head)
	}
	git("checkout", "--quiet", "-B", "main", base)

	compare := func(left, right string) (int, string) {
		cmd := exec.CommandContext(t.Context(), "git", "rev-list", "--left-right", "--count", left+"..."+right)
		cmd.Dir, cmd.Env = origin.Repository(), origin.Environment()
		output, err := cmd.CombinedOutput()
		counts := strings.Fields(string(output))
		if err != nil || len(counts) != 2 {
			t.Errorf("read Git ancestry of %s and %s: %v (%s)", left, right, err, output)
			return http.StatusInternalServerError, ""
		}
		switch {
		case counts[0] == "0" && counts[1] == "0":
			return http.StatusOK, "identical"
		case counts[0] == "0":
			return http.StatusOK, "ahead"
		case counts[1] == "0":
			return http.StatusOK, "behind"
		default:
			return http.StatusOK, "diverged"
		}
	}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, map[string]bool{h1: true, h2: true, h3: true}, "main", compare)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, apitest.CiJobProject, repo, "Scoped check results").Key
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the settlement lease pool: %v", err)
	}
	rig := &testserver.CheckStatesRig{Handler: handler, Database: database, Issue: issue, Callers: callers, Served: served}
	rig.Settler = rig.NewSettler(t, "check states")
	verification := rig.Upload(t, issue, apitest.CiCheckBlock("part", `branches="`+partRef+`"`)+"\n"+apitest.CiCheckBlock("whole", ""))

	reader := deps.ResultsGitHubForAPI()
	owner, name, _ := strings.Cut(repo, "/")
	token, err := reader.RepositoryToken(t.Context(), owner, name)
	if err != nil {
		t.Fatalf("open the GitHub repository reader for %s: %v", repo, err)
	}
	requireComparison := func(left, right, want string) {
		t.Helper()
		status, err := reader.BranchComparison(t.Context(), token, owner, name, left, right)
		if err != nil || status != want {
			t.Fatalf("GitHub comparison %s...%s: got %q (%v), want %q", left, right, status, err, want)
		}
	}
	requireComparison(h1, h2, "diverged")
	requireComparison(h3, h2, "behind")
	requireComparison(h1, h3, "diverged")

	pulls := []delivery.PullRequestHead{
		{Number: 1, HeadRef: partRef, HeadSHA: h1},
		{Number: 2, HeadRef: wholeIssueRef, HeadSHA: h2},
	}
	storeHead := func(pull delivery.PullRequestHead) {
		t.Helper()
		pull.Repo, pull.BaseRef, pull.IssueKey = repo, "main", &issue
		pull.AttributionSource, pull.AttributionComplete = "title", true
		pull.URL = fmt.Sprintf("https://github.com/%s/pull/%d", repo, pull.Number)
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, pull); err != nil {
			t.Fatalf("store pull request #%d at %s: %v", pull.Number, pull.HeadSHA, err)
		}
	}
	for i := range pulls {
		pulls[i].State, pulls[i].BaseSHA = "open", base
		storeHead(pulls[i])
	}
	checks := []struct {
		id, recordedAt, otherHead, finalHead, answer, reason string
		pull                                                 int
	}{
		{"part", h1, h2, h1, model.PassStandsYes, "", 1},
		{"whole", h2, h1, h3, model.PassStandsNo, model.PassSubjectReasonNoResult, 2},
	}
	for _, check := range checks {
		got := testserver.RecordResult(t, handler, issue, apitest.ResultBody(check.id, "pass", check.recordedAt, map[string]any{"role": "tester"}))
		if got.Code != http.StatusCreated {
			t.Errorf("record %s at %s: status %d: %s", check.id, check.recordedAt, got.Code, got.Body)
		}
	}
	events := testserver.SettleOwed(t, rig)
	open := apitest.ReadResults(t, handler, issue)
	for _, want := range checks {
		check := apitest.CheckOf(t, open, want.id)
		for _, subject := range check.PassStands.Subjects {
			if subject.Basis.Commit == want.otherHead {
				t.Errorf("both open: %s has an out-of-scope subject at %s with %s/%s", want.id, want.otherHead, subject.Answer, subject.Reason)
			}
		}
		if row, held := apitest.PublishedRow(t, database, issue, repo, want.recordedAt, want.id); !held || row.State != model.PassStandsYes || row.Reason != "" {
			t.Errorf("both open: %s state at its head %s is %q/%q (present %t), want yes", want.id, want.recordedAt, row.State, row.Reason, held)
		}
		if row, held := apitest.PublishedRow(t, database, issue, repo, want.otherHead, want.id); held {
			t.Errorf("both open: %s state at the other head %s is %q/%q, want no state", want.id, want.otherHead, row.State, row.Reason)
		}
	}
	t.Run("state_events", func(t *testing.T) {
		var states []apitest.CheckStatesEvent
		for _, event := range events {
			if event.Check() == "" {
				continue
			}
			states = append(states, event)
			if event.Issue != issue || event.Payload.Issue != issue || event.Payload.Repo != repo ||
				event.Payload.CheckArtifactID == nil || *event.Payload.CheckArtifactID != verification {
				t.Errorf("state event %s, want issue %s in %s for Verification %s", event.Line(), issue, repo, verification)
			}
		}
		wantEventSet(t, "both open", states,
			apitest.StateWant{Check: "part", Head: h1, State: model.PassStandsYes},
			apitest.StateWant{Check: "whole", Head: h2, State: model.PassStandsYes})
	})
	for _, want := range checks {
		head := []string{want.recordedAt}
		check := apitest.CheckOf(t, open, want.id)
		requireBranchCheck(t, "both pull requests open", check, head, head, model.PassStandsYes, "")
		if subjects := check.PassStands.Subjects; len(subjects) == 1 && (subjects[0].Answer != model.PassStandsYes || subjects[0].Reason != "") {
			t.Errorf("both open: %s subject at %s reads %q/%q, want yes", want.id, want.recordedAt, subjects[0].Answer, subjects[0].Reason)
		}
	}

	for index, number := range mergeOrder {
		pull := &pulls[number-1]
		if number == 2 {
			origin.Git(t, origin.Repository(), "update-ref", "refs/heads/"+wholeIssueRef, h3, h2)
			pull.HeadSHA, pull.Before = h3, h2
		}
		pull.BaseSHA = git("rev-parse", "HEAD")
		git("merge", "--quiet", "--no-ff", "-m", "Merge "+pull.HeadRef, pull.HeadSHA)
		pull.MergeCommitSHA = git("rev-parse", "HEAD")
		origin.Push(t, work, pull.MergeCommitSHA)
		origin.Git(t, origin.Repository(), "update-ref", "refs/heads/main", pull.MergeCommitSHA, pull.BaseSHA)
		when := time.Date(2026, 6, 1, 12+index, 0, 0, 0, time.UTC)
		pull.State, pull.MergedAt = "merged", &when
		storeHead(*pull)
		requireComparison(pull.MergeCommitSHA, pull.HeadSHA, "behind")
		requireComparison(pull.MergeCommitSHA, pull.BaseSHA, "behind")
		if index == 0 && number == 1 {
			read := apitest.ReadResults(t, handler, issue)
			requireBranchCheck(t, "part merged", apitest.CheckOf(t, read, "part"), []string{h1}, []string{h1}, "yes", "")
			requireBranchCheck(t, "part merged", apitest.CheckOf(t, read, "whole"), []string{h2}, []string{h2}, "yes", "")
		}
	}
	requireComparison("main", h1, "behind")
	requireComparison("main", h3, "behind")

	read := apitest.ReadResults(t, handler, issue)
	for _, want := range checks {
		check := apitest.CheckOf(t, read, want.id)
		bases, subjects := check.ComparedWith, check.PassStands.Subjects
		atFinalHead := func(basis model.CheckBasis) bool {
			return basis.Commit == want.finalHead && basis.Merged && basis.PullRequest != nil && *basis.PullRequest == want.pull
		}
		if len(subjects) != 1 || !atFinalHead(subjects[0].Basis) || subjects[0].Answer != want.answer || subjects[0].Reason != want.reason {
			t.Errorf("both merged: %s subjects %+v, want only merged pull request #%d at %s with %q/%q",
				want.id, subjects, want.pull, want.finalHead, want.answer, want.reason)
		}
		if len(bases) != 1 || !atFinalHead(bases[0]) {
			t.Errorf("both merged: %s compares with %+v, want only merged pull request #%d at %s", want.id, bases, want.pull, want.finalHead)
		}
		if results := check.Results; len(results) != 1 || results[0].CommitSHA != want.recordedAt || results[0].Verdict != "pass" {
			t.Errorf("both merged: %s results %+v, want one saved pass at %s", want.id, results, want.recordedAt)
		}
	}

	t.Run("fresh_pass_at_the_final_head", func(t *testing.T) {
		testserver.RecordStored(t, handler, issue, "whole", h3)
		read := apitest.ReadResults(t, handler, issue)
		requireBranchCheck(t, "both pull requests merged", apitest.CheckOf(t, read, "part"), []string{h1}, []string{h1}, "yes", "")
		requireBranchCheck(t, "both pull requests merged", apitest.CheckOf(t, read, "whole"), []string{h3}, []string{h3}, "yes", "")
	})
}

func TestResultsKeepAKnownForkOffTheTargetsBranches(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	text := apitest.CiCheckBlock("p1", `branches="`+partRef+`"`) + "\n" + apitest.CiCheckBlock("w1", "")
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, partRef, ciJobHead, nil)
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $1, false from pull_request_heads where repo = $2 and number = 2`,
		rig.Issue, apitest.CiJobRepository); err != nil {
		t.Fatal(err)
	}
	testserver.RecordStored(t, rig.Handler, rig.Issue, "p1", ciJobCommit)
	testserver.RecordStored(t, rig.Handler, rig.Issue, "w1", ciJobHead)

	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "in-repo", apitest.CheckOf(t, read, "p1"), []string{ciJobCommit}, []string{ciJobCommit}, "yes", "")
	requireBranchCheck(t, "fork", apitest.CheckOf(t, read, "w1"), []string{ciJobHead}, []string{ciJobHead}, "yes", "")
}

func TestACheckThatNamesNoBranchComparesWithThePullRequestsOnUnnamedBranches(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	text := apitest.CiCheckBlock("part", `branches="`+partRef+`"`) + "\n" + apitest.CiCheckBlock("whole", "")
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	writeBranchCheckHead(t, rig, 3, "legion/ACME-1-other", eachHeadH3, nil)
	testserver.RecordStored(t, rig.Handler, rig.Issue, "whole", ciJobHead)
	testserver.RecordStored(t, rig.Handler, rig.Issue, "whole", eachHeadH3)

	unnamed := []string{eachHeadH3, ciJobHead}
	slices.Sort(unnamed)
	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "all open", apitest.CheckOf(t, read, "whole"), unnamed, unnamed, "yes", "")

	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &partMerged)
	read = apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "named branch merged", apitest.CheckOf(t, read, "whole"), unnamed, unnamed, "yes", "")

	wholeMerged := partMerged.Add(time.Hour)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, &wholeMerged)
	read = apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "one unnamed branch merged", apitest.CheckOf(t, read, "whole"), unnamed, []string{eachHeadH3}, "yes", "")
}

func TestACheckThatNamesNoBranchWhosePullRequestsAreAllOnNamedBranchesComparesWithNothing(t *testing.T) {
	t.Parallel()
	text := apitest.CiCheckBlock("part", `branches="`+partRef+`"`) + "\n" + apitest.CiCheckBlock("whole", "")
	withHead := testserver.NewHeadRuleRig(t)
	if w := apitest.UploadVerification(t, withHead.Handler, withHead.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, withHead, 1, partRef, ciJobCommit, nil)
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
		{Repo: consumer, Number: 9, HeadRef: "boot-reader", HeadSHA: eachHeadH2, URL: "https://github.com/acme/infra/pull/9"},
	} {
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store %s head: %v", head.HeadRef, err)
		}
	}

	testserver.EachHeadResult(t, handler, issue.Key, "producer", "tester", "pass", apitest.EachHeadH1)
	testserver.EachHeadResult(t, handler, issue.Key, "consumer", "tester", "pass", eachHeadH2)
	testserver.EachHeadResult(t, handler, issue.Key, "wrong", "tester", "pass", apitest.EachHeadH1)

	for _, row := range []struct{ id, commit string }{{"producer", apitest.EachHeadH1}, {"consumer", eachHeadH2}} {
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
	apitest.EachHeadWants(t, "the consumer with only a producer pass", apitest.EachHeadAt(t, wrong, eachHeadH2), "no", "no_result")
}

func TestAnOrdinaryCheckIntersectsItsRepositoryAndBranches(t *testing.T) {
	t.Parallel()
	const one, two = "acme/one", "acme/two"
	handler, database := testserver.ResultsGitHubAnswering(t, map[string]bool{one: true, two: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "SCOPE", one, "A part in one repository")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("part", `ci_repo="`+one+`" branches="`+partRef+`" run="Read the matching head."`)+"\n"+
			apitest.CiCheckBlock("foreign", `ci_repo="`+two+`" branches="`+partRef+`"`)+"\n"+
			apitest.CiCheckBlock("other", `ci_repo="`+one+`" branches="`+wholeIssueRef+`"`))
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
	foreign := delivery.PullRequestHead{Repo: two, Number: 1, HeadRef: partRef, HeadSHA: apitest.EachHeadH1}
	other := delivery.PullRequestHead{Repo: one, Number: 2, HeadRef: wholeIssueRef, HeadSHA: eachHeadH2}
	store(foreign, nil)
	store(other, nil)
	wrong := testserver.RecordStored(t, handler, issue.Key, "part", apitest.EachHeadH1)
	if repo := apitest.StoredCommitRepo(t, database, wrong); repo == nil || *repo != two {
		t.Fatalf("foreign result repository = %v, want %s", repo, two)
	}
	requireBranchCheck(t, "no head in the intersection", apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "part"),
		nil, nil, "no", model.ReasonNoPullRequestOnBranches)

	local := delivery.PullRequestHead{Repo: one, Number: 3, HeadRef: partRef, HeadSHA: apitest.EachHeadH1}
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
		[]string{eachHeadH2}, []string{eachHeadH2}, "no", "")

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
	localLater := delivery.PullRequestHead{Repo: one, Number: 4, HeadRef: partRef, HeadSHA: eachHeadH3}
	mergedLater := merged.Add(time.Hour)
	store(localLater, &mergedLater)
	excludedLater := mergedLater.Add(time.Hour)
	store(other, &excludedLater)
	store(foreign, &excludedLater)
	read = apitest.ReadResults(t, handler, issue.Key)
	requireBranchCheck(t, "the last matching merge has no result", apitest.CheckOf(t, read, "part"),
		[]string{apitest.EachHeadH1, eachHeadH3}, []string{eachHeadH3}, "no", "")
	testserver.RecordStored(t, handler, issue.Key, "part", eachHeadH3)
	read = apitest.ReadResults(t, handler, issue.Key)
	part = apitest.CheckOf(t, read, "part")
	requireBranchCheck(t, "the final head of the last matching merge", part,
		[]string{apitest.EachHeadH1, eachHeadH3}, []string{eachHeadH3}, "yes", "")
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
		{name: "an unqualified branch in its declared repository", scope: apitest.CiJobRepository, branch: partRef, names: true},
		{name: "a qualified branch in its declared repository", scope: apitest.CiJobRepository, branch: apitest.CiJobRepository + ":" + partRef, names: true},
		{name: "a qualified branch contradicts its declared repository", scope: apitest.CiJobRepository, branch: two + ":" + partRef},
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
			writeBranchCheckHead(t, rig, 1, wholeIssueRef, apitest.EachHeadH1, nil)
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: two, Number: 2, HeadRef: partRef, HeadSHA: eachHeadH2, BaseRef: "main",
				IssueKey: &issue.Key, AttributionSource: "title", AttributionComplete: true, State: "open",
				URL: "https://github.com/" + two + "/pull/2",
			}); err != nil {
				t.Fatal(err)
			}
			testserver.RecordStored(t, handler, issue.Key, "foreign-whole", eachHeadH2)
			testserver.RecordStored(t, handler, issue.Key, "all", apitest.EachHeadH1)
			testserver.RecordStored(t, handler, issue.Key, "all", eachHeadH2)
			read := apitest.ReadResults(t, handler, issue.Key)
			requireBranchCheck(t, "a branch match outside the part's repository", apitest.CheckOf(t, read, "foreign-whole"),
				[]string{eachHeadH2}, []string{eachHeadH2}, "yes", "")
			requireBranchCheck(t, "no applicable part is open", apitest.CheckOf(t, read, "all"),
				[]string{apitest.EachHeadH1, eachHeadH2}, []string{apitest.EachHeadH1, eachHeadH2}, "yes", "")

			writeBranchCheckHead(t, rig, 3, partRef, eachHeadH3, nil)
			testserver.RecordStored(t, handler, issue.Key, "all", eachHeadH3)
			read = apitest.ReadResults(t, handler, issue.Key)
			requireBranchCheck(t, "the other repository still has no applicable part", apitest.CheckOf(t, read, "foreign-whole"),
				[]string{eachHeadH2}, []string{eachHeadH2}, "yes", "")
			if tc.names {
				requireBranchCheck(t, "a branch named in scope", apitest.CheckOf(t, read, "all"),
					[]string{apitest.EachHeadH1, eachHeadH2}, []string{apitest.EachHeadH1, eachHeadH2}, "yes", "")
			} else {
				requireBranchCheck(t, "the part's repository and qualified branch have no intersection", apitest.CheckOf(t, read, "all"),
					[]string{apitest.EachHeadH1, eachHeadH2, eachHeadH3}, []string{apitest.EachHeadH1, eachHeadH2, eachHeadH3}, "yes", "")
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
	partInTwo := delivery.PullRequestHead{Repo: two, Number: 1, HeadRef: part, HeadSHA: eachHeadH2}
	store(delivery.PullRequestHead{Repo: one, Number: 1, HeadRef: work, HeadSHA: apitest.EachHeadH1}, nil)
	store(partInTwo, nil)
	github.Deliver(t, one, apitest.EachHeadH1, apitest.CompletedRun(61, apitest.CiCheckRun, "success"))
	github.Deliver(t, two, eachHeadH2, apitest.CompletedRun(62, apitest.CiCheckRun, "failure"))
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
	store(delivery.PullRequestHead{Repo: one, Number: 2, HeadRef: part, HeadSHA: eachHeadH3}, nil)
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
		{Repo: two, Number: 1, HeadRef: x, HeadSHA: eachHeadH2},
		{Repo: two, Number: 2, HeadRef: c, HeadSHA: eachHeadH3},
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
	testserver.RecordStored(t, handler, issue.Key, "q", eachHeadH2)
	testserver.RecordStored(t, handler, issue.Key, "c", apitest.EachHeadH1)
	testserver.RecordStored(t, handler, issue.Key, "whole", apitest.EachHeadH1)

	read := apitest.ReadResults(t, handler, issue.Key)
	qHead, cHead := []string{eachHeadH2}, []string{eachHeadH3}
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
	writeBranchCheckHead(t, rig, 1, wholeIssueRef, ciJobCommit, nil)
	const qualified = "Acme/Other:release/part"
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, apitest.CiCheckBlock("part", `branches="`+partRef+`   `+qualified+`"`)); w.Code != http.StatusCreated {
		t.Fatalf("write valid branches: status %d: %s", w.Code, w.Body)
	}
	part := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "part")
	if !slices.Equal(part.Branches, []string{partRef, qualified}) {
		t.Errorf("branches = %q, want [%s %s]", part.Branches, partRef, qualified)
	}
	requireBranchCheck(t, "no matching pull request", part, nil, nil, "no", model.ReasonNoPullRequestOnBranches)

	for _, row := range []struct{ value, message string }{
		{"", "branches must name at least one branch"},
		{"   ", "branches must name at least one branch"},
		{partRef + " release/../broken", `invalid Git branch name "release/../broken"`},
		{"@", `invalid Git branch name "@"`},
		{"/one:main", `invalid repository-qualified branch "/one:main"`},
		{"acme/:main", `invalid repository-qualified branch "acme/:main"`},
		{"acme/one:", `invalid repository-qualified branch "acme/one:"`},
		{"acme/one:release/../broken", `invalid repository-qualified branch "acme/one:release/../broken"`},
		{"acme/widgets.git:main", `invalid repository-qualified branch "acme/widgets.git:main"`},
		{"Acme/Widgets.GIT:main", `invalid repository-qualified branch "Acme/Widgets.GIT:main"`},
	} {
		w := apitest.UploadVerification(t, rig.Handler, rig.Issue, apitest.CiCheckBlock("part", `branches="`+row.value+`"`))
		t.Run(fmt.Sprintf("write branches %q", row.value), func(t *testing.T) {
			apitest.RequireRefused(t, w, http.StatusBadRequest, "INVALID_CHECK_BRANCHES", row.message)
		})
	}
}

func TestAnIssueWhoseChecksNameNoBranchComparesEachCheckWithEachOpenHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	text := apitest.CiCheckBlock("first", "") + "\n" + apitest.CiCheckBlock("second", "")
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	for _, id := range []string{"first", "second"} {
		for _, commit := range []string{ciJobCommit, ciJobHead} {
			testserver.RecordStored(t, rig.Handler, rig.Issue, id, commit)
		}
	}
	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	both := []string{ciJobCommit, ciJobHead}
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
	text := apitest.CiCheckBlock("part", apitest.CiCheckKept+` branches="`+apitest.CiJobRepository+":"+partRef+`"`) + "\n" + apitest.CiCheckBlock("whole", apitest.CiCheckKept)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	github.Deliver(t, apitest.CiJobRepository, ciJobCommit, apitest.CompletedRun(51, apitest.CiCheckRun, "success"))
	github.Deliver(t, apitest.CiJobRepository, ciJobHead, apitest.CompletedRun(52, apitest.CiCheckRun, "success"))

	read := apitest.ReadResults(t, handler, issue.Key)
	part, whole := apitest.CheckOf(t, read, "part"), apitest.CheckOf(t, read, "whole")
	if part.CI == nil || part.CI.Commit != ciJobCommit || len(part.Results) != 1 || part.PassStands.Answer != "yes" {
		t.Errorf("part's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", part.CI, len(part.Results), part.PassStands.Answer, ciJobCommit)
	}
	if whole.CI == nil || whole.CI.Commit != ciJobHead || len(whole.Results) != 1 || whole.PassStands.Answer != "yes" {
		t.Errorf("whole's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", whole.CI, len(whole.Results), whole.PassStands.Answer, ciJobHead)
	}

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &merged)
	read = apitest.ReadResults(t, handler, issue.Key)
	for id, commit := range map[string]string{"part": ciJobCommit, "whole": ciJobHead} {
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
		branchCheck = ":::check{#b1 surface=\"cli\" run=\"go test ./...\" branches=\"" + partRef + "\"}\nThe server records a result against a check.\n:::\n"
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
					rig := newDiscoveryRig(t, appKey, "FDR", branchCheck)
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
					rig := newDiscoveryRig(t, appKey, "FDR", apitest.CiCheckBlock("named", `branches="legion/work"`)+"\n"+apitest.CiCheckBlock("whole", ""))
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
