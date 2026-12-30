//go:build testhooks

package delivery_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMergeBotStageAcceptanceRefusalStaysAReadinessReason(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.SeedExec(t, database, "private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	seedRelationshipHead(t, database, "acme/widgets", 7, "head-seven", "PRIV-7")
	apitest.CreateTestProject(t, handler, "OPEN")
	apitest.SeedExec(t, database, "a visible project that holds the repository", `update projects set default_repo='acme/widgets' where key='OPEN'`)
	seedReadPullRequest(t, database, "acme/widgets", 8, "head-eight")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	rank := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", BoardRank: "a0"}
	previous := stagingDayRow(t, database, "acme/widgets", day, []mergebot.Member{{Number: 7, Head: "head-seven", Rank: rank}})
	readablePrevious := stagingDayRow(t, database, "acme/widgets", day.Add(time.Minute), []mergebot.Member{{Number: 8, Head: "head-eight"}})
	passAt := day.Add(2 * time.Hour)
	group := mergebot.Group{
		Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), PassAt: passAt,
		Judgement: storetest.Judgement(t, database.Pool, passAt), BaseSHA: "base", Size: 4, Mode: mergebot.ModeStage,
		LeftOut: []mergebot.LeftOut{{Number: 7, Rank: rank, Reason: mergebot.LeftOutIssueAcceptanceNotPassed}},
	}
	if recorded, err := mergebotstore.New(database.Pool).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record stage refusal: %t %v", recorded, err)
	}
	readable := group
	readable.ID, readable.PassAt = uuid.Must(uuid.NewV7()), passAt.Add(time.Hour)
	readable.Judgement = storetest.Judgement(t, database.Pool, readable.PassAt)
	readable.LeftOut = []mergebot.LeftOut{{Number: 8, Reason: mergebot.LeftOutIssueAcceptanceNotPassed}}
	if recorded, err := mergebotstore.New(database.Pool).RecordGroup(t.Context(), readable); err != nil || !recorded {
		t.Fatalf("record readable stage refusal: %t %v", recorded, err)
	}
	const query = "repo=acme/widgets&day=2026-12-07"
	for _, login := range []string{"alice", "bob"} {
		groups := botDayJSON(t, handler, "groups", login, query)["groups"].([]any)
		ids, numbers := []string{group.ID.String(), readable.ID.String()}, []int{7, 8}
		stagingIDs := []string{previous.String(), readablePrevious.String()}
		if login == "bob" {
			ids, numbers, stagingIDs = ids[1:], numbers[1:], stagingIDs[1:]
		}
		if len(groups) != len(ids) {
			t.Fatalf("stage groups as %s = %+v, want %v", login, groups, ids)
		}
		for i, answered := range groups {
			current := answered.(map[string]any)
			left := current["left_out"].([]any)
			if current["id"] != ids[i] || current["mode"] != "stage" || len(current["members"].([]any)) != 0 || len(left) != 1 {
				t.Fatalf("stage acceptance visibility as %s: %+v", login, current)
			}
			refusal := left[0].(map[string]any)
			if refusal["number"] != float64(numbers[i]) || refusal["reason"] != "issue_acceptance_not_passed" || refusal["check"] != "" || refusal["fact"] != "" {
				t.Fatalf("fixed acceptance refusal changed as %s: %+v", login, refusal)
			}
		}
		stagings := botDayJSON(t, handler, "staging", login, query)["stagings"].([]any)
		if len(stagings) != len(stagingIDs) {
			t.Fatalf("historical stagings as %s = %+v, want %v", login, stagings, stagingIDs)
		}
		for i, answered := range stagings {
			history := answered.(map[string]any)
			members := history["members"].([]any)
			if history["id"] != stagingIDs[i] || len(members) != 1 || len(history["left"].([]any)) != 0 {
				t.Fatalf("acceptance refusal became historical departure blame as %s: %+v", login, history)
			}
			member := members[0].(map[string]any)
			if member["number"] != float64(numbers[i]) {
				t.Fatalf("historical member changed as %s: %+v", login, member)
			}
			if numbers[i] == 7 && member["rank"].(map[string]any)["issue_key"] != "PRIV-7" {
				t.Fatalf("historical rank changed: %+v", member)
			}
		}
	}
}
