//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestAReadOnlyResultsReadAnswersAsAWriterInEveryState(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	newIssue := func(t *testing.T, project, checks string) (*parityPair, string) {
		t.Helper()
		pair := newParityPair(t, appKey)
		return pair, pair.Issue(t, project, checks)
	}
	t.Run("a result at a stored head", func(t *testing.T) {
		t.Parallel()
		pair, issue := newIssue(t, "ROA", parityBeforeMergeCheck)
		pair.each(func(stack *parityStack) {
			storeParityHead(t, stack.rig.Database, 41, apitest.HeadCommit, issue, pair.clock.Now().Add(-time.Hour))
		})
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		read := pair.Read(t, issue, "the stored head")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 41 at %.7s", apitest.HeadCommit))
		read.callsNone(t)
	})

	pushed := func(t *testing.T, open bool) (*parityPair, string) {
		t.Helper()
		pair, issue := newIssue(t, "ROB", siblingChecks)
		pair.Record(t, issue, "k1", behindHeadCommit)
		pair.Record(t, issue, "k3", apitest.HeadCommit)
		if open {
			at := pair.clock.Now()
			pair.each(func(stack *parityStack) { storeParityHead(t, stack.rig.Database, 61, apitest.HeadCommit, issue, at) })
		}
		return pair, issue
	}
	t.Run("an older result beside a head stored after the writes", func(t *testing.T) {
		t.Parallel()
		pair, issue := pushed(t, true)
		at := pair.clock.Now()
		want := fmt.Sprintf("pull request 61 at %.7s", apitest.HeadCommit)
		for _, label := range []string{"the first read", "the second read", "the read past the old cache window"} {
			read := pair.Read(t, issue, label)
			for _, check := range []string{"k1", "k3"} {
				if got := parityBases(apitest.CheckOf(t, read.writer, check)); !slices.Equal(got, []string{want}) {
					t.Errorf("%s: %s compares with %v, want %s alone", label, check, got, want)
				}
			}
			apitest.StandsAt(t, read.writer, "k1", pair.writer.ids[0], "the result left behind", model.CommitOtherCommit, false)
			standsAtBasis(t, read.writer, "k3", pair.writer.ids[1], want)
			bases := apitest.CheckOf(t, read.writer, "k3").ComparedWith
			if len(bases) != 1 || bases[0].LearnedAt == nil || bases[0].LearnedAt.Kind != model.BasisLearnedReadAt ||
				!bases[0].LearnedAt.At.Equal(at) {
				t.Errorf("%s: k3 compares with %+v, want #61 learned at %s", label, bases, at)
			}
			read.callsNone(t)
			pair.clock.advance(5 * time.Minute)
		}
	})
	t.Run("covered commits that no head names", func(t *testing.T) {
		t.Parallel()
		pair, issue := pushed(t, false)
		read := pair.Read(t, issue, "the covered commits")
		for index, check := range []string{"k1", "k3"} {
			apitest.StandsAt(t, read.writer, check, pair.writer.ids[index], "the unheaded result", model.CommitOtherCommit, false)
			if got := apitest.CheckOf(t, read.writer, check).ComparedNothing; got != model.ReasonNoPullRequestOrBranch {
				t.Errorf("%s compared with nothing for %q, want no pull request or branch", check, got)
			}
		}
		read.callsNone(t)
	})

	for _, row := range []struct {
		name, project, branch, commit string
		offTrunk, old                 bool
	}{
		{"a stored default branch yes", "ROC", "main", apitest.IntegrationCommit, false, false},
		{"a stored default branch with a pass and an off-trunk result", "ROJ", "main", apitest.MergeCommit, true, false},
		{"the same answers from an old stored default branch", "ROK", "main", apitest.MergeCommit, true, true},
		{"a merge to a deleted side branch", "ROD", "integration/x", apitest.IntegrationCommit, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair, issue := newIssue(t, row.project, parityAfterMergeCheck)
			at := pair.clock.Now()
			if row.old {
				at = at.Add(-time.Hour)
			}
			pair.each(func(stack *parityStack) {
				apitest.WriteKnownMergeOnBase(t, stack.rig.Database, parityRepo, 51, apitest.HeadCommit, issue, row.branch, apitest.BaseMergeCommit)
				storeParityBranch(t, stack.rig.Database, parityRepo, row.commit, row.branch == "main", at)
				if row.offTrunk {
					storeParityBranch(t, stack.rig.Database, parityRepo, apitest.StrayCommit, false, at)
				}
			})
			pair.github.answersCompare(func(base, head string) (int, string) {
				if base == row.commit && head == apitest.BaseMergeCommit {
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			})
			if row.offTrunk {
				pair.Record(t, issue, "m1", apitest.StrayCommit)
			}
			pair.Record(t, issue, "m1", row.commit)
			read := pair.Read(t, issue, row.name)
			if row.branch != "main" {
				apitest.ComparedNothing(t, read.writer, "m1", model.ReasonNotMerged, model.PassStandsNo)
				for _, id := range pair.writer.ids {
					apitest.StandsAt(t, read.writer, "m1", id, "a side-only merge", model.CommitOtherCommit, false)
				}
			} else {
				standsAtBranch(t, read.writer, "m1", pair.writer.ids[len(pair.writer.ids)-1], "main")
				if row.offTrunk {
					apitest.StandsAt(t, read.writer, "m1", pair.writer.ids[0], "the result off main", model.CommitOtherCommit, false)
				}
			}
			read.callsNone(t)
		})
	}

	unseen := func(t *testing.T) (*parityPair, string) {
		t.Helper()
		pair, issue := newIssue(t, "ROF", apitest.ParityDefaultBranchCheck)
		pair.recordWithoutApp(t, issue, "d1", apitest.MergeCommit)
		pair.each(func(stack *parityStack) {
			storeParityUnreadBranch(t, stack.rig.Database, apitest.MergeCommit, "GitHub answered 404", pair.clock.Now())
		})
		return pair, issue
	}
	t.Run("the repository refused the writer", func(t *testing.T) {
		t.Parallel()
		pair, issue := newIssue(t, "ROE", apitest.ParityDefaultBranchCheck)
		pair.recordWithoutApp(t, issue, "d1", apitest.MergeCommit)
		pair.each(func(stack *parityStack) {
			apitest.SeedExec(t, stack.rig.Database, "remove the default branch learned during project setup",
				`delete from repository_default_branches where repo = $1`, parityRepo)
			if err := delivery.RecordRepositoryRefused(t.Context(), stack.rig.Database.Pool,
				parityRepo, "GitHub refused the App", "repository_read"); err != nil {
				t.Fatal(err)
			}
		})
		read := pair.Read(t, issue, "the refused repository")
		stand := apitest.StandsAt(t, read.writer, "d1", pair.writer.ids[0], "the result", model.CommitUnknown, false)
		if stand.Reason != model.ReasonRepositoryUnreadable {
			t.Errorf("the result is unknown for %q, want repository_unreadable", stand.Reason)
		}
		read.callsNone(t)
	})
	for _, failure := range []struct{ name, project, cause string }{
		{"the writer's branch compare answered 404", "ROF", "GitHub answered 404"},
		{"the writer's branch compare answered 502", "ROG", "GitHub answered 502"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			pair, issue := newIssue(t, failure.project, apitest.ParityDefaultBranchCheck)
			pair.recordWithoutApp(t, issue, "d1", apitest.MergeCommit)
			pair.each(func(stack *parityStack) {
				storeParityUnreadBranch(t, stack.rig.Database, apitest.MergeCommit, failure.cause, pair.clock.Now())
			})
			read := pair.Read(t, issue, failure.name)
			stand := apitest.StandsAt(t, read.writer, "d1", pair.writer.ids[0], "the result", model.CommitUnknown, false)
			if stand.Reason != model.ReasonReadFailed {
				t.Errorf("the result is unknown for %q, want read_failed", stand.Reason)
			}
			read.callsNone(t)
		})
	}
	t.Run("a stored default branch no still stands at its tip", func(t *testing.T) {
		t.Parallel()
		pair, issue := newIssue(t, "ROH", apitest.ParityDefaultBranchCheck)
		pair.each(func(stack *parityStack) {
			storeParityBranch(t, stack.rig.Database, parityRepo, apitest.StrayCommit, false, pair.clock.Now())
		})
		pair.Record(t, issue, "d1", apitest.StrayCommit)
		pair.clock.advance(time.Minute)
		read := pair.Read(t, issue, "the stored no")
		apitest.StandsAt(t, read.writer, "d1", pair.writer.ids[0], "the result off main", model.CommitOtherCommit, false)
		read.callsNone(t)
	})
	oldDefault := func(t *testing.T) (*parityPair, string) {
		t.Helper()
		pair, issue := newIssue(t, "ROI", apitest.ParityDefaultBranchCheck)
		pair.each(func(stack *parityStack) {
			storeParityBranch(t, stack.rig.Database, parityRepo, apitest.MergeCommit, true, pair.clock.Now().Add(-time.Hour))
		})
		pair.Record(t, issue, "d1", apitest.MergeCommit)
		return pair, issue
	}
	t.Run("the default branch answer survives the old cache window", func(t *testing.T) {
		t.Parallel()
		pair, issue := oldDefault(t)
		read := pair.Read(t, issue, "the old default branch fact")
		standsAtBranch(t, read.writer, "d1", pair.writer.ids[0], "main")
		read.callsNone(t)
	})
	afterMerge := func(t *testing.T, unread bool) (*parityPair, string) {
		t.Helper()
		pair, issue := newIssue(t, "ROJ", parityAfterMergeCheck)
		at := pair.clock.Now()
		pair.each(func(stack *parityStack) {
			storeParityMerge(t, stack.rig.Database, parityRepo, 53, apitest.HeadCommit, &issue, "main", apitest.BaseMergeCommit, at)
			for _, commit := range []string{apitest.StrayCommit, apitest.IntegrationCommit} {
				if unread {
					storeParityUnreadBranch(t, stack.rig.Database, commit, "GitHub answered 404", at)
				} else {
					storeParityBranch(t, stack.rig.Database, parityRepo, commit, false, at)
				}
			}
		})
		pair.recordWithoutApp(t, issue, "m1", apitest.StrayCommit)
		pair.recordWithoutApp(t, issue, "m1", apitest.IntegrationCommit)
		return pair, issue
	}
	t.Run("both results have an unread branch answer", func(t *testing.T) {
		t.Parallel()
		pair, issue := afterMerge(t, true)
		read := pair.Read(t, issue, "the unread branch answers")
		for _, id := range pair.writer.ids {
			stand := apitest.StandsAt(t, read.writer, "m1", id, "the result", model.CommitUnknown, false)
			if stand.Reason != model.ReasonReadFailed {
				t.Errorf("the result is unknown for %q, want read_failed", stand.Reason)
			}
		}
		read.callsNone(t)
	})
	t.Run("a writer answers the same after a read-only read", func(t *testing.T) {
		t.Parallel()
		for _, state := range []struct {
			name string
			make func(*testing.T) (*parityPair, string)
		}{
			{"a stored head", func(t *testing.T) (*parityPair, string) { return pushed(t, true) }},
			{"an unseen branch compare", unseen},
			{"an older default branch", oldDefault},
			{"two unread branch answers", func(t *testing.T) (*parityPair, string) { return afterMerge(t, true) }},
			{"two known branch answers", func(t *testing.T) (*parityPair, string) { return afterMerge(t, false) }},
		} {
			t.Run(state.name, func(t *testing.T) {
				t.Parallel()
				pair, issue := state.make(t)
				first := pair.Read(t, issue, state.name)
				after := pair.writersRead(t, issue, "the writer after the read-only read")
				if after.writerBody != first.writerBody {
					t.Errorf("the writer answered after the read-only read:\n%s\nwant:\n%s", after.writerBody, first.writerBody)
				}
				if got, want := parityGitHubReads(after.writerCalls), parityGitHubReads(first.writerCalls); !maps.Equal(got, want) {
					t.Errorf("the second writer's GitHub calls were %v, want %v", got, want)
				}
				if got, want := parityStoredAcross(t, pair.readOnly.rig.Database), parityStoredAcross(t, pair.writer.rig.Database); got != want {
					t.Errorf("the second writer left:\n%s\nwant:\n%s", got, want)
				}
			})
		}
	})

	t.Run("the stored head and its CI evidence are read together", func(t *testing.T) {
		t.Parallel()
		pair, issue, atHead := ciCheckAtLearnedHead(t, appKey, "ROCI")
		read := pair.Read(t, issue, "the first read")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atHead)
		derived := apitest.CheckOf(t, read.writer, "c1")
		apitest.AssertCI(t, derived, apitest.CiCheckRun, model.CIStatePass, "success",
			apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, model.CIStatePass, apitest.HeadCommit))
		assertDerived(t, derived, 11, apitest.CiCheckRun, "success", model.CIStatePass, apitest.HeadCommit)
		read.callsNone(t)
		apitest.RequireNoCIReadOfGitHub(t, pair.writer.counter, "the writer's first read")
		apitest.RequireNoCIReadOfGitHub(t, pair.readOnly.counter, "the read-only first read")
	})
	addParityAttributionCases(t, appKey)
}

