//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciRepositoryShared = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"

type ciRepositoryRead struct {
	CI           map[string]any       `json:"ci"`
	CIUnread     bool                 `json:"ci_unread"`
	Results      []ciRepositoryResult `json:"results"`
	ComparedWith []struct {
		Commit string `json:"commit"`
		Repo   string `json:"repo"`
	} `json:"compared_with"`
	PassStands struct {
		Answer   string `json:"answer"`
		Reason   string `json:"reason"`
		Subjects []struct {
			Basis struct {
				Commit      string `json:"commit"`
				PullRequest *int   `json:"pull_request"`
				Repo        string `json:"repo"`
			} `json:"basis"`
			Answer  string         `json:"answer"`
			Reason  string         `json:"reason"`
			Results []string       `json:"results"`
			CI      map[string]any `json:"ci"`
		} `json:"subjects"`
	} `json:"pass_stands"`
}

type ciRepositoryResult struct {
	ID           string `json:"id"`
	Verdict      string `json:"verdict"`
	CommitSHA    string `json:"commit_sha"`
	NotCounted   string `json:"not_counted"`
	CommitStands struct {
		Answer string `json:"answer"`
		Basis  *struct {
			PullRequest *int   `json:"pull_request"`
			Repo        string `json:"repo"`
		} `json:"basis"`
	} `json:"commit_stands"`
}

type ciRepositoryRig struct {
	handler  http.Handler
	github   *ciEachHeadGitHub
	database *store.Store
	issue    string
	write    func(repo string, number int, sha string)
}

func newCIRepositoryRig(t *testing.T) ciRepositoryRig {
	t.Helper()
	return newCIRepositoryRigOf(t, "")
}

func newCIRepositoryRigOf(t *testing.T, ciRepo string) ciRepositoryRig {
	t.Helper()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true, "Acme/Widgets": true, "acme/infra": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESRP", "acme/widgets", "A check CI proves in two repositories")
	verification := ciEachHeadVerification
	if ciRepo != "" {
		verification = ciRepoVerification(ciRepo)
	}
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	return ciRepositoryRig{handler: handler, github: github, database: database, issue: issue.Key,
		write: func(repo string, number int, sha string) {
			apitest.WriteHead(t, database, repo, number, sha, "open", issue.Key)
		}}
}

func ciRepoVerification(repo string) string {
	return strings.Replace(ciEachHeadVerification, `ci_check="go-checks"`, `ci_check="go-checks" ci_repo="`+repo+`"`, 1)
}

func (r ciRepositoryRig) Read(t *testing.T) ciRepositoryRead {
	t.Helper()
	return r.ReadAt(t, "")
}

func (r ciRepositoryRig) ReadAt(t *testing.T, at string) ciRepositoryRead {
	t.Helper()
	path := "/api/v1/issues/" + r.issue + "/results"
	if at != "" {
		path += "?at=" + at
	}
	response := apitest.DispatchRequest(t, r.handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			ciRepositoryRead
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.issue, err)
	}
	for _, check := range read.Checks {
		if check.BlockID == "c1" {
			return check.ciRepositoryRead
		}
	}
	t.Fatalf("the read of %s holds no check c1: %s", r.issue, response.Body.String())
	return ciRepositoryRead{}
}

func ciReadWants(t *testing.T, what string, ci map[string]any, want map[string]any) {
	t.Helper()
	for member, value := range want {
		got, held := ci[member]
		switch {
		case value == nil && held:
			t.Errorf("%s: the CI read %v holds %s=%v, want it left out", what, ci, member, got)
		case value != nil && got != value:
			t.Errorf("%s: the CI read %v holds %s=%v, want %v", what, ci, member, got, value)
		}
	}
}

