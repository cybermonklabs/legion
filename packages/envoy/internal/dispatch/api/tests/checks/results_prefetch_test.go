//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type openCalls struct {
	atOnce      int32
	asked, open atomic.Int32
	together    chan struct{}
	meet        func()
}

func newOpenCalls(atOnce int32) *openCalls {
	together := make(chan struct{})
	return &openCalls{atOnce: atOnce, together: together, meet: sync.OnceFunc(func() { close(together) })}
}

func (c *openCalls) hold() {
	c.asked.Add(1)
	defer c.open.Add(-1)
	if c.open.Add(1) >= c.atOnce {
		c.meet()
	}
	select {
	case <-c.together:
	case <-time.After(5 * time.Second):
	}
}

type callGauge struct {
	open, most atomic.Int32
}

func (g *callGauge) enter() {
	now := g.open.Add(1)
	for most := g.most.Load(); now > most && !g.most.CompareAndSwap(most, now); most = g.most.Load() {
	}
}

func (g *callGauge) leave() {
	g.open.Add(-1)
}

func (c *openCalls) met() bool {
	select {
	case <-c.together:
		return true
	default:
		return false
	}
}

const (
	linkedPullHead  = "b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8"
	linkedPullMerge = "b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9"
)

func storeLinkedMerge(t *testing.T, stack *parityStack, issue string) {
	t.Helper()
	apitest.LinkPullRequests(t, stack.rig.Handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/9")
	apitest.WriteKnownMergeOnBase(t, stack.rig.Database, parityLinkedRepo, 9, linkedPullHead, "", "main", linkedPullMerge)
}

func TestParallelResultsFetchesKeepReadOnlyParity(t *testing.T) {
	t.Parallel()
	branchChecks := apitest.ParityDefaultBranchCheck + "\n" +
		strings.ReplaceAll(apitest.ParityDefaultBranchCheck, "#d1", "#d2") + "\n" +
		strings.ReplaceAll(apitest.ParityDefaultBranchCheck, "#d1", "#d3")
	for _, row := range []struct {
		name, verification string
		checks             [3][]string
		route              string
		linked             bool
	}{
		{"pull requests of commits", siblingChecks, [3][]string{{"k1", "k3"}, {"k1", "k3"}, {"k1", "k3"}}, parityPulls, false},
		{"branch comparisons of one check", apitest.ParityDefaultBranchCheck, [3][]string{{"d1"}, {"d1"}, {"d1"}}, parityCompare, false},
		{"branch comparisons of three checks", branchChecks, [3][]string{{"d1"}, {"d2"}, {"d3"}}, parityCompare, false},
		{"branch comparisons in a linked repository", apitest.AfterMergeAndDefaultChecks, [3][]string{{"k4"}, {"k5"}, {"k4", "k5"}}, parityCompare, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			issue := pair.Issue(t, "PFP", row.verification)
			commits, counted := []string{behindHeadCommit, apitest.StrayCommit, apitest.IntegrationCommit}, row.route
			if row.linked {
				pair.github.linksTo(parityLinked{held: commits, states: map[int]string{9: "merged"}})
				pair.each(func(stack *parityStack) { storeLinkedMerge(t, stack, issue) })
				counted = parityLinkedCall(row.route)
			}
			for index, sha := range commits {
				for _, check := range row.checks[index] {
					pair.Record(t, issue, check, sha)
				}
			}
			calls := map[*parityStack]*openCalls{}
			pair.each(func(stack *parityStack) {
				held := newOpenCalls(3)
				calls[stack] = held
				stack.github.intercepts(func(_ http.ResponseWriter, _ *http.Request, route string) bool {
					if route == row.route {
						held.hold()
					}
					return false
				})
				if row.route == parityPulls {
					stack.github.answersPulls(func(string) string { return parityOpenPull(61, apitest.HeadCommit, issue) })
				}
			})
			read := pair.Read(t, issue, "three independent historical fetches")
			read.Calls(t, counted, 3)
			for _, stack := range []*parityStack{pair.writer, pair.readOnly} {
				if !calls[stack].met() {
					t.Errorf("%s made its %d calls of %s one after another, want three at once", stack.who, calls[stack].asked.Load(), counted)
				}
			}
			for _, checks := range row.checks {
				for _, result := range apitest.CheckOf(t, read.writer, checks[0]).Results {
					apitest.StandsAt(t, read.writer, checks[0], result.ID, "the historical result", model.CommitOtherCommit, false)
				}
			}
		})
	}
}

