//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	applicabilityPrimary = "acme/widgets"
	applicabilitySource  = "acme/legion"
	applicabilityHead    = "9191919191919191919191919191919191919191"
	applicabilityOther   = "9292929292929292929292929292929292929292"
	applicabilityMerge   = "9393939393939393939393939393939393939393"
	applicabilityLive    = "9494949494949494949494949494949494949494"
)

// If this test fails because it is brittle, delete it.
func TestCheckRepositoryApplicabilityRoundTrips(t *testing.T) {
	t.Parallel()
	t.Run("native writes and required heads", func(t *testing.T) {
		github := &apitest.LinkedGitHub{
			Held: map[string][]string{
				applicabilityPrimary: {apitest.HeadCommit, applicabilityHead, applicabilityOther},
				applicabilitySource:  {applicabilityHead},
			},
			Pulls: map[string]string{applicabilitySource + "#9": "open"},
		}
		var broken *apitest.InvalidLoadOnceStore
		handler, database, deps := testserver.LinkedRepositoriesGitHubWith(t, github, testserver.TestServerOptions{
			Settle: time.Hour, BrowserPeers: true,
			Persistence: func(database *store.Store) docs.VersionedStore {
				broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
				return broken
			},
		})
		documents := deps.Docs.(*docs.Service)
		issue := testserver.IssueInRepository(t, handler, "SCOPE", applicabilityPrimary, "Primary infrastructure and Legion source")
		apitest.LinkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9")
		apitest.WriteHead(t, database, applicabilityPrimary, 70, apitest.HeadCommit, "open", issue.Key)
		id := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			apitest.CiCheckBlock("source", `ci_repo="acme/legion" run="Read the source head."`)+"\n"+
				apitest.CiCheckBlock("unscoped", `run="Read all required heads."`)).Artifact.ID
		read := func() apitest.IssueResults { return apitest.ReadResults(t, handler, issue.Key) }
		requireScope := func(stage string) {
			t.Helper()
			check := apitest.CheckOf(t, read(), "source")
			if check.CIRepo != "Acme/Legion.git" || check.CICheck != "" || check.CI != nil {
				t.Fatalf("%s lost ordinary applicability or derived CI: %+v", stage, check)
			}
		}
		if got := apitest.CheckOf(t, read(), "source"); got.CIRepo != applicabilitySource || got.PassStands.Answer == model.PassStandsYes || len(got.ComparedWith) != 0 || got.CI != nil || len(got.Results) != 0 {
			t.Fatalf("a missing source head must not fall back to the primary or derive CI: %+v", got)
		}
		if response := apitest.ApplyOp(t, handler, id, map[string]any{
			"op": "retype", "block": "source", "type": "check",
			"attributes": map[string]any{"ci_repo": "Acme/Legion.git", "run": "Read the source head."},
		}); response.Code != http.StatusOK {
			t.Fatalf("update ordinary applicability: %d %s", response.Code, response.Body.String())
		}
		requireScope("native update")
		markdown := testserver.DocumentMarkdown(t, handler, id)
		broken.FailNextLoad(id)
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
			map[string]any{"markdown": markdown + "\nRebuilt.\n"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("rebuild scoped document: %d %s", response.Code, response.Body.String())
		}
		requireScope("rebuild")
		apitest.WriteBrowserDocument(t, documents, id, testserver.DocumentMarkdown(t, handler, id)+"\n"+
			apitest.CiCheckBlock("repaired", apitest.CiCheckKept+` ci_repo="acme/legion" run="Read it."`))
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatal(err)
		}
		requireScope("settlement")
		if repaired := apitest.CheckOf(t, read(), "repaired"); repaired.CIRepo != applicabilitySource || repaired.CICheck != "" || repaired.CI != nil {
			t.Fatalf("settlement erased ordinary scope with broken CI derivation: %+v", repaired)
		}
		testserver.RecordStored(t, handler, issue.Key, "source", applicabilityHead)
		apitest.WriteHead(t, database, applicabilitySource, 9, applicabilityHead, "open", "")
		check := apitest.CheckOf(t, read(), "source")
		if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.Repo != applicabilitySource || check.PassStands.Subjects[0].Basis.Commit != applicabilityHead || check.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("the wrong-repository same-SHA pass satisfied source applicability: %+v", check)
		}
		if len(check.Results) != 1 || check.Results[0].CommitStands == nil || check.Results[0].CommitStands.Answer != model.CommitOtherCommit {
			t.Fatalf("the primary result was reassigned to the source: %+v", check.Results)
		}
		testserver.RecordStored(t, handler, issue.Key, "source", applicabilityHead)
		if got := apitest.CheckOf(t, read(), "source"); got.PassStands.Answer != model.PassStandsYes || got.CI != nil || len(got.Results) != 2 {
			t.Fatalf("a real source-owned pass should stand with no primary pass or derived CI: %+v", got)
		}
		testserver.RecordStored(t, handler, issue.Key, "unscoped", applicabilityHead)
		if got := apitest.CheckOf(t, read(), "unscoped"); got.PassStands.Answer == model.PassStandsYes || len(got.PassStands.Subjects) != 2 {
			t.Fatalf("source-only evidence replaced an unscoped primary-head obligation: %+v", got)
		}
		apitest.WriteHead(t, database, applicabilityPrimary, 71, applicabilityOther, "open", issue.Key)
		testserver.RecordStored(t, handler, issue.Key, "unscoped", apitest.HeadCommit)
		if got := apitest.CheckOf(t, read(), "unscoped"); got.PassStands.Answer == model.PassStandsYes || len(got.PassStands.Subjects) != 3 {
			t.Fatalf("an unscoped check lost a previously required open head: %+v", got)
		}
		testserver.RecordStored(t, handler, issue.Key, "unscoped", applicabilityOther)
		if got := apitest.CheckOf(t, read(), "unscoped"); got.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("all three native required-head passes should stand: %+v", got)
		}
		apitest.WriteBrowserDocument(t, documents, id, strings.Replace(testserver.DocumentMarkdown(t, handler, id), `ci_repo="Acme/Legion.git"`, `ci_repo="acme/.."`, 1))
		if got := apitest.CheckOf(t, read(), "source"); got.PassStands.Answer == model.PassStandsYes || len(got.ComparedWith) != 0 {
			t.Fatalf("invalid nonempty scope fell back to unscoped heads: %+v", got)
		}
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatal(err)
		}
		if got := apitest.CheckOf(t, read(), "source"); got.CIRepo != "" || got.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("removing invalid scope manufactured a standing pass: %+v", got)
		}
	})
	t.Run("an unrelated primary merge cannot satisfy a source check", func(t *testing.T) {
		handler, database := testserver.LinkedRepositoriesGitHub(t, applicabilityBranchGitHub())
		issue := testserver.IssueInRepository(t, handler, "BRANCH", applicabilityPrimary, "Source branches remain their own")
		apitest.LinkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9")
		apitest.WriteKnownMergeOnBase(t, database, applicabilitySource, 9, applicabilityHead, "", "source-release", applicabilityMerge)
		apitest.WriteKnownMergeOnBase(t, database, applicabilityPrimary, 70, apitest.HeadCommit, issue.Key, "main", apitest.BaseMergeCommit)
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			apitest.CiCheckBlock("after", `ci_repo="acme/legion" when="after_merge"`)+"\n"+
				apitest.CiCheckBlock("default", `ci_repo="acme/legion" when="default_branch"`))
		for _, id := range []string{"after", "default"} {
			testserver.RecordStored(t, handler, issue.Key, id, apitest.BaseMergeCommit)
			if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), id); check.PassStands.Answer == model.PassStandsYes {
				t.Fatalf("primary branch satisfied source-scoped %s: %+v", id, check)
			}
		}
		sideResult := testserver.RecordStored(t, handler, issue.Key, "after", applicabilityMerge)
		read := apitest.ReadResults(t, handler, issue.Key)
		apitest.ComparedNothing(t, read, "after", model.ReasonNotMerged, model.PassStandsNo)
		apitest.StandsAt(t, read, "after", sideResult.ID, "a source result at a side merge", model.CommitOtherCommit, false)
		apitest.WriteKnownMergeOnBase(t, database, applicabilitySource, 10, applicabilityLive, "", "main", applicabilityOther)
		if _, err := database.Pool.Exec(context.Background(), `update pull_request_heads set head_ref = 'source-release' where repo = $1 and number = 10`, applicabilitySource); err != nil {
			t.Fatal(err)
		}
		apitest.WriteResultsBranchMembership(t, database, applicabilitySource, "main", applicabilityOther, []string{applicabilityLive}, []string{applicabilityMerge})
		apitest.WriteHead(t, database, applicabilitySource, 11, applicabilityLive, "open", issue.Key)
		testserver.RecordStored(t, handler, issue.Key, "default", applicabilityLive)
		check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "default")
		if check.PassStands.Answer != model.PassStandsYes || len(check.ComparedWith) != 1 || check.ComparedWith[0].Repo != applicabilitySource || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != applicabilityOther {
			t.Fatalf("default_branch did not use the source repository's containing landing: %+v", check)
		}
		apitest.LinkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9", "https://github.com/"+applicabilitySource+"/pull/10")
		testserver.RecordStored(t, handler, issue.Key, "after", applicabilityLive)
		after := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "after")
		if after.PassStands.Answer != model.PassStandsYes || len(after.ComparedWith) != 1 ||
			after.ComparedWith[0].Repo != applicabilitySource || after.ComparedWith[0].Branch != "main" ||
			after.ComparedWith[0].MergeCommit != applicabilityOther {
			t.Fatalf("after_merge did not use the linked default-branch merge: %+v", after)
		}
	})
}