func TestEachRepositoryAtOneCommitDerivesItsOwnCIResult(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 70, ciRepositoryShared)
	rig.write("acme/infra", 9, ciRepositoryShared)
	rig.github.Deliver(t, "acme/widgets", ciRepositoryShared, apitest.CompletedRun(61, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciRepositoryShared, apitest.CompletedRun(62, "go-checks", "failure"))
	read := rig.Read(t)

	rig.github.requireNoCIRead(t, "a read of the commit in acme/widgets and acme/infra")
	verdicts := map[string]string{}
	for _, result := range read.Results {
		if result.CommitSHA == ciRepositoryShared && result.NotCounted == "" {
			verdicts[result.ID] = result.Verdict
		}
	}
	if want := map[string]string{"ci-run:61": "pass", "ci-run:62": "fail"}; len(verdicts) != 2 || verdicts["ci-run:61"] != "pass" || verdicts["ci-run:62"] != "fail" {
		t.Fatalf("c1 counts the results %v at %s, want %v: one derived from each repository's run", verdicts, ciRepositoryShared, want)
	}
	if read.PassStands.Answer != "unknown" || read.PassStands.Reason != "pass_and_fail" {
		t.Fatalf("c1 reads %q (reason %q), want unknown for pass_and_fail", read.PassStands.Answer, read.PassStands.Reason)
	}
	ownRead := map[string]map[string]any{
		"acme/widgets": {"state": "pass", "repo": "acme/widgets", "commit": ciRepositoryShared, "result": "ci-run:61"},
		"acme/infra":   {"state": "fail", "repo": "acme/infra", "commit": ciRepositoryShared, "result": "ci-run:62"},
	}
	seen := map[string]bool{}
	for _, subject := range read.PassStands.Subjects {
		repo := subject.Basis.Repo
		if repo == "" {
			repo = "acme/widgets"
		}
		seen[repo] = true
		if subject.Answer != "unknown" || subject.Reason != "pass_and_fail" || !slices.Equal(subject.Results, []string{"ci-run:61", "ci-run:62"}) {
			t.Errorf("the head of %s#%d reads %q (reason %q) with results %v, want unknown for pass_and_fail, naming the pass ci-run:61 and the fail ci-run:62",
				repo, *subject.Basis.PullRequest, subject.Answer, subject.Reason, subject.Results)
		}
		ciReadWants(t, "the head of "+repo, subject.CI, ownRead[repo])
	}
	if len(read.PassStands.Subjects) != 2 || !seen["acme/widgets"] || !seen["acme/infra"] {
		t.Fatalf("c1's subjects are %+v, want the head of #70 of acme/widgets and of #9 of acme/infra", read.PassStands.Subjects)
	}
}

func TestEachHeadAtOneCommitNamesTheResultItsOwnRunDerived(t *testing.T) {
	t.Parallel()
	for _, each := range []struct{ conclusion, answer, reason string }{
		{"success", "yes", ""},
		{"failure", "no", "fail"},
	} {
		t.Run(each.conclusion, func(t *testing.T) {
			t.Parallel()
			rig := newCIRepositoryRig(t)
			rig.write("acme/widgets", 70, ciRepositoryShared)
			rig.write("acme/infra", 9, ciRepositoryShared)
			widgets, infra := apitest.CompletedRun(71, "go-checks", each.conclusion), apitest.CompletedRun(72, "go-checks", each.conclusion)
			widgets["completed_at"], infra["completed_at"] = "2026-11-12T11:00:00Z", "2026-11-12T10:00:00Z"
			rig.github.Deliver(t, "acme/widgets", ciRepositoryShared, widgets)
			rig.github.Deliver(t, "acme/infra", ciRepositoryShared, infra)
			read := rig.Read(t)

			own := map[string]string{"acme/widgets": "ci-run:71", "acme/infra": "ci-run:72"}
			number := map[string]int{"ci-run:71": 70, "ci-run:72": 9}
			if len(read.PassStands.Subjects) != 2 {
				t.Fatalf("c1's subjects are %+v, want the head of #70 of acme/widgets and of #9 of acme/infra", read.PassStands.Subjects)
			}
			for _, subject := range read.PassStands.Subjects {
				repo := subject.Basis.Repo
				if repo == "" {
					repo = "acme/widgets"
				}
				if subject.Answer != each.answer || subject.Reason != each.reason || !slices.Equal(subject.Results, []string{own[repo]}) {
					t.Errorf("the head of %s reads %q (reason %q) decided by %v, want %q (reason %q) decided by its own run's %s",
						repo, subject.Answer, subject.Reason, subject.Results, each.answer, each.reason, own[repo])
				}
			}
			for _, result := range read.Results {
				want, derived := number[result.ID]
				if !derived {
					continue
				}
				if basis := result.CommitStands.Basis; result.CommitStands.Answer != "at_basis" || basis == nil || basis.PullRequest == nil || *basis.PullRequest != want {
					t.Errorf("the result %s stands %+v at %+v, want at_basis at #%d, the head its run was read at", result.ID, result.CommitStands.Answer, basis, want)
				}
				delete(number, result.ID)
			}
			if len(number) != 0 {
				t.Errorf("c1's results hold no result %v", number)
			}
		})
	}
}

