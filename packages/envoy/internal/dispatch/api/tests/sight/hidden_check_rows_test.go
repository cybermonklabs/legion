//go:build testhooks

package sight_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	vaultRepo   = "acme/vault"
	nobodysRepo = "acme/nobodys"
)

// newCheckRows holds an issue of SEEN with checks. SEEN's repository is hiddenResultsRepo, HIDDEN's is vaultRepo, and no project
// names nobodysRepo. GitHub serves all three.
func newCheckRows(t *testing.T, checks ...string) (*hiddenResults, *apitest.CiRecordRig) {
	t.Helper()
	options := testserver.ResultsGitHubOptions(t, map[string]bool{hiddenResultsRepo: true, vaultRepo: true, nobodysRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.CiRecord = apitest.NewCIRecordRig(t)
	rows := newHiddenResults(t, options)
	testserver.SetDefaultRepository(t, rows.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	testserver.SetDefaultRepository(t, rows.Rig.Handler, apitest.SightHidden, vaultRepo)
	rows.parent = apitest.CreatedIssue(t, "file an issue of SEEN", rows.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Holds more checks", "spec": "A spec.\n", "force": true})).Key
	apitest.UploadDocument(t, rows.Rig.Handler, "/api/v1/issues/"+rows.parent, "verification.md", strings.Join(checks, "\n"))
	return rows, options.CiRecord
}

func pullsNamedIn(check displaymodel.CheckBlock) []int {
	bases := slices.Clone(check.ComparedWith)
	for _, subject := range check.PassStands.Subjects {
		bases = append(bases, subject.Basis)
	}
	for _, result := range check.Results {
		if result.CommitStands != nil && result.CommitStands.Basis != nil {
			bases = append(bases, *result.CommitStands.Basis)
		}
	}
	pulls := []int{}
	for _, basis := range bases {
		if basis.PullRequest != nil {
			pulls = append(pulls, *basis.PullRequest)
		}
	}
	slices.Sort(pulls)
	return slices.Compact(pulls)
}

// TestTheAnswersAboutChecksNameNoHiddenPullRequest: two pull requests of an issue of SEEN are open, and an issue of HIDDEN links
// the second. Every reader is told the same of each check, judged by both. A reader without HIDDEN is told neither the number of the
// second, nor what CI said at its head. While HIDDEN is public, they read what a member of it reads.
func TestTheAnswersAboutChecksNameNoHiddenPullRequest(t *testing.T) {
	t.Parallel()
	const (
		shownPull, hiddenPull = 17, 18
		shownRun, hiddenRun   = int64(907701), int64(907702)
	)
	rows, ci := newCheckRows(t, apitest.CiCheckBlock("recorded", apitest.CiCheckOrdinary), apitest.CiCheckBlock("ci", apitest.CiCheckKept))
	for _, pull := range []struct {
		number           int
		head, conclusion string
		run              int64
	}{{shownPull, apitest.FormerC, "success", shownRun}, {hiddenPull, apitest.FormerD, "failure", hiddenRun}} {
		apitest.WriteHeadOf(t, rows.Rig.Database, hiddenResultsRepo, pull.number, rows.parent, apitest.PrEventOf("opened", pull.head, 0))
		apitest.DeliverCIRuns(t, ci, hiddenResultsRepo, pull.head, []map[string]any{apitest.CompletedRun(pull.run, apitest.CiCheckRun, pull.conclusion)})
		apitest.SeedExec(t, rows.Rig.Database, "the words of the pull request", `insert into delivery_pull_requests (repo, number, title, url, author, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
			values ($1, $2, 'The work', 'https://github.com/' || $1::text || '/pull/' || $2::integer, 'octocat', $3,
				array[$3::text], '{}', '{}', '{}', '{}', '{}', '{}', $1)`, hiddenResultsRepo, pull.number, rows.parent)
		storetest.StoreWholeRead(t, rows.Rig.Database.Pool, hiddenResultsRepo, pull.number)
	}
	linkOnHidden := func(pull int) {
		apitest.SeedExec(t, rows.Rig.Database, "link the pull request on HIDDEN's issue", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_pr')`,
			rows.child, fmt.Sprintf("https://github.com/%s/pull/%d", hiddenResultsRepo, pull))
	}
	linkOnHidden(hiddenPull)
	recorded := rows.recordAt(t, rows.parent, "recorded", shownResultRun, apitest.FormerD, "pass")

	list, checks := "/api/v1/issues/"+rows.parent+"/results", "/api/v2/issues/"+rows.parent+"/checks"
	hiddenWords := []string{fmt.Sprintf(`"pull_request":%d`, hiddenPull), fmt.Sprintf("#%d", hiddenPull), fmt.Sprintf("ci-run:%d", hiddenRun), apitest.CiRunURL(hiddenRun)}
	paths := []string{list, list + "?results=standing", checks, list + "?at=" + apitest.FormerB, list + "?at=" + apitest.FormerC, list + "?at=" + apitest.FormerD}
	for _, path := range paths {
		named := strings.Contains(path, "?at=")
		every, whole := rows.checks(t, path, apitest.SightControl)
		if all := pullsNamedIn(every["ci"]); !named && !slices.Equal(all, []int{shownPull, hiddenPull}) {
			t.Fatalf("GET %s names the pull requests %v to a member of HIDDEN, want both: %s", path, all, whole)
		}
		for _, reader := range []string{apitest.SightOutsider, agentNamingSeen, apitest.SightRestricted} {
			seen, body := rows.checks(t, path, reader)
			for _, word := range hiddenWords {
				if strings.Contains(body, word) {
					t.Errorf("GET %s tells %s %q: %.2000s", path, reader, word, body)
				}
			}
			for _, check := range []string{"recorded", "ci"} {
				got, want := seen[check], every[check]
				if got.PassStands.Answer != want.PassStands.Answer || got.PassStands.Reason != want.PassStands.Reason {
					t.Errorf("GET %s answers %s %q (%s) for %s, a member %q (%s)", path, reader, got.PassStands.Answer, got.PassStands.Reason, check, want.PassStands.Answer, want.PassStands.Reason)
				}
				if pulls := pullsNamedIn(got); !named && (!slices.Equal(pulls, []int{shownPull}) || got.ComparedNothing != "") {
					t.Errorf("GET %s names the pull requests %v (%s) to %s for %s, want #%d", path, pulls, got.ComparedNothing, reader, check, shownPull)
				}
			}
			for _, result := range seen["recorded"].Results {
				if result.ID == recorded.ID && (result.CommitStands == nil || !named && (result.CommitStands.Answer != model.CommitAtBasis || result.CommitStands.Basis != nil)) {
					t.Errorf("GET %s tells %s that the recorded pass stands by %+v, want at_basis and no basis", path, reader, result.CommitStands)
				}
			}
			if path == list+"?at="+apitest.FormerC && (seen["ci"].CI == nil || seen["ci"].CI.State != model.CIStatePass) {
				t.Errorf("GET %s tells %s the CI %+v at the head it may see, want the pass", path, reader, seen["ci"].CI)
			}
		}
	}
	linkOnHidden(shownPull)
	for _, reader := range []string{apitest.SightOutsider, agentNamingSeen, apitest.SightRestricted} {
		seen, body := rows.checks(t, checks, reader)
		if got := seen["ci"]; len(got.ComparedWith) != 0 || got.ComparedNothing != model.ReasonNoPullRequestOrBranch || got.CI != nil || got.PassStands.Answer != model.PassStandsNo || strings.Contains(body, "ci-run:") {
			t.Errorf("with both pull requests hidden, GET %s answers %s %+v, want no pull request, no CI, and that no pass stands", checks, reader, got)
		}
	}
	rows.HiddenNoLonger(t)
	for _, path := range paths {
		_, member := rows.checks(t, path, apitest.SightControl)
		for _, reader := range []string{apitest.SightOutsider, agentNamingSeen} {
			if _, body := rows.checks(t, path, reader); body != member {
				t.Errorf("while HIDDEN is public, GET %s answers %s\n%.3000s\nand a member\n%.3000s", path, reader, body, member)
			}
		}
	}
}

// TestACheckOfAClosedRepositoryReadsAsOneOfAnEmptyRepository: of HIDDEN's repository Dispatch holds a pull request of SEEN's issue,
// its CI and a deploy. A reader without HIDDEN is answered about it as about a repository that no project names.
func TestACheckOfAClosedRepositoryReadsAsOneOfAnEmptyRepository(t *testing.T) {
	t.Parallel()
	const pull = 19
	var blocks []string
	for name, repo := range map[string]string{"vault": vaultRepo, "nobodys": nobodysRepo} {
		blocks = append(blocks,
			apitest.CiCheckBlock(name+"-ci", apitest.CiCheckKept+` ci_repo="`+repo+`"`),
			apitest.CiCheckBlock(name+"-live", apitest.CiCheckOrdinary+` when="after_merge" subject="production" ci_repo="`+repo+`"`))
	}
	rows, ci := newCheckRows(t, blocks...)
	apitest.WriteHeadOf(t, rows.Rig.Database, vaultRepo, pull, rows.parent, apitest.PrEventOf("opened", apitest.FormerC, 0))
	apitest.DeliverCIRuns(t, ci, vaultRepo, apitest.FormerC, []map[string]any{apitest.CompletedRun(907703, apitest.CiCheckRun, "success")})
	apitest.RequireTaken(t, "record a deploy of HIDDEN's repository", apitest.DispatchRequest(t, rows.Rig.Handler, http.MethodPost, "/api/v2/deploys",
		map[string]any{"repo": vaultRepo, "program": "vault-program", "commit": apitest.FormerD}, apitest.SightControl), http.StatusCreated)

	list := "/api/v1/issues/" + rows.parent + "/results"
	for _, path := range []string{list, "/api/v2/issues/" + rows.parent + "/checks", list + "?at=" + apitest.FormerC} {
		named := strings.Contains(path, "?at=")
		every, _ := rows.checks(t, path, apitest.SightControl)
		if read := every["vault-ci"].CI; read == nil || read.State != model.CIStatePass {
			t.Fatalf("GET %s answers a member of HIDDEN the CI %+v, want the pass at the head", path, read)
		}
		if deploy := every["vault-live"].PassStands.Deploy; !named && (deploy == nil || deploy.Commit != apitest.FormerD) {
			t.Fatalf("GET %s answers a member of HIDDEN the deploy %+v, want the one at %s", path, deploy, apitest.FormerD)
		}
		for _, reader := range []string{apitest.SightOutsider, agentNamingSeen, apitest.SightRestricted} {
			seen, body := rows.checks(t, path, reader)
			for _, word := range []string{fmt.Sprintf(`"pull_request":%d`, pull), "907703", "vault-program", apitest.FormerD} {
				if strings.Contains(body, word) {
					t.Errorf("GET %s tells %s %q: %.2000s", path, reader, word, body)
				}
			}
			for _, kind := range []string{"-ci", "-live"} {
				vault, empty := seen["vault"+kind], seen["nobodys"+kind]
				told := func(check displaymodel.CheckBlock, name, repo string) string {
					said := fmt.Sprintf("compared with %+v (%s), stands %+v, unread %t, results %v", check.ComparedWith, check.ComparedNothing, check.PassStands, check.CIUnread, resultIDs(check))
					if check.CI != nil {
						said += fmt.Sprintf(", CI %+v", *check.CI)
					}
					return strings.NewReplacer(repo, "REPO", name+kind, "CHECK").Replace(said)
				}
				if got, want := told(vault, "vault", vaultRepo), told(empty, "nobodys", nobodysRepo); got != want {
					t.Errorf("GET %s tells %s of the closed repository\n%s\nand of an empty one\n%s", path, reader, got, want)
				}
			}
		}
	}
}

// TestACloseJudgesNothingOfAClosedRepository: a check passes at the merged head of a pull request in HIDDEN's repository. The close
// by a reader without HIDDEN finds no pass, as their answer about the check does, and a member's close is taken.
func TestACloseJudgesNothingOfAClosedRepository(t *testing.T) {
	t.Parallel()
	rows, ci := newCheckRows(t, apitest.CiCheckBlock("vault-ci", apitest.CiCheckKept+` ci_repo="`+vaultRepo+`"`))
	apitest.WriteHeadOf(t, rows.Rig.Database, vaultRepo, 20, rows.parent, apitest.PrEventOf("merged", apitest.FormerC, 0))
	apitest.DeliverCIRuns(t, ci, vaultRepo, apitest.FormerC, []map[string]any{apitest.CompletedRun(907704, apitest.CiCheckRun, "success")})
	closing := func(reader string) (int, string) {
		answer := apitest.DispatchRequest(t, rows.Rig.Handler, http.MethodPatch, "/api/v1/issues/"+rows.parent, map[string]any{"status": "done"}, reader)
		return answer.Code, answer.Body.String()
	}
	if code, body := closing(apitest.SightOutsider); code != http.StatusConflict || !strings.Contains(body, "vault-ci (no") || strings.Contains(body, apitest.FormerC) {
		t.Errorf("the close by %s answers %d %s, want it refused for a check with no pass", apitest.SightOutsider, code, body)
	}
	if code, body := closing(apitest.SightControl); code != http.StatusOK {
		t.Errorf("the close by %s answers %d %s, want it taken", apitest.SightControl, code, body)
	}
}