func TestRepositoryScopedAfterMergeRequiresItsSourceMerge(t *testing.T) {
	t.Parallel()
	github := applicabilityBranchGitHub()
	github.Pulls[applicabilitySource+"#9"] = "open"
	handler, database := testserver.LinkedRepositoriesGitHub(t, github)
	issue := testserver.IssueInRepository(t, handler, "UNMERGED", applicabilityPrimary, "Source checks before any merge")
	apitest.LinkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9")
	apitest.WriteHead(t, database, applicabilitySource, 9, applicabilityLive, "open", "")
	apitest.SeedAfterMergeMain(t, database, applicabilitySource, applicabilityLive)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("after", `ci_repo="acme/legion" when="after_merge"`)+"\n"+
			apitest.CiCheckBlock("default", `ci_repo="acme/legion" when="default_branch"`))
	afterResult := testserver.RecordStored(t, handler, issue.Key, "after", applicabilityLive)
	defaultResult := testserver.RecordStored(t, handler, issue.Key, "default", applicabilityLive)
	for _, result := range []displaymodel.CheckResult{afterResult, defaultResult} {
		if repo := apitest.StoredCommitRepo(t, database, result); repo == nil || *repo != applicabilitySource {
			t.Fatalf("result %s was not stored with source repository ownership: %+v", result.ID, result)
		}
	}
	read := apitest.ReadResults(t, handler, issue.Key)
	apitest.ComparedNothing(t, read, "after", model.ReasonNotMerged, model.PassStandsNo)
	apitest.StandsAt(t, read, "after", afterResult.ID, "a source-owned pass before any merge", model.CommitOtherCommit, false)
	check := apitest.CheckOf(t, read, "default")
	if check.PassStands.Answer != model.PassStandsYes || len(check.ComparedWith) != 1 || check.ComparedWith[0].Repo != applicabilitySource || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != "" {
		t.Fatalf("default_branch lost its pre-merge source-owned pass: %+v", check)
	}
	apitest.StandsAt(t, read, "default", defaultResult.ID, "a source-owned default-branch pass before any merge", model.CommitAtBasis, false)
}

