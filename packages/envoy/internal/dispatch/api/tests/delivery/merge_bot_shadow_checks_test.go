//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestTheShadowReportUsesTheQueueEntryProposal(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"waiting entry", "same head reentered", "continuous since two days ago", "earliest member entry", "GitHub start before membership read", "unnamed entries", "membership not read"} {
		t.Run(scenario, func(t *testing.T) {
			ready := mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base-a", Size: 4,
				Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}}}
			empty := mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 5), BaseSHA: "base-a", Size: 4, Mode: mergebot.ModePrint}
			records := &shadowRecords{groups: []mergebot.Group{ready, empty}, reads: []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 0), "g1", 1)}, bases: map[string]string{"g1": "base-a"}}
			started := shadowAt(1, 10)
			want := ready.ID.String()
			switch scenario {
			case "same head reentered":
				old := ready
				old.ID, old.BaseSHA = uuid.Must(uuid.NewV7()), "old-base"
				ready.PassAt, ready.BaseSHA = shadowAt(2, 10), "new-base"
				empty.PassAt, empty.BaseSHA = shadowAt(2, 30), "new-base"
				records.groups = []mergebot.Group{old, ready, empty}
				records.reads = []mergebot.QueueRead{
					shadowQueueRead(shadowAt(1, 0), "old-group", 1),
					{Repo: shadowRepo, ReadAt: shadowAt(2, 0)},
					shadowQueueRead(shadowAt(2, 20), "g1", 1),
					shadowQueueRead(shadowAt(2, 25), "g1", 1),
					{Repo: shadowRepo, ReadAt: shadowAt(2, 40)},
				}
				records.bases["g1"], started = "new-base", shadowAt(3, 0)
			case "continuous since two days ago":
				ready.PassAt = shadowAt(-48, 30)
				records.groups = []mergebot.Group{ready, empty}
				records.reads = append([]mergebot.QueueRead{shadowQueueRead(shadowAt(-47, 0), "g1", 1)}, records.reads...)
			case "earliest member entry":
				ready.Members = append(ready.Members, mergebot.Member{Number: 2, Head: "h2"})
				records.groups = []mergebot.Group{ready, empty}
				records.reads = []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 0), "earlier-group", 1), shadowQueueRead(shadowAt(1, 10), "g1", 1, 2)}
				started = shadowAt(1, 20)
			case "GitHub start before membership read":
				ready.PassAt = shadowAt(2, 5)
				records.groups = []mergebot.Group{empty, ready}
				records.reads = []mergebot.QueueRead{
					shadowQueueRead(shadowAt(1, 0), "old-group", 1),
					{Repo: shadowRepo, ReadAt: shadowAt(1, 30)},
					shadowQueueRead(shadowAt(2, 10), "g1", 1),
				}
				started = shadowAt(2, 0)
				records.outcomes = []mergebot.Outcome{shadowOutcome(1, mergebot.OutcomeLanded, shadowAt(2, 11), 101, "")}
			case "unnamed entries":
				records.reads = []mergebot.QueueRead{{Repo: shadowRepo, ReadAt: shadowAt(1, 0),
					Groups: []mergebot.QueueGroup{{GroupSHA: "g1", Entries: []mergebot.QueueEntry{{Position: 1}}}}}}
				want = ""
			case "membership not read":
				records.reads = []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 0), "another-group", 1)}
				want = ""
			}
			if records.outcomes == nil {
				for _, member := range ready.Members {
					records.outcomes = append(records.outcomes, shadowOutcome(member.Number, mergebot.OutcomeLanded, started.Add(time.Minute), 101, ""))
				}
			}
			handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "g1", created: started, conclusion: "success"}}, nil)
			run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
			if want == "" {
				if run.BotGroup != nil || run.BotVerdict != "not_tested" {
					t.Errorf("missing queue entry used a default proposal: %+v", run)
				}
				if !slices.Contains(run.Differences, apiMoveDelivery.MergeBotShadowDifferenceV2ForTest{Kind: "unknown", GitHub: "queue entry unknown", Bot: "not compared", Reason: "fact_not_read"}) {
					t.Errorf("missing queue entry evidence was not named: %+v", run.Differences)
				}
			} else if run.BotGroup == nil || *run.BotGroup != want || run.BotVerdict != "lands" || len(run.Differences) != 0 {
				t.Errorf("run must compare with its queue-entry proposal %s, not the later empty group: %+v", want, run)
			}
		})
	}
}