func TestTheCIReadNamesItsHeadAndTheResultItDerived(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/widgets", 71, ciEachHeadH2)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(63, "go-checks", "success"))
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH2, apitest.PendingRun(64, "go-checks", "in_progress"))
	read := rig.Read(t)

	if !slices.ContainsFunc(read.Results, func(result ciRepositoryResult) bool {
		return result.ID == "ci-run:63" && result.CommitSHA == ciEachHeadH1
	}) {
		t.Fatalf("c1's results %+v hold no result ci-run:63 at %s", read.Results, ciEachHeadH1)
	}
	want := map[string]map[string]any{
		ciEachHeadH1: {"state": "pass", "commit": ciEachHeadH1, "repo": "acme/widgets", "result": "ci-run:63"},
		ciEachHeadH2: {"state": "no_result", "case": "not_completed", "commit": ciEachHeadH2, "repo": "acme/widgets", "result": nil},
		ciEachHeadH3: {"state": "unread", "commit": ciEachHeadH3, "repo": "acme/infra", "result": nil},
	}
	for _, subject := range read.PassStands.Subjects {
		wanted, named := want[subject.Basis.Commit]
		if !named {
			t.Fatalf("c1 names a subject at %s, which no pull request of the test is open at", subject.Basis.Commit)
		}
		ciReadWants(t, "the head at "+subject.Basis.Commit, subject.CI, wanted)
		delete(want, subject.Basis.Commit)
	}
	if len(want) != 0 {
		t.Fatalf("c1 names no subject at %v", want)
	}
	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "no_result", "commit": ciEachHeadH2, "repo": "acme/widgets", "result": nil})

	t.Run("no head", func(t *testing.T) {
		t.Parallel()
		rig := newCIRepositoryRig(t)
		read := rig.Read(t)
		ciReadWants(t, "c1's read with no pull request", read.CI,
			map[string]any{"state": "no_result", "case": "no_head", "commit": nil, "repo": nil, "result": nil})
	})
}

const (
	ciRepoWidgetsNewest = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	ciRepoWidgetsOlder  = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	ciRepoInfraTimed    = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	ciRepoInfraUntimed  = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	ciRepoWidgetsMerge  = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
)

func ciSubjectCommits(read ciRepositoryRead) []string {
	commits := make([]string, 0, len(read.PassStands.Subjects))
	for _, subject := range read.PassStands.Subjects {
		commits = append(commits, subject.Basis.Commit)
	}
	return commits
}

func writeWidgetsMergedLastAtTheLowerNumber(t *testing.T, rig ciRepositoryRig) {
	t.Helper()
	apitest.WriteKnownMergeOnBase(t, rig.database, "acme/widgets", 69, ciRepoWidgetsNewest, rig.issue, "main", ciRepoWidgetsMerge)
	apitest.WriteHead(t, rig.database, "acme/widgets", 70, ciRepoWidgetsOlder, "merged", rig.issue)
}

func TestACheckNamingItsRepositoryStandsOnThatRepositorysHeadAlone(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	if written := apitest.UploadVerification(t, rig.handler, rig.issue, ciRepoVerification("acme/widgets")); written.Code != http.StatusCreated {
		t.Fatalf("add ci_repo to the existing check: status=%d body=%s, want 201", written.Code, written.Body.String())
	}
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/infra/pull/9")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(81, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(82, "lint", "success"))
	read := rig.Read(t)

	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the head of acme/widgets, the repository it names",
			read.PassStands.Answer, read.PassStands.Reason)
	}
	if subjects := read.PassStands.Subjects; len(subjects) != 1 {
		t.Errorf("c1's subjects are %+v, want the head of #70 of acme/widgets alone", subjects)
	} else {
		subject := subjects[0]
		if subject.Basis.Commit != ciEachHeadH1 || subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != 70 {
			t.Errorf("c1's subject is %+v, want the head of #70 of acme/widgets at %s", subject.Basis, ciEachHeadH1)
		}
		ciReadWants(t, "the subject of c1", subject.CI, map[string]any{"state": "pass", "commit": ciEachHeadH1, "repo": "acme/widgets"})
	}
	requireCheckMember(t, servedCheckMembers(t, rig.handler, rig.issue), "c1", "ci_repo", `"acme/widgets"`)
	rig.github.requireNoCIRead(t, "the reads of c1, which names acme/widgets")
}