func addParityAttributionCases(t *testing.T, appKey string) {
	t.Helper()
	t.Run("a writer keeps the head it can attribute before a rate limit", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "ROM", parityBeforeMergeCheck)
		pair.github.answersPulls(func(string) string {
			return "[" + parityOpenPullMentioning(61, apitest.HeadCommit, issue) + "," +
				parityOpenPullTitled(62, apitest.NewHeadCommit, "Tidy the build") + "]"
		})
		pair.github.limitsCommitsOfAfter(62, 61)
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		pair.pinLearnedTime(t, parityRepo, 61)
		read := pair.Read(t, issue, "the writer's partial discovery")
		want := map[string]bool{fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, apitest.HeadCommit, issue): true}
		if held := parityRows(t, pair.writer.rig.Database); !maps.Equal(held, want) {
			t.Errorf("the writer left %v, want %v", slices.Sorted(maps.Keys(held)), slices.Sorted(maps.Keys(want)))
		}
		read.callsNone(t)
	})
	t.Run("an older discovery does not move a newer head", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "RON", parityBeforeMergeCheck)
		stored := pair.clock.Now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			storeParityHead(t, stack.rig.Database, 5, apitest.NewHeadCommit, issue, stored)
		})
		pair.github.answersPulls(func(string) string { return parityOpenPull(5, apitest.HeadCommit, issue) })
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		read := pair.Read(t, issue, "the newer stored head")
		bases := apitest.CheckOf(t, read.writer, "k1").ComparedWith
		if names := parityBases(apitest.CheckOf(t, read.writer, "k1")); !slices.Equal(names, []string{fmt.Sprintf("pull request 5 at %.7s", apitest.NewHeadCommit)}) ||
			bases[0].LearnedAt == nil || !bases[0].LearnedAt.At.Equal(stored) {
			t.Errorf("k1 compared with %+v, want #5 at %.7s alone, learned at %s", bases, apitest.NewHeadCommit, stored)
		}
		apitest.StandsAt(t, read.writer, "k1", pair.writer.ids[0], "the result at the old head", model.CommitOtherCommit, false)
		read.callsNone(t)
	})
	t.Run("two writes see different heads of one pull request", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "ROP", siblingChecks)
		pair.github.answersPulls(func(sha string) string {
			if sha == apitest.HeadCommit {
				return "[" + parityOpenPullUpdated(5, apitest.HeadCommit, issue+" the work", "2026-11-07T07:15:08Z") + "]"
			}
			return "[" + parityOpenPullUpdated(5, apitest.NewHeadCommit, issue+" the work", "2026-11-05T07:15:08Z") + "]"
		})
		pair.github.headsAt(5, apitest.HeadCommit)
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		pair.Record(t, issue, "k3", apitest.NewHeadCommit)
		pair.pinLearnedTime(t, parityRepo, 5)
		read := pair.Read(t, issue, "the newer head of the one pull request")
		atHead := fmt.Sprintf("pull request 5 at %.7s", apitest.HeadCommit)
		for _, check := range []string{"k1", "k3"} {
			if bases := parityBases(apitest.CheckOf(t, read.writer, check)); !slices.Equal(bases, []string{atHead}) {
				t.Errorf("%s compared with %v, want %s alone", check, bases, atHead)
			}
		}
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atHead)
		apitest.StandsAt(t, read.writer, "k3", pair.writer.ids[1], "the result at the older head", model.CommitOtherCommit, false)
		read.callsNone(t)
	})
	t.Run("a head named by a result's discovery belongs to another issue", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "ROQ", siblingChecks)
		var other string
		pair.each(func(stack *parityStack) {
			response := apitest.DispatchRequest(t, stack.rig.Handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "ROQ", "title": "Another issue's work", "spec": "A spec\n"}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create the other issue: status=%d body=%s", response.Code, response.Body)
			}
			key := apitest.DecodeBody[model.Issue](t, response).Key
			if other != "" && key != other {
				t.Fatalf("the other issue is %s, want %s", key, other)
			}
			other = key
			storeParityHead(t, stack.rig.Database, 71, apitest.HeadCommit, other, time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC))
		})
		pair.github.answersPulls(func(string) string { return parityOpenPull(71, apitest.NewHeadCommit, other) })
		pair.Record(t, issue, "k1", behindHeadCommit)
		pair.Record(t, issue, "k3", apitest.HeadCommit)
		read := pair.Read(t, issue, "the head of another issue")
		for index, check := range []string{"k1", "k3"} {
			apitest.StandsAt(t, read.writer, check, pair.writer.ids[index], "the result", model.CommitOtherCommit, false)
		}
		want := map[string]bool{fmt.Sprintf("pull request head %s#71 at %s, base main, open, issue %s", parityRepo, apitest.NewHeadCommit, other): true}
		if held := parityRows(t, pair.writer.rig.Database); !maps.Equal(held, want) {
			t.Errorf("the writer left %v, want %v", slices.Sorted(maps.Keys(held)), slices.Sorted(maps.Keys(want)))
		}
		read.callsNone(t)
	})
	t.Run("GitHub could not compute a diff for the writer's branch compare", func(t *testing.T) {
		t.Parallel()
		const tip = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		notAvailable := githubtest.ReadFixture(t, "compare-not-available.json")
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "ROR", apitest.ParityDefaultBranchCheck)
		pair.each(func(stack *parityStack) {
			if _, _, err := delivery.RecordBranchTip(t.Context(), stack.rig.Database.Pool, parityRepo, "main", tip, pair.clock.Now()); err != nil {
				t.Fatal(err)
			}
		})
		pair.github.answersCompare(func(string, string) (int, string) { return http.StatusUnprocessableEntity, string(notAvailable) })
		pair.Record(t, issue, "d1", apitest.MergeCommit)
		read := pair.Read(t, issue, "the writer's comparison with no diff")
		apitest.StandsAt(t, read.writer, "d1", pair.writer.ids[0], "the result off main", model.CommitOtherCommit, false)
		read.callsNone(t)
	})
	t.Run("a head's attribution became complete", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "ROS", parityBeforeMergeCheck)
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		pair.each(func(stack *parityStack) {
			database := stack.rig.Database
			storeUnattributedHead(t, database, 61, apitest.HeadCommit)
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: parityRepo, Number: 61, HeadSHA: apitest.HeadCommit, HeadRef: "legion/x", BaseRef: "main",
				State: "open", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
				Title: issue + " the work", URL: "https://github.com/" + parityRepo + "/pull/61",
			}); err != nil {
				t.Fatal(err)
			}
		})
		read := pair.Read(t, issue, "the now complete attribution")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 61 at %.7s", apitest.HeadCommit))
		if stood := apitest.CheckOf(t, read.writer, "k1").PassStands; stood.Answer != model.PassStandsYes {
			t.Errorf("k1 answers pass_stands %+v, want yes", stood)
		}
		if !parityAttributionComplete(t, pair.writer.rig.Database, 61) {
			t.Error("the stored attribution of #61 is incomplete, want complete")
		}
		read.callsNone(t)
	})
	t.Run("a writer leaves attribution unread after a failed history read", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "ROU", parityBeforeMergeCheck)
		pair.github.answersPulls(func(string) string {
			return "[" + parityOpenPullTitled(62, apitest.HeadCommit, "Tidy the build") + "]"
		})
		pair.each(func(stack *parityStack) {
			stack.github.intercepts(func(w http.ResponseWriter, r *http.Request, route string) bool {
				if route != parityPullCommits || r.PathValue("number") != "62" {
					return false
				}
				discoveryServerError.Write(w)
				return true
			})
		})
		pair.Record(t, issue, "k1", apitest.HeadCommit)
		read := pair.Read(t, issue, "the stored incomplete attribution")
		stands := apitest.StandsAt(t, read.writer, "k1", pair.writer.ids[0], "the result at the incomplete row", model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Errorf("the result is unknown for %q, want read_failed", stands.Reason)
		}
		if stood := apitest.CheckOf(t, read.writer, "k1").PassStands; stood.Answer != model.PassStandsUnknown || stood.Reason != model.PassStandsReasonReadFailed {
			t.Errorf("k1 answers pass_stands %+v, want unknown for read_failed", stood)
		}
		if parityAttributionComplete(t, pair.writer.rig.Database, 62) {
			t.Error("the stored attribution of #62 is complete, want incomplete")
		}
		read.callsNone(t)
	})
	t.Run("a writer left a merged head's attribution incomplete", func(t *testing.T) {
		t.Parallel()
		pair := newParityPair(t, appKey)
		issue := pair.Issue(t, "ROT", parityBeforeMergeCheck)
		pair.recordWithoutApp(t, issue, "k1", apitest.HeadCommit)
		at := pair.clock.Now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			pool := stack.rig.Database.Pool
			if _, err := pool.Exec(t.Context(), `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
					attribution_source, event_at, checked_at, merge_commit_sha, merged_at, attribution_rule,
					attribution_complete, attribution_whole_read_at, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at)
				values ($1, 51, $2, 'legion/work', 'main', 'merged', $3, 'commit_message', $5, $5, $6, $5, $7,
						false, null, 'the-merge-writer', 'GitHub answered 404', $5),
					($1, 52, $4, 'legion/more', 'main', 'merged', $3, 'title', $5, $5, $6, $5, $8,
						true, clock_timestamp(), null, null, null)
			`, parityRepo, apitest.HeadCommit, issue, apitest.NewHeadCommit, at, apitest.MergeCommit,
				delivery.AttributionRuleVersion-1, delivery.AttributionRuleVersion); err != nil {
				t.Fatal(err)
			}
		})
		read := pair.Read(t, issue, "the unread merged head")
		stands := apitest.StandsAt(t, read.writer, "k1", pair.writer.ids[0], "the result at the incomplete merged head", model.CommitUnknown, false)
		if stands.Reason != model.ReasonReadFailed {
			t.Errorf("the result is unknown for %q, want read_failed", stands.Reason)
		}
		if parityAttributionComplete(t, pair.writer.rig.Database, 51) {
			t.Error("the stored attribution of #51 is complete, want incomplete")
		}
		read.callsNone(t)
	})
}

