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

// A member that the build of its staging left out is no member of the staging, so the rank that the
// staging recorded for it among the members it started with keeps the readers of its departure: a
// reader who does not see the project of its staged issue reads no conflict files of it, also
// where the departure names no issue and no group row holds it. Such a departure is stored as the
// build stores it, with its files in their own column and an empty test, which is all that a server
// of the release before shows; the route gives the files as its test.
func TestMergeBotStagingRouteKeepsTheStagedReadersOfAMemberTheBuildLeftOut(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "OLD")
	apitest.SeedExec(t, db, "private staged project", `update projects set owner='bob', visibility='private' where key='OLD'`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	kept := stagingDayMemberRow{Number: 8, Head: "head-eight", Rank: stagingDayRankRow{Known: true}}
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{{Number: kept.Number, Head: kept.Head, Rank: mergewindow.DeliveryRank{Known: true}}})
	members, err := json.Marshal([]stagingDayMemberRow{
		{Number: 7, Head: "head-seven", Rank: stagingDayRankRow{Known: true, HasIssue: true, IssueKey: "OLD-7", Project: "OLD"}},
		kept,
	})
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, db, "the members the staging started with", `update merge_bot_stagings set started_members=$2, built_at=started_at where id=$1`, id, members)
	apitest.SeedExec(t, db, "the build's departure, which names no issue", `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,files)
		values ('acme/widgets',$1,7,'head-seven','','conflict',0,'','{private/secret.go,"a, b.go"}')`, id)
	for _, tc := range []struct{ login, files string }{
		{"bob", "private/secret.go, a, b.go"},
		{"alice", ""},
	} {
		t.Run(tc.login, func(t *testing.T) {
			report := botDayJSON(t, handler, "staging", tc.login, "repo=Acme/Widgets&day=2026-12-07")
			departure := report["stagings"].([]any)[0].(map[string]any)["left"].([]any)[0].(map[string]any)
			if departure["number"] != float64(7) || departure["test"] != tc.files {
				t.Fatalf("departure = %+v; want #7 with files %q", departure, tc.files)
			}
		})
	}
}

// The route reports when the bot recorded each staging's build, null before it: a member that the
// build left out was in the staging's group until then.
func TestMergeBotStagingRouteReportsWhenTheBuildWasRecorded(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	built := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{{Number: 8, Head: "head-eight", Rank: mergewindow.DeliveryRank{Known: true}}})
	stagingDayRow(t, db, "acme/widgets", day.Add(time.Hour), []mergebot.Member{{Number: 9, Head: "head-nine", Rank: mergewindow.DeliveryRank{Known: true}}})
	apitest.SeedExec(t, db, "the first staging's build", `update merge_bot_stagings set built_at=started_at + interval '1.5 seconds' where id=$1`, built)
	stagings := botDayJSON(t, handler, "staging", "alice", "repo=Acme/Widgets&day=2026-12-07")["stagings"].([]any)
	if len(stagings) != 2 {
		t.Fatalf("stagings = %+v; want two", stagings)
	}
	for i, want := range []any{"2026-12-07T00:00:01.5Z", nil} {
		got, present := stagings[i].(map[string]any)["built_at"]
		if !present || got != want {
			t.Fatalf("staging %d built_at = %v (present %t); want %v", i, got, present, want)
		}
	}
}