func TestBranchComparisonsOfARenamedRepositoryRunTogether(t *testing.T) {
	t.Parallel()
	const renamedAsGitHubSpellsIt = "Acme/Widgets-Renamed"
	for _, row := range []struct {
		name, mergedUnder, want    string
		renamed, withoutID, linked bool
		asked                      int32
	}{
		{name: "the repository has one name", mergedUnder: "acme/widgets", want: "yes", asked: 12},
		{name: "the issue has the old name and its merge the new one", mergedUnder: crossedRenamed, want: "yes", renamed: true, asked: 12},
		{name: "the results do not carry the id of the renamed repository", mergedUnder: crossedRenamed, want: "no", renamed: true, withoutID: true},
		{name: "the issue links a pull request under the new name", mergedUnder: crossedRenamed, want: "yes", renamed: true, linked: true, asked: 12},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			if row.renamed {
				rig.Github.Rename("acme/widgets", renamedAsGitHubSpellsIt)
			}
			issue := crossedIssue(t, rig, "acme/widgets", "Results at many commits")
			merge := strings.Repeat("c1", 20)
			commits := []string{merge}
			for index := range 6 {
				commits = append(commits, strings.Repeat(fmt.Sprintf("d%d", index), 20))
			}
			rig.Github.Carry("main", commits...)
			rig.Github.Hold(merge, commits...)
			for index, commit := range commits[1:] {
				check := []string{"k5", "k6"}[index%2]
				if row.linked {
					apitest.SeedExec(t, rig.Database, "store an earlier result at the commit as one of the linked repository",
						`update check_results set commit_repo = $2, commit_repository_id = null where id = $1::uuid`,
						rig.Record(t, issue, check, "tester", "pass", commit), crossedRenamed)
				}
				pass := rig.Record(t, issue, check, "tester", "pass", commit)
				if row.withoutID {
					apitest.SeedExec(t, rig.Database, "store the result with no repository id, or with another repository's",
						`update check_results set commit_repository_id = $2 where id = $1::uuid`,
						pass, []any{nil, renameGuardTaker}[index/3])
				}
			}
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, "main", merge)
			apitest.SeedExec(t, rig.Database, "store the merge under the name of its row",
				`update pull_request_heads set repo = $2 where number = $1`, 70, row.mergedUnder)
			if row.linked {
				apitest.LinkPullRequests(t, rig.Handler, issue, "https://github.com/"+crossedRenamed+"/pull/71")
				apitest.WriteKnownMergeOnBase(t, rig.Database, crossedRenamed, 71, linkedPullHead, "", "main", merge)
			}

			calls := newOpenCalls(2)
			rig.Github.BeforeCompare = calls.hold
			read := rig.Read(t, issue)
			for _, id := range []string{"k5", "k6"} {
				if stands := read[id].PassStands; stands.Answer != row.want {
					t.Errorf("%s answers %+v, want %s", id, stands, row.want)
				}
			}
			if asked := calls.asked.Load(); asked != row.asked {
				t.Errorf("GitHub was asked for %d comparisons, want %d", asked, row.asked)
			}
			if row.asked != 0 && !calls.met() {
				t.Errorf("GitHub was asked for %d comparisons one after another, want those with the branch side by side", calls.asked.Load())
			}
		})
	}
}

func TestARateLimitEndsTheComparisonsOfALinkedRepository(t *testing.T) {
	t.Parallel()
	const atOnce, results = 8, 12
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "RLL", apitest.AfterMergeAndDefaultChecks)
	var commits []string
	for index := range results {
		commits = append(commits, fmt.Sprintf("%040x", 0xc0000000+index))
	}
	pair.github.linksTo(parityLinked{held: commits, states: map[int]string{9: "merged"}})
	pair.each(func(stack *parityStack) { storeLinkedMerge(t, stack, issue) })
	for _, sha := range commits {
		pair.Record(t, issue, "k5", sha)
	}
	calls := map[*parityStack]*openCalls{}
	pair.each(func(stack *parityStack) {
		held := newOpenCalls(atOnce)
		calls[stack] = held
		stack.github.intercepts(func(w http.ResponseWriter, _ *http.Request, route string) bool {
			if route != parityCompare {
				return false
			}
			held.hold()
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
			return true
		})
	})
	read := pair.Read(t, issue, "a read that GitHub refuses for a rate limit")
	for _, stack := range []*parityStack{pair.writer, pair.readOnly} {
		if asked := calls[stack].asked.Load(); asked == 0 || asked > atOnce {
			t.Errorf("%s asked for %d comparisons of %d results, want no more than the %d that were open when GitHub refused the first", stack.who, asked, results, atOnce)
		}
	}
	for _, result := range apitest.CheckOf(t, read.writer, "k5").Results {
		if stood := result.CommitStands; stood.Answer != model.CommitUnknown || stood.Reason != model.ReasonReadFailed {
			t.Errorf("the result at %s stands %q for %q, want %q for %q", result.CommitSHA, stood.Answer, stood.Reason, model.CommitUnknown, model.ReasonReadFailed)
		}
	}
}