func (p *parityPair) pinLearnedTime(t *testing.T, repo string, number int) {
	t.Helper()
	at := p.clock.Now()
	p.each(func(stack *parityStack) {
		changed, err := stack.rig.Database.Pool.Exec(t.Context(), `
			update pull_request_heads set checked_at = case when checked_at is not null then $3::timestamptz end
			where repo = $1 and number = $2
		`, repo, number, at)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("pin the learned time of %s#%d on %s: %s (%v), want one row", repo, number, stack.who, changed, err)
		}
	})
}

func (p *parityPair) recordWithoutApp(t *testing.T, issue, check, commit string) {
	t.Helper()
	p.each(func(stack *parityStack) {
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: stack.rig.Database})
		stack.ids = append(stack.ids, testserver.RecordStored(t, handler, issue, check, commit).ID)
	})
}

func storeParityUnreadBranch(t *testing.T, database *store.Store, commit, cause string, at time.Time) {
	t.Helper()
	if err := delivery.RecordDefaultBranch(t.Context(), database.Pool, parityRepo, "main", at, "push"); err != nil {
		t.Fatal(err)
	}
	fact := delivery.MissingFact{Kind: delivery.FactOnBranch, Repo: parityRepo, Branch: "main", Commit: commit}
	if err := delivery.StoreUnread(t.Context(), database.Pool, fact, delivery.UnreadReadFailed, "the-branch-writer", fmt.Errorf("%s", cause)); err != nil {
		t.Fatal(err)
	}
}