func TestTheShadowReportRejectsOnlyEmptyRecordedGroups(t *testing.T) {
	t.Parallel()
	records := &shadowRecords{
		groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 0), BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint}},
		reads:  []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 59), "g1", 1)}, bases: map[string]string{"g1": "base"},
		causes: []mergebot.RunCause{{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(2, 30), Verdict: "lands"}},
	}
	handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "g1", created: shadowAt(2, 0), conclusion: "failure"}}, nil)
	report := shadowOf(t, handler, "alice")
	if len(report.Failures) != 1 || report.Failures[0].Kind != apiMoveDelivery.ShadowNoGroupForTest {
		t.Fatalf("only empty recorded groups must fail no_group: %+v", report.Failures)
	}
	if len(report.Diagnostics) != 1 || report.Diagnostics[0].Kind != apiMoveDelivery.ShadowGroupsNotTestedForTest {
		t.Fatalf("untested comparison is a separate diagnostic: %+v", report.Diagnostics)
	}
}

func TestTheShadowReportRefusesRepositoriesOutsideTheWindow(t *testing.T) {
	t.Parallel()
	var reads atomic.Int64
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		MergeWindowRepos: []string{shadowRepo}, App: &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			http.NotFound(w, r)
		}}),
	})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo=another/repo&day="+shadowDay.Format("2006-01-02"), nil, "alice")
	apitest.AssertRankRouteRefusal(t, response, http.StatusNotFound, "NOT_FOUND")
	if got := reads.Load(); got != 0 {
		t.Fatalf("an unserved repository made %d GitHub reads", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheShadowReportFindsPushAndDispatchedStagingCIRuns(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"push", "workflow_dispatch"} {
		for _, branch := range []string{"main", conflicts.GitHubStagingRefs + "g1"} {
			t.Run(event+"/"+branch, func(t *testing.T) {
				records := &shadowRecords{}
				handler, _ := shadowServer(t, records, nil, []shadowRun{{id: 301, sha: "staging", branch: branch, event: event, created: shadowAt(2, 0), conclusion: "success"}})
				report := shadowOf(t, handler, "alice")
				want := strings.HasPrefix(branch, conflicts.GitHubStagingRefs)
				if got := slices.ContainsFunc(report.Failures, func(f apiMoveDelivery.MergeBotShadowFailureV2ForTest) bool {
					return f.Kind == apiMoveDelivery.ShadowBotRanCIForTest
				}); got != want {
					t.Errorf("%s on %s: bot_ran_ci=%t, want %t; failures=%+v", event, branch, got, want, report.Failures)
				}
				if (len(report.BotRuns) == 1) != want {
					t.Errorf("%s on %s: bot runs=%+v", event, branch, report.BotRuns)
				}
			})
		}
	}
}

func TestTheShadowDayDiagnosesUnknownOutcomesWithoutChangingValidity(t *testing.T) {
	t.Parallel()
	groups := []apiMoveDelivery.MergeBotGroupV2ForTest{{Members: []apiMoveDelivery.MergeBotMemberV2ForTest{{Number: 1, Head: "h1"}}}}
	failed := *apiMoveDelivery.NewMergeBotShadowRunV2ForTest(apiMoveDelivery.MergeBotShadowRunV2FieldsForTest{
		MergeBotRunV2: apiMoveDelivery.MergeBotRunV2ForTest{Conclusion: new("failure")},
		Members:       []apiMoveDelivery.MergeBotShadowMemberV2ForTest{{Number: 2, Head: "h2"}},
		BotVerdict:    "not_tested",
		Cause:         &apiMoveDelivery.MergeBotShadowCauseV2ForTest{Known: true, Verdict: "leaves", Named: []int{2}},
	})
	for _, status := range []string{"cancelled", "running"} {
		for _, verdict := range []string{"not_tested", "unknown"} {
			t.Run(status+"/"+verdict, func(t *testing.T) {
				matching := apiMoveDelivery.MergeBotShadowRunV2ForTest{
					Members: []apiMoveDelivery.MergeBotShadowMemberV2ForTest{{Number: 1, Head: "h1"}}, BotVerdict: verdict,
				}
				if status == "cancelled" {
					matching.Conclusion = new("cancelled")
				} else {
					matching.Status = "in_progress"
				}
				failures, diagnostics := apiMoveDelivery.ShadowDayStatusForTest(shadowRepo, shadowDay, shadowAt(23, 59), shadowAt(30, 0),
					groups, []apiMoveDelivery.MergeBotShadowRunV2ForTest{matching, failed}, nil)
				if len(failures) != 0 || len(diagnostics) != 1 || diagnostics[0].Kind != apiMoveDelivery.ShadowGroupsNotTestedForTest {
					t.Fatalf("unknown outcomes are diagnostic only: failures=%+v diagnostics=%+v", failures, diagnostics)
				}
			})
		}
	}
	for _, verdict := range []string{"lands", "leaves", "splits", "runs_again"} {
		t.Run("known/"+verdict, func(t *testing.T) {
			matching := *apiMoveDelivery.NewMergeBotShadowRunV2ForTest(apiMoveDelivery.MergeBotShadowRunV2FieldsForTest{
				MergeBotRunV2: apiMoveDelivery.MergeBotRunV2ForTest{Conclusion: new("failure")},
				Members:       []apiMoveDelivery.MergeBotShadowMemberV2ForTest{{Number: 1, Head: "h1"}},
				BotVerdict:    verdict,
				Cause:         &apiMoveDelivery.MergeBotShadowCauseV2ForTest{Known: true, Verdict: verdict},
			})
			if verdict == "lands" {
				matching.Conclusion = new("success")
			}
			failures, diagnostics := apiMoveDelivery.ShadowDayStatusForTest(shadowRepo, shadowDay, shadowAt(23, 59), shadowAt(30, 0),
				groups, []apiMoveDelivery.MergeBotShadowRunV2ForTest{matching, failed}, nil)
			if len(failures) != 0 || len(diagnostics) != 0 {
				t.Fatalf("known outcomes need no diagnostic: failures=%+v diagnostics=%+v", failures, diagnostics)
			}
		})
	}
}

func TestTheShadowReportSelectsQueueReadableProposalWithinTheEntry(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"event and read together", "event judged before queue read", "timed read before enqueue", "timed read then event judged before queue read", "first entry hours after the proposal", "same head reentered", "earlier entry has the only readable proposal", "older head entered before the current head", "no readable proposal", "first member bounds a two-member entry"} {
		t.Run(scenario, func(t *testing.T) {
			ready := mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base", Size: 4,
				Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}}}
			gap := mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 50), BaseSHA: "base", Size: 4,
				Mode: mergebot.ModePrint, LeftOut: []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutFactNotRead, Fact: "queue"}}}
			records := &shadowRecords{groups: []mergebot.Group{ready}, reads: []mergebot.QueueRead{
				{Repo: shadowRepo, ReadAt: shadowAt(0, 0)}, shadowQueueRead(shadowAt(1, 0), "g1", 1),
			}, bases: map[string]string{"g1": "base"}}
			want := ready.ID.String()
			started := shadowAt(1, 10)
			switch scenario {
			case "event judged before queue read":
				records.groups = append(records.groups, gap)
			case "timed read before enqueue", "timed read then event judged before queue read":
				records.reads = []mergebot.QueueRead{{Repo: shadowRepo, ReadAt: shadowAt(0, 0)},
					{Repo: shadowRepo, ReadAt: shadowAt(0, 40)}, shadowQueueRead(shadowAt(1, 0), "g1", 1)}
				if scenario == "timed read then event judged before queue read" {
					records.groups = append(records.groups, gap)
				}
			case "first entry hours after the proposal":
				records.reads = []mergebot.QueueRead{{Repo: shadowRepo, ReadAt: shadowAt(0, 0)}}
				for minute := 35; minute < 7*60; minute += 5 {
					records.reads = append(records.reads, mergebot.QueueRead{Repo: shadowRepo, ReadAt: shadowAt(0, minute)})
				}
				records.reads = append(records.reads, shadowQueueRead(shadowAt(7, 0), "g1", 1))
				started = shadowAt(7, 10)
			case "same head reentered", "older head entered before the current head":
				old := ready
				old.ID, old.BaseSHA = uuid.Must(uuid.NewV7()), "old-base"
				oldRead := shadowQueueRead(shadowAt(0, 40), "old-group", 1)
				if scenario == "older head entered before the current head" {
					old.Members = []mergebot.Member{{Number: 1, Head: "old-head"}}
					oldRead.Groups[0].Entries[0].Head = "old-head"
				}
				empty := mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 55), BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint}
				ready.PassAt, gap.PassAt = shadowAt(1, 5), shadowAt(1, 10)
				records.groups = []mergebot.Group{old, empty, ready, gap}
				records.reads = []mergebot.QueueRead{oldRead, {Repo: shadowRepo, ReadAt: shadowAt(1, 0)},
					{Repo: shadowRepo, ReadAt: shadowAt(1, 10)}, {Repo: shadowRepo, ReadAt: shadowAt(1, 15)},
					shadowQueueRead(shadowAt(1, 20), "g1", 1)}
				started = shadowAt(1, 30)
			case "earlier entry has the only readable proposal":
				gap.PassAt = shadowAt(1, 10)
				records.groups = []mergebot.Group{ready, gap}
				records.reads = []mergebot.QueueRead{shadowQueueRead(shadowAt(0, 40), "old-group", 1),
					{Repo: shadowRepo, ReadAt: shadowAt(1, 0)}, shadowQueueRead(shadowAt(1, 20), "g1", 1)}
				want, started = "", shadowAt(1, 30)
			case "no readable proposal":
				records.groups, want = []mergebot.Group{gap}, ""
			case "first member bounds a two-member entry":
				ready.Members = append(ready.Members, mergebot.Member{Number: 2, Head: "h2"})
				gap.Members = []mergebot.Member{{Number: 2, Head: "h2"}}
				records.groups = []mergebot.Group{ready, gap}
				records.reads = append(records.reads, shadowQueueRead(shadowAt(1, 10), "g1", 1, 2))
				records.reads[1].Groups[0].GroupSHA = "earlier-group"
				started = shadowAt(1, 20)
			}
			for _, member := range ready.Members {
				records.outcomes = append(records.outcomes, shadowOutcome(member.Number, mergebot.OutcomeLanded, started.Add(time.Minute), 101, ""))
			}
			handler, database := shadowServer(t, records, []shadowRun{{id: 101, sha: "g1", created: started, conclusion: "success"}}, nil)
			if scenario == "older head entered before the current head" {
				for _, event := range []map[string]string{
					{"kind": "pr", "repo": shadowRepo, "number": "1", "action": "synchronize", "head_sha": "h1", "updated_at": shadowAt(1, 5).Format(time.RFC3339)},
					{"kind": "pr", "repo": shadowRepo, "number": "1", "action": "enqueued", "head_sha": "old-head", "updated_at": shadowAt(0, 30).Format(time.RFC3339)},
				} {
					payload, err := json.Marshal(event)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := delivery.RecordWindowEnvelope(t.Context(), database.Pool, []string{shadowRepo}, string(payload)); err != nil {
						t.Fatal(err)
					}
				}
				var head string
				var unread bool
				if err := database.Pool.QueryRow(t.Context(), `select head_sha, queue_request is not null from pull_request_window_facts
					where repo = $1 and number = 1`, shadowRepo).Scan(&head, &unread); err != nil || head != "h1" || !unread {
					t.Fatalf("delayed old-head enqueue did not leave the current queue place unread: head=%q unread=%t err=%v", head, unread, err)
				}
			}
			run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
			if want == "" {
				if run.BotGroup != nil || run.BotVerdict != "not_tested" ||
					!slices.Contains(run.Differences, apiMoveDelivery.MergeBotShadowDifferenceV2ForTest{Kind: "unknown", GitHub: "not compared", Bot: "unknown", Reason: "no_bot_group"}) {
					t.Fatalf("no eligible proposal in this entry, but run=%+v", run)
				}
			} else if run.BotGroup == nil || *run.BotGroup != want || run.BotVerdict != "lands" || len(run.Differences) != 0 {
				t.Fatalf("want readable proposal %s in this entry, got %+v", want, run)
			}
		})
	}
}

