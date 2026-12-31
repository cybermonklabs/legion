//go:build testhooks

package ciresults_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/checkstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	manyHeadsOwn   = "acme/widgets"
	manyHeadsTools = "acme/tools"
	manyHeadsInfra = "acme/infra"
)

type manyHead struct {
	repo   string
	number int
	commit string
}

func (h manyHead) String() string {
	return fmt.Sprintf("%s#%d at %s", h.repo, h.number, h.commit)
}

func manyHeads() []manyHead {
	var heads []manyHead
	for index, number := range []int{70, 71, 72, 73} {
		heads = append(heads, manyHead{repo: manyHeadsOwn, number: number, commit: fmt.Sprintf("a%039x", index+1)})
	}
	for index, number := range []int{7, 8, 9} {
		heads = append(heads, manyHead{repo: manyHeadsTools, number: number, commit: fmt.Sprintf("b%039x", index+1)})
	}
	for index, number := range []int{17, 18, 19} {
		heads = append(heads, manyHead{repo: manyHeadsInfra, number: number, commit: fmt.Sprintf("c%039x", index+1)})
	}
	return heads
}

func TestTenOpenHeadsInThreeRepositoriesAreEachASubject(t *testing.T) {
	t.Parallel()
	heads := manyHeads()
	handler, database := testserver.ResultsGitHubAnswering(t,
		map[string]bool{manyHeadsOwn: true, manyHeadsTools: true, manyHeadsInfra: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := testserver.IssueInRepository(t, handler, "MANY", manyHeadsOwn, "Work in ten pull requests across three repositories").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", checkstest.SiblingChecks)
	var links []string
	for _, head := range heads {
		attributed := issue
		if head.repo != manyHeadsOwn {
			attributed = ""
			links = append(links, fmt.Sprintf("https://github.com/%s/pull/%d", head.repo, head.number))
		}
		apitest.WriteHead(t, database, head.repo, head.number, head.commit, "open", attributed)
	}
	apitest.LinkPullRequests(t, handler, issue, links...)
	tenth := heads[len(heads)-1]
	for _, head := range heads {
		testserver.EachHeadResult(t, handler, issue, "k1", "tester", "pass", head.commit)
		if head != tenth {
			testserver.EachHeadResult(t, handler, issue, "k3", "tester", "pass", head.commit)
		}
	}

	read := apitest.ReadResults(t, handler, issue)
	for _, check := range []string{"k1", "k3"} {
		answered := apitest.CheckOf(t, read, check)
		if got := manyHeadsOf(answered.ComparedWith); !slices.Equal(got, manyHeadNames(heads)) {
			t.Errorf("%s compares with %q, want exactly the ten open heads %q", check, got, manyHeadNames(heads))
		}
		subjects := make([]model.CheckBasis, 0, len(answered.PassStands.Subjects))
		for _, subject := range answered.PassStands.Subjects {
			subjects = append(subjects, subject.Basis)
		}
		if got := manyHeadsOf(subjects); !slices.Equal(got, manyHeadNames(heads)) {
			t.Errorf("%s names the subjects %q, want exactly the ten open heads %q", check, got, manyHeadNames(heads))
		}
	}
	if stands := apitest.CheckOf(t, read, "k1").PassStands; stands.Answer != model.PassStandsYes {
		t.Errorf("k1, with a pass at each of the ten heads, answers %s, want yes", passText(stands))
	}
	k3 := apitest.CheckOf(t, read, "k3").PassStands
	if k3.Answer != model.PassStandsNo {
		t.Errorf("k3, with a pass at nine heads and none at %s, answers %s, want no", tenth, passText(k3))
	}
	for _, subject := range k3.Subjects {
		want, reason := model.PassStandsYes, ""
		if manyHeadOf(subject.Basis) == tenth.String() {
			want, reason = model.PassStandsNo, model.PassSubjectReasonNoResult
		}
		if subject.Answer != want || subject.Reason != reason {
			t.Errorf("k3's subject %s answers %q (reason %q), want %q (reason %q)", manyHeadOf(subject.Basis), subject.Answer, subject.Reason, want, reason)
		}
	}

	at := heads[5]
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results?at="+at.commit, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s at %s: status=%d body=%s", issue, at, response.Code, response.Body.String())
	}
	atHead := apitest.DecodeBody[apitest.IssueResults](t, response)
	for _, check := range []string{"k1", "k3"} {
		answered := apitest.CheckOf(t, atHead, check)
		if len(answered.ComparedWith) != 1 || answered.ComparedWith[0].Kind != model.CheckBasisNamed || answered.ComparedWith[0].Commit != at.commit {
			t.Errorf("%s read at %s compares with %+v, want that one commit alone", check, at, answered.ComparedWith)
		}
		stands := answered.PassStands
		if stands.Answer != model.PassStandsYes || stands.Commit != at.commit || len(stands.Subjects) != 0 {
			t.Errorf("%s read at %s answers %s at %q with the subjects %+v, want yes at that commit, its pass there, with no subject",
				check, at, passText(stands), stands.Commit, stands.Subjects)
		}
	}
}

func manyHeadNames(heads []manyHead) []string {
	names := make([]string, 0, len(heads))
	for _, head := range heads {
		names = append(names, head.String())
	}
	slices.Sort(names)
	return names
}

func manyHeadsOf(bases []model.CheckBasis) []string {
	names := make([]string, 0, len(bases))
	for _, basis := range bases {
		names = append(names, manyHeadOf(basis))
	}
	slices.Sort(names)
	return names
}

func manyHeadOf(basis model.CheckBasis) string {
	repo := basis.Repo
	if repo == "" {
		repo = manyHeadsOwn
	}
	if basis.PullRequest == nil {
		return fmt.Sprintf("%s %s at %s, no pull request", basis.Kind, repo, basis.Commit)
	}
	return manyHead{repo: repo, number: *basis.PullRequest, commit: basis.Commit}.String()
}