func TestWhetherCommitsHoldTheNewestMergeIsAskedSideBySide(t *testing.T) {
	t.Parallel()
	const atOnce = 8
	commit := func(index int) string { return fmt.Sprintf("%040x", 0xc0000000+index) }
	production := func(index int) string {
		program := fmt.Sprintf("w%d", index)
		return apitest.CiCheckBlock(program, `when="after_merge" subject="production" program="`+program+`" ci_repo="`+parityLinkedRepo+`"`)
	}
	const without, unanswered, notOnMain = 3, 4, 5
	type compared struct{ branch, merge int }
	for _, row := range []struct {
		name            string
		checks          string
		own, buildFirst bool
		results, builds []int
		carried         int
		together        int32
		calls           compared
		answers         []string
	}{
		{
			name:    "the results of a check in a linked repository",
			checks:  apitest.AfterMergeAndDefaultChecks,
			results: []int{0, 1, 2, without, unanswered, notOnMain},
			carried: notOnMain, together: 5, calls: compared{branch: 6, merge: 5},
			answers: []string{
				"k5 unknown not_placed", "k5 0 at_basis", "k5 1 at_basis", "k5 2 at_basis",
				"k5 3 other_commit", "k5 4 unknown read_failed", "k5 5 other_commit",
			},
		},
		{
			name:    "the results of a check in the issue's repository",
			checks:  apitest.AfterMergeAndDefaultChecks,
			own:     true,
			results: []int{0, 1, 2, without, unanswered, notOnMain},
			carried: notOnMain, together: 5, calls: compared{branch: 6, merge: 5},
			answers: []string{
				"k5 unknown not_placed", "k5 0 at_basis", "k5 1 at_basis", "k5 2 at_basis",
				"k5 3 other_commit", "k5 4 unknown read_failed", "k5 5 other_commit",
			},
		},
		{
			name:    "the builds that the programs of production checks run",
			checks:  production(0) + "\n" + production(1) + "\n" + production(without) + "\n" + production(unanswered) + "\n" + production(notOnMain),
			builds:  []int{0, 1, without, unanswered, notOnMain},
			carried: notOnMain, together: 4, calls: compared{branch: 5, merge: 4},
			answers: []string{
				"w0 unknown no_result_from_deploy", "w1 unknown no_result_from_deploy",
				"w3 unknown deploy_not_merged", "w4 unknown read_failed", "w5 unknown deploy_not_merged",
			},
		},
		{
			name:       "a running build and results",
			checks:     production(0) + "\n" + apitest.AfterMergeAndDefaultChecks,
			buildFirst: true,
			builds:     []int{0},
			results:    []int{0, 1, 2, notOnMain},
			carried:    notOnMain, together: 2, calls: compared{branch: 4, merge: 3},
			answers: []string{"w0 unknown no_result_from_deploy", "k5 yes", "k5 0 at_basis", "k5 1 at_basis", "k5 2 at_basis", "k5 5 other_commit"},
		},
		{
			name:    "more results than calls that run at once",
			checks:  apitest.AfterMergeAndDefaultChecks,
			results: []int{10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21},
			carried: 22, together: atOnce, calls: compared{branch: 12, merge: 12},
			answers: []string{
				"k5 yes", "k5 10 at_basis", "k5 11 at_basis", "k5 12 at_basis", "k5 13 at_basis", "k5 14 at_basis", "k5 15 at_basis",
				"k5 16 at_basis", "k5 17 at_basis", "k5 18 at_basis", "k5 19 at_basis", "k5 20 at_basis", "k5 21 at_basis",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			issue := pair.Issue(t, "HLD", row.checks)
			github := parityLinked{held: []string{linkedPullMerge}, states: map[int]string{9: "merged"}, branches: map[string][]string{"main": {linkedPullMerge}}}
			for index := range 22 {
				github.held = append(github.held, commit(index))
				if index < row.carried {
					github.branches["main"] = append(github.branches["main"], commit(index))
				}
				if index != without {
					github.branches[commit(index)] = []string{linkedPullMerge}
				}
			}
			if row.own {
				pair.each(func(stack *parityStack) {
					stack.github.answersCompare(github.Compare)
					apitest.WriteKnownMergeOnBase(t, stack.rig.Database, parityRepo, 9, linkedPullHead, issue, "main", linkedPullMerge)
				})
			} else {
				pair.github.linksTo(github)
				pair.each(func(stack *parityStack) { storeLinkedMerge(t, stack, issue) })
			}
			pair.each(func(stack *parityStack) {
				for _, index := range row.builds {
					apitest.PostDeploy(t, stack.rig.Handler, map[string]any{
						"repo": parityLinkedRepo, "program": fmt.Sprintf("w%d", index), "commit": commit(index), "deployed_at": "2026-11-20T12:00:00Z",
					}, http.StatusCreated)
				}
			})
			for _, index := range row.results {
				pair.Record(t, issue, "k5", commit(index))
			}
			type stage struct{ branch, merge *openCalls }
			stages, gauges := map[*parityStack]stage{}, map[*parityStack]*callGauge{}
			pair.each(func(stack *parityStack) {
				asks := stage{branch: newOpenCalls(min(atOnce, int32(row.calls.branch))), merge: newOpenCalls(row.together)}
				gauge := &callGauge{}
				stages[stack], gauges[stack] = asks, gauge
				stack.github.intercepts(func(w http.ResponseWriter, r *http.Request, route string) bool {
					if route != parityCompare {
						return false
					}
					gauge.enter()
					defer gauge.leave()
					base, _, _ := strings.Cut(r.PathValue("basehead"), "...")
					if base == "main" {
						asks.branch.hold()
						return false
					}
					if row.buildFirst && base == commit(row.builds[0]) {
						asks.merge.asked.Add(1)
						return false
					}
					asks.merge.hold()
					if base == commit(unanswered) {
						w.WriteHeader(http.StatusInternalServerError)
						return true
					}
					return false
				})
			})
			read := pair.Read(t, issue, row.name)
			for _, stack := range []*parityStack{pair.writer, pair.readOnly} {
				asks := stages[stack]
				if asked := (compared{branch: int(asks.branch.asked.Load()), merge: int(asks.merge.asked.Load())}); asked != row.calls {
					t.Errorf("%s asked GitHub for the comparisons %+v, want %+v", stack.who, asked, row.calls)
				}
				if !asks.branch.met() {
					t.Errorf("%s asked whether the default branch carries %d commits, and never had %d of these calls open at once", stack.who, asks.branch.asked.Load(), asks.branch.atOnce)
				}
				if !asks.merge.met() {
					t.Errorf("%s asked whether %d commits hold the merge, and never had %d of these calls open at once", stack.who, asks.merge.asked.Load(), row.together)
				}
				if most := gauges[stack].most.Load(); most > atOnce {
					t.Errorf("%s had %d comparisons open at once, want %d at most", stack.who, most, atOnce)
				}
			}
			var answers []string
			for _, check := range read.writer.Checks {
				if check.BlockID != "k4" {
					answers = append(answers, strings.TrimSpace(check.BlockID+" "+check.PassStands.Answer+" "+check.PassStands.Reason))
				}
				for _, result := range check.Results {
					at := slices.Index(pair.writer.ids, result.ID)
					answers = append(answers, strings.TrimSpace(fmt.Sprintf("%s %d %s %s", check.BlockID, row.results[at], result.CommitStands.Answer, result.CommitStands.Reason)))
				}
			}
			slices.Sort(answers)
			slices.Sort(row.answers)
			if !slices.Equal(answers, row.answers) {
				t.Errorf("the read answered\n%s\nwant\n%s", strings.Join(answers, "\n"), strings.Join(row.answers, "\n"))
			}
		})
	}
}