func TestAReadOnlyResultsReadOfALinkedRepositoryAnswersAsAWriter(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)

	t.Run("a result at a linked pull request's head", func(t *testing.T) {
		t.Parallel()
		const toolsHead = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
		pair := newParityPair(t, appKey)
		pair.github.linksTo(parityLinked{held: []string{toolsHead}, states: map[int]string{7: "open"}})
		issue := pair.Issue(t, "ROL", parityBeforeMergeCheck)
		learned := pair.clock.Now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			apitest.LinkPullRequests(t, stack.rig.Handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
			storeParityHead(t, stack.rig.Database, 5, apitest.HeadCommit, issue, learned)
		})
		pair.github.namesLinkedPulls(toolsHead, parityLinkedPull(7, toolsHead, "main", ""))
		pair.Record(t, issue, "k1", toolsHead)
		pair.pinLearnedTime(t, parityLinkedRepo, 7)
		pair.takenAsLinked(t, 0)

		atTools := fmt.Sprintf("pull request 7 at %.7s of %s", toolsHead, parityLinkedRepo)
		wantBases := []string{atTools, fmt.Sprintf("pull request 5 at %.7s", apitest.HeadCommit)}
		for _, label := range []string{"the first read", "the second read"} {
			read := pair.Read(t, issue, label)
			standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atTools)
			if bases := parityBases(apitest.CheckOf(t, read.writer, "k1")); !slices.Equal(bases, wantBases) {
				t.Errorf("%s: the writer's k1 compared with %v, want %v", label, bases, wantBases)
			}
			read.callsNone(t)
			pair.clock.advance(time.Minute)
		}
	})

	t.Run("a linked side merge is not an after_merge basis", func(t *testing.T) {
		t.Parallel()
		const (
			toolsHead  = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
			toolsMerge = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		)
		pair := newParityPair(t, appKey)
		pair.github.linksTo(parityLinked{held: []string{toolsHead, toolsMerge}, states: map[int]string{10: "merged"},
			branches: map[string][]string{"integration/x": {toolsMerge}}})
		issue := pair.Issue(t, "ROM", parityChecksOfEachWhen)
		at := pair.clock.Now()
		pair.each(func(stack *parityStack) {
			apitest.LinkPullRequests(t, stack.rig.Handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
			storeParityMerge(t, stack.rig.Database, parityLinkedRepo, 10, toolsHead, nil, "integration/x", toolsMerge, at)
			storeParityBranch(t, stack.rig.Database, parityLinkedRepo, toolsMerge, false, at)
		})
		pair.Record(t, issue, "k1", toolsHead)
		pair.Record(t, issue, "k4", toolsMerge)
		pair.Record(t, issue, "k5", toolsMerge)
		for index := range 3 {
			pair.takenAsLinked(t, index)
		}

		read := pair.Read(t, issue, "the first read")
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 10 at %.7s of %s", toolsHead, parityLinkedRepo))
		apitest.ComparedNothing(t, read.writer, "k4", model.ReasonNotMerged, model.PassStandsNo)
		apitest.StandsAt(t, read.writer, "k4", pair.writer.ids[1], "a linked side merge", model.CommitOtherCommit, false)
		want := []string{"branch main", "branch main of " + parityLinkedRepo}
		if bases := parityBases(apitest.CheckOf(t, read.writer, "k5")); !slices.Equal(bases, want) {
			t.Errorf("the writer's k5 compared with %v, want %v", bases, want)
		}
		offTrunk := apitest.StandsAt(t, read.writer, "k5", pair.writer.ids[2], "the writer's result of k5", model.CommitOtherCommit, false)
		if offTrunk.Repo != parityLinkedRepo {
			t.Errorf("the writer's result of k5 is at another commit of %q, want of %s", offTrunk.Repo, parityLinkedRepo)
		}
		read.callsNone(t)
	})
}

func storeParityMerge(t *testing.T, database *store.Store, repo string, number int, head string, issue *string, base, merge string, at time.Time) {
	t.Helper()
	mergedAt := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	checkedAt := at.Add(-time.Second)
	row := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/work", BaseRef: base,
		State: "merged", IssueKey: issue, AttributionSource: "none", AttributionComplete: true,
		EventAt: &at, CheckedAt: &checkedAt, MergeCommitSHA: merge, MergedAt: &mergedAt,
	}
	if issue != nil {
		row.AttributionSource, row.Title = "title", *issue+" the work"
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, row); err != nil {
		t.Fatalf("store the merge of %s#%d into %s: %v", repo, number, base, err)
	}
}

func storeParityBranch(t *testing.T, database *store.Store, repo, commit string, onBranch bool, at time.Time) {
	t.Helper()
	ctx := t.Context()
	const tip = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	if err := delivery.RecordDefaultBranch(ctx, database.Pool, repo, "main", at, "push"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := delivery.RecordBranchTip(ctx, database.Pool, repo, "main", tip, at); err != nil {
		t.Fatal(err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, database.Pool, repo, "main", commit, onBranch, tip, at); err != nil {
		t.Fatal(err)
	}
}

func ciCheckAtLearnedHead(t *testing.T, appKey, project string) (pair *parityPair, issue, atHead string) {
	t.Helper()
	pair = newParityPair(t, appKey)
	issue = pair.Issue(t, project, apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+parityBeforeMergeCheck)
	pair.github.answersPulls(func(string) string { return parityOpenPull(5, apitest.HeadCommit, issue) })
	pair.github.deliversRuns(apitest.HeadCommit, apitest.CompletedRun(11, apitest.CiCheckRun, "success"))
	pair.Record(t, issue, "k1", apitest.HeadCommit)
	pair.pinLearnedTime(t, parityRepo, 5)
	return pair, issue, fmt.Sprintf("pull request 5 at %.7s", apitest.HeadCommit)
}

// TestACheckCIProvesIsAnsweredFromTheHeadItsFirstReadLearned checks that both callers use the
// stored head to derive the CI result and place both results at that head without asking GitHub.
func TestACheckCIProvesIsAnsweredFromTheHeadItsFirstReadLearned(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	pair, issue, atHead := ciCheckAtLearnedHead(t, appKey, "RON")

	for _, stack := range []*parityStack{pair.writer, pair.readOnly} {
		t.Run(stack.who, func(t *testing.T) {
			settleAndQuiesce(t, stack.rig, stack.documentClock)
			before := stack.calls.Snapshot()
			response := stack.rig.Serve(pair.caller.Presenting(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", stack.token, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", stack.who, response.Code, response.Body.String())
			}
			read := apitest.DecodeBody[apitest.IssueResults](t, response)
			calls := stack.calls.Since(before)
			t.Logf("%s answered %s, with the GitHub calls %v", stack.who, stack.summary(read), calls)

			ci := apitest.CheckOf(t, read, "c1")
			apitest.AssertCI(t, ci, apitest.CiCheckRun, model.CIStatePass, "success",
				apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, model.CIStatePass, apitest.HeadCommit))
			derived := assertDerived(t, ci, 11, apitest.CiCheckRun, "success", model.CIStatePass, apitest.HeadCommit)
			if basis := derived.CommitStands.Basis; basis == nil || parityBasisName(basis) != atHead {
				t.Errorf("%s stands c1's derived result at %+v, want %s", stack.who, basis, atHead)
			}
			if bases := parityBases(apitest.CheckOf(t, read, "k1")); !slices.Equal(bases, []string{atHead}) {
				t.Errorf("%s compares k1 with %v, want %s alone", stack.who, bases, atHead)
			}
			stands := apitest.StandsAt(t, read, "k1", stack.ids[0], stack.who+": k1's result", model.CommitAtBasis, false)
			if stands.Basis == nil || parityBasisName(stands.Basis) != atHead {
				t.Errorf("%s stands k1's result at %+v, want %s", stack.who, stands.Basis, atHead)
			}
			if len(calls) != 0 {
				t.Errorf("%s made the GitHub calls %v, want none: it answers from the stored rows", stack.who, calls)
			}
			apitest.RequireNoCIReadOfGitHub(t, stack.counter, stack.who)
		})
	}
}

const parityRepo = "acme/widgets"

const parityLinkedRepo = "acme/tools"

const parityParentRepo = "acme-upstream/widgets"

const behindHeadCommit = "7777777777777777777777777777777777777777"

const (
	parityBeforeMergeCheck   = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n"
	parityAfterMergeCheck    = ":::check{#m1 when=\"after_merge\"}\nThe branch the work merged into carries the commit.\n:::\n"
	parityDefaultBranchCheck = apitest.ParityDefaultBranchCheck
	parityChecksOfEachWhen   = parityBeforeMergeCheck + "\n" + apitest.AfterMergeAndDefaultChecks
)

const (
	parityInstallation = "GET /repos/{owner}/{repo}/installation"
	parityToken        = "POST /app/installations/{id}/access_tokens"
	parityRepository   = "GET /repos/{owner}/{repo}"
	parityCommit       = "GET /repos/{owner}/{repo}/commits/{sha}"
	parityPulls        = "GET /repos/{owner}/{repo}/commits/{sha}/pulls"
	parityPull         = "GET /repos/{owner}/{repo}/pulls/{number}"
	parityPullCommits  = "GET /repos/{owner}/{repo}/pulls/{number}/commits"
	parityCompare      = "GET /repos/{owner}/{repo}/compare/{basehead}"
	parityCheckRuns    = "GET /repos/{owner}/{repo}/commits/{sha}/check-runs"
)

func parityLinkedCall(route string) string {
	return route + " of " + parityLinkedRepo
}

const parityTestSession = "ses_parity"

const (
	parityWriterToken   = "a-token-that-writes"
	parityReadOnlyToken = "a-token-narrowed-to-reading"
)

type parityClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *parityClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *parityClock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(by)
}

