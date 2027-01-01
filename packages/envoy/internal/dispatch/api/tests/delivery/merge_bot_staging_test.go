//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type stagingDayRankRow struct {
	Known     bool   `json:"known"`
	Unread    string `json:"unread,omitempty"`
	HasIssue  bool   `json:"has_issue"`
	IssueKey  string `json:"issue_key,omitempty"`
	Project   string `json:"project,omitempty"`
	Priority  *int   `json:"priority,omitempty"`
	BoardRank string `json:"board_rank,omitempty"`
}

type stagingDayMemberRow struct {
	Number int               `json:"number"`
	Head   string            `json:"head"`
	Rank   stagingDayRankRow `json:"rank"`
	Lower  int               `json:"lower,omitempty"`
}

func stagingDayRow(t *testing.T, db *store.Store, repo string, at time.Time, members []mergebot.Member) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	rows := make([]stagingDayMemberRow, len(members))
	for i, member := range members {
		rank := member.Rank
		rows[i] = stagingDayMemberRow{Number: member.Number, Head: member.Head, Lower: member.Lower, Rank: stagingDayRankRow{
			Known: rank.Known, Unread: rank.Unread, HasIssue: rank.HasIssue, IssueKey: rank.IssueKey,
			Project: rank.Project, Priority: rank.Priority, BoardRank: rank.BoardRank,
		}}
	}
	body, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, db, "staging day row", `insert into merge_bot_stagings
 (repo,id,group_id,base_sha,members,sha,tree,commits,started_at,ended_at,verdict,retried)
 values ($1,$2,$3,'base',$4,'staging-sha','tree','[]',$5::timestamptz,$5::timestamptz + interval '1 hour','leaves','["//pkg:retry"]')`, repo, id, uuid.Must(uuid.NewV7()), body, at)
	return id
}