func applicabilityBranchGitHub() *apitest.LinkedGitHub {
	return &apitest.LinkedGitHub{
		Held: map[string][]string{
			applicabilityPrimary: {apitest.HeadCommit, apitest.BaseMergeCommit, applicabilityLive},
			applicabilitySource:  {applicabilityHead, applicabilityMerge, applicabilityOther, applicabilityLive},
		},
		Pulls: map[string]string{applicabilitySource + "#9": "merged"},
		Branches: map[string][]string{
			applicabilityPrimary + ":main":                {apitest.BaseMergeCommit, applicabilityLive},
			applicabilitySource + ":source-release":       {applicabilityMerge},
			applicabilitySource + ":main":                 {applicabilityLive, applicabilityOther},
			applicabilitySource + ":" + applicabilityLive: {applicabilityMerge, applicabilityOther},
		},
	}
}

func TestRepositoryScopedLiveChecksUseTheirOwnDeploy(t *testing.T) {
	t.Parallel()
	github := applicabilityBranchGitHub()
	github.Held[applicabilityPrimary] = append(github.Held[applicabilityPrimary], applicabilityOther)
	github.Branches[applicabilityPrimary+":"+applicabilityLive] = []string{applicabilityOther}
	handler, database := testserver.LinkedRepositoriesGitHub(t, github)
	issue := testserver.IssueInRepository(t, handler, "LIVE", applicabilityPrimary, "Read the deployed source build")
	apitest.LinkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9")
	apitest.WriteKnownMergeOnBase(t, database, applicabilitySource, 9, applicabilityHead, "", "main", applicabilityOther)
	apitest.WriteKnownMergeOnBase(t, database, applicabilityPrimary, 70, apitest.HeadCommit, issue.Key, "main", apitest.BaseMergeCommit)
	apitest.SeedAfterMergeMain(t, database, applicabilitySource, applicabilityLive)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("live", `ci_repo="acme/legion" when="after_merge" subject="production"`))
	deploy := func(repo, program, commit string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/deploys", map[string]any{
			"repo": repo, "program": program, "commit": commit,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s deploy: %d %s", repo, response.Code, response.Body.String())
		}
	}
	deploy(applicabilityPrimary, "wrong-program", applicabilityLive)
	read := func() displaymodel.CheckBlock {
		return apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "live")
	}
	if got := read(); got.PassStands.Answer == model.PassStandsYes || got.PassStands.Deploy != nil || got.PassStands.Reason != "no_deploy" {
		t.Fatalf("source live check selected the primary's deployment: %+v", got)
	}
	deploy(applicabilitySource, "legion", applicabilityLive)
	testserver.RecordStored(t, handler, issue.Key, "live", applicabilityLive)
	if got := read(); got.PassStands.Deploy == nil || got.PassStands.Deploy.Program != "legion" || got.PassStands.Answer == model.PassStandsYes {
		t.Fatalf("wrong-repository same-build observation counted: %+v", got)
	}
	apitest.WriteHead(t, database, applicabilitySource, 11, applicabilityLive, "open", issue.Key)
	testserver.RecordStored(t, handler, issue.Key, "live", applicabilityLive)
	if got := read(); got.PassStands.Answer != model.PassStandsYes || got.PassStands.Deploy == nil || got.PassStands.Deploy.Program != "legion" {
		t.Fatalf("scoped deployment probe did not retain source ownership: %+v", got)
	}
}