func (c *parityClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

type parityGitHub struct {
	mu          sync.Mutex
	unreadable  bool
	pulls       func(sha string) string
	compare     func(base, head string) (int, string)
	limited     map[int]bool
	waits       map[int]chan struct{}
	served      map[int]chan struct{}
	details     map[int]string
	heads       map[int]string
	linked      *parityLinked
	parentPulls map[string]string
	runs        map[string][]map[string]any
	intercept   func(w http.ResponseWriter, r *http.Request, route string) bool
}

type parityLinked struct {
	held     []string
	states   map[int]string
	pulls    map[string]string
	branches map[string][]string
}

func (l *parityLinked) Compare(base, head string) (int, string) {
	switch {
	case !slices.Contains(l.held, head):
		return http.StatusNotFound, ""
	case slices.Contains(l.branches[base], head):
		return http.StatusOK, "behind"
	}
	return http.StatusOK, "diverged"
}

func (g *parityGitHub) answersPulls(pulls func(sha string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = pulls
}

func (g *parityGitHub) answersCompare(compare func(base, head string) (int, string)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.compare = compare
}

func (g *parityGitHub) limitsCommitsOf(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.limited == nil {
		g.limited = map[int]bool{}
	}
	g.limited[number] = true
}

func (g *parityGitHub) limitsCommitsOfAfter(number, after int) {
	g.limitsCommitsOf(number)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.served == nil {
		g.served = map[int]chan struct{}{}
	}
	if g.served[after] == nil {
		g.served[after] = make(chan struct{})
	}
	if g.waits == nil {
		g.waits = map[int]chan struct{}{}
	}
	g.waits[number] = g.served[after]
}

func (g *parityGitHub) listsRuns(sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runs == nil {
		g.runs = map[string][]map[string]any{}
	}
	g.runs[sha] = runs
}

func (g *parityGitHub) headsAt(number int, head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.heads == nil {
		g.heads = map[int]string{}
	}
	g.heads[number] = head
}

func (g *parityGitHub) loseRepository() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.unreadable = true
}

func (g *parityGitHub) intercepts(intercept func(w http.ResponseWriter, r *http.Request, route string) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.intercept = intercept
}

func (g *parityGitHub) linksTo(linked parityLinked) {
	g.mu.Lock()
	defer g.mu.Unlock()
	linked.pulls = map[string]string{}
	g.linked = &linked
}

func (g *parityGitHub) namesLinkedPulls(sha, pulls string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.linked.pulls[sha] = pulls
}

func (g *parityGitHub) namesParentPulls(sha, pulls string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.parentPulls == nil {
		g.parentPulls = map[string]string{}
	}
	g.parentPulls[sha] = pulls
}

type parityScript struct {
	pair *parityPair
}

func (s parityScript) answersPulls(pulls func(sha string) string) {
	s.pair.each(func(stack *parityStack) { stack.github.answersPulls(pulls) })
}

func (s parityScript) answersCompare(compare func(base, head string) (int, string)) {
	s.pair.each(func(stack *parityStack) { stack.github.answersCompare(compare) })
}

func (s parityScript) limitsCommitsOfAfter(number, after int) {
	s.pair.each(func(stack *parityStack) { stack.github.limitsCommitsOfAfter(number, after) })
}

func (s parityScript) deliversRuns(sha string, runs ...map[string]any) {
	s.pair.each(func(stack *parityStack) { stack.deliversRuns(sha, runs...) })
}

func (s parityScript) headsAt(number int, head string) {
	s.pair.each(func(stack *parityStack) { stack.github.headsAt(number, head) })
}

func (s parityScript) loseRepository() {
	s.pair.each(func(stack *parityStack) { stack.github.loseRepository() })
}

func (s parityScript) linksTo(linked parityLinked) {
	s.pair.each(func(stack *parityStack) { stack.github.linksTo(linked) })
}

func (s parityScript) namesLinkedPulls(sha, pulls string) {
	s.pair.each(func(stack *parityStack) { stack.github.namesLinkedPulls(sha, pulls) })
}

func (s parityScript) namesParentPulls(sha, pulls string) {
	s.pair.each(func(stack *parityStack) { stack.github.namesParentPulls(sha, pulls) })
}

func (g *parityGitHub) Holds(repo, sha string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	linked := g.linked != nil && slices.Contains(g.linked.held, sha)
	if repo == parityLinkedRepo {
		return linked
	}
	return !linked
}

type parityCalls struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *parityCalls) Add(route string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[route]++
}

func (c *parityCalls) Snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.counts)
}

func (c *parityCalls) Since(before map[string]int) map[string]int {
	made := map[string]int{}
	for route, count := range c.Snapshot() {
		if count > before[route] {
			made[route] = count - before[route]
		}
	}
	return made
}

