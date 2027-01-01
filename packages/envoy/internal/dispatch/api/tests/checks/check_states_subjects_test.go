//go:build testhooks

package checks_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAHeadThatTwoPullRequestsShareIsOneSubject(t *testing.T) {
	t.Parallel()
	t.Run("two pull requests of one repository", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, apitest.EachHeadH1, "open", rig.Issue)
		events := testserver.SettleOwed(t, rig)
		wantEventSet(t, "#70 and #71 at H1", events, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		for _, event := range events {
			if !slices.Equal(event.Payload.PullRequests, []int{70, 71}) || event.Payload.Repo != apitest.CiJobRepository {
				t.Fatalf("the event %s names %s and the pull requests %v, want %s and [70 71]", event.Line(), event.Payload.Repo, event.Payload.PullRequests, apitest.CiJobRepository)
			}
		}
	})
	t.Run("a mixed-case row of one repository", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, "acme/tools", 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, "Acme/Tools", 71, apitest.EachHeadH1, "open", rig.Issue)
		events := testserver.SettleOwed(t, rig)
		wantEventSet(t, "acme/tools#70 and Acme/Tools#71 at H1", events, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		for _, event := range events {
			if !slices.Equal(event.Payload.PullRequests, []int{70, 71}) || event.Payload.Repo != "acme/tools" {
				t.Fatalf("the event %s names %s and the pull requests %v, want acme/tools and [70 71]", event.Line(), event.Payload.Repo, event.Payload.PullRequests)
			}
		}
	})
}

func TestTheHighestPullRequestsCIStandsForTheCheckWhicheverWasLearnedLast(t *testing.T) {
	t.Parallel()
	for _, last := range []int{70, 71, 72} {
		t.Run(fmt.Sprintf("#%d learned last", last), func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			issue := pair.Issue(t, "SHR", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
			learned := pair.clock.Now().Add(-2 * time.Hour)
			pair.each(func(stack *parityStack) {
				for number, sha := range map[int]string{70: apitest.HeadCommit, 71: apitest.NewHeadCommit, 72: apitest.HeadCommit} {
					at := learned
					if number == last {
						at = learned.Add(time.Minute)
					}
					storeParityHead(t, stack.rig.Database, number, sha, issue, at)
				}
			})
			pair.github.deliversRuns(apitest.HeadCommit, apitest.CompletedRun(11, apitest.CiCheckRun, "success"))
			pair.github.deliversRuns(apitest.NewHeadCommit, apitest.CompletedRun(12, apitest.CiCheckRun, "failure"))
			read := pair.Read(t, issue, "read three pull requests, two of them at one head")
			if ci := apitest.CheckOf(t, read.writer, "c1").CI; ci == nil || ci.Commit != apitest.HeadCommit {
				t.Fatalf("the check's CI is %+v, want that of #72 at %s", ci, apitest.HeadCommit)
			}
			elsewhere := apitest.CheckOf(t, readResultsAt(t, pair.writer.rig.Handler, issue, apitest.MergeCommit), "c1").CI
			places := fmt.Sprintf("only at %s, the head of %s#72 and at %s, the head of %s#71.", apitest.HeadCommit, parityRepo, apitest.NewHeadCommit, parityRepo)
			if elsewhere == nil || !strings.HasSuffix(elsewhere.Detail, places) {
				t.Fatalf("the check's CI at a commit that no pull request heads is %+v, want its detail to end %q", elsewhere, places)
			}
		})
	}
}

func TestAHeadsReadKeepsTwoRepositoriesThatShareANumberAndAHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	apitest.StoreHead(t, rig.Database, "acme/widgets", 70, apitest.EachHeadH1, "open", rig.Issue, at)
	apitest.StoreHead(t, rig.Database, "acme/gadgets", 70, apitest.EachHeadH1, "open", rig.Issue, at)
	events := testserver.SettleOwed(t, rig)
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		wantEventSet(t, repo+"#70 at H1", eventsAt(events, repo, apitest.EachHeadH1),
			apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	}
	if len(events) != 4 {
		t.Fatalf("the two repositories at H1 published %v, want four events", apitest.EventLines(events))
	}
}