// A check ID comes from a project's issue, so a viewer who does not see every project reads no test
// of a check_not_proven departure, also where the staging holds only pull requests the viewer sees.
func TestMergeBotStagingRouteHidesAnUnprovenCheckFromAViewerWhoMissesAProject(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "OLD")
	apitest.SeedExec(t, db, "a project alice does not see", `update projects set owner='bob', visibility='private' where key='OLD'`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{
		{Number: 8, Head: "head-eight", Rank: mergewindow.DeliveryRank{Known: true}},
		{Number: 9, Head: "head-nine", Rank: mergewindow.DeliveryRank{Known: true}},
	})
	apitest.SeedExec(t, db, "departures of pull requests with no issue", `insert into merge_bot_staging_left values
		('acme/widgets',$1,8,'head-eight','','own_failure',41,'//public:test'),
		('acme/widgets',$1,9,'head-nine','','check_not_proven',41,'c-exact')`, id)
	for _, tc := range []struct{ login, check string }{
		{"bob", "c-exact"},
		{"alice", ""},
	} {
		t.Run(tc.login, func(t *testing.T) {
			report := botDayJSON(t, handler, "staging", tc.login, "repo=Acme/Widgets&day=2026-12-07")
			left := report["stagings"].([]any)[0].(map[string]any)["left"].([]any)
			own, check := left[0].(map[string]any), left[1].(map[string]any)
			if own["test"] != "//public:test" || check["test"] != tc.check {
				t.Fatalf("departures = %+v; want #8's test for every reader and #9's check %q", left, tc.check)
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

func TestMergeBotStagingRefusesInvalidReads(t *testing.T) {
	t.Parallel()
	const route = "/api/v2/merge-bot/staging?"
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{NoMergeBot: true})
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, route+"repo=acme/widgets&day=2026-12-07", nil, "alice"), http.StatusNotFound, "FEATURE_OFF")
	handler, _ = testserver.NewTestHandlerWithStore(t)
	for _, bad := range []struct {
		query, login, code string
		status             int
	}{
		{"repo=acme/widgets&day=no-date", "", "NO_IDENTITY", 401},
		{"repo=acme/widgets&day=no-date", "alice", "INVALID_QUERY", 400},
		{"repo=acme&day=2026-12-07", "alice", "INVALID_REPOSITORY", 400},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, route+bad.query, nil, bad.login), bad.status, bad.code)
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

// stagingPushEnds renders each push of a staging in a staging day's JSON answer as its number and
// its members completed_at, timed_out and cancel, with "absent" for a member the answer leaves out,
// so a null and an empty list read differently from a missing member.
func stagingPushEnds(t *testing.T, staging any) string {
	t.Helper()
	row, _ := staging.(map[string]any)
	pushes, _ := row["pushes"].([]any)
	ends := make([]map[string]any, 0, len(pushes))
	for _, item := range pushes {
		push, _ := item.(map[string]any)
		end := map[string]any{"n": push["n"]}
		for _, member := range []string{"completed_at", "timed_out", "cancel"} {
			value, present := push[member]
			if !present {
				value = "absent"
			}
			end[member] = value
		}
		ends = append(ends, end)
	}
	return stagingJSONText(t, ends)
}

func stagingJSONText(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// Each push gives the database time at which the bot first saw its run end (completed_at), the
// jobs of a stored timeout (timed_out), and its stored lost work (cancel): the reason of the push
// after it, the pull requests its departures name, and each lost work with its run and the time
// the bot stored it, ordered by work. The reason and the names are as stored: lost work that an
// earlier build stored has a null reason and null names (not known), and lost work stored with no
// names has an empty list (names none). A push with no lost work has a null cancel, and a push
// with no stored timeout an empty timed_out.
func TestMergeBotStagingRouteAnswersEachPushsEndAndItsLostWork(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 9, Head: "head-nine"}}
	cancelled := stagingDayRow(t, db, "acme/widgets", day, members)
	passed := stagingDayRow(t, db, "acme/widgets", day.Add(time.Hour), members)
	apitest.SeedExec(t, db, "pushes", `insert into merge_bot_staging_pushes
		(repo,staging,n,ref,reason,intended_at,sent_at,run,completed_at,timed_out,cancel_reason,cancel_named_pull_requests) values
		('acme/widgets',$1,1,'automation/merge-bot/c/1','first',$3,$3,41,null,null,null,null),
		('acme/widgets',$1,2,'automation/merge-bot/c/2','outside_cancel',$3,$3,42,null,null,'runs_again','{9}'),
		('acme/widgets',$1,3,'automation/merge-bot/c/3','runs_again',$3,$3,43,$3::timestamptz + interval '20 minutes','{"build (linux)","test (slow)"}',null,null),
		('acme/widgets',$1,4,'automation/merge-bot/c/4','outside_cancel',$3,$3,44,null,null,'outside_cancel','{}'),
		('acme/widgets',$2,1,'automation/merge-bot/p/1','first',$4,$4,51,$4::timestamptz + interval '5 minutes',null,null,null)`,
		cancelled, passed, day.Add(time.Minute), day.Add(time.Hour+time.Minute))
	apitest.SeedExec(t, db, "lost work", `insert into merge_bot_staging_cancels (repo,staging,n,run,work,observed_at) values
		('acme/widgets',$1,1,41,'z-work',$2),('acme/widgets',$1,1,41,'a-work',$2),
		('acme/widgets',$1,2,42,'z-work',$2::timestamptz + interval '8 minutes'),('acme/widgets',$1,2,42,'a-work',$2::timestamptz + interval '9 minutes'),
		('acme/widgets',$1,4,44,'a-work',$2::timestamptz + interval '30 minutes')`,
		cancelled, day.Add(2*time.Minute))
	report := botDayJSON(t, handler, "staging", "alice", "repo=acme/widgets&day=2026-12-07")
	stagings, _ := report["stagings"].([]any)
	if len(stagings) != 2 {
		t.Fatalf("staging day = %v; want the cancelled and the passed staging", report)
	}
	lost := func(work string, run int, at string) map[string]any {
		return map[string]any{"work": work, "run": run, "observed_at": at}
	}
	for i, tc := range []struct {
		name string
		want []map[string]any
	}{
		{"the cancelled staging", []map[string]any{
			{"n": 1, "completed_at": nil, "timed_out": []string{}, "cancel": map[string]any{"reason": nil, "named": nil,
				"works": []map[string]any{lost("a-work", 41, "2026-12-07T00:02:00Z"), lost("z-work", 41, "2026-12-07T00:02:00Z")}}},
			{"n": 2, "completed_at": nil, "timed_out": []string{}, "cancel": map[string]any{"reason": "runs_again", "named": []int{9},
				"works": []map[string]any{lost("a-work", 42, "2026-12-07T00:11:00Z"), lost("z-work", 42, "2026-12-07T00:10:00Z")}}},
			{"n": 3, "completed_at": "2026-12-07T00:21:00Z", "timed_out": []string{"build (linux)", "test (slow)"}, "cancel": nil},
			{"n": 4, "completed_at": nil, "timed_out": []string{}, "cancel": map[string]any{"reason": "outside_cancel", "named": []int{},
				"works": []map[string]any{lost("a-work", 44, "2026-12-07T00:32:00Z")}}},
		}},
		{"the passed staging", []map[string]any{
			{"n": 1, "completed_at": "2026-12-07T01:06:00Z", "timed_out": []string{}, "cancel": nil},
		}},
	} {
		if got, want := stagingPushEnds(t, stagings[i]), stagingJSONText(t, tc.want); got != want {
			t.Errorf("the pushes of %s end as\n%s\nwant\n%s", tc.name, got, want)
		}
	}
	row, _ := stagings[0].(map[string]any)
	if got, want := stagingJSONText(t, row["cancels"]), `[{"count":3,"work":"a-work"},{"count":2,"work":"z-work"}]`; got != want {
		t.Errorf("the cancelled staging's cancels = %s; want the count of each work over its pushes, %s", got, want)
	}
}

