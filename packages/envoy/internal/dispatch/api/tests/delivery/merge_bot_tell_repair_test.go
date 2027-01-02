//go:build testhooks

package delivery_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// repairStagingCommit is the staging commit of each staging that recordRepairStaging records.
const repairStagingCommit = "5afe0000000000000000000000000000c0ffee01"

// repairDelivery is one delivery of a merge bot comment: the target of its mention and the mode
// of its delivery intent.
type repairDelivery struct{ Target, Mode string }

// holdIssueRole stores session as a daemon-proven holder of role on issue, as the Legion daemon
// publishes a live claim.
func holdIssueRole(t *testing.T, database *store.Store, issue, role, session string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issue_role_session_holders (issue_key, role, session, daemon_proven) values ($1, $2, $3, true)`,
		issue, role, session); err != nil {
		t.Fatalf("hold %s of %s by %s: %v", role, issue, session, err)
	}
}

// recordRepairStaging records a group in mode and a staging of it whose commit is
// repairStagingCommit, and answers the departure of pull request number of repo at head, with
// issue and reason, as the bot tells it.
func recordRepairStaging(t *testing.T, database *store.Store, mode, repo string, number int, head, issue, reason string) mergebot.StagingLeft {
	t.Helper()
	ctx := t.Context()
	group, staging := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	if _, err := database.Pool.Exec(ctx, `
		insert into merge_bot_groups (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode)
		values ($1, $2, now(), $3, 'base', '[]', 4, '[]', $4)`,
		repo, group, storetest.Judgement(t, database.Pool, time.Now()), mode); err != nil {
		t.Fatalf("record the %s group: %v", mode, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, tree, commits, started_at, ended_at, verdict)
		values ($1, $2, $3, 'base', '[]', $4, 'tree', '[]', now(), now(), 'leaves')`,
		repo, staging, group, repairStagingCommit); err != nil {
		t.Fatalf("record the staging: %v", err)
	}
	return mergebot.StagingLeft{Repo: repo, Staging: staging, Number: number, Head: head, IssueKey: issue, Reason: reason, Run: 402, Test: "//pkg:x_test"}
}

// tellOnce tells left and requires the tell to be new where fresh is set, and a repeat otherwise.
func tellOnce(t *testing.T, teller *delivery.MergeBotTeller, left mergebot.StagingLeft, fresh bool) {
	t.Helper()
	if told, err := teller.Tell(t.Context(), left); err != nil || told != fresh {
		t.Fatalf("Tell of #%d at %s in %s = %t, %v; want %t", left.Number, left.Head, left.Staging, told, err, fresh)
	}
}

// tellComment answers the id and body of the merge bot's one comment about left's staging and head.
func tellComment(t *testing.T, database *store.Store, left mergebot.StagingLeft) (string, string) {
	t.Helper()
	var id, body, kind, actor string
	if err := database.Pool.QueryRow(t.Context(), `
		select c.id::text, c.body, c.author->>'kind', c.author->>'id'
		from merge_bot_tells t join comments c on c.id::text = t.comment_id
		where t.repo = $1 and t.number = $2 and t.head = $3 and t.staging = $4`,
		left.Repo, left.Number, left.Head, left.Staging).Scan(&id, &body, &kind, &actor); err != nil {
		t.Fatalf("read the comment of #%d at %s in %s: %v", left.Number, left.Head, left.Staging, err)
	}
	if kind != "system" || actor != "merge-bot" {
		t.Fatalf("comment %s is written by %s/%s, want system/merge-bot", id, kind, actor)
	}
	return id, body
}

// repairDeliveries answers each delivery of comment: a mention of it with its pending delivery
// attempt and its delivery intent.
func repairDeliveries(t *testing.T, database *store.Store, comment string) []repairDelivery {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select m.target, i.delivery
		from comment_mentions m
		join comment_deliveries d on d.comment_id = m.comment_id and d.target = m.target and d.attempt = 1
		join delivery_intents i on i.post_kind = 'comment' and i.post_id = m.comment_id and i.target = m.target and i.attempt = 1
		where m.comment_id = $1::uuid
		order by m.target`, comment)
	if err != nil {
		t.Fatal(err)
	}
	deliveries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[repairDelivery])
	if err != nil {
		t.Fatal(err)
	}
	var loose int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from comment_mentions where comment_id = $1::uuid) +
		       (select count(*) from comment_deliveries where comment_id = $1::uuid) +
		       (select count(*) from delivery_intents where post_id = $1::uuid)`, comment).Scan(&loose); err != nil {
		t.Fatal(err)
	}
	if loose != 3*len(deliveries) {
		t.Fatalf("comment %s has %d mention, attempt and intent rows, want three for each of its %d deliveries", comment, loose, len(deliveries))
	}
	return deliveries
}

func requireRepairDeliveries(t *testing.T, got []repairDelivery, want ...repairDelivery) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("the comment's deliveries = %+v, want %+v", got, want)
	}
}

