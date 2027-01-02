//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheMergeBotGroupsReadAnswersTheDaysGroupsInPassOrderToEachCallerAsItMaySee(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.New(day)})
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.SeedExec(t, database, "PRIV made private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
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
	later.LeftOut = append(later.LeftOut, mergebot.LeftOut{Number: 11, Reason: mergebot.LeftOutStackNotProven, OwnReadiness: "ready"})
	bot := mergebotstore.New(database.Pool)
	for _, g := range []mergebot.Group{earlier, later, group("cybermonklabs/legion", day.Add(24*time.Hour)), group("cybermonklabs/other", day.Add(10*time.Hour))} {
		if recorded, err := bot.RecordGroup(t.Context(), g); err != nil || !recorded {
			t.Fatalf("record a group: %t, %v", recorded, err)
		}
	}
	read := func(login, query string) ([]delivery.MergeBotGroupV2ForTest, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET groups?%s as %s = %d %s; want 200", query, login, response.Code, response.Body.String())
		}
		var answer delivery.MergeBotGroupsV2ForTest
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Groups, response.Body.String()
	}
	const query = "repo=CyberMonkLabs/Legion&day=2026-12-07"
	ids := func(groups []delivery.MergeBotGroupV2ForTest) []string {
		out := make([]string, len(groups))
		for k, g := range groups {
			out[k] = g.ID
		}
		return out
	}
	want := []string{earlier.ID.String(), later.ID.String()}
	seen, _ := read("alice", query)
	if !reflect.DeepEqual(ids(seen), want) {
		t.Fatalf("alice's groups of 2026-12-07 = %v; want %v, the day's two of cybermonklabs/legion in pass order", ids(seen), want)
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
	if !reflect.DeepEqual(ids(hidden), want) || hidden[0].Members[0].Rank != (delivery.MergeBotRankV2ForTest{Known: true, HasIssue: true}) ||
		hidden[0].LeftOut[0] != (delivery.MergeBotLeftOutV2ForTest{Number: 10, Rank: delivery.MergeBotRankV2ForTest{Known: true, HasIssue: true}, Reason: "check_not_passed"}) {
		t.Fatalf("bob, who does not see PRIV, read %+v; want the same groups with nothing of PRIV's issue", hidden)
	}
	if got := hidden[1].LeftOut[0]; got.OwnReadiness != "check_not_passed" || got.Check != "" {
		t.Fatalf("bob's stack row = %+v; want the readiness reason without the private check", got)
	}
	if none, body := read("alice", "repo=cybermonklabs/legion&day=2026-12-09"); len(none) != 0 || !strings.Contains(body, `"groups":[]`) {
		t.Fatalf("a day with no group answered %s; want an empty list", body)
	}
	for _, anonymous := range []string{query, "repo=cybermonklabs/legion&day=2026-13-07"} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+anonymous, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, bad := range []struct{ query, code string }{
		{"repo=cybermonklabs/legion&day=2026-13-07", "INVALID_QUERY"},
		{"repo=cybermonklabs/legion&day=", "INVALID_QUERY"},
		{"repo=cybermonklabs&day=2026-12-07", "INVALID_REPOSITORY"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/groups?"+bad.query, nil, "alice"), http.StatusBadRequest, bad.code)
	}
}

func TestMergeBotDayReadsDistinguishExpiredHistoryFromAnEmptyDay(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.New(now), MergeWindowRepos: []string{"acme/widgets"}, Register: apptest.RegisterModules,
	})
	for _, route := range []string{"groups", "shadow"} {
		t.Run(route, func(t *testing.T) {
			query := "/merge-bot/" + route + "?repo=acme/widgets&day="
			empty := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2"+query+"2026-12-29", nil, "alice")
			if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), `"groups":[]`) {
				t.Fatalf("retained empty day = %d %s, want 200 and empty groups", empty.Code, empty.Body.String())
			}
			for _, address := range []string{"/api/v2", "/api/internal"} {
				expired := apitest.DispatchRequest(t, handler, http.MethodGet, address+query+"2026-11-27", nil, "alice")
				apitest.RequireRefused(t, expired, http.StatusGone, "MERGE_BOT_DAY_NOT_KEPT")
			}
		})
	}
}