func parityStandIn(t *testing.T, script *parityGitHub, calls *parityCalls) *githubtest.Counter {
	t.Helper()
	mux, heads := http.NewServeMux(), &apitest.PullHeads{}
	repoOf := func(r *http.Request) string { return r.PathValue("owner") + "/" + r.PathValue("repo") }
	route := func(pattern string, serve func(w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if repoOf(r) == parityLinkedRepo {
				calls.Add(parityLinkedCall(pattern))
			} else {
				calls.Add(pattern)
			}
			script.mu.Lock()
			intercept := script.intercept
			script.mu.Unlock()
			if intercept != nil && intercept(w, r, pattern) {
				return
			}
			serve(w, r)
		})
	}
	unread := func(w http.ResponseWriter, r *http.Request) bool {
		script.mu.Lock()
		readable := !script.unreadable &&
			(repoOf(r) == parityRepo || (repoOf(r) == parityLinkedRepo && script.linked != nil))
		script.mu.Unlock()
		if readable {
			return false
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return true
	}
	route(parityInstallation, func(w http.ResponseWriter, r *http.Request) {
		if !unread(w, r) {
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
		}
	})
	route(parityToken, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	route(parityRepository, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		parent := ""
		if repoOf(r) == parityRepo {
			parent = fmt.Sprintf(`,"fork":true,"parent":{"full_name":%q}`, parityParentRepo)
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"%s}`, apitest.TestRepositoryIDOf(repoOf(r)), repoOf(r), parent)
	})
	route(parityCommit, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		sha := r.PathValue("sha")
		if !script.Holds(repoOf(r), sha) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, sha)
	})
	route(parityPulls, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		sha := r.PathValue("sha")
		script.mu.Lock()
		pulls, named, parents := script.pulls, "", ""
		if repoOf(r) == parityLinkedRepo {
			pulls, named = nil, script.linked.pulls[sha]
		} else {
			parents = script.parentPulls[sha]
		}
		script.mu.Unlock()
		if pulls != nil {
			named = pulls(sha)
		}
		if named == "" {
			named = `[]`
		}
		if parents != "" {
			var listed, added []json.RawMessage
			if err := json.Unmarshal([]byte(named), &listed); err != nil {
				t.Errorf("decode the pull requests the script names for %s: %v", sha, err)
			}
			if err := json.Unmarshal([]byte(parents), &added); err != nil {
				t.Errorf("decode the parent's pull requests the script names for %s: %v", sha, err)
			}
			joined, err := json.Marshal(append(listed, added...))
			if err != nil {
				t.Errorf("encode the pull requests of %s: %v", sha, err)
			}
			named = string(joined)
		}
		fmt.Fprint(w, named)
	})
	route(parityPull, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		number, _ := strconv.Atoi(r.PathValue("number"))
		state := ""
		detail := ""
		script.mu.Lock()
		if repoOf(r) == parityRepo {
			detail = script.details[number]
		}
		if repoOf(r) == parityLinkedRepo {
			state = script.linked.states[number]
		}
		script.mu.Unlock()
		if detail != "" {
			fmt.Fprint(w, detail)
			return
		}
		switch state {
		case "open":
			fmt.Fprintf(w, `{"number":%d,"state":"open","merged":false,"merged_at":null}`, number)
		case "merged":
			fmt.Fprintf(w, `{"number":%d,"state":"closed","merged":true,"merged_at":"2026-11-14T00:00:00Z"}`, number)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	})
	route(parityPullCommits, func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		script.mu.Lock()
		limited := repoOf(r) == parityRepo && script.limited[number]
		wait := script.waits[number]
		pinned := ""
		var served chan struct{}
		if repoOf(r) == parityRepo {
			pinned = script.heads[number]
			if !limited {
				served = script.served[number]
				delete(script.served, number)
			}
		}
		script.mu.Unlock()
		if served != nil {
			defer close(served)
		}
		if limited {
			if wait != nil {
				select {
				case <-wait:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
			return
		}
		if pinned != "" {
			fmt.Fprint(w, apitest.CommitListAt(pinned))
			return
		}
		fmt.Fprint(w, heads.CommitList(repoOf(r), r.PathValue("number")))
	})
	route(parityCheckRuns, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		script.mu.Lock()
		listed := script.runs[r.PathValue("sha")]
		script.mu.Unlock()
		runs := []map[string]any{}
		if repoOf(r) == parityRepo && r.URL.Query().Get("page") == "1" && listed != nil {
			runs = listed
		}
		body, err := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	})
	route(parityCompare, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		script.mu.Lock()
		compare := script.compare
		if repoOf(r) == parityLinkedRepo {
			compare = script.linked.Compare
		}
		script.mu.Unlock()
		status, comparison := http.StatusOK, "diverged"
		if compare != nil {
			status, comparison = compare(base, head)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			if comparison != "" {
				_, _ = fmt.Fprint(w, comparison)
				return
			}
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		fmt.Fprintf(w, `{"status":%q}`, comparison)
	})
	return githubtest.NewCounter(t, githubtest.Spec{Handle: heads.Recording(mux).ServeHTTP})
}

func parityOpenPull(number int, head, issueKey string) string {
	return "[" + parityOpenPullTitled(number, head, issueKey+" the work") + "]"
}

const parityPullUpdatedAt = "2026-11-05T07:15:08Z"

func parityOpenPullMentioning(number int, head, issueKey string) string {
	return parityOpenPullText(number, head, "Tidy the build", "Follows "+issueKey+".", parityPullUpdatedAt)
}

func parityOpenPullTitled(number int, head, title string) string {
	return parityOpenPullUpdated(number, head, title, parityPullUpdatedAt)
}

func parityOpenPullUpdated(number int, head, title, updatedAt string) string {
	return parityOpenPullText(number, head, title, "", updatedAt)
}

func parityOpenPullText(number int, head, title, body, updatedAt string) string {
	repoID, pullID := apitest.TestPullIDs(parityRepo, number)
	return fmt.Sprintf(`{"id":%d,"number":%d,"title":%q,"body":%q,"html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":%q,
		"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}`,
		pullID, number, title, body, parityRepo, number, updatedAt, head, repoID, parityRepo, repoID, parityRepo)
}

func parityLinkedPull(number int, head, base, mergeCommit string) string {
	repoID, pullID := apitest.TestPullIDs(parityLinkedRepo, number)
	state := `"state":"open","merged_at":null,"merge_commit_sha":null`
	if mergeCommit != "" {
		state = fmt.Sprintf(`"state":"closed","merged_at":"2026-11-14T00:00:00Z","merge_commit_sha":%q`, mergeCommit)
	}
	return fmt.Sprintf(`[{"id":%d,"number":%d,"title":"The second half of the work","body":"","html_url":"https://github.com/%s/pull/%d",
		%s,"updated_at":"2026-11-14T00:00:00Z",
		"head":{"ref":"work","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":%q,"repo":{"id":%d,"full_name":%q}}}]`,
		pullID, number, parityLinkedRepo, number, state, head, repoID, parityLinkedRepo, base, repoID, parityLinkedRepo)
}