// If this test fails because it is brittle, delete it.
func TestACheckNamingItsRepositoryReadsNoOnAFailThere(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(81, "go-checks", "failure"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(82, "lint", "success"))
	read := rig.Read(t)

	if read.PassStands.Answer != "no" {
		t.Errorf("c1 reads %q (reason %q), want no: go-checks failed at the head of acme/widgets", read.PassStands.Answer, read.PassStands.Reason)
	}
	subjects := read.PassStands.Subjects
	if len(subjects) != 1 || subjects[0].Basis.Commit != ciEachHeadH1 || subjects[0].Answer != "no" || subjects[0].Reason != "fail" {
		t.Fatalf("c1's subjects are %+v, want the head of #70 of acme/widgets (%s) alone, reading no for fail", subjects, ciEachHeadH1)
	}
}

func TestACheckNamingItsRepositoryDerivesNothingFromAnotherRepositorysRun(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(83, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(84, "go-checks", "failure"))
	read := rig.Read(t)

	for _, result := range read.Results {
		if result.ID == "ci-run:84" {
			t.Errorf("c1 holds %+v, a result derived from the run of acme/infra, which is no repository of c1", result)
		}
	}
	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the head of acme/widgets, and the fail of acme/infra is no answer of c1",
			read.PassStands.Answer, read.PassStands.Reason)
	}
}

func TestACheckNamingItsRepositoryReadsItsOwnOpenHeadOfALowerNumber(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 5, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(85, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(86, "go-checks", "success"))
	read := rig.Read(t)

	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciEachHeadH1, "result": "ci-run:85"})
}

func TestAReadAtAnotherRepositorysHeadIsNotDerivedThere(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(81, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(82, "go-checks", "success"))
	read := rig.ReadAt(t, ciEachHeadH3)

	ciReadWants(t, "c1's read at the head of acme/infra", read.CI, map[string]any{"state": "no_result", "case": "not_derived_at", "commit": ciEachHeadH3, "repo": nil})
}

func TestACheckNamingItsRepositoryReadsItsRowsWhateverTheirCase(t *testing.T) {
	t.Parallel()
	for _, each := range []struct{ name, ciRepo, row string }{
		{"a row with capitals", "acme/widgets", "Acme/Widgets"},
		{"a ci_repo with capitals", "Acme/Widgets", "acme/widgets"},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRepositoryRigOf(t, each.ciRepo)
			rig.write(each.row, 70, ciEachHeadH1)
			rig.write("acme/infra", 9, ciEachHeadH3)
			rig.github.Deliver(t, each.row, ciEachHeadH1, apitest.CompletedRun(81, "go-checks", "success"))
			rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(82, "go-checks", "failure"))
			read := rig.Read(t)

			if read.PassStands.Answer != "yes" {
				t.Errorf("c1 (ci_repo %s) reads %q (reason %q), want yes: go-checks passed at the head of %s#70, of the repository it names",
					each.ciRepo, read.PassStands.Answer, read.PassStands.Reason, each.row)
			}
			if subjects := ciSubjectCommits(read); !slices.Equal(subjects, []string{ciEachHeadH1}) {
				t.Errorf("c1's subjects are at %v, want the head of %s#70 (%s) alone", subjects, each.row, ciEachHeadH1)
			}
			ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": each.row, "commit": ciEachHeadH1})
			requireCheckMember(t, servedCheckMembers(t, rig.handler, rig.issue), "c1", "ci_repo", `"`+each.ciRepo+`"`)
		})
	}
}

func TestACheckNamingItsRepositoryReadsTheHeadThatMergedLastThere(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/infra", 9, ciEachHeadH3)
	writeWidgetsMergedLastAtTheLowerNumber(t, rig)
	rig.github.Deliver(t, "acme/widgets", ciRepoWidgetsNewest, apitest.CompletedRun(87, "go-checks", "success"))
	rig.github.Deliver(t, "acme/widgets", ciRepoWidgetsOlder, apitest.CompletedRun(88, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(89, "go-checks", "success"))
	read := rig.Read(t)

	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciRepoWidgetsNewest, "result": "ci-run:87"})
	if subjects := ciSubjectCommits(read); !slices.Equal(subjects, []string{ciRepoWidgetsNewest}) {
		t.Errorf("c1's subjects are at %v, want the final head of #69 of acme/widgets (%s) alone", subjects, ciRepoWidgetsNewest)
	}
	rig.github.requireNoCIRead(t, "c1's read at the head that merged last in acme/widgets")
}