func TestAnAnswerThatOneMergeHoldsAnotherDecidesTheComparisonsAfterIt(t *testing.T) {
	t.Parallel()
	const earlier, later = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1", "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	merge := func(number int) string { return fmt.Sprintf("%040x", 0xd0000000+number) }
	check := func(id, when string) string {
		return ":::check{#" + id + ` when="` + when + "\"}\nThe trunk answers at the merged commit.\n:::\n"
	}
	production := func(id, when string) string {
		return apitest.CiCheckBlock(id, `when="`+when+`" subject="production" program="`+id+`"`)
	}
	type at struct{ check, commit string }
	for _, row := range []struct {
		name            string
		checks          string
		merges          []int
		holds           map[string][]string
		stored          [][2]int
		builds, results []at
		compares        int
		answers         []string
	}{
		{
			name:     "a running build is compared as the builds of the checks before it leave the merges",
			checks:   production("trunk", "default_branch") + "\n" + production("merged", "after_merge"),
			merges:   []int{5, 6, 7},
			holds:    map[string][]string{merge(5): {merge(6), merge(7)}, merge(6): {merge(7)}},
			builds:   []at{{check: "trunk", commit: merge(6)}, {check: "merged", commit: merge(5)}},
			compares: 5,
			answers:  []string{"merged unknown no_result_from_deploy", "trunk unknown deploy_not_merged"},
		},
		{
			name:     "a result is compared as the results of the checks before it leave the merges",
			checks:   check("first", "default_branch") + "\n" + check("second", "after_merge") + "\n" + check("third", "default_branch"),
			merges:   []int{6, 7},
			holds:    map[string][]string{earlier: {merge(7)}, later: {merge(7)}, merge(6): {merge(7)}},
			results:  []at{{check: "first", commit: earlier}, {check: "second", commit: later}, {check: "third", commit: merge(6)}},
			compares: 6,
			answers:  []string{"first yes", "second yes", "third yes"},
		},
		{
			name:     "a merge that a stored answer rules out still rules out the one it holds",
			checks:   check("first", "default_branch") + "\n" + check("second", "after_merge"),
			merges:   []int{5, 6, 7},
			holds:    map[string][]string{merge(5): {merge(6), merge(7)}, merge(6): {merge(7)}},
			stored:   [][2]int{{5, 6}},
			results:  []at{{check: "first", commit: merge(6)}, {check: "second", commit: merge(6)}},
			compares: 3,
			answers:  []string{"first yes", "second no no_result"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			issue := pair.Issue(t, "MRG", row.checks)
			pair.github.answersCompare(func(base, head string) (int, string) {
				if base == "main" || slices.Contains(row.holds[base], head) {
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			})
			for _, result := range row.results {
				pair.Record(t, issue, result.check, result.commit)
			}
			pair.each(func(stack *parityStack) {
				for _, number := range row.merges {
					apitest.WriteKnownMergeOnBase(t, stack.rig.Database, parityRepo, number, fmt.Sprintf("%040x", 0xe0000000+number), issue, "main", merge(number))
				}
				for _, held := range row.stored {
					apitest.SeedExec(t, stack.rig.Database, "store that one merge holds another",
						`insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, true, now())`,
						parityRepo, merge(held[0]), merge(held[1]))
				}
				for _, build := range row.builds {
					apitest.PostDeploy(t, stack.rig.Handler, map[string]any{
						"repo": parityRepo, "program": build.check, "commit": build.commit, "deployed_at": "2026-11-20T12:00:00Z",
					}, http.StatusCreated)
				}
			})
			read := pair.Read(t, issue, row.name)
			read.Calls(t, parityCompare, row.compares)
			var answers []string
			for _, check := range read.writer.Checks {
				answers = append(answers, strings.TrimSpace(check.BlockID+" "+check.PassStands.Answer+" "+check.PassStands.Reason))
			}
			slices.Sort(answers)
			if !slices.Equal(answers, row.answers) {
				t.Errorf("the checks stand\n%s\nwant\n%s", strings.Join(answers, "\n"), strings.Join(row.answers, "\n"))
			}
		})
	}
}

func TestALinkedRepositorysResultsAskGitHubOnlyForTheAnswersTheyUse(t *testing.T) {
	t.Parallel()
	const (
		one, two, three  = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1", "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2", "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
		ownOne, ownTwo   = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1", "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
		ownHead, ownDone = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8", "e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9"
		scopedToOne      = apitest.CiCheckOrdinary + ` when="after_merge" ci_repo="`
		linkedCompare    = parityCompare + " of " + parityLinkedRepo
		linkedRepository = parityRepository + " of " + parityLinkedRepo
		linkedPulls      = parityPulls + " of " + parityLinkedRepo
		linkedInstalled  = "GET /repos/{owner}/{repo}/installation of " + parityLinkedRepo
		linkedBranchHead = "GET /repos/{owner}/{repo}/git/ref/heads/{branch...} of " + parityLinkedRepo
	)
	type recorded struct{ check, commit, repo string }
	ownMerge := func(t *testing.T, stack *parityStack, issue string) {
		t.Helper()
		apitest.WriteKnownMergeOnBase(t, stack.rig.Database, parityRepo, 70, ownHead, issue, "main", ownDone)
	}
	bothMerges := func(t *testing.T, stack *parityStack, issue string) {
		t.Helper()
		ownMerge(t, stack, issue)
		storeLinkedMerge(t, stack, issue)
	}
	for _, row := range []struct {
		name, checks  string
		before, after func(t *testing.T, stack *parityStack, issue string)
		results       []recorded
		calls         map[string]int
		stands        []string
	}{
		{
			name:    "a superseding result is compared with the head of the branch",
			checks:  apitest.AfterMergeAndDefaultChecks,
			before:  storeLinkedMerge,
			results: []recorded{{check: "k5", commit: two}, {check: "k5", commit: three}, {check: "k4", commit: two}},
			after: func(t *testing.T, stack *parityStack, issue string) {
				t.Helper()
				for _, verdict := range []map[string]any{{"verdict": "fail", "failed": 1}, {"verdict": "pass"}} {
					verdict["run_branch"] = "main"
					stack.ids = append(stack.ids, apitest.RecordBranchResultAsPerson(t, stack.rig.Handler, issue, "bob",
						apitest.ResultBody("k5", "", one, verdict)).ID)
				}
				annotateTestResult(t, stack.rig.Handler, stack.ids[4], stack.ids[3])
			},
			calls: map[string]int{parityRepository: 1, linkedRepository: 1, linkedCompare: 4, linkedBranchHead: 1},
			stands: []string{
				"k4 result 2 other_commit acme/tools",
				"k5 result 0 other_commit acme/tools",
				"k5 result 1 other_commit acme/tools",
				"k5 result 3 at_basis branch main of acme/tools",
				"k5 result 4 at_basis branch main of acme/tools",
			},
		},
		{
			name:    "GitHub no longer shows the linked repository",
			checks:  apitest.AfterMergeAndDefaultChecks,
			before:  storeLinkedMerge,
			results: []recorded{{check: "k4", commit: one}, {check: "k4", commit: two}, {check: "k5", commit: one}, {check: "k5", commit: two}},
			after: func(_ *testing.T, stack *parityStack, _ string) {
				stack.github.mu.Lock()
				defer stack.github.mu.Unlock()
				stack.github.linked = nil
			},
			calls: map[string]int{parityRepository: 1, linkedRepository: 1},
			stands: []string{
				"k4 result 0 unknown repository_unreadable",
				"k4 result 1 unknown repository_unreadable",
				"k5 result 2 unknown acme/tools repository_unreadable",
				"k5 result 3 unknown acme/tools repository_unreadable",
			},
		},
		{
			name:   "the pull request of the linked repository is not merged",
			checks: apitest.AfterMergeAndDefaultChecks,
			before: func(t *testing.T, stack *parityStack, issue string) {
				t.Helper()
				ownMerge(t, stack, issue)
				apitest.LinkPullRequests(t, stack.rig.Handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
			},
			results: []recorded{{check: "k4", commit: one}, {check: "k4", commit: two}, {check: "k4", commit: ownOne}, {check: "k5", commit: one}, {check: "k5", commit: two}, {check: "k5", commit: ownTwo}},
			calls:   map[string]int{parityRepository: 1, parityCompare: 2, linkedRepository: 1},
			stands: []string{
				"k4 result 0 other_commit acme/tools",
				"k4 result 1 other_commit acme/tools",
				"k4 result 2 other_commit",
				"k5 result 3 other_commit acme/tools",
				"k5 result 4 other_commit acme/tools",
				"k5 result 5 other_commit",
			},
		},
		{
			name:   "no pull request of the issue is merged",
			checks: apitest.AfterMergeAndDefaultChecks,
			before: func(t *testing.T, stack *parityStack, issue string) {
				t.Helper()
				apitest.LinkPullRequests(t, stack.rig.Handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
			},
			results: []recorded{{check: "k4", commit: three}, {check: "k5", commit: one}, {check: "k5", commit: two}},
			calls:   map[string]int{parityRepository: 1, linkedRepository: 1, linkedCompare: 2},
			stands: []string{
				"k4 result 0 other_commit",
				"k5 result 1 at_basis branch main of acme/tools",
				"k5 result 2 other_commit acme/tools",
			},
		},
		{
			name:    "a result names the issue's own repository",
			checks:  apitest.AfterMergeAndDefaultChecks,
			before:  bothMerges,
			results: []recorded{{check: "k5", commit: ownOne}, {check: "k5", commit: ownOne, repo: "ACME/Widgets"}, {check: "k4", commit: ownTwo, repo: parityRepo}},
			calls:   map[string]int{parityRepository: 1, parityCompare: 2, linkedRepository: 1, linkedInstalled: 1},
			stands:  []string{"k4 result 2 other_commit", "k5 result 0 other_commit", "k5 result 1 other_commit"},
		},
		{
			name:    "results name the linked repository in two spellings",
			checks:  apitest.AfterMergeAndDefaultChecks,
			before:  storeLinkedMerge,
			results: []recorded{{check: "k5", commit: one}, {check: "k5", commit: one, repo: "ACME/Tools"}, {check: "k4", commit: two, repo: "Acme/Tools"}},
			calls:   map[string]int{parityRepository: 1, linkedRepository: 1, linkedCompare: 3},
			stands: []string{
				"k4 result 2 other_commit Acme/Tools",
				"k5 result 0 at_basis branch main of acme/tools",
				"k5 result 1 at_basis branch main of acme/tools",
			},
		},
		{
			name:    "a before_merge check holds results of the linked repository",
			checks:  parityChecksOfEachWhen,
			before:  storeLinkedMerge,
			results: []recorded{{check: "k1", commit: one}, {check: "k1", commit: two}, {check: "k4", commit: three}},
			calls:   map[string]int{parityRepository: 1, linkedRepository: 1, linkedPulls: 2, linkedCompare: 1},
			stands: []string{
				"k1 result 0 other_commit acme/tools",
				"k1 result 1 other_commit acme/tools",
				"k4 result 2 other_commit acme/tools",
			},
		},
		{
			name:    "checks are scoped to one repository",
			checks:  apitest.CiCheckBlock("s1", scopedToOne+parityLinkedRepo+`"`) + "\n" + apitest.CiCheckBlock("s2", scopedToOne+parityRepo+`"`),
			before:  bothMerges,
			results: []recorded{{check: "s1", commit: one}, {check: "s1", commit: two}, {check: "s1", commit: ownOne}, {check: "s2", commit: three}, {check: "s2", commit: ownTwo}},
			calls:   map[string]int{parityRepository: 1, parityCompare: 1, linkedRepository: 1, linkedCompare: 3},
			stands: []string{
				"s1 result 0 at_basis branch main of acme/tools",
				"s1 result 1 other_commit acme/tools",
				"s1 result 2 other_commit",
				"s2 result 3 other_commit",
				"s2 result 4 other_commit",
			},
		},
		{
			name:   "a check that is scoped to the issue's repository holds a result of the linked repository",
			checks: apitest.CiCheckBlock("s2", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+parityRepo+`"`),
			before: func(t *testing.T, stack *parityStack, issue string) {
				t.Helper()
				ownMerge(t, stack, issue)
				apitest.LinkPullRequests(t, stack.rig.Handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
				stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
			},
			results: []recorded{{check: "s2", commit: ownOne}, {check: "s2", commit: one}},
			calls:   map[string]int{parityRepository: 1, parityCompare: 2},
			stands:  []string{"s2 result 0 at_basis branch main", "s2 result 1 other_commit"},
		},
		{
			name:    "GitHub fails one of three comparisons",
			checks:  apitest.AfterMergeAndDefaultChecks,
			before:  storeLinkedMerge,
			results: []recorded{{check: "k5", commit: one}, {check: "k5", commit: two}, {check: "k5", commit: three}},
			after: func(_ *testing.T, stack *parityStack, _ string) {
				stack.github.intercepts(func(w http.ResponseWriter, r *http.Request, route string) bool {
					fails := route == parityCompare && strings.Contains(r.PathValue("basehead"), two)
					if fails {
						w.WriteHeader(http.StatusInternalServerError)
					}
					return fails
				})
			},
			calls: map[string]int{parityRepository: 1, linkedRepository: 1, linkedCompare: 4},
			stands: []string{
				"k5 result 0 at_basis branch main of acme/tools",
				"k5 result 1 unknown acme/tools read_failed",
				"k5 result 2 other_commit acme/tools",
			},
		},
		{
			name:   "a running build and a result name one commit",
			checks: apitest.CiCheckBlock("live", `when="after_merge" subject="production" program="worker" ci_repo="`+parityLinkedRepo+`"`),
			before: func(t *testing.T, stack *parityStack, issue string) {
				t.Helper()
				storeLinkedMerge(t, stack, issue)
				apitest.PostDeploy(t, stack.rig.Handler, map[string]any{
					"repo": parityLinkedRepo, "program": "worker", "commit": one, "deployed_at": "2026-11-20T12:00:00Z",
				}, http.StatusCreated)
			},
			results: []recorded{{check: "live", commit: one}, {check: "live", commit: two}, {check: "live", commit: three}},
			calls:   map[string]int{linkedRepository: 1, linkedCompare: 4},
			stands: []string{
				"live result 0 at_basis branch main of acme/tools",
				"live result 1 other_commit acme/tools",
				"live result 2 other_commit acme/tools",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			issue := pair.Issue(t, "LNK", row.checks)
			pair.github.linksTo(parityLinked{
				held:     []string{one, two, three, linkedPullHead, linkedPullMerge},
				states:   map[int]string{9: "merged", 10: "open"},
				branches: map[string][]string{"main": {one, linkedPullMerge}, apitest.MergeCommit: {one}, one: {linkedPullMerge}},
			})
			learned := pair.clock.Now()
			pair.each(func(stack *parityStack) {
				row.before(t, stack, issue)
				apitest.SeedExec(t, stack.rig.Database, "give both databases one time of the last read of each pull request",
					`update pull_request_heads set event_at = $1, checked_at = $1`, learned)
			})
			for index, result := range row.results {
				pair.Record(t, issue, result.check, result.commit)
				if result.repo != "" {
					pair.each(func(stack *parityStack) {
						apitest.SeedExec(t, stack.rig.Database, "store the result under another spelling of its repository",
							`update check_results set commit_repo = $2 where id = $1::uuid`, stack.ids[index], result.repo)
					})
				}
			}
			if row.after != nil {
				pair.each(func(stack *parityStack) { row.after(t, stack, issue) })
			}
			pair.clock.advance(delivery.BranchCommitStaleAfter)
			read := pair.Read(t, issue, row.name)
			if calls := parityGitHubReads(read.writerCalls); !maps.Equal(calls, row.calls) {
				t.Errorf("the read made the GitHub calls %v, want %v", calls, row.calls)
			}
			var stands []string
			for _, check := range read.writer.Checks {
				for _, result := range check.Results {
					stood := result.CommitStands
					answer := fmt.Sprintf("%s result %d %s", check.BlockID, slices.Index(pair.writer.ids, result.ID), stood.Answer)
					if stood.Basis != nil {
						answer += " " + parityBasisName(stood.Basis)
					}
					stands = append(stands, strings.Join(strings.Fields(answer+" "+stood.Repo+" "+stood.Reason), " "))
				}
			}
			slices.Sort(stands)
			if !slices.Equal(stands, row.stands) {
				t.Errorf("the results stand\n%s\nwant\n%s", strings.Join(stands, "\n"), strings.Join(row.stands, "\n"))
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestSpeculativeCommitAnswersAreAppliedInDocumentOrder(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "ORD", siblingChecks)
	pair.Record(t, issue, "k1", behindHeadCommit)
	pair.Record(t, issue, "k3", apitest.HeadCommit)
	pair.each(func(stack *parityStack) {
		later := make(chan struct{})
		doneLater := sync.OnceFunc(func() { close(later) })
		stack.github.answersPulls(func(sha string) string {
			if sha == behindHeadCommit {
				select {
				case <-later:
				case <-t.Context().Done():
				}
				return parityOpenPull(61, apitest.HeadCommit, issue)
			}
			doneLater()
			return parityOpenPull(62, apitest.NewHeadCommit, issue)
		})
	})
	read := pair.Read(t, issue, "reverse-completing fetches")
	read.Calls(t, parityPulls, 2)
	standsAtBasis(t, read.writer, "k3", pair.writer.ids[1], fmt.Sprintf("pull request 61 at %.7s", apitest.HeadCommit))
	rows := parityRows(t, pair.writer.rig.Database)
	if len(rows) != 1 || !rows[fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, apitest.HeadCommit, issue)] {
		t.Errorf("ordered applications left %v, want only pull request 61", rows)
	}
}

// A pull request that nobody holds waits for a repository id recorded after its read, so a read of
// GitHub that took long is stored under the time at which it began, not the time of its write.
func TestAFetchedCommitAnswerIsStoredUnderTheTimeOfItsRead(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "PFT", siblingChecks)
	pair.Record(t, issue, "k1", apitest.HeadCommit)
	began := pair.clock.Now()
	pair.each(func(stack *parityStack) {
		stack.github.answersPulls(func(string) string {
			pair.clock.advance(20 * time.Second)
			return parityOpenPull(61, apitest.HeadCommit, issue)
		})
	})
	pair.writersRead(t, issue, "a read that GitHub answers twenty seconds later").Calls(t, parityPulls, 1)
	var checkedAt time.Time
	if err := pair.writer.rig.Database.Pool.QueryRow(t.Context(),
		`select checked_at from pull_request_heads where repo = $1 and number = 61`, parityRepo).Scan(&checkedAt); err != nil {
		t.Fatal(err)
	}
	if !checkedAt.Equal(began) {
		t.Errorf("the pull request is stored as read at %s, want %s, when its read began", checkedAt, began)
	}
}

func TestAFetchedBranchComparisonStandsFromTheTimeOfItsQuestion(t *testing.T) {
	t.Parallel()
	_, database, served := testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	branches, client, write := api.ServerBranchesForTest(served), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served)
	asked := api.ServerResultsNowForTest(served)
	stale := asked.Add(delivery.BranchCommitStaleAfter)
	fetchAt := func(now time.Time) *delivery.BranchComparison {
		return branches.PrefetchDefaultBranchCommit(t.Context(), database.Pool, client, delivery.HeadAnswers{}, nil, parityRepo, "main", apitest.HeadCommit, now)
	}
	if _, read := branches.DefaultBranchOf(t.Context(), client, write, parityRepo, asked); read != delivery.RepositoryReadable {
		t.Fatalf("the repository reads %v, want readable", read)
	}
	fetched := fetchAt(asked)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	applied := asked.Add(20 * time.Second)
	if answer, _ := branches.ObserveCommitOnBranch(t.Context(), write, database.Pool, client, delivery.HeadAnswers{}, nil,
		parityRepo, "main", apitest.HeadCommit, applied, fetched); answer != delivery.BranchDoesNotCarry {
		t.Fatalf("the fetched comparison answers %v, want no", answer)
	}
	if fetchAt(stale.Add(-time.Second)) != nil {
		t.Errorf("GitHub was asked again %s after the question, want the stored answer until %s", delivery.BranchCommitStaleAfter-time.Second, delivery.BranchCommitStaleAfter)
	}
	if _, read := branches.DefaultBranchOf(t.Context(), client, write, parityRepo, stale); read != delivery.RepositoryReadable {
		t.Fatalf("the repository reads %v once its branch is stale, want readable", read)
	}
	if fetchAt(stale) == nil {
		t.Errorf("the answer still stood %s after the question, want GitHub asked again", delivery.BranchCommitStaleAfter)
	}
}

func TestReadOnlyBranchApplicationStoresNoAnswer(t *testing.T) {
	t.Parallel()
	_, database, served := testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	now := api.ServerResultsNowForTest(served)
	if branch, read := api.ServerBranchesForTest(served).DefaultBranchOf(t.Context(), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	var carry delivery.BranchCarry
	fetched := api.ServerBranchesForTest(served).PrefetchDefaultBranchCommit(t.Context(), database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", apitest.HeadCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	answer, _ := api.ServerBranchesForTest(served).ObserveCommitOnBranch(t.Context(), nil, database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", apitest.HeadCommit, now, fetched)
	if answer != delivery.BranchDoesNotCarry {
		t.Fatalf("read-only branch answer = %v, want no", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("a read-only branch application stored %v", got)
	}
}

func TestCancelledBranchApplicationDiscardsACompletedFetch(t *testing.T) {
	t.Parallel()
	_, database, served := testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	now := api.ServerResultsNowForTest(served)
	if branch, read := api.ServerBranchesForTest(served).DefaultBranchOf(t.Context(), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	fetched := api.ServerBranchesForTest(served).PrefetchDefaultBranchCommit(t.Context(), database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", apitest.HeadCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Fatalf("the pure fetch stored %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	answer, _ := api.ServerBranchesForTest(served).ObserveCommitOnBranch(ctx, nil, database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", apitest.HeadCommit, now, fetched)
	if answer != delivery.BranchUnknown {
		t.Errorf("cancelled branch application = %v, want unknown", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("the cancelled application stored %v", got)
	}
}
