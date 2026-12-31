//go:build testhooks

package delivery_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestThePullRequestsThatAMergeBotTextNamesChangeNoAnswerAndNoNotice(t *testing.T) {
	t.Parallel()
	const repo, line, departure = "acme/widgets", "#10 waits for #9.", "#9 waits for #10."
	handler, database := testserver.NewTestHandlerWithStore(t)
	bot := mergebotstore.New(database.Pool)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	passAt := day.Add(time.Hour)
	members := []mergebot.Member{{Number: 9, Head: "head-nine"}}
	recorded, err := bot.RecordGroup(t.Context(), mergebot.Group{
		Repo: repo, ID: uuid.Must(uuid.NewV7()), PassAt: passAt, Judgement: storetest.Judgement(t, database.Pool, passAt),
		BaseSHA: "base", Members: members, Size: 4, Mode: mergebot.ModePrint,
		LeftOut:  []mergebot.LeftOut{{Number: 10, Reason: mergebot.LeftOutNotJudged}},
		Verdicts: []mergebot.WindowVerdict{{Number: 10, Head: "head-ten", Line: line, Named: []int{9}}},
	})
	if err != nil || !recorded {
		t.Fatalf("record the group: %t, %v", recorded, err)
	}
	apitest.SeedExec(t, database, "a departure whose test names another", `insert into merge_bot_staging_left
		(repo, staging, number, head, issue_key, reason, run, test, named_pull_requests) values ($1, $2, 9, 'head-nine', '', $3, 0, $4, '{10}')`,
		repo, stagingDayRow(t, database, repo, day, members), mergebot.LeftNotReady, departure)
	stored := func() (lists int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from merge_bot_groups where verdicts->0->'named' = '[9]')
			+ (select count(*) from merge_bot_staging_left where named_pull_requests = '{10}')`).Scan(&lists); err != nil {
			t.Fatal(err)
		}
		return lists
	}
	read := func() (texts []string) {
		t.Helper()
		for _, route := range []string{"groups", "staging", "journal", "tree-checks"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/"+route+"?repo="+repo+"&day=2026-12-07", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s = %d %s, want 200", route, response.Code, response.Body.String())
			}
			texts = append(texts, response.Body.String())
		}
		untold, err := bot.UntoldLeft(t.Context(), repo, 10)
		if err != nil || len(untold) != 1 {
			t.Fatalf("the departures to tell are %+v, %v; want one", untold, err)
		}
		notice, err := delivery.MergeBotTellBodyForTest(untold[0], mergebot.ModeLand)
		if err != nil {
			t.Fatal(err)
		}
		return append(texts, notice)
	}
	if lists := stored(); lists != 2 {
		t.Fatalf("%d lists are stored, want the group's and the departure's", lists)
	}
	with := read()
	if !strings.Contains(with[1], departure) || !strings.Contains(with[len(with)-1], departure) {
		t.Fatalf("the staging's answer and the notice lack the departure's test %q:\n%s\n%s", departure, with[1], with[len(with)-1])
	}
	apitest.SeedExec(t, database, "the group as an older build records it", `update merge_bot_groups
		set verdicts = (select jsonb_agg(verdict - 'named') from jsonb_array_elements(verdicts) verdict)`)
	apitest.SeedExec(t, database, "the departure as an older build records it", `update merge_bot_staging_left set named_pull_requests = null`)
	if lists := stored(); lists != 0 {
		t.Fatalf("%d lists are left, want none", lists)
	}
	if without := read(); !slices.Equal(with, without) {
		t.Errorf("with the lists the answers and the notice are\n%s\nand without them\n%s", strings.Join(with, "\n"), strings.Join(without, "\n"))
	}
}