func TestTheShadowReportRequiresUnambiguousMemberEntries(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{true, false} {
		name := "control member is named beside an unrelated unnamed entry"
		if !named {
			name = "unnamed read does not name the member"
		}
		t.Run(name, func(t *testing.T) {
			id := uuid.Must(uuid.NewV7())
			middle := mergebot.QueueRead{Repo: shadowRepo, ReadAt: shadowAt(0, 50)}
			if named {
				middle = shadowQueueRead(shadowAt(0, 50), "earlier-group", 1)
			}
			middle.Groups = append(middle.Groups, mergebot.QueueGroup{Entries: []mergebot.QueueEntry{{Position: 2}}})
			records := &shadowRecords{
				groups: []mergebot.Group{{Repo: shadowRepo, ID: id, PassAt: shadowAt(0, 30), BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint,
					Members: []mergebot.Member{{Number: 1, Head: "h1"}}}},
				reads: []mergebot.QueueRead{shadowQueueRead(shadowAt(0, 40), "earlier-group", 1), middle, shadowQueueRead(shadowAt(1, 0), "g1", 1)},
				bases: map[string]string{"g1": "base"}, outcomes: []mergebot.Outcome{shadowOutcome(1, mergebot.OutcomeLanded, shadowAt(1, 20), 101, "")},
			}
			handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "g1", created: shadowAt(1, 10), conclusion: "success"}}, nil)
			run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
			if named {
				if run.BotGroup == nil || *run.BotGroup != id.String() || run.BotVerdict != "lands" || len(run.Differences) != 0 {
					t.Fatalf("positive member evidence was discarded: %+v", run)
				}
			} else if run.BotGroup != nil || run.BotVerdict != "not_tested" ||
				!slices.Contains(run.Differences, apiMoveDelivery.MergeBotShadowDifferenceV2ForTest{Kind: "unknown", GitHub: "queue read unnamed", Bot: "not compared", Reason: "fact_not_read"}) {
				t.Fatalf("ambiguous member entry was compared or not named: %+v", run)
			}
		})
	}
}