func TestMergeBotTellsTheMergerOfTheIssueThatItsPullRequestFailedOnce(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	_, pass := f.StartOn(t, "work", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	pass()
	merger := f.Worker(t, "session-merger")
	holdIssueRole(t, f.Database, f.Issue.Key, "merger", merger.Token)
	teller := delivery.NewMergeBotTeller(*api.ServerDepsForTest(f.Served))
	left := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
	tellOnce(t, teller, left, true)
	comment, body := tellComment(t, f.Database, left)
	if !strings.Contains(body, "\nStaging commit: "+repairStagingCommit+"\n") {
		t.Errorf("the comment does not name the staging commit %s:\n%s", repairStagingCommit, body)
	}
	requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment), repairDelivery{"session:" + merger.Token, "steer"})

	// The merge bot is a system author: Envoy takes its comment for the merger's session.
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		merger.Token: {Title: "merger", Capabilities: []string{"steer"}},
	}, nil)
	listened := apitest.NewListenerLog(t, listener.Url)
	deps := *api.ServerDepsForTest(f.Served)
	deps.Envoy = envoy.New(listened.Url, envoy.WithTimeout(apitest.PastAnyRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listened.Url)))
	requireRelayed(t, testserver.DirectServer(deps), comment)
	if intent := testserver.IntentOfPost(t, f.Database, comment); intent.State != model.IntentSent {
		t.Fatalf("the delivery of the merge bot's comment ended as %+v, want %s", intent, model.IntentSent)
	}
	var sentTo []string
	for _, request := range listened.Since(0) {
		if request.Path == "/v1/messages/send" {
			sentTo = append(sentTo, request.Session)
		}
	}
	if !slices.Equal(sentTo, []string{merger.Token}) {
		t.Fatalf("Envoy took sends for %v, want one for the merger %s", sentTo, merger.Token)
	}

	tellOnce(t, teller, left, false)
	var comments, intents int
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select (select count(*) from comments where author->>'id' = 'merge-bot'),
		       (select count(*) from delivery_intents i join comments c on c.id = i.post_id where c.author->>'id' = 'merge-bot')`).
		Scan(&comments, &intents); err != nil || comments != 1 || intents != 1 {
		t.Fatalf("after a second tell of the same staging and head: %d comments and %d delivery intents (%v), want one of each", comments, intents, err)
	}
}

func TestMergeBotTellsTheSessionThatReportedTheHeadWhereNoMergerHoldsTheIssue(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	_, pass := f.StartOn(t, "work", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	pass()
	holdIssueRole(t, f.Database, f.Issue.Key, "architect", f.Worker(t, "session-architect").Token)
	teller := delivery.NewMergeBotTeller(*api.ServerDepsForTest(f.Served))

	unreported := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, f.Issue.Key, mergebot.LeftOwnFailure)
	tellOnce(t, teller, unreported, true)
	comment, _ := tellComment(t, f.Database, unreported)
	requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment))

	reported := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
	tellOnce(t, teller, reported, true)
	comment, _ = tellComment(t, f.Database, reported)
	requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment), repairDelivery{"session:session-work", "steer"})
}

func TestMergeBotTellsASessionOnlyOfADepartureThatItsAgentRepairs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason string
		unknowns     int
		repairs      bool
	}{
		{"own_failure", mergebot.LeftOwnFailure, 0, true},
		{"failed_alone", mergebot.LeftFailedAlone, 0, true},
		{"check_not_proven", mergebot.LeftCheckNotProven, 0, true},
		{"conflict", mergebot.LeftConflict, 0, true},
		{"stale_stack", mergebot.LeftStaleStack, 0, true},
		{"unknown_held", mergebot.LeftUnknown, 3, true},
		{"unknown_tested_again", mergebot.LeftUnknown, 1, false},
		{"not_ready", mergebot.LeftNotReady, 0, false},
		{"cancelled_three_times", mergebot.LeftCancelledThrice, 0, false},
		{"stalled", mergebot.LeftStalled, 0, false},
		{"layer_below_left", mergebot.LeftLayerBelow, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newTellerCase(t, mergebot.ModeLand)
			holdIssueRole(t, database, left.IssueKey, "merger", "session-merger")
			left.Reason, left.UnknownCount, left.Run = tc.reason, tc.unknowns, 402
			tellOnce(t, teller, left, true)
			comment, _ := tellComment(t, database, left)
			var want []repairDelivery
			if tc.repairs {
				want = append(want, repairDelivery{"session:session-merger", "steer"})
			}
			requireRepairDeliveries(t, repairDeliveries(t, database, comment), want...)
		})
	}
}

func TestMergeBotTellsNoSessionInStageMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode string
		want []repairDelivery
	}{
		{mergebot.ModeLand, []repairDelivery{{"session:session-merger", "steer"}}},
		{mergebot.ModeStage, nil},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newTellerCase(t, tc.mode)
			holdIssueRole(t, database, left.IssueKey, "merger", "session-merger")
			left.Reason, left.Run = mergebot.LeftOwnFailure, 402
			tellOnce(t, teller, left, true)
			comment, body := tellComment(t, database, left)
			if strings.Contains(body, "The merge bot is in stage mode:") != (tc.mode == mergebot.ModeStage) {
				t.Fatalf("the %s comment misstates the mode:\n%s", tc.mode, body)
			}
			requireRepairDeliveries(t, repairDeliveries(t, database, comment), tc.want...)
		})
	}
}
