//go:build testhooks

package checks_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/checkstest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAHeadThatTwoPullRequestsShareIsOneSubject(t *testing.T) {
	t.Parallel()
	t.Run("two pull requests of one repository", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, apitest.EachHeadH1, "open", rig.Issue)
		events := testserver.SettleOwed(t, rig)
		checkstest.WantEventSet(t, "#70 and #71 at H1", events, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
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
		checkstest.WantEventSet(t, "acme/tools#70 and Acme/Tools#71 at H1", events, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		for _, event := range events {
			if !slices.Equal(event.Payload.PullRequests, []int{70, 71}) || event.Payload.Repo != "acme/tools" {
				t.Fatalf("the event %s names %s and the pull requests %v, want acme/tools and [70 71]", event.Line(), event.Payload.Repo, event.Payload.PullRequests)
			}
		}
	})
}

func TestAHeadsReadKeepsTwoRepositoriesThatShareANumberAndAHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	apitest.StoreHead(t, rig.Database, "acme/widgets", 70, apitest.EachHeadH1, "open", rig.Issue, at)
	apitest.StoreHead(t, rig.Database, "acme/gadgets", 70, apitest.EachHeadH1, "open", rig.Issue, at)
	events := testserver.SettleOwed(t, rig)
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		checkstest.WantEventSet(t, repo+"#70 at H1", eventsAt(events, repo, apitest.EachHeadH1),
			apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	}
	if len(events) != 4 {
		t.Fatalf("the two repositories at H1 published %v, want four events", apitest.EventLines(events))
	}
}