func parityParentPull(number int, head, issueKey string) string {
	baseID, pullID := apitest.TestPullIDs(parityParentRepo, number)
	return fmt.Sprintf(`[{"id":%d,"number":%d,"title":"Fix the popup","body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
		"head":{"ref":%q,"sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
		pullID, number, parityParentRepo, number, issueKey+"-fix", head, apitest.TestRepositoryIDOf(parityRepo), parityRepo, baseID, parityParentRepo)
}

type parityStack struct {
	t             *testing.T
	who           string
	rig           *testserver.BrokerTokenRig
	github        *parityGitHub
	calls         *parityCalls
	counter       *githubtest.Counter
	record        *apitest.CiRecordRig
	token         string
	ids           []string
	documentClock *clocktest.Fake
}

func (s *parityStack) deliversRuns(sha string, runs ...map[string]any) {
	s.t.Helper()
	apitest.DeliverCIRuns(s.t, s.record, parityRepo, sha, runs)
}

type parityPair struct {
	clock             *parityClock
	github            parityScript
	caller            *testserver.BrokerCaller
	appKey            string
	writing, narrowed ciphertoken.Introspection
	writer            *parityStack
	readOnly          *parityStack
	steps             []parityStep
	spent             bool
}

type parityStep struct {
	at  time.Time
	run func(stack *parityStack)
}

func newParityPair(t *testing.T, appKey string) *parityPair {
	t.Helper()
	pair := newParityIdentity(t, appKey)
	pair.writer = pair.stack(t, "the writer's read", parityWriterToken)
	pair.readOnly = pair.stack(t, "the read-only read", parityReadOnlyToken)
	return pair
}

func newParityIdentity(t *testing.T, appKey string) *parityPair {
	t.Helper()
	pair := &parityPair{
		clock:  &parityClock{at: time.Now().UTC().Truncate(time.Second)},
		caller: testserver.NewBrokerCaller(t),
		appKey: appKey,
	}
	pair.github = parityScript{pair: pair}
	pair.narrowed = ciphertokentest.NarrowedAnswers(t, pair.caller.Jkt, parityTestSession, time.Now().Add(apitest.PastTheRun).Unix())["machine-login"]
	pair.writing = pair.narrowed
	pair.writing.ProjectScope, pair.writing.Scope = ciphertoken.ProjectScopePerson, ""
	return pair
}

func (p *parityPair) stack(t *testing.T, who, token string) *parityStack {
	t.Helper()
	return p.stackWith(t, who, token, nil)
}

func (p *parityPair) stackWith(t *testing.T, who, token string, configure func(*testserver.TestServerOptions)) *parityStack {
	t.Helper()
	stack := &parityStack{t: t, who: who, token: token, github: &parityGitHub{}, calls: &parityCalls{counts: map[string]int{}},
		record: apitest.NewCIRecordRig(t), documentClock: clocktest.New(time.Now())}
	stack.counter = parityStandIn(t, stack.github, stack.calls)
	pageWaits := clocktest.New(time.Now())
	pageWaits.MoveAtEachArm(t)
	options := testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: p.appKey},
		GithubAPIBase: stack.counter.URL(),
		DocumentClock: stack.documentClock,
		PageWaits:     pageWaits,
		CiRecord:      stack.record,
	}
	if configure != nil {
		configure(&options)
	}
	stack.rig = testserver.NewBrokerTokenRigOn(t, options)
	(*api.ServerResultsClockForTest(stack.rig.Served)) = p.clock.Now
	stack.rig.Broker.Says(parityWriterToken, p.writing)
	stack.rig.Broker.Says(parityReadOnlyToken, p.narrowed)
	return stack
}

func (p *parityPair) each(step func(stack *parityStack)) {
	p.steps = append(p.steps, parityStep{at: p.clock.Now(), run: step})
	if !p.spent {
		step(p.writer)
	}
	step(p.readOnly)
}

func (p *parityPair) replayed(t *testing.T) *parityStack {
	t.Helper()
	oracle := p.stack(t, "the writer's read", parityWriterToken)
	now := p.clock.Now()
	for _, step := range p.steps {
		p.clock.Set(step.at)
		step.run(oracle)
	}
	p.clock.Set(now)
	return oracle
}

func (p *parityPair) Issue(t *testing.T, project, verification string) string {
	t.Helper()
	keys := map[string]bool{}
	p.each(func(stack *parityStack) {
		issue := testserver.IssueInRepository(t, stack.rig.Handler, project, parityRepo, "Read as a writer reads")
		apitest.UploadDocument(t, stack.rig.Handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
		keys[issue.Key] = true
	})
	if len(keys) != 1 {
		t.Fatalf("the two stacks made the issues %v, want one key", slices.Collect(maps.Keys(keys)))
	}
	return slices.Collect(maps.Keys(keys))[0]
}

func (p *parityPair) Record(t *testing.T, issueKey, check, commit string) {
	t.Helper()
	p.each(func(stack *parityStack) {
		response := testserver.RecordResult(t, stack.rig.Handler, issueKey, apitest.ResultBody(check, "pass", commit, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s at %s on %s's stack: status=%d body=%s", check, commit, stack.who, response.Code, response.Body.String())
		}
		stack.ids = append(stack.ids, apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID)
	})
}

// only a repository the issue links a pull request in holds (refuseUnknownCommit).
func (p *parityPair) takenAsLinked(t *testing.T, index int) {
	t.Helper()
	p.each(func(stack *parityStack) {
		repo := apitest.StoredCommitRepo(t, stack.rig.Database, displaymodel.CheckResult{ID: stack.ids[index]})
		if repo == nil || *repo != parityLinkedRepo {
			t.Fatalf("result %d, on the stack of %s, stored commit_repo %v, want %s", index, stack.who, repo, parityLinkedRepo)
		}
	})
}

type parityRead struct {
	writer      apitest.IssueResults
	writerBody  string
	writerCalls map[string]int
}

func (s parityRead) Calls(t *testing.T, route string, count int) {
	t.Helper()
	if s.writerCalls[route] != count {
		t.Errorf("the writer's read made %d calls of %s, want %d (all its calls: %v)", s.writerCalls[route], route, count, s.writerCalls)
	}
}

func (s parityRead) callsNone(t *testing.T) {
	t.Helper()
	if len(s.writerCalls) != 0 {
		t.Errorf("the writer's read made the GitHub calls %v, want none", s.writerCalls)
	}
}

func (s *parityStack) Serve(t *testing.T, caller *testserver.BrokerCaller, issueKey, token, what string) (string, map[string]int) {
	t.Helper()
	before := s.calls.Snapshot()
	response := s.rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/issues/"+issueKey+"/results", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("%s, on the stack of %s: status=%d body=%s", what, s.who, response.Code, response.Body.String())
	}
	return response.Body.String(), s.calls.Since(before)
}

func (s *parityStack) Answered(t *testing.T, raw string, calls map[string]int, what string) parityRead {
	t.Helper()
	read := parityRead{writerBody: s.normalized(t, raw), writerCalls: calls}
	if err := json.Unmarshal([]byte(raw), &read.writer); err != nil {
		t.Fatalf("decode %s, on the stack of %s: %v", what, s.who, err)
	}
	return read
}

func (p *parityPair) writersRead(t *testing.T, issueKey, what string) parityRead {
	t.Helper()
	var made parityRead
	p.each(func(stack *parityStack) {
		settleAndQuiesce(t, stack.rig, stack.documentClock)
		raw, calls := stack.Serve(t, p.caller, issueKey, parityWriterToken, what)
		if stack == p.readOnly {
			made = stack.Answered(t, raw, calls, what)
		}
	})
	t.Logf("%s: answered %s, with the GitHub calls %v", what, p.readOnly.summary(made.writer), made.writerCalls)
	return made
}

func (p *parityPair) Read(t *testing.T, issueKey, what string) parityRead {
	t.Helper()
	if p.spent {
		p.writer = p.replayed(t)
	}
	p.spent = true
	settleAndQuiesce(t, p.writer.rig, p.writer.documentClock)
	settleAndQuiesce(t, p.readOnly.rig, p.readOnly.documentClock)

	writerRaw, writerCalls := p.writer.Serve(t, p.caller, issueKey, p.writer.token, what)
	found := parityStateOf(t, p.readOnly)
	readOnlyRaw, readOnlyCalls := p.readOnly.Serve(t, p.caller, issueKey, p.readOnly.token, what)
	left := parityStateOf(t, p.readOnly)
	p.steps = append(p.steps, parityStep{at: p.clock.Now(), run: func(stack *parityStack) {
		settleAndQuiesce(t, stack.rig, stack.documentClock)
		stack.Serve(t, p.caller, issueKey, parityReadOnlyToken, what+", made again")
	}})

	read := p.writer.Answered(t, writerRaw, writerCalls, what)
	t.Logf("%s: the writer answered %s, with the GitHub calls %v", what, p.writer.summary(read.writer), writerCalls)
	if got := p.readOnly.normalized(t, readOnlyRaw); got != read.writerBody {
		var readOnly apitest.IssueResults
		if err := json.Unmarshal([]byte(readOnlyRaw), &readOnly); err != nil {
			t.Fatalf("decode %s, the read-only read's: %v", what, err)
		}
		t.Errorf("%s: the read-only read answered %s, and the writer %s; in whole, the read-only read answered\n%s\nwant the writer's answer\n%s",
			what, p.readOnly.summary(readOnly), p.writer.summary(read.writer), got, read.writerBody)
	}
	if !maps.Equal(readOnlyCalls, writerCalls) {
		t.Errorf("%s: the read-only read made the GitHub calls %v, want the writer's %v", what, readOnlyCalls, writerCalls)
	}
	if left.stored != found.stored {
		t.Errorf("%s: the read-only read changed the rows its stack holds; it found\n%s\nand left\n%s", what, found.stored, left.stored)
	}
	if left.inProcess != found.inProcess {
		t.Errorf("%s: the read-only read changed its server's in-process state; it found\n%s\nand left\n%s", what, found.inProcess, left.inProcess)
	}
	return read
}

func settleAndQuiesce(t *testing.T, rig *testserver.BrokerTokenRig, documentClock *clocktest.Fake) {
	t.Helper()
	apitest.AwaitNoSettlementOwedOn(t, rig.Database, documentClock)
	testserver.AwaitBackgroundWrites(t, rig.Served)
}

func parityGitHubReads(calls map[string]int) map[string]int {
	reads := maps.Clone(calls)
	delete(reads, parityInstallation)
	delete(reads, parityToken)
	return reads
}

func parityStored(t *testing.T, database *store.Store) string {
	t.Helper()
	return parityStoredRows(t, database, false)
}

func parityStoredAcross(t *testing.T, database *store.Store) string {
	t.Helper()
	return parityStoredRows(t, database, true)
}

func parityStoredRows(t *testing.T, database *store.Store, across bool) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(row, E'\n' order by row), '')
		from (
			select 'pull request head ' || (case when $1
				then to_jsonb(head) || jsonb_build_object('attribution_whole_read_at', head.attribution_whole_read_at is not null)
				else to_jsonb(head) end)::text as row from pull_request_heads head
			union all
			select 'branch answer ' || to_jsonb(answer)::text from branch_commits answer
			union all
			select 'commit history answer ' || to_jsonb(answer)::text from commit_holds answer
			union all
			select 'commit pull read ' || to_jsonb(answer)::text from commit_pull_reads answer
			union all
			select 'default branch ' || (case when $1 then to_jsonb(r) - 'read_at' else to_jsonb(r) end)::text
				from repository_default_branches r
			union all
			select 'default branch outcome ' || (case when $1 then to_jsonb(r) - 'observed_at' else to_jsonb(r) end)::text
				from repository_default_branch_outcomes r
			union all
			select 'branch tip ' || to_jsonb(r)::text from branch_tips r
			union all
			select 'branch commit read ' || (case when $1 then to_jsonb(r) - 'read_at' else to_jsonb(r) end)::text
				from branch_commit_reads r
			union all
			select 'commit pull coverage ' || (case when $1 then to_jsonb(r) - 'read_at' - 'failed_at' else to_jsonb(r) end)::text
				from commit_pull_coverage r
			union all
			select 'merge state unread ' || to_jsonb(r)::text from pull_request_merge_unread r
			union all
			select 'commit hold unread ' || to_jsonb(r)::text from commit_holds_unread r
			union all
			select count(*)::text || ' events' from events
		) held
	`, across).Scan(&stored); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return stored
}