func botDayJSON(t *testing.T, handler http.Handler, route, login, query string) map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/"+route+"?"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s = %d %s; want 200", route, login, response.Code, response.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestMergeBotStagingRouteRedactsAMemberOfAnUnseenProject(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.SeedExec(t, db, "private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	apitest.SeedExec(t, db, "private issue", `insert into issues(key,project_key,number,title,status,created_by,rank)
		values ('PRIV-7','PRIV',7,'Staged issue','todo','{"kind":"user","id":"alice"}','U')`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 7, Head: "head-seven", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", BoardRank: "a0"}}}
	id := stagingDayRow(t, db, "acme/widgets", day, members)
	apitest.SeedExec(t, db, "left member", `insert into merge_bot_staging_left values ('acme/widgets',$1,7,'head-seven','PRIV-7','own_failure',41,'//private:test')`, id)
	apitest.SeedExec(t, db, "told member", `insert into merge_bot_tells (repo,staging,number,head,comment_id) values ('acme/widgets',$1,7,'head-seven','comment-seven')`, id)
	for _, login := range []string{"alice", "bob"} {
		report := botDayJSON(t, handler, "staging", login, "repo=Acme/Widgets&day=2026-12-07")
		staging := report["stagings"].([]any)[0].(map[string]any)
		rank := staging["members"].([]any)[0].(map[string]any)["rank"].(map[string]any)
		left := staging["left"].([]any)[0].(map[string]any)
		if left["told"] != true || left["reason"] != "own_failure" || left["run"] != float64(41) {
			t.Fatalf("departure lost: %+v", left)
		}
		if login == "alice" {
			if rank["issue_key"] != "PRIV-7" || left["test"] != "//private:test" || left["comment"] != "dispatch://PRIV-7/comment/comment-seven" {
				t.Fatalf("visible project redacted: rank=%+v left=%+v", rank, left)
			}
		} else if rank["issue_key"] != "" || rank["project"] != "" || rank["board_rank"] != "" || left["test"] != "" || left["comment"] != "" {
			t.Fatalf("unseen project leaked: rank=%+v left=%+v", rank, left)
		}
	}
}

// The reasons of a landing can name a pull request outside its staging, so a reader who misses a
// project reads that there is one, and not its words.
func TestMergeBotStagingRouteSaysWhatALandingWaitsForAndWhyItEnded(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.SeedExec(t, db, "private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 9, Head: "head-nine"}}
	stagingDayRow(t, db, "acme/widgets", day, members)
	ended := stagingDayRow(t, db, "acme/widgets", day.Add(time.Hour), members)
	apitest.SeedExec(t, db, "discarded landing", `update merge_bot_stagings set landing_failure='main moved',discard_reason='main moved',
		landing_wait='{"reason":"an old wait","since":"2026-12-07T01:00:00Z"}' where id=$1`, ended)
	open := stagingDayRow(t, db, "acme/widgets", day.Add(2*time.Hour), members)
	apitest.SeedExec(t, db, "waiting landing", `update merge_bot_stagings set ended_at=null,verdict='passed',
		landing_wait='{"reason":"the delivery rank of #9 is not read","member":9,"since":"2026-12-07T03:00:00Z"}' where id=$1`, open)
	const unseen = "This reason can name a pull request that you do not see."
	for _, tc := range []struct{ login, failure, wait string }{
		{"alice", "main moved", "the delivery rank of #9 is not read"},
		{"bob", unseen, unseen},
	} {
		t.Run(tc.login, func(t *testing.T) {
			stagings := botDayJSON(t, handler, "staging", tc.login, "repo=acme/widgets&day=2026-12-07")["stagings"].([]any)
			plain, left, waits := stagings[0].(map[string]any), stagings[1].(map[string]any), stagings[2].(map[string]any)
			for _, field := range []string{"landing_failure", "discard_reason", "landing_wait"} {
				if value, found := plain[field]; found {
					t.Errorf("a staging that no landing waited or ended for has %s = %v", field, value)
				}
			}
			if left["landing_failure"] != tc.failure || left["discard_reason"] != tc.failure || left["landing_wait"] != nil {
				t.Errorf("ended landing = %v %v %v, want %q for both reasons and no wait", left["landing_failure"], left["discard_reason"], left["landing_wait"], tc.failure)
			}
			wait, _ := waits["landing_wait"].(map[string]any)
			if wait["reason"] != tc.wait || wait["member"] != float64(9) || wait["since"] != "2026-12-07T03:00:00Z" {
				t.Errorf("wait = %v, want %q for #9", wait, tc.wait)
			}
		})
	}
}

func TestMergeBotStagingRouteUsesDepartureIssueVisibilityAfterRelink(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "OLD", "NEXT")
	// Since main's #18088 a reader who misses any project sees no not_ready test, so alice must see OLD
	// for the relinked departure to show. bob sees OLD and not NEXT: the departure's issue still hides its comment.
	apitest.SeedExec(t, db, "bob's public project and alice's private one", `update projects
		set owner=case key when 'NEXT' then 'alice' else 'bob' end,
			visibility=case key when 'NEXT' then 'private' else 'public' end
		where key in ('OLD','NEXT')`)
	apitest.SeedExec(t, db, "departure issue", `insert into issues(key,project_key,number,title,status,created_by,rank)
		values ('NEXT-1','NEXT',1,'New issue','todo','{"kind":"user","id":"alice"}','U')`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{{
		Number: 7, Head: "head-seven",
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "OLD-7", Project: "OLD"},
	}})
	apitest.SeedExec(t, db, "relinked departure", `insert into merge_bot_staging_left values
		('acme/widgets',$1,7,'head-seven','NEXT-1','not_ready',41,'issue_acceptance_not_passed')`, id)
	apitest.SeedExec(t, db, "departure tell", `insert into merge_bot_tells(repo,staging,number,head,comment_id)
		values ('acme/widgets',$1,7,'head-seven','comment-seven')`, id)
	for _, tc := range []struct{ login, test, comment string }{
		{"alice", "issue_acceptance_not_passed", "dispatch://NEXT-1/comment/comment-seven"},
		{"bob", "", ""},
	} {
		t.Run(tc.login, func(t *testing.T) {
			report := botDayJSON(t, handler, "staging", tc.login, "repo=Acme/Widgets&day=2026-12-07")
			row := report["stagings"].([]any)[0].(map[string]any)
			left := row["left"].([]any)[0].(map[string]any)
			if left["told"] != true || left["test"] != tc.test || left["comment"] != tc.comment {
				t.Fatalf("departure = %+v; want told with test %q and comment %q", left, tc.test, tc.comment)
			}
		})
	}
}

func TestMergeBotStagingRouteKeepsTheStagedReadersOfADepartureWithNoIssue(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "OLD")
	apitest.SeedExec(t, db, "private staged project", `update projects set owner='bob', visibility='private' where key='OLD'`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{
		{Number: 7, Head: "head-seven", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "OLD-7", Project: "OLD"}},
		{Number: 8, Head: "head-eight", Rank: mergewindow.DeliveryRank{Known: true}},
	})
	apitest.SeedExec(t, db, "departures that name no issue", `insert into merge_bot_staging_left values
		('acme/widgets',$1,7,'head-seven','','not_ready',41,'issue_acceptance_not_passed'),
		('acme/widgets',$1,8,'head-eight','','own_failure',41,'//public:test')`, id)
	for _, tc := range []struct{ login, cleared string }{
		{"bob", "issue_acceptance_not_passed"},
		{"alice", ""},
	} {
		t.Run(tc.login, func(t *testing.T) {
			report := botDayJSON(t, handler, "staging", tc.login, "repo=Acme/Widgets&day=2026-12-07")
			left := report["stagings"].([]any)[0].(map[string]any)["left"].([]any)
			cleared, unclaimed := left[0].(map[string]any), left[1].(map[string]any)
			if cleared["test"] != tc.cleared || cleared["comment"] != "" || unclaimed["test"] != "//public:test" {
				t.Fatalf("departures = %+v; want #7's test %q and #8's test for every reader", left, tc.cleared)
			}
		})
	}
}

func TestMergeBotStagingRouteAnswersADayWithNoStagingWithAnEmptyList(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	report := botDayJSON(t, handler, "staging", "alice", "repo=acme/widgets&day=2026-12-07")
	rows, ok := report["stagings"].([]any)
	if !ok || len(rows) != 0 {
		t.Fatalf("empty staging day = %#v; want []", report)
	}
}

func TestMergeBotStagingRouteShowsAnIntendedPushNotYetSent(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{})
	ref := "automation/merge-bot/" + id.String() + "/1"
	apitest.SeedExec(t, db, "intended push", `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,intended_at) values ('acme/widgets',$1,1,$2,'first',$3)`, id, ref, day.Add(time.Minute))
	report := botDayJSON(t, handler, "staging", "alice", "repo=acme/widgets&day=2026-12-07")
	staging := report["stagings"].([]any)[0].(map[string]any)
	push := staging["pushes"].([]any)[0].(map[string]any)
	if push["n"] != float64(1) || push["ref"] != ref || push["reason"] != "first" || push["sent_at"] != nil || push["run"] != float64(0) || push["run_url"] != "" || push["intended_at"] != "2026-12-07T00:01:00Z" {
		t.Fatalf("intended push = %+v; want unsent intent without a run", push)
	}
	for _, key := range []string{"members", "cancels", "left"} {
		if _, ok := staging[key].([]any); !ok {
			t.Errorf("%s is not an array: %#v", key, staging[key])
		}
	}
}

func TestMergeBotTreeChecksRouteAnswersEachRowOfTheDay(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	first, later := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	for _, row := range []struct {
		id   uuid.UUID
		repo string
		at   time.Time
	}{
		{later, "acme/widgets", day.Add(time.Hour)}, {first, "acme/widgets", day},
		{uuid.Must(uuid.NewV7()), "acme/widgets", day.Add(-time.Microsecond)},
		{uuid.Must(uuid.NewV7()), "acme/widgets", day.Add(24 * time.Hour)},
		{uuid.Must(uuid.NewV7()), "acme/other", day.Add(time.Hour)},
	} {
		apitest.SeedExec(t, db, "tree check", `insert into merge_bot_tree_checks
   (repo,id,kind,head_sha,head_ref,base_sha,members,verdict,state,check_run,ci_run,ci_sends,intended_at,sending_at)
   values ($1,$2::uuid,'merge_group',$2::uuid::text,'refs/heads/queue','base','[{"number":7,"head":"head-seven","position":1}]','runs_ci','ci_running',501,601,2,$3,$3)`, row.repo, row.id, row.at)
	}
	report := botDayJSON(t, handler, "tree-checks", "alice", "repo=ACME/Widgets&day=2026-12-07")
	rows := report["tree_checks"].([]any)
	if len(rows) != 2 {
		t.Fatalf("day rows = %+v; want exactly 2", rows)
	}
	for i, id := range []uuid.UUID{first, later} {
		row := rows[i].(map[string]any)
		if row["head_sha"] != id.String() || row["state"] != "ci_running" || row["check_run"] != float64(501) || row["ci_run"] != float64(601) || row["ci_sends"] != float64(2) {
			t.Fatalf("row %d = %+v", i, row)
		}
		body, _ := json.Marshal(row)
		if strings.Contains(string(body), "IssueKey") || !strings.Contains(string(body), `"number":7`) {
			t.Fatalf("bad member encoding: %s", body)
		}
	}
	empty := botDayJSON(t, handler, "tree-checks", "alice", "repo=acme/widgets&day=2026-12-09")
	if rows, ok := empty["tree_checks"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("empty tree checks = %+v", empty)
	}
}

func TestMergeBotTreeChecksRouteDoesNotExposeDispatchIntent(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	intent := uuid.Must(uuid.NewV7())
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	apitest.SeedExec(t, db, "tree check", `insert into merge_bot_tree_checks
  (repo,id,kind,head_sha,head_ref,base_sha,state,intended_at)
  values ('acme/widgets',$1,'merge_group','1111111111111111111111111111111111111111','refs/heads/queue','base','ci_sending',$2)`, intent, day)
	report := botDayJSON(t, handler, "tree-checks", "alice", "repo=acme/widgets&day=2026-12-07")
	rows := report["tree_checks"].([]any)
	if len(rows) != 1 {
		t.Fatalf("day rows = %+v; want one", rows)
	}
	row := rows[0].(map[string]any)
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := row["id"]; ok || strings.Contains(string(body), intent.String()) {
		t.Fatalf("tree-check response exposes its dispatch intent: %s", body)
	}
}

func TestMergeBotShadowAStageDayIsNoPrintOnlyDay(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
		groups := []delivery.MergeBotGroupV2ForTest{{Mode: mode, Members: []delivery.MergeBotMemberV2ForTest{{Number: 7}}}}
		failures, _ := delivery.ShadowDayStatusForTest("acme/widgets", shadowDay, shadowAt(23, 59), shadowAt(30, 0), groups, nil, nil)
		got := slices.ContainsFunc(failures, func(f delivery.MergeBotShadowFailureV2ForTest) bool { return f.Kind == "stage_day" })
		if got != (mode != mergebot.ModePrint) {
			t.Errorf("mode %s: stage_day=%t, failures=%+v", mode, got, failures)
		}
	}
}

func TestMergeBotStagingAndTreeChecksRefuseInvalidReads(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{NoMergeBot: true})
	for _, route := range []string{"staging", "tree-checks"} {
		apitest.AssertRankRouteRefusal(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/"+route+"?repo=acme/widgets&day=2026-12-07", nil, "alice"), http.StatusNotFound, "FEATURE_OFF")
	}
	handler, _ = testserver.NewTestHandlerWithStore(t)
	for _, route := range []string{"staging", "tree-checks"} {
		for _, bad := range []struct {
			query, login, code string
			status             int
		}{
			{"repo=acme/widgets&day=no-date", "", "NO_IDENTITY", 401},
			{"repo=acme/widgets&day=no-date", "alice", "INVALID_QUERY", 400},
			{"repo=acme&day=2026-12-07", "alice", "INVALID_REPOSITORY", 400},
		} {
			apitest.AssertRankRouteRefusal(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/"+route+"?"+bad.query, nil, bad.login), bad.status, bad.code)
		}
	}
}

func TestMergeBotStagingRouteAnswersEachStagingAndPushOfTheDay(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 9, Head: "head-nine"}}
	later := stagingDayRow(t, db, "acme/widgets", day.Add(time.Hour), members)
	first := stagingDayRow(t, db, "acme/widgets", day, members)
	stagingDayRow(t, db, "acme/widgets", day.Add(-time.Microsecond), members)
	stagingDayRow(t, db, "acme/widgets", day.Add(24*time.Hour), members)
	stagingDayRow(t, db, "acme/other", day, members)
	group, half := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	apitest.SeedExec(t, db, "split staging", `update merge_bot_stagings set group_id=$2,half_of=$3 where id=$1`, first, group, half)
	ref := "automation/merge-bot/" + first.String()
	apitest.SeedExec(t, db, "retry push", `insert into merge_bot_staging_pushes
		(repo,staging,n,ref,reason,retry,intended_at) values
		('acme/widgets',$1,2,$2,'retry','[{"Target":"//pkg:retry","Key":"input-key","Members":[9]}]',$3)`, first, ref+"/2", day.Add(2*time.Minute))
	apitest.SeedExec(t, db, "sent push", `insert into merge_bot_staging_pushes
		(repo,staging,n,ref,reason,intended_at,sent_at,run) values
		('acme/widgets',$1,1,$2,'first',$3,$3,41)`, first, ref+"/1", day.Add(time.Minute))
	apitest.SeedExec(t, db, "cause matched its base", `insert into merge_bot_run_causes
		(repo,run,attempt,group_sha,at,verdict,named,tests,cancelled,base_runs) values
		('acme/widgets',41,1,'staging-sha',$1,'lands','{}','{}',false,'[{"run":17,"attempt":2}]'),
		('acme/widgets',41,2,'staging-sha',$1,'lands','{}','{}',false,'[{"run":18,"attempt":1}]'),
		('acme/other',41,1,'staging-sha',$1,'lands','{}','{}',false,'[{"run":19,"attempt":1}]')`, day.Add(time.Minute))
	apitest.SeedExec(t, db, "cancels", `insert into merge_bot_staging_cancels (repo,staging,n,run,work) values
		('acme/widgets',$1,1,41,'z-work'),('acme/widgets',$1,2,42,'z-work'),('acme/widgets',$1,1,41,'a-work')`, first)
	apitest.SeedExec(t, db, "departure with no issue", `insert into merge_bot_staging_left values
		('acme/widgets',$1,9,'head-nine','','conflict',0,'file.go')`, first)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("staging day = %d %s", response.Code, response.Body.String())
	}
	var report delivery.MergeBotStagingsV2ForTest
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Stagings) != 2 || report.Stagings[0].ID != first.String() || report.Stagings[1].ID != later.String() {
		t.Fatalf("day bounds/order/repository = %+v", report.Stagings)
	}
	row := report.Stagings[0]
	if row.GroupID != group.String() || row.HalfOf == nil || *row.HalfOf != half.String() ||
		row.BaseSHA != "base" || row.SHA != "staging-sha" || row.Tree != "tree" ||
		!row.StartedAt.Equal(day) || row.EndedAt == nil || !row.EndedAt.Equal(day.Add(time.Hour)) || row.Verdict != "leaves" ||
		len(row.Members) != 1 || row.Members[0].Number != 9 || row.Members[0].Head != "head-nine" ||
		!slices.Equal(row.Retried, []string{"//pkg:retry"}) {
		t.Fatalf("staging fields lost: %+v", row)
	}
	if len(row.Pushes) != 2 || row.Pushes[0].N != 1 || row.Pushes[0].SentAt == nil ||
		row.Pushes[0].Run != 41 || row.Pushes[0].RunURL != "https://github.com/acme/widgets/actions/runs/41" ||
		!slices.Equal(row.Pushes[0].BaseRuns, []mergebot.BaseRun{{Run: 17, Attempt: 2}}) ||
		row.Pushes[1].BaseRuns == nil || len(row.Pushes[1].BaseRuns) != 0 ||
		row.Pushes[1].N != 2 || row.Pushes[1].SentAt != nil ||
		!slices.Equal(row.Pushes[1].Retry, []delivery.MergeBotRetryPairV2ForTest{{Target: "//pkg:retry", Key: "input-key"}}) {
		t.Fatalf("push states lost: %+v", row.Pushes)
	}
	if !slices.Equal(row.Cancels, []delivery.MergeBotStagingCancelV2ForTest{{Work: "a-work", Count: 1}, {Work: "z-work", Count: 2}}) ||
		!slices.Equal(row.Left, []delivery.MergeBotStagingLeftV2ForTest{{Number: 9, Head: "head-nine", Reason: "conflict", Test: "file.go"}}) {
		t.Fatalf("cancel/departure states lost: cancels=%+v left=%+v", row.Cancels, row.Left)
	}
}

func TestMergeBotStagingByEndedReadsTheStagingsThatEndedOnTheDay(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 9, Head: "head-nine"}}
	overnight := stagingDayRow(t, db, "acme/widgets", day.Add(-30*time.Minute), members)
	running := stagingDayRow(t, db, "acme/widgets", day.Add(time.Hour), members)
	intoNextDay := stagingDayRow(t, db, "acme/widgets", day.Add(23*time.Hour+30*time.Minute), members)
	stagingDayRow(t, db, "acme/other", day.Add(-30*time.Minute), members)
	apitest.SeedExec(t, db, "running staging", `update merge_bot_stagings set ended_at=null,verdict=null where id=$1`, running)
	apitest.SeedExec(t, db, "overnight departure", `insert into merge_bot_staging_left values
		('acme/widgets',$1,9,'head-nine','','conflict',0,'file.go')`, overnight)
	read := func(query string) []delivery.MergeBotStagingV2ForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("staging %s = %d %s", query, response.Code, response.Body.String())
		}
		var report delivery.MergeBotStagingsV2ForTest
		if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report.Stagings
	}
	ids := func(stagings []delivery.MergeBotStagingV2ForTest) []string {
		out := make([]string, len(stagings))
		for i, staging := range stagings {
			out[i] = staging.ID
		}
		return out
	}
	started := []string{running.String(), intoNextDay.String()}
	for _, query := range []string{"repo=acme/widgets&day=2026-12-07", "repo=acme/widgets&day=2026-12-07&by=started"} {
		if got := ids(read(query)); !slices.Equal(got, started) {
			t.Errorf("%s = %v; want the stagings started that day %v", query, got, started)
		}
	}
	ended := read("repo=acme/widgets&day=2026-12-07&by=ended")
	if got := ids(ended); !slices.Equal(got, []string{overnight.String()}) {
		t.Fatalf("by=ended = %v; want only the staging that started the day before and ended this day, %s", got, overnight)
	}
	if !slices.Equal(ended[0].Left, []delivery.MergeBotStagingLeftV2ForTest{{Number: 9, Head: "head-nine", Reason: "conflict", Test: "file.go"}}) {
		t.Errorf("by=ended lost the overnight staging's departure: %+v", ended[0].Left)
	}
	apitest.AssertRankRouteRefusal(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07&by=bogus", nil, "alice"), http.StatusBadRequest, "INVALID_QUERY")
}

func TestLegionPublisherReadsOnlyItsStagingReceipts(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "publisher-fixture-token"
	const general = "ordinary-reader-fixture-token"
	publisher := apitest.ReadOnlyToken(caller.Jkt)
	publisher.Service = "legion-full-suite-publisher"
	rig.Broker.Says(token, publisher)
	rig.Broker.Says(general, apitest.ReadOnlyToken(caller.Jkt))
	apitest.CreateInteractionIssue(t, rig.Handler, "READER", "Unrelated issue", "This issue is not a staging receipt.")
	at := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, rig.Database, "cybermonklabs/legion", at, nil)
	const endpoint = "/api/v2/merge-bot/staging?day=2026-12-07&repo="
	const issue = "/api/v2/issues/READER-1"
	if res := rig.Serve(caller.Presenting(t, http.MethodGet, endpoint+"cybermonklabs%2Flegion", token, nil)); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), id.String()) {
		t.Fatalf("publisher cannot read its receipt: %d %s", res.Code, res.Body.String())
	}
	if res := rig.Serve(caller.Presenting(t, http.MethodGet, issue, general, nil)); res.Code != http.StatusOK {
		t.Fatalf("control: ordinary reader cannot read the issue: %d %s", res.Code, res.Body.String())
	}
	if res := rig.Serve(caller.Presenting(t, http.MethodGet, requestkit.OpenAPIV2Path, token, nil)); res.Code != http.StatusOK {
		t.Fatalf("publisher cannot read caller introspection %s: %d %s", requestkit.OpenAPIV2Path, res.Code, res.Body.String())
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, issue},
		{http.MethodGet, endpoint + "cybermonklabs%2Fother"},
		{http.MethodGet, endpoint + "cybermonklabs%2Flegion&by=ended"},
		{http.MethodGet, "/api/v2/merge-bot/%73taging?day=2026-12-07&repo=cybermonklabs%2Flegion"},
		{http.MethodGet, "/api/v2/merge-bot/%73taging?day=2026-12-07&repo=cybermonklabs%2Flegion&undeclared=1"},
		{http.MethodGet, "/api/v2/merge%2Dbot/staging?day=2026-12-07&repo=cybermonklabs%2Flegion"},
		{http.MethodPost, issue + "/comments"},
	} {
		res := rig.Serve(caller.Presenting(t, tc.method, tc.path, token, nil))
		if why := apitest.NotTheGatesRefusal(res, "READ_ONLY_TOKEN", ""); why != "" {
			t.Errorf("publisher %s %s %s, want 403 READ_ONLY_TOKEN", tc.method, tc.path, why)
		}
		if got := apitest.GateRefusalOf(res).Error; got == "" || got != (*api.ServerPublisherRefusalForTest(rig.Served)) {
			t.Errorf("publisher %s %s message = %q, want %q", tc.method, tc.path, got, (*api.ServerPublisherRefusalForTest(rig.Served)))
		}
	}
	res := rig.Serve(caller.Presenting(t, http.MethodGet, endpoint+"cybermonklabs%2Flegion&repo=cybermonklabs%2Fother", token, nil))
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "repo is given 2 times") {
		t.Fatalf("publisher duplicate repo = %d %s, want the typed query refusal", res.Code, res.Body.String())
	}
}