func TestRepositoryScopedOwnBranchPreservesReadFailures(t *testing.T) {
	t.Parallel()
	for _, when := range []string{core.CheckWhenAfterMergeForTest, core.CheckWhenDefaultBranchForTest} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			github := &apitest.LinkedGitHub{
				Held:   map[string][]string{applicabilityPrimary: {apitest.HeadCommit}},
				Hidden: []string{applicabilityPrimary},
			}
			handler, database := testserver.LinkedRepositoriesGitHub(t, github)
			issue := testserver.IssueInRepository(t, handler, "OWNREAD", applicabilityPrimary, "Own branch read is unavailable")
			apitest.WriteKnownMergeOnBase(t, database, applicabilityPrimary, 70, apitest.HeadCommit, issue.Key, "", apitest.BaseMergeCommit)
			if err := delivery.RecordRepositoryRefused(t.Context(), database.Pool, applicabilityPrimary, "Not Found", "repository_read"); err != nil {
				t.Fatal(err)
			}
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("own", `ci_repo="`+applicabilityPrimary+`" when="`+when+`"`))
			read := apitest.ReadResults(t, handler, issue.Key)
			apitest.ComparedNothing(t, read, "own", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
			if got := apitest.CheckOf(t, read, "own").PassStands; got.Reason != model.PassStandsReasonReadFailed {
				t.Fatalf("an unread branch with no result answered %+v, want unknown for read_failed", got)
			}
			recorded := testserver.RecordStored(t, handler, issue.Key, "own", apitest.HeadCommit)
			read = apitest.ReadResults(t, handler, issue.Key)
			apitest.ComparedNothing(t, read, "own", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
			stands := apitest.StandsAt(t, read, "own", recorded.ID, "a scoped result whose own branch could not be read", model.CommitUnknown, false)
			if stands.Reason != model.ReasonRepositoryUnreadable {
				t.Fatalf("the scoped result is unknown for %q, want %q", stands.Reason, model.ReasonRepositoryUnreadable)
			}
			if got := apitest.CheckOf(t, read, "own").PassStands; got.Reason != model.PassStandsReasonReadFailed {
				t.Fatalf("an unread branch with a stored pass answered %+v, want unknown for read_failed", got)
			}
		})
	}
}