// A staging that holds a pull request the viewer does not see answers no work or job name, as its
// staging-level cancels answer none: each lost work of a push and each job of its timeout keep
// their place with an empty name, and the times, runs, reason and pull request numbers stay.
func TestMergeBotStagingRouteBlanksThePushWorkNamesOfABatchWithAnUnseenMember(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	apitest.SeedExec(t, db, "private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{{Number: 7, Head: "head-seven",
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", BoardRank: "a0"}}})
	apitest.SeedExec(t, db, "pushes", `insert into merge_bot_staging_pushes
		(repo,staging,n,ref,reason,intended_at,sent_at,run,completed_at,timed_out,cancel_reason,cancel_named_pull_requests) values
		('acme/widgets',$1,1,'automation/merge-bot/x/1','first',$2,$2,41,null,null,'runs_again','{7}'),
		('acme/widgets',$1,2,'automation/merge-bot/x/2','runs_again',$2,$2,42,$2::timestamptz + interval '20 minutes','{"test (//private:slow)"}',null,null)`,
		id, day.Add(time.Minute))
	apitest.SeedExec(t, db, "lost work", `insert into merge_bot_staging_cancels (repo,staging,n,run,work,observed_at) values
		('acme/widgets',$1,1,41,'test (//private:a)',$2)`, id, day.Add(2*time.Minute))
	for _, tc := range []struct{ login, work, job string }{
		{"alice", "test (//private:a)", "test (//private:slow)"},
		{"bob", "", ""},
	} {
		t.Run(tc.login, func(t *testing.T) {
			report := botDayJSON(t, handler, "staging", tc.login, "repo=acme/widgets&day=2026-12-07")
			stagings, _ := report["stagings"].([]any)
			if len(stagings) != 1 {
				t.Fatalf("staging day = %v; want one staging", report)
			}
			want := stagingJSONText(t, []map[string]any{
				{"n": 1, "completed_at": nil, "timed_out": []string{}, "cancel": map[string]any{"reason": "runs_again", "named": []int{7},
					"works": []map[string]any{{"work": tc.work, "run": 41, "observed_at": "2026-12-07T00:02:00Z"}}}},
				{"n": 2, "completed_at": "2026-12-07T00:21:00Z", "timed_out": []string{tc.job}, "cancel": nil},
			})
			if got := stagingPushEnds(t, stagings[0]); got != want {
				t.Errorf("the pushes end as\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// Each staging gives tested_at, the database time at which the bot stored a passed verdict
// (merge_bot_stagings.tested_at), as it is stored: null for a staging that did not pass, and null
// for a passed staging that an earlier build ended without that time, not its end.
func TestMergeBotStagingRouteAnswersWhenEachStagingsTestPassed(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 9, Head: "head-nine"}}
	passed := stagingDayRow(t, db, "acme/widgets", day, members)
	failed := stagingDayRow(t, db, "acme/widgets", day.Add(time.Hour), members)
	older := stagingDayRow(t, db, "acme/widgets", day.Add(2*time.Hour), members)
	apitest.SeedExec(t, db, "verdicts", `update merge_bot_stagings set
		verdict=case when id=$1 or id=$3 then 'passed' else 'leaves' end,
		tested_at=case when id=$1 then started_at + interval '50 minutes' end
		where id in ($1,$2,$3)`, passed, failed, older)
	report := botDayJSON(t, handler, "staging", "alice", "repo=acme/widgets&day=2026-12-07")
	stagings, _ := report["stagings"].([]any)
	got := make([]map[string]any, 0, len(stagings))
	for _, item := range stagings {
		row, _ := item.(map[string]any)
		tested, present := row["tested_at"]
		if !present {
			tested = "absent"
		}
		got = append(got, map[string]any{"verdict": row["verdict"], "tested_at": tested})
	}
	want := []map[string]any{
		{"verdict": "passed", "tested_at": "2026-12-07T00:50:00Z"},
		{"verdict": "leaves", "tested_at": nil},
		{"verdict": "passed", "tested_at": nil},
	}
	if got, want := stagingJSONText(t, got), stagingJSONText(t, want); got != want {
		t.Errorf("the stagings of the day give\n%s\nwant\n%s", got, want)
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
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07&by=bogus", nil, "alice"), http.StatusBadRequest, "INVALID_QUERY")
}

// by=built reads the stagings whose build was recorded on the day, whatever day they started and
// whether or not they ended, each with its departures: a staging that started the day before and
// left a member out at a build after midnight is there with that departure, and its layer above
// gives the layer below as its test.
func TestMergeBotStagingByBuiltReadsTheStagingsBuiltOnTheDay(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 9, Head: "head-nine"}}
	overnight := stagingDayRow(t, db, "acme/widgets", day.Add(-time.Minute), members)
	unbuilt := stagingDayRow(t, db, "acme/widgets", day.Add(time.Hour), members)
	nextDay := stagingDayRow(t, db, "acme/widgets", day.Add(23*time.Hour+59*time.Minute), members)
	apitest.SeedExec(t, db, "the builds", `update merge_bot_stagings set ended_at=case id when $1 then null else ended_at end,
		verdict=case id when $1 then null else verdict end,
		built_at=case id when $1 then $4::timestamptz + interval '30 seconds' when $3 then $4::timestamptz + interval '1 day 30 seconds' end
		where id in ($1,$2,$3)`, overnight, unbuilt, nextDay, day)
	apitest.SeedExec(t, db, "the build's departures", `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,named_pull_requests,files)
		values ('acme/widgets',$1,7,'head-seven','','conflict',0,'','{}','{file.go}'),
			('acme/widgets',$1,8,'head-eight','','layer_below_left',0,'','{7}',null)`, overnight)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/staging?repo=acme/widgets&day=2026-12-07&by=built", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("by=built = %d %s", response.Code, response.Body.String())
	}
	var report delivery.MergeBotStagingsV2ForTest
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Stagings) != 1 || report.Stagings[0].ID != overnight.String() {
		t.Fatalf("by=built = %+v; want only the staging that started the day before and was built this day, %s", report.Stagings, overnight)
	}
	want := []delivery.MergeBotStagingLeftV2ForTest{{Number: 7, Head: "head-seven", Reason: "conflict", Test: "file.go"}, {Number: 8, Head: "head-eight", Reason: "layer_below_left", Test: "#7"}}
	if !slices.Equal(report.Stagings[0].Left, want) {
		t.Fatalf("by=built departures = %+v; want %+v", report.Stagings[0].Left, want)
	}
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