func TestACheckNamingItsRepositoryReadAtAnOlderMergeThereReadsItsOwnRunAlone(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	writeWidgetsMergedLastAtTheLowerNumber(t, rig)
	rig.write("acme/infra", 9, ciRepoWidgetsOlder)
	rig.github.Deliver(t, "acme/widgets", ciRepoWidgetsNewest, apitest.CompletedRun(101, "go-checks", "success"))
	rig.github.Deliver(t, "acme/widgets", ciRepoWidgetsOlder, apitest.CompletedRun(102, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciRepoWidgetsOlder, apitest.CompletedRun(103, "go-checks", "failure"))
	read := rig.ReadAt(t, ciRepoWidgetsOlder)

	ciReadWants(t, "c1's read at the final head of #70 of acme/widgets", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciRepoWidgetsOlder, "result": "ci-run:102"})
	if !slices.ContainsFunc(read.Results, func(result ciRepositoryResult) bool {
		return result.ID == "ci-run:102" && result.Verdict == "pass" && result.CommitSHA == ciRepoWidgetsOlder
	}) {
		t.Errorf("c1 holds the results %+v, want among them ci-run:102, the pass derived from the run of acme/widgets at %s",
			read.Results, ciRepoWidgetsOlder)
	}
	for _, result := range read.Results {
		if result.ID == "ci-run:103" || result.Verdict == "fail" {
			t.Errorf("c1 holds %+v, want no result derived from the run of acme/infra (ci-run:103) and no fail: acme/infra is no repository of c1", result)
		}
	}
	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 at %s reads %q (reason %q), want yes: go-checks passed there in acme/widgets, and the fail of acme/infra there is no answer of c1",
			ciRepoWidgetsOlder, read.PassStands.Answer, read.PassStands.Reason)
	}
	rig.github.requireNoCIRead(t, "c1's read at "+ciRepoWidgetsOlder)
}

func TestACheckNamingItsRepositoryIsNotHeldByAnotherRepositorysUnorderedMerges(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	writeWidgetsMergedLastAtTheLowerNumber(t, rig)
	apitest.WriteHead(t, rig.database, "acme/infra", 9, ciRepoInfraTimed, "merged", rig.issue)
	apitest.WriteHead(t, rig.database, "acme/infra", 10, ciRepoInfraUntimed, "merged", rig.issue)
	if _, err := rig.database.Pool.Exec(t.Context(),
		`update pull_request_heads set merged_at = null where repo = 'acme/infra' and number = 10`); err != nil {
		t.Fatalf("leave acme/infra#10 with no time of merge: %v", err)
	}
	rig.github.Deliver(t, "acme/widgets", ciRepoWidgetsNewest, apitest.CompletedRun(87, "go-checks", "success"))
	read := rig.Read(t)

	if read.CI["case"] == "read_failed" {
		t.Fatalf("c1's read is %v, want no read_failed: the merges of acme/widgets, the repository c1 names, can be ordered", read.CI)
	}
	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciRepoWidgetsNewest})
	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the final head of #69 of acme/widgets, which merged last there",
			read.PassStands.Answer, read.PassStands.Reason)
	}
}