func TestMergeBotFirstReadinessPreservesTheFirstRankAndExpiredHistory(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.SeedExec(t, database, "PRIV made private", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	now := time.Now().UTC().Truncate(time.Microsecond)
	first := now.Add(-32 * 24 * time.Hour)
	bot := mergebotstore.New(database.Pool)
	rank := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", BoardRank: "first-rank"}
	g := mergebot.Group{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), PassAt: first,
		Judgement: storetest.Judgement(t, database.Pool, first), BaseSHA: "first-base", Size: 4, Mode: mergebot.ModePrint,
		Members: []mergebot.Member{{Number: 7, Head: "head-7", Rank: rank}}}
	if recorded, err := bot.RecordGroup(t.Context(), g); err != nil || !recorded {
		t.Fatalf("record first group: %t %v", recorded, err)
	}
	floor := g
	floor.ID, floor.PassAt, floor.BaseSHA = uuid.Must(uuid.NewV7()), now.Add(-31*24*time.Hour), "floor"
	floor.Members = []mergebot.Member{{Number: 10, Head: "head-10", Rank: rank}}
	floor.Judgement = storetest.Judgement(t, database.Pool, floor.PassAt)
	if recorded, err := bot.RecordGroup(t.Context(), floor); err != nil || !recorded {
		t.Fatalf("record carried group: %t %v", recorded, err)
	}
	stagingID := uuid.Must(uuid.NewV7())
	apitest.SeedExec(t, database, "active staging from the carried proposal", `insert into merge_bot_stagings
		(repo,id,group_id,base_sha,members,commits,started_at)
		values ($1,$2,$3,'floor','[{"number":17,"head":"0123456789abcdef0123456789abcdef01234567"}]','[]',$4)`,
		g.Repo, stagingID, floor.ID, now.Add(-29*24*time.Hour))
	latest := floor
	latest.ID, latest.PassAt, latest.BaseSHA = uuid.Must(uuid.NewV7()), now, "latest"
	latest.Judgement = storetest.Judgement(t, database.Pool, now)
	if recorded, err := bot.RecordGroup(t.Context(), latest); err != nil || !recorded {
		t.Fatalf("record current group and prune: %t %v", recorded, err)
	}
	var firstStillStored bool
	if err := database.Pool.QueryRow(t.Context(), `select exists(select from merge_bot_groups where repo=$1 and id=$2)`,
		g.Repo, g.ID).Scan(&firstStillStored); err != nil || firstStillStored {
		t.Fatalf("first proposal present = %t %v, want pruned", firstStillStored, err)
	}
	apitest.SeedExec(t, database, "reopened pull request with expired readiness", `
		insert into pull_request_heads (repo,number,head_sha,state,merge_bot_readiness_history_incomplete)
		values ('acme/widgets',8,'head-8','open',true)`)
	type readiness struct {
		Number            int                             `json:"number"`
		FirstReadyAt      *time.Time                      `json:"first_ready_at"`
		FirstReadyGroup   string                          `json:"first_ready_group"`
		Rank              *delivery.MergeBotRankV2ForTest `json:"rank"`
		HistoryIncomplete bool                            `json:"history_incomplete"`
	}
	const (
		readinessPath = "/api/internal/merge-bot/first-readiness?repo=acme/widgets&numbers=7,8,9"
		statePath     = "/api/internal/merge-bot/state?repo=acme/widgets&at="
	)
	expiredStart := url.QueryEscape(floor.PassAt.Format(time.RFC3339Nano))
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, statePath+expiredStart, nil, "alice"),
		http.StatusGone, "MERGE_BOT_DAY_NOT_KEPT")
	hundred := strings.TrimSuffix(strings.Repeat("7,", 100), ",")
	for _, refused := range []struct{ target, code string }{
		{"state?repo=acme/widgets", "INVALID_INPUT"},
		{"state?repo=acme/widgets&at=yesterday", "INVALID_QUERY"},
		{"state?repo=acme&at=2026-12-07T00:00:00Z", "INVALID_REPOSITORY"},
		{"first-readiness?repo=acme/widgets", "INVALID_INPUT"},
		{"first-readiness?repo=acme/widgets&numbers=7,", "INVALID_QUERY"},
		{"first-readiness?repo=acme/widgets&numbers=0", "INVALID_QUERY"},
		{"first-readiness?repo=acme/widgets&numbers=" + hundred + ",7", "INVALID_QUERY"},
		{"first-readiness?repo=acme&numbers=7", "INVALID_REPOSITORY"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/internal/merge-bot/"+refused.target, nil, "alice"),
			http.StatusBadRequest, refused.code)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/internal/merge-bot/first-readiness?repo=acme/widgets&numbers="+hundred, nil, "alice"); response.Code != http.StatusOK {
		t.Errorf("first readiness of 100 numbers = %d %s, want 200", response.Code, response.Body.String())
	}
	if old := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/internal/merges?kind=first_readiness&repo=acme/widgets&numbers=7", nil, "alice"); old.Code != http.StatusNotFound {
		t.Errorf("the old address /api/internal/merges = %d %s, want 404", old.Code, old.Body.String())
	}
	at := url.QueryEscape(now.Add(-60 * time.Hour).Format(time.RFC3339Nano))
	for _, login := range []string{"alice", "bob"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, statePath+at, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("merge bot state as %s = %d %s, want 200", login, response.Code, response.Body.String())
		}
		var state struct {
			FirstGroupAt   time.Time                           `json:"first_group_at"`
			GroupAt        *delivery.MergeBotGroupV2ForTest    `json:"group_at"`
			ActiveStagings []delivery.MergeBotStagingV2ForTest `json:"active_stagings"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		if !state.FirstGroupAt.Equal(first) || state.GroupAt == nil || state.GroupAt.ID != floor.ID.String() ||
			len(state.ActiveStagings) != 1 || state.ActiveStagings[0].ID != stagingID.String() {
			t.Fatalf("merge bot state as %s = first group at %s, group %+v, stagings %+v, want %s, %s and %s",
				login, state.FirstGroupAt, state.GroupAt, state.ActiveStagings, first, floor.ID, stagingID)
		}
		if member := state.GroupAt.Members; len(member) != 1 || member[0].Number != 10 ||
			login == "alice" && member[0].Rank.BoardRank != "first-rank" || login == "bob" && (member[0].Rank.BoardRank != "" || member[0].Rank.IssueKey != "") {
			t.Errorf("proposal members at the start as %s = %+v, want #10 with PRIV's rank for alice alone", login, member)
		}
		response = apitest.DispatchRequest(t, handler, http.MethodGet, readinessPath, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("first readiness as %s = %d %s, want 200", login, response.Code, response.Body.String())
		}
		var page struct {
			Items []readiness     `json:"items"`
			Total int             `json:"total"`
			Next  json.RawMessage `json:"next"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 2 || page.Total != 2 || string(page.Next) != "null" {
			t.Fatalf("first readiness as %s = %s, want the two requested rows with a record, total 2 and next null", login, response.Body.String())
		}
		ok, expired := page.Items[0], page.Items[1]
		if ok.Number != 7 || ok.FirstReadyAt == nil || !ok.FirstReadyAt.Equal(first) || ok.FirstReadyGroup != g.ID.String() || ok.Rank == nil {
			t.Fatalf("first readiness of #7 as %s = %+v", login, ok)
		}
		if login == "alice" && ok.Rank.BoardRank != "first-rank" || login == "bob" && (ok.Rank.BoardRank != "" || ok.Rank.IssueKey != "") {
			t.Errorf("first rank as %s = %+v", login, ok.Rank)
		}
		if expired.Number != 8 || expired.FirstReadyAt != nil || !expired.HistoryIncomplete {
			t.Errorf("first readiness of #8 as %s = %+v, want incomplete history without a new first time", login, expired)
		}
	}
}