type parityState struct {
	stored, inProcess string
}

func parityStateOf(t *testing.T, stack *parityStack) parityState {
	t.Helper()
	return parityState{stored: parityStored(t, stack.rig.Database), inProcess: parityInProcess(stack)}
}

func parityInProcess(stack *parityStack) string {
	return api.ServerCommitPullsForTest(stack.rig.Served).CacheState() + "\n" + api.ServerBranchesForTest(stack.rig.Served).CacheState()
}

func (s *parityStack) normalized(t *testing.T, body string) string {
	t.Helper()
	var answer any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode %s: %v", s.who, err)
	}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for member, inner := range value {
				switch member {
				case "verification_artifact_id", "artifact_id", "check_artifact_id", "created_at", "event_seq":
					value[member] = "cleared"
				case "id":
					if id, isString := inner.(string); isString {
						if index := slices.Index(s.ids, id); index >= 0 {
							value[member] = fmt.Sprintf("result %d", index)
						}
					}
				default:
					walk(inner)
				}
			}
		case []any:
			for place, inner := range value {
				if id, isString := inner.(string); isString {
					if index := slices.Index(s.ids, id); index >= 0 {
						value[place] = fmt.Sprintf("result %d", index)
						continue
					}
				}
				walk(inner)
			}
		}
	}
	walk(answer)
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode %s: %v", s.who, err)
	}
	return string(encoded)
}

func (s *parityStack) summary(read apitest.IssueResults) string {
	var checks []string
	for _, check := range read.Checks {
		bases := make([]string, 0, len(check.ComparedWith))
		for _, basis := range check.ComparedWith {
			name := parityBasisName(&basis)
			if basis.LearnedAt != nil {
				name += fmt.Sprintf(" learned by %s %s", basis.LearnedAt.Kind, basis.LearnedAt.At.Format(time.TimeOnly))
			}
			bases = append(bases, name)
		}
		compared := "[" + strings.Join(bases, ", ") + "]"
		if check.ComparedNothing != "" {
			compared = "nothing (" + check.ComparedNothing + ")"
		}
		if check.CI != nil {
			compared += fmt.Sprintf(", CI %s (%s)", check.CI.State, check.CI.Case)
		}
		results := make([]string, 0, len(check.Results))
		for _, result := range check.Results {
			stands := "no answer"
			if result.CommitStands != nil {
				stands = result.CommitStands.Answer
				if result.CommitStands.Basis != nil {
					stands += " " + parityBasisName(result.CommitStands.Basis)
				}
				if result.CommitStands.Reason != "" {
					stands += " (" + result.CommitStands.Reason + ")"
				}
			}
			results = append(results, fmt.Sprintf("result %d at %.7s %s", slices.Index(s.ids, result.ID), result.CommitSHA, stands))
		}
		checks = append(checks, fmt.Sprintf("%s compared with %s: %s", check.BlockID, compared, strings.Join(results, "; ")))
	}
	return strings.Join(checks, " | ")
}

func parityBases(check displaymodel.CheckBlock) []string {
	bases := make([]string, 0, len(check.ComparedWith))
	for _, basis := range check.ComparedWith {
		bases = append(bases, parityBasisName(&basis))
	}
	return bases
}

func parityBasisName(basis *model.CheckBasis) string {
	var name string
	switch {
	case basis.PullRequest != nil:
		name = fmt.Sprintf("pull request %d at %.7s", *basis.PullRequest, basis.Commit)
	case basis.Branch != "":
		name = "branch " + basis.Branch
	default:
		name = fmt.Sprintf("commit %.7s", basis.Commit)
	}
	if basis.Repo != "" {
		name += " of " + basis.Repo
	}
	return name
}

func standsAtBasis(t *testing.T, read apitest.IssueResults, check, resultID, want string) {
	t.Helper()
	stands := apitest.StandsAt(t, read, check, resultID, "the writer's result of "+check, model.CommitAtBasis, false)
	if stands.Basis == nil || parityBasisName(stands.Basis) != want {
		t.Errorf("the writer's result of %s stands at %+v, want %s", check, stands.Basis, want)
	}
}

func standsAtBranch(t *testing.T, read apitest.IssueResults, check, resultID, branch string) {
	t.Helper()
	stands := apitest.StandsAt(t, read, check, resultID, "the writer's result on "+branch, model.CommitAtBasis, false)
	if stands.Basis == nil || stands.Basis.Branch != branch {
		t.Errorf("the writer's result stands at %+v, want the branch %s", stands.Basis, branch)
	}
}

func storeParityHead(t *testing.T, database *store.Store, number int, sha, issueKey string, learned time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			attribution_whole_read_at)
		values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5, $5, clock_timestamp())
	`, parityRepo, number, sha, issueKey, learned); err != nil {
		t.Fatalf("store the head of %s#%d: %v", parityRepo, number, err)
	}
}

func storeParityParentHead(t *testing.T, database *store.Store, number int, sha, issueKey string, learned time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, read_via,
			attribution_whole_read_at)
		values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5, $5, $6, clock_timestamp())
	`, parityParentRepo, number, sha, issueKey, learned, parityRepo); err != nil {
		t.Fatalf("store the head of %s#%d: %v", parityParentRepo, number, err)
	}
}

func storeUnattributedHead(t *testing.T, database *store.Store, number int, sha string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_complete)
		values ($1, $2, $3, 'legion/x', 'main', 'open', false)
	`, parityRepo, number, sha); err != nil {
		t.Fatalf("store the head of %s#%d: %v", parityRepo, number, err)
	}
}

func parityAttributionComplete(t *testing.T, database *store.Store, number int) bool {
	t.Helper()
	var complete bool
	if err := database.Pool.QueryRow(context.Background(),
		`select attribution_complete from pull_request_heads where repo = $1 and number = $2`, parityRepo, number).Scan(&complete); err != nil {
		t.Fatalf("read the attribution of %s#%d: %v", parityRepo, number, err)
	}
	return complete
}

func parityRows(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('pull request head %s#%s at %s, base %s, %s, issue %s', repo, number, head_sha, base_ref, state, coalesce(issue_key, 'none'))
		from pull_request_heads
		union all
		select format('branch answer %s %s %s on the branch: %s', repo, branch, sha, on_branch)
		from branch_commits
	`)
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a stored row: %v", err)
		}
		held[row] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return held
}