func TestACheckNamingItsRepositoryReadsReadFailedWhereItsOwnMergesCannotBeOrdered(t *testing.T) {
	t.Parallel()
	write := func(rig ciRepositoryRig) {
		t.Helper()
		writeWidgetsMergedLastAtTheLowerNumber(t, rig)
		apitest.WriteHead(t, rig.database, "acme/infra", 9, ciRepoInfraTimed, "merged", rig.issue)
		apitest.WriteHead(t, rig.database, "acme/infra", 10, ciRepoInfraUntimed, "merged", rig.issue)
		if _, err := rig.database.Pool.Exec(t.Context(),
			`update pull_request_heads set merged_at = null where repo = 'acme/widgets' and number = 70`); err != nil {
			t.Fatalf("leave acme/widgets#70 with no time of merge: %v", err)
		}
		rig.github.Deliver(t, "acme/widgets", ciRepoWidgetsNewest, apitest.CompletedRun(104, "go-checks", "success"))
		rig.github.Deliver(t, "acme/widgets", ciRepoWidgetsOlder, apitest.CompletedRun(105, "go-checks", "success"))
		rig.github.Deliver(t, "acme/infra", ciRepoInfraTimed, apitest.CompletedRun(106, "go-checks", "success"))
		rig.github.Deliver(t, "acme/infra", ciRepoInfraUntimed, apitest.CompletedRun(107, "go-checks", "success"))
	}

	rig := newCIRepositoryRigOf(t, "acme/widgets")
	write(rig)
	read := rig.Read(t)

	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "unread", "case": "read_failed", "commit": nil, "repo": nil})
	if !read.CIUnread {
		t.Error("c1 reads no head, since Dispatch cannot order the merges, and carries no ci_unread")
	}
	if read.PassStands.Answer != "unknown" || read.PassStands.Reason != "read_failed" {
		t.Errorf("c1 reads %q (reason %q), want unknown for read_failed: Dispatch cannot tell which merge of acme/widgets, the repository c1 names, is the newest",
			read.PassStands.Answer, read.PassStands.Reason)
	}
	commits := make([]string, 0, len(read.ComparedWith))
	for _, basis := range read.ComparedWith {
		commits = append(commits, basis.Commit)
		if basis.Commit == ciRepoInfraTimed || basis.Commit == ciRepoInfraUntimed || basis.Repo == "acme/infra" {
			t.Errorf("c1 is compared with %+v, want no basis of acme/infra: R3, a check that names acme/widgets is compared with that repository's pull request heads alone", basis)
		}
	}
	slices.Sort(commits)
	if want := []string{ciRepoWidgetsNewest, ciRepoWidgetsOlder}; !slices.Equal(commits, want) {
		t.Errorf("c1 is compared with the commits %v, want exactly %v, the final heads of #69 and #70 of acme/widgets: R3, a check that names acme/widgets is compared with that repository's pull request heads alone",
			commits, want)
	}
	rig.github.requireNoCIRead(t, "c1's read where it cannot order the merges of acme/widgets")

	plain := newCIRepositoryRig(t)
	write(plain)
	read = plain.Read(t)

	ciReadWants(t, "c1 naming no repository", read.CI, map[string]any{"state": "unread", "case": "read_failed", "commit": nil, "repo": nil})
	if read.PassStands.Answer != "unknown" || read.PassStands.Reason != "read_failed" {
		t.Errorf("c1 naming no repository reads %q (reason %q), want unknown for read_failed: Dispatch cannot tell which of the issue's merges is the newest",
			read.PassStands.Answer, read.PassStands.Reason)
	}
}

func TestACheckNamingNoRepositoryReadsEveryRepositorysOpenHead(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(91, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(92, "go-checks", "failure"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH1, apitest.CompletedRun(94, "go-checks", "failure"))
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH3, apitest.CompletedRun(95, "go-checks", "success"))
	read := rig.Read(t)

	want := map[string]map[string]any{
		ciEachHeadH1: {"state": "pass", "repo": "acme/widgets", "commit": ciEachHeadH1, "result": "ci-run:91"},
		ciEachHeadH3: {"state": "fail", "repo": "acme/infra", "commit": ciEachHeadH3, "result": "ci-run:92"},
	}
	for _, subject := range read.PassStands.Subjects {
		wanted, named := want[subject.Basis.Commit]
		if !named {
			t.Fatalf("c1 names a subject at %s, which no pull request of the test is open at", subject.Basis.Commit)
		}
		ciReadWants(t, "the head at "+subject.Basis.Commit, subject.CI, wanted)
		delete(want, subject.Basis.Commit)
	}
	if len(want) != 0 {
		t.Errorf("c1 names no subject at %v", want)
	}
	if read.PassStands.Answer != "no" {
		t.Errorf("c1 reads %q (reason %q), want no: go-checks failed at the head of acme/infra", read.PassStands.Answer, read.PassStands.Reason)
	}
	rig.github.requireNoCIRead(t, "c1's read at the heads of acme/widgets and acme/infra")
}

