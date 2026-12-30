//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheMergeBotGroupsReadAnswersTheDaysGroupsInPassOrderToEachCallerAsItMaySee(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.SeedExec(t, database, "PRIV made private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	apitest.CreateTestProject(t, handler, "OPEN")
	apitest.SeedExec(t, database, "a visible project that holds the repository", `update projects set default_repo = 'cybermonklabs/legion' where key = 'OPEN'`)
	seedRelationshipHead(t, database, "cybermonklabs/legion", 7, "head-7", "PRIV-7")
	seedRelationshipHead(t, database, "cybermonklabs/legion", 10, "head-10", "PRIV-7")
	seedReadPullRequest(t, database, "cybermonklabs/legion", 11, "head-11")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	priority := 1
	own := deliveryrank.Base{Issue: "PRIV-7", Project: "PRIV", Board: "a0", CreatedAt: day, Private: true}
	private := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", Priority: &priority, BoardRank: "a0",
		Ranked: deliveryrank.Ranked{Own: own, Effective: own}}
	group := func(repo string, passAt time.Time) mergebot.Group {
		return mergebot.Group{
			Repo: repo, ID: uuid.Must(uuid.NewV7()), PassAt: passAt, Judgement: storetest.Judgement(t, database.Pool, passAt),
			BaseSHA: passAt.Format(time.RFC3339Nano),
			Members: []mergebot.Member{{Number: 7, Head: "head-7", Rank: private}},
			Size:    4, Mode: mergebot.ModePrint,
			LeftOut: []mergebot.LeftOut{{Number: 10, Rank: private, Reason: mergebot.LeftOutCheckNotPassed, Check: "e2e PRIV-10"}},
		}
	}
	earlier, later := group("cybermonklabs/legion", day.Add(9*time.Hour)), group("cybermonklabs/legion", day.Add(15*time.Hour))
	later.Mode, later.Waits = mergebot.ModeLand, mergebot.WaitsRulesetNotCutOver
	later.LeftOut[0].Reason = mergebot.LeftOutStackNotProven
	later.LeftOut[0].OwnReadiness = "check_not_passed"
	later.LeftOut = append(later.LeftOut, mergebot.LeftOut{Number: 11, Rank: mergewindow.DeliveryRank{Known: true}, Reason: mergebot.LeftOutStackNotProven, OwnReadiness: "ready"})
	readable := group("cybermonklabs/legion", day.Add(16*time.Hour))
	readable.Members, readable.LeftOut, readable.Size = nil, later.LeftOut[1:], 0
	bot := mergebotstore.New(database.Pool)
	for _, g := range []mergebot.Group{earlier, later, readable, group("cybermonklabs/legion", day.Add(24*time.Hour)), group("cybermonklabs/other", day.Add(10*time.Hour))} {
		if recorded, err := bot.RecordGroup(t.Context(), g); err != nil || !recorded {
			t.Fatalf("record a group: %t, %v", recorded, err)
		}
	}
	read := func(login, query string) ([]api.MergeBotGroupV2ForTest, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET groups?%s as %s = %d %s; want 200", query, login, response.Code, response.Body.String())
		}
		var answer api.MergeBotGroupsV2ForTest
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Groups, response.Body.String()
	}
	const query = "repo=CyberMonkLabs/Legion&day=2026-12-07"
	ids := func(groups []api.MergeBotGroupV2ForTest) []string {
		out := make([]string, len(groups))
		for k, g := range groups {
			out[k] = g.ID
		}
		return out
	}
	want := []string{earlier.ID.String(), later.ID.String(), readable.ID.String()}
	seen, _ := read("alice", query)
	if !reflect.DeepEqual(ids(seen), want) {
		t.Fatalf("alice's groups of 2026-12-07 = %v; want %v, the day's three of cybermonklabs/legion in pass order", ids(seen), want)
	}
	if rank := seen[0].Members[0].Rank; rank.IssueKey != "PRIV-7" || seen[0].LeftOut[0].Rank.IssueKey != "PRIV-7" || seen[0].LeftOut[0].Check != "e2e PRIV-10" || !seen[0].PassAt.Equal(earlier.PassAt) || seen[0].Judgement != earlier.Judgement {
		t.Fatalf("alice, who sees PRIV, read %+v; want #7's issue PRIV-7, #10's issue PRIV-7, #10's check and judgement %d", seen[0], earlier.Judgement)
	}
	if seen[0].Waits != nil || seen[1].Waits == nil || *seen[1].Waits != "ruleset_not_cut_over" {
		t.Fatalf("the groups wait for %v and %v; want nothing and ruleset_not_cut_over", seen[0].Waits, seen[1].Waits)
	}
	if got := seen[1].LeftOut; len(got) != 2 || got[0].Reason != "stack_not_proven" || got[0].OwnReadiness != "check_not_passed" ||
		got[0].Check != "e2e PRIV-10" || got[1].Reason != "stack_not_proven" || got[1].OwnReadiness != "ready" {
		t.Fatalf("alice's stack rows = %+v; want #10's failed check and #11's ready marker", got)
	}
	hidden, _ := read("bob", query)
	if !reflect.DeepEqual(ids(hidden), want[2:]) {
		t.Fatalf("bob's groups of 2026-12-07 = %v; want %v, the one that lists no hidden pull request", ids(hidden), want[2:])
	}
	if got := hidden[0].LeftOut; len(got) != 1 || got[0].Number != 11 || got[0].OwnReadiness != "ready" {
		t.Fatalf("bob's stack rows = %+v; want only visible #11's readiness", got)
	}
	if none, body := read("alice", "repo=cybermonklabs/legion&day=2026-12-09"); len(none) != 0 || !strings.Contains(body, `"groups":[]`) {
		t.Fatalf("a day with no group answered %s; want an empty list", body)
	}
	for _, anonymous := range []string{query, "repo=cybermonklabs/legion&day=2026-13-07"} {
		apitest.AssertRankRouteRefusal(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+anonymous, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, bad := range []struct{ query, code string }{
		{"repo=cybermonklabs/legion&day=2026-13-07", "INVALID_QUERY"},
		{"repo=cybermonklabs/legion&day=", "INVALID_QUERY"},
		{"repo=cybermonklabs&day=2026-12-07", "INVALID_REPOSITORY"},
	} {
		apitest.AssertRankRouteRefusal(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+bad.query, nil, "alice"), http.StatusBadRequest, bad.code)
	}
}
