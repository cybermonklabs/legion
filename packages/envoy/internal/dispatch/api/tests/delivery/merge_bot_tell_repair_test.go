//go:build testhooks

package delivery_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	dispatchdelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const repairStagingCommit = "5afe0000000000000000000000000000c0ffee01"

type repairDelivery struct{ Target, Mode string }

func holdIssueRole(t *testing.T, database *store.Store, issue, role, session string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issue_role_session_holders (issue_key, role, session, daemon_proven) values ($1, $2, $3, true)`,
		issue, role, session); err != nil {
		t.Fatalf("hold %s of %s by %s: %v", role, issue, session, err)
	}
}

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

func tellOnce(t *testing.T, teller *delivery.MergeBotTeller, left mergebot.StagingLeft, fresh bool) {
	t.Helper()
	if told, err := teller.Tell(t.Context(), left); err != nil || told != fresh {
		t.Fatalf("Tell of #%d at %s in %s = %t, %v; want %t", left.Number, left.Head, left.Staging, told, err, fresh)
	}
}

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

func tellHeldCase(t *testing.T, mode, reason string, unknowns int) (string, []repairDelivery) {
	t.Helper()
	teller, database, left := newTellerCase(t, mode)
	holdIssueRole(t, database, left.IssueKey, "merger", "session-merger")
	left.Reason, left.UnknownCount, left.Run = reason, unknowns, 402
	tellOnce(t, teller, left, true)
	comment, body := tellComment(t, database, left)
	return body, repairDeliveries(t, database, comment)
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
	if !strings.Contains(body, ".\nStaging commit: "+repairStagingCommit+"\nRun: ") || !strings.Contains(body, "\nReason: ") {
		t.Errorf("the comment does not name the staging commit %s between its reason and its run:\n%s", repairStagingCommit, body)
	}
	for _, instruction := range []string{
		"For session " + merger.Token + ", the agent of this pull request: repair the change and push a new head.",
		"If the change did not cause this, tell the issue's architect.",
		"Do not close the pull request, make it a draft, or end your task for it.",
	} {
		if !strings.Contains(body, instruction) {
			t.Errorf("the delivered comment lacks %q:\n%s", instruction, body)
		}
	}
	requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment), repairDelivery{"session:" + merger.Token, "steer"})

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
			if !strings.Contains(request.Message, repairStagingCommit) {
				t.Errorf("Envoy send omits staging commit %s: %q", repairStagingCommit, request.Message)
			}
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
	if _, err := f.Database.Pool.Exec(t.Context(), `
		with project as (
			update projects set proven_sessions = true
			where key = (select project_key from issues where key = $1)
		)
		insert into issue_role_session_holders (issue_key, role, session, daemon_proven)
		values ($1, 'merger', 'session-unproven', false)`, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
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

func TestMergeBotTellsTheProducerWhenTheRecordedMergersLaunchEnded(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "other", "role": "implementer"})
	_, pass := f.StartOn(t, "work", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	pass()
	merger := f.Worker(t, "session-merger")
	attempt := f.Take(t, "other", f.Team)
	f.Confirm(t, attempt, f.Team, merger)
	holdIssueRole(t, f.Database, f.Issue.Key, "merger", merger.Token)
	teller := delivery.NewMergeBotTeller(*api.ServerDepsForTest(f.Served))

	check := func(session string) {
		t.Helper()
		left := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
		tellOnce(t, teller, left, true)
		comment, _ := tellComment(t, f.Database, left)
		requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment), repairDelivery{"session:" + session, "steer"})
	}
	check(merger.Token)
	ended, err := f.Database.Pool.Exec(t.Context(), `
		update workflow_run_launches set ended_at = now()
		where issue_key = $1 and run_id = $2 and session = $3 and ended_at is null and not retired`,
		f.Issue.Key, attempt, merger.Token)
	if err != nil || ended.RowsAffected() != 1 {
		t.Fatalf("record the merger's launch ending: %s, %v", ended, err)
	}
	check("session-work")
}

func TestMergeBotTellsTheHeadReporterAfterARepositoryRename(t *testing.T) {
	t.Parallel()
	const original, renamed, number, head = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull, apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	attempt, pass := f.StartOn(t, "work", original, number, head)
	pass()
	repoID, pullID := apitest.TestPullIDs(original, number)
	now := time.Now()
	if err := dispatchdelivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, dispatchdelivery.PullRequestHead{
		Repo: renamed, Number: number, HeadSHA: head, HeadRef: "legion/work", BaseRef: "main", State: "open",
		PullRepositoryID: repoID, PullRequestID: pullID, VerifiedHeadRepository: renamed,
		EventAt: &now, CheckedAt: &now, FromEvent: true,
		IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	producer := workflow.Attempt(attempt)
	if producer == nil {
		t.Fatalf("control: the workflow does not hold the producer attempt %s", attempt)
	}
	result := workflowstore.ResultPullRequest(producer)
	current := workflow.Pull(renamed, number)
	if result == nil || result.Repository != original || current == nil || current.RepositoryID != repoID || current.PullID != pullID {
		t.Fatalf("control: the producer reported %+v and the renamed pull is %+v", result, current)
	}
	teller := delivery.NewMergeBotTeller(*api.ServerDepsForTest(f.Served))
	left := recordRepairStaging(t, f.Database, mergebot.ModeLand, renamed, number, head, f.Issue.Key, mergebot.LeftOwnFailure)
	tellOnce(t, teller, left, true)
	comment, _ := tellComment(t, f.Database, left)
	requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment), repairDelivery{"session:session-work", "steer"})
}

func TestMergeBotTellsAnIssueWithoutAReportOfItsHead(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCase(t, mergebot.ModeLand)
	left.Reason = mergebot.LeftOwnFailure
	if _, err := database.Pool.Exec(t.Context(), `
		with opened as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"opening_github_reference":42}', false)
			returning issue_key, seq
		)
		update issues i set last_seq = opened.seq from opened where i.key = opened.issue_key`, left.IssueKey); err != nil {
		t.Fatal(err)
	}
	if _, err := workflowstore.ReadTaskWorkflow(t.Context(), database.Pool, left.IssueKey); err == nil || !strings.Contains(err.Error(), "opening_github_reference") {
		t.Fatalf("control: reading the irrelevant workflow facts returned %v, want an invalid opening reference", err)
	}
	tellOnce(t, teller, left, true)
	comment, body := tellComment(t, database, left)
	requireRepairDeliveries(t, repairDeliveries(t, database, comment))
	if strings.Contains(body, "Staging commit:") {
		t.Fatalf("the staging has a null SHA, but the comment contains a staging commit:\n%s", body)
	}
}

func TestMergeBotTellsCanRetryAfterAnIntentWriteRollsBack(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCase(t, mergebot.ModeLand)
	left.Reason = mergebot.LeftOwnFailure
	holdIssueRole(t, database, left.IssueKey, "merger", "session-merger")
	if _, err := database.Pool.Exec(t.Context(), `alter table delivery_intents add constraint planted_tell_intent_failure check (false) not valid`); err != nil {
		t.Fatal(err)
	}
	if told, err := teller.Tell(t.Context(), left); told || err == nil || !strings.Contains(err.Error(), "planted_tell_intent_failure") {
		t.Fatalf("Tell with an intent write refused = %t, %v", told, err)
	}
	if n := apitest.CountRows(t, database, `select (select count(*) from merge_bot_tells) +
		(select count(*) from comments) + (select count(*) from events where type = 'comment.created') +
		(select count(*) from comment_mentions) + (select count(*) from comment_deliveries) +
		(select count(*) from delivery_intents)`); n != 0 {
		t.Fatalf("the refused intent left %d rows after rollback, want zero", n)
	}
	if _, err := database.Pool.Exec(t.Context(), `alter table delivery_intents drop constraint planted_tell_intent_failure`); err != nil {
		t.Fatal(err)
	}
	tellOnce(t, teller, left, true)
	tellOnce(t, teller, left, false)
	comment, _ := tellComment(t, database, left)
	requireRepairDeliveries(t, repairDeliveries(t, database, comment), repairDelivery{"session:session-merger", "steer"})
}

func TestMergeBotTellsTheNewestProducerOfTheHead(t *testing.T) {
	t.Parallel()
	firstStart := time.Unix(1, 0)
	secondStart := firstStart.Add(time.Second)
	newAttempt := func(id, role string, started time.Time) report.TaskAttempt {
		return report.TaskAttempt{
			ID: id, Definition: report.AttemptPlanTask{Role: role}, StartedAt: &started,
			Report: &report.Receipt{Facts: report.Facts{
				Commit: apitest.TaskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			}},
		}
	}
	var workflow workflowstore.TaskWorkflow
	workflow.Attempts = []report.TaskAttempt{
		newAttempt("old-producer", "implementer", firstStart),
		newAttempt("new-producer", "implementer", secondStart),
		newAttempt("reviewer", "reviewer", secondStart.Add(time.Second)),
	}
	if got := workflow.HeadReporter(apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead); got == nil || got.ID != "new-producer" {
		t.Fatalf("the head's reporter = %+v, want the newest producer", got)
	}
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
			_, deliveries := tellHeldCase(t, mergebot.ModeLand, tc.reason, tc.unknowns)
			var want []repairDelivery
			if tc.repairs {
				want = append(want, repairDelivery{"session:session-merger", "steer"})
			}
			requireRepairDeliveries(t, deliveries, want...)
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
			body, deliveries := tellHeldCase(t, tc.mode, mergebot.LeftOwnFailure, 0)
			if strings.Contains(body, "The merge bot is in stage mode:") != (tc.mode == mergebot.ModeStage) ||
				strings.Contains(body, "For session session-merger") != (tc.mode == mergebot.ModeLand) {
				t.Fatalf("the %s comment misstates the mode or its recipient:\n%s", tc.mode, body)
			}
			requireRepairDeliveries(t, deliveries, tc.want...)
		})
	}
}