func TestACheckNamingARepositoryWithNoPullRequestReadsNoHead(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/other")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(93, "go-checks", "success"))
	read := rig.Read(t)

	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "no_result", "case": "no_head", "repo": "acme/other", "commit": nil, "result": nil})
	if read.PassStands.Answer != "no" {
		t.Errorf("c1 reads %q (reason %q), want no: the issue has no pull request in acme/other", read.PassStands.Answer, read.PassStands.Reason)
	}
	rig.github.requireNoCIRead(t, "c1's read, which names acme/other")
}

func TestACheckNamingItsRepositoryWithAGitSuffixReadsItsRows(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRigOf(t, "acme/widgets.git")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(97, "go-checks", "success"))
	rig.github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(98, "lint", "success"))
	read := rig.Read(t)

	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the head of acme/widgets, the repository acme/widgets.git names",
			read.PassStands.Answer, read.PassStands.Reason)
	}
	if subjects := ciSubjectCommits(read); !slices.Equal(subjects, []string{ciEachHeadH1}) {
		t.Errorf("c1's subjects are at %v, want the head of #70 of acme/widgets (%s) alone", subjects, ciEachHeadH1)
	}
	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciEachHeadH1, "result": "ci-run:97"})
	requireCheckMember(t, servedCheckMembers(t, rig.handler, rig.issue), "c1", "ci_repo", `"acme/widgets.git"`)
	rig.github.requireNoCIRead(t, "the reads of c1, which names acme/widgets.git")
}

func TestACIDerivedResultUsesAProvenMergedForkBesideAnUnprovenOpenParent(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	for _, parentLast := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent-learned-last=%t", parentLast), func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiscoveryRig(t, appKey, "MERGEDCI")
				rig.Upload(t, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
				database := rig.stack.rig.Database
				early, late := rig.clock.Now().Add(-2*time.Hour), rig.clock.Now().Add(-time.Hour)
				forkAt, parentAt := late, early
				if parentLast {
					forkAt, parentAt = early, late
				}
				proven := func() {
					apitest.WriteKnownMergeOnBase(t, database, parityRepo, 7, unheadedCommit, rig.issue, "main", apitest.MergeCommit)
					if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
						set event_at = $2, checked_at = $2, merged_at = $2
						where repo = $1 and number = 7`, parityRepo, forkAt); err != nil {
						t.Fatal(err)
					}
				}
				parent := func() {
					storeParityParentHead(t, database, 7, unheadedCommit, rig.issue, parentAt)
					if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
						set attribution_source = 'commit_message', attribution_complete = false,
							attribution_whole_read_at = null
						where repo = $1 and number = 7`, parityParentRepo); err != nil {
						t.Fatal(err)
					}
				}
				if parentLast {
					proven()
					parent()
				} else {
					parent()
					proven()
				}
				rig.github.Answer(parityPull+" of "+parityParentRepo, discoveryServerError)
				rig.stack.record.Webhook(parityRepo, unheadedCommit, apitest.CiCheckRun, 11, "completed", "success", apitest.CiRunCompletedAt)
				before := len(rig.stack.counter.Requests())
				read, _ := rig.Read(t, caller, "the shared CI read whose only open subject is unproven")
				if sent := rig.stack.counter.Requests()[before:]; len(sent) != 0 {
					t.Errorf("the stored CI read sent GitHub requests: %+v", sent)
				}
				check := apitest.CheckOf(t, read, "c1")
				if check.CI == nil || check.CI.State != model.CIStatePass {
					t.Fatalf("CI is %+v, want the shared commit's pass", check.CI)
				}
				if check.PassStands.Answer != model.PassStandsUnknown || len(check.PassStands.Subjects) != 1 {
					t.Fatalf("c1 stands %+v, want one unproven open subject and unknown", check.PassStands)
				}
				subject := check.PassStands.Subjects[0]
				if subject.Basis.Repo != parityParentRepo || subject.Answer != model.PassStandsUnknown ||
					subject.Reason != model.PassSubjectReasonReadFailed {
					t.Errorf("the open subject is %+v, want the unproven parent's read_failed", subject)
				}
				result := apitest.ResultRead(t, read, "c1", check.CI.Result)
				standing := result.CommitStands
				if standing == nil || standing.Answer != model.CommitAtBasis || standing.Basis == nil ||
					!standing.Basis.Merged || standing.Basis.PullRequest == nil || *standing.Basis.PullRequest != 7 ||
					standing.Basis.Repo == parityParentRepo {
					t.Errorf("derived result stands %+v, want the proven merged fork's pull request 7", standing)
				}
			})
		})
	}
}
