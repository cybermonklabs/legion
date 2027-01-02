//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"net/http"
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
		insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, tree, commits, started_at, ended_at,
		                                started_mode, ended_mode, verdict)
		values ($1, $2, $3, 'base', '[]', $4, 'tree', '[]', now(), now(), $5, $5, 'leaves')`,
		repo, staging, group, repairStagingCommit, mode); err != nil {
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

func newReporterCase(t *testing.T) (testserver.TaskSettlementFixture, *delivery.MergeBotTeller, string) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	attempt, pass := f.StartOn(t, "work", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
	pass()
	return f, delivery.NewMergeBotTeller(*api.ServerDepsForTest(f.Served)), attempt
}

func tellRepairCase(t *testing.T, f testserver.TaskSettlementFixture, teller *delivery.MergeBotTeller, left mergebot.StagingLeft) (string, []repairDelivery) {
	t.Helper()
	tellOnce(t, teller, left, true)
	comment, body := tellComment(t, f.Database, left)
	return body, repairDeliveries(t, f.Database, comment)
}

func endLaunches(t *testing.T, database *store.Store, issue, run, session string) {
	t.Helper()
	ended, err := database.Pool.Exec(t.Context(), `
		update workflow_run_launches set ended_at = now()
		where issue_key = $1 and ($2 = '' or run_id::text = $2) and session = $3 and ended_at is null and not retired`,
		issue, run, session)
	if err != nil || ended.RowsAffected() != 1 {
		t.Fatalf("record the end of the launch of %s: %s, %v", session, ended, err)
	}
}

const secondRepairPull = 71

type repairMergers struct {
	testserver.TaskSettlementFixture
	teller       *delivery.MergeBotTeller
	implementers map[string]string
	works        map[string]string
	mergers      map[string]string
}

func newRepairMergers(t *testing.T) repairMergers {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	review := func(id string) map[string]any {
		return map[string]any{"id": id + "-review", "role": "reviewer", "attests": []string{id}}
	}
	rig.SetPlan(t, map[string]any{"id": "first", "role": "implementer", "merges": true}, review("first"),
		map[string]any{"id": "second", "role": "implementer", "merges": true}, review("second"))
	rig.ServeTaskPullIdentity(apitest.SettlementRepo, secondRepairPull)
	type pullAt struct {
		number int
		head   string
	}
	pulls := map[string]pullAt{"first": {apitest.SettlementPull, apitest.TaskWorkflowHead}, "second": {secondRepairPull, apitest.TaskWorkflowHead}}
	for _, pull := range pulls {
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, pull.number, pull.head, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull.number)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	launch := func(attempt string, worker testserver.TourCaller, task string) string {
		t.Helper()
		binding := uuid.NewString()
		apitest.WantStatus(t, "launch "+attempt+" on the pull request of "+task, f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "pull_request": pulls[task].number, "revision": pulls[task].head,
			"readiness_revision": f.LaunchRevision(t, attempt),
		}), http.StatusOK)
		return binding
	}
	reviewer := f.Worker(t, "session-reviewer")
	c := repairMergers{TaskSettlementFixture: f, teller: delivery.NewMergeBotTeller(*api.ServerDepsForTest(f.Served)),
		implementers: map[string]string{}, works: map[string]string{}, mergers: map[string]string{}}
	for _, task := range []string{"first", "second"} {
		implementer := f.Worker(t, "session-implementer-"+task)
		work := f.Take(t, task, f.Team)
		f.ReportFor(t, work, launch(work, implementer, task), implementer,
			report.Facts{Summary: "Work is ready", Commit: pulls[task].head, Body: "{}"})
		c.implementers[task] = implementer.Token
		check := f.Take(t, task+"-review", f.Team)
		f.ReportFor(t, check, launch(check, reviewer, task), reviewer,
			report.Facts{Summary: "Independent review", Verdict: "pass", Commit: pulls[task].head, Body: "{}"})
		c.works[task] = work
	}
	for _, slot := range f.Workflow(t).Tasks {
		if slot.Role != "merger" || !slot.Ready {
			continue
		}
		attempt := testserver.TakeGeneratedRolesTask(t, f, slot)
		inputs := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Inputs
		for task, work := range c.works {
			if slices.ContainsFunc(inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == work }) {
				merger := f.Worker(t, "session-merger-"+task)
				launch(attempt, merger, task)
				c.mergers[task] = merger.Token
			}
		}
	}
	if len(c.mergers) != 2 {
		t.Fatalf("control: the generated mergers launched for %v, want one for each pull request", c.mergers)
	}
	return c
}

func TestMergeBotTellsTheMergerOfThePullRequestThatFailedOnce(t *testing.T) {
	t.Parallel()
	c := newRepairMergers(t)
	merger := c.mergers["second"]
	holdIssueRole(t, c.Database, c.Issue.Key, "merger", merger)
	holdIssueRole(t, c.Database, c.Issue.Key, "merger", c.mergers["first"])
	left := recordRepairStaging(t, c.Database, mergebot.ModeLand, apitest.SettlementRepo, secondRepairPull, apitest.TaskWorkflowHead, c.Issue.Key, mergebot.LeftOwnFailure)
	tellOnce(t, c.teller, left, true)
	comment, body := tellComment(t, c.Database, left)
	if !strings.Contains(body, ".\nStaging commit: "+repairStagingCommit+"\nRun: ") || !strings.Contains(body, "\nReason: ") {
		t.Errorf("the comment does not name the staging commit %s between its reason and its run:\n%s", repairStagingCommit, body)
	}
	for _, instruction := range []string{
		"For session " + merger + ", the agent of this pull request: repair the change and push a new head.",
		"If the change did not cause this, tell the issue's architect.",
		"Do not close the pull request, make it a draft, or end your task for it.",
	} {
		if !strings.Contains(body, instruction) {
			t.Errorf("the delivered comment lacks %q:\n%s", instruction, body)
		}
	}
	requireRepairDeliveries(t, repairDeliveries(t, c.Database, comment), repairDelivery{"session:" + merger, "steer"})

	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		merger: {Title: "merger", Capabilities: []string{"steer"}},
	}, nil)
	listened := apitest.NewListenerLog(t, listener.Url)
	deps := *api.ServerDepsForTest(c.Served)
	deps.Envoy = envoy.New(listened.Url, envoy.WithTimeout(apitest.PastAnyRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listened.Url)))
	requireRelayed(t, testserver.DirectServer(deps), comment)
	if intent := testserver.IntentOfPost(t, c.Database, comment); intent.State != model.IntentSent {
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
	if !slices.Equal(sentTo, []string{merger}) {
		t.Fatalf("Envoy took sends for %v, want one for the merger %s", sentTo, merger)
	}

	tellOnce(t, c.teller, left, false)
	var comments, intents int
	if err := c.Database.Pool.QueryRow(t.Context(), `
		select (select count(*) from comments where author->>'id' = 'merge-bot'),
		       (select count(*) from delivery_intents i join comments c on c.id = i.post_id where c.author->>'id' = 'merge-bot')`).
		Scan(&comments, &intents); err != nil || comments != 1 || intents != 1 {
		t.Fatalf("after a second tell of the same staging and head: %d comments and %d delivery intents (%v), want one of each", comments, intents, err)
	}

	first := recordRepairStaging(t, c.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, c.Issue.Key, mergebot.LeftOwnFailure)
	_, deliveries := tellRepairCase(t, c.TaskSettlementFixture, c.teller, first)
	requireRepairDeliveries(t, deliveries, repairDelivery{"session:" + c.mergers["first"], "steer"})
}

func TestMergeBotTellsTheReporterWhereThePullRequestsMergerCannotTakeIt(t *testing.T) {
	t.Parallel()
	c := newRepairMergers(t)
	merger := c.mergers["second"]
	tell := func(number int, want ...repairDelivery) {
		t.Helper()
		left := recordRepairStaging(t, c.Database, mergebot.ModeLand, apitest.SettlementRepo, number, apitest.TaskWorkflowHead, c.Issue.Key, mergebot.LeftOwnFailure)
		_, deliveries := tellRepairCase(t, c.TaskSettlementFixture, c.teller, left)
		requireRepairDeliveries(t, deliveries, want...)
	}
	tell(apitest.SettlementPull, repairDelivery{"session:" + c.implementers["first"], "steer"})
	tell(secondRepairPull, repairDelivery{"session:" + c.implementers["second"], "steer"})
	holdIssueRole(t, c.Database, c.Issue.Key, "merger", c.mergers["first"])
	if _, err := c.Database.Pool.Exec(t.Context(), `
		with project as (
			update projects set proven_sessions = true
			where key = (select project_key from issues where key = $1)
		)
		insert into issue_role_session_holders (issue_key, role, session, daemon_proven)
		values ($1, 'merger', $2, false)`, c.Issue.Key, merger); err != nil {
		t.Fatal(err)
	}
	check := func(want ...repairDelivery) {
		t.Helper()
		tell(secondRepairPull, want...)
	}
	check(repairDelivery{"session:" + c.implementers["second"], "steer"})
	if _, err := c.Database.Pool.Exec(t.Context(), `update issue_role_session_holders set daemon_proven = true
		where issue_key = $1 and role = 'merger' and session = $2`, c.Issue.Key, merger); err != nil {
		t.Fatal(err)
	}
	check(repairDelivery{"session:" + merger, "steer"})
	endLaunches(t, c.Database, c.Issue.Key, "", merger)
	check(repairDelivery{"session:" + c.implementers["second"], "steer"})
	endLaunches(t, c.Database, c.Issue.Key, c.works["second"], c.implementers["second"])
	check()
}

func TestMergeBotTellsTheSessionThatReportedTheHeadWhileItsLaunchLives(t *testing.T) {
	t.Parallel()
	f, teller, attempt := newReporterCase(t)
	holdIssueRole(t, f.Database, f.Issue.Key, "architect", f.Worker(t, "session-architect").Token)

	unreported := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, f.Issue.Key, mergebot.LeftOwnFailure)
	_, deliveries := tellRepairCase(t, f, teller, unreported)
	requireRepairDeliveries(t, deliveries)

	reported := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
	_, deliveries = tellRepairCase(t, f, teller, reported)
	requireRepairDeliveries(t, deliveries, repairDelivery{"session:session-work", "steer"})

	endLaunches(t, f.Database, f.Issue.Key, attempt, "session-work")
	ended := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
	_, deliveries = tellRepairCase(t, f, teller, ended)
	requireRepairDeliveries(t, deliveries)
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
	_, deliveries := tellRepairCase(t, f, teller, left)
	requireRepairDeliveries(t, deliveries, repairDelivery{"session:session-work", "steer"})
}

func TestMergeBotTellsNoReporterThatOnlyANameTiesToThePullRequest(t *testing.T) {
	t.Parallel()
	f, teller, attempt := newReporterCase(t)
	for _, statement := range []string{
		`update workflow_run_reports set pull_repository_id = null, pull_request_id = null, pull_identity_checked = false
		 where issue_key = $1 and run_id = $2::uuid`,
		`update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
		 where issue_key = $1 and run_id = $2::uuid`,
	} {
		if _, err := f.Database.Pool.Exec(t.Context(), statement, f.Issue.Key, attempt); err != nil {
			t.Fatal(err)
		}
	}
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	current := workflow.Pull(apitest.SettlementRepo, apitest.SettlementPull)
	recorded := workflow.RecordedResultPull(workflow.Attempt(attempt))
	if current == nil || current.RepositoryID <= 0 || current.PullID <= 0 || recorded == nil ||
		recorded.Number != apitest.SettlementPull || !strings.EqualFold(recorded.Repository, apitest.SettlementRepo) ||
		recorded.RepositoryID != 0 || recorded.PullID != 0 {
		t.Fatalf("control: the pull request is %+v and the report names %+v, want GitHub IDs only on the pull request", current, recorded)
	}
	left := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
	_, deliveries := tellRepairCase(t, f, teller, left)
	requireRepairDeliveries(t, deliveries)
}

func unreadableFactsCase(t *testing.T) (*delivery.MergeBotTeller, *store.Store, mergebot.StagingLeft) {
	t.Helper()
	teller, database, left := newTellerCase(t, mergebot.ModeLand)
	left.Reason = mergebot.LeftOwnFailure
	if _, err := database.Pool.Exec(t.Context(), `update merge_bot_stagings set started_mode = 'land'
		where repo = $1 and id = $2 and ended_mode = 'land'`, left.Repo, left.Staging); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		with opened as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"opening_github_reference":42}', false)
			returning issue_key, seq
		)
		update issues i set last_seq = opened.seq from opened where i.key = opened.issue_key`, left.IssueKey); err != nil {
		t.Fatal(err)
	}
	return teller, database, left
}

const insertLiveLaunch = `
	insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
	values ($1, gen_random_uuid(), 1, 'work', 'step', 1, 1, 'session-work', gen_random_uuid())`

func requireUnreadableAgents(t *testing.T, q store.Queryer, left mergebot.StagingLeft) {
	t.Helper()
	if _, err := workflowstore.ReadPullAgents(t.Context(), q, left.IssueKey, left.Repo, left.Number, left.Head); err == nil || !strings.Contains(err.Error(), "opening_github_reference") {
		t.Fatalf("control: with a live launch, reading the pull request's agents returned %v, want an invalid opening reference", err)
	}
}

func TestMergeBotTellsAnIssueWithoutALiveLaunch(t *testing.T) {
	t.Parallel()
	teller, database, left := unreadableFactsCase(t)
	launched, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := launched.Exec(t.Context(), insertLiveLaunch, left.IssueKey); err != nil {
		t.Fatal(err)
	}
	requireUnreadableAgents(t, launched, left)
	if err := launched.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	tellOnce(t, teller, left, true)
	comment, body := tellComment(t, database, left)
	requireRepairDeliveries(t, repairDeliveries(t, database, comment))
	if strings.Contains(body, "Staging commit:") {
		t.Fatalf("the staging has a null SHA, but the comment contains a staging commit:\n%s", body)
	}
}

func TestMergeBotTellsTheCommentWhenTheIssuesTaskFactsCannotBeRead(t *testing.T) {
	t.Parallel()
	teller, database, left := unreadableFactsCase(t)
	if _, err := database.Pool.Exec(t.Context(), insertLiveLaunch, left.IssueKey); err != nil {
		t.Fatal(err)
	}
	requireUnreadableAgents(t, database.Pool, left)
	tellOnce(t, teller, left, true)
	tellOnce(t, teller, left, false)
	comment, body := tellComment(t, database, left)
	requireRepairDeliveries(t, repairDeliveries(t, database, comment))
	if !strings.Contains(body, "left merge bot staging") || strings.Contains(body, "For session") {
		t.Fatalf("the comment after an unreadable read of the issue's task facts is:\n%s\nwant the departure with no session line", body)
	}
}

func TestMergeBotTellsCanRetryAfterAnIntentWriteRollsBack(t *testing.T) {
	t.Parallel()
	f, teller, _ := newReporterCase(t)
	left := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
	const written = `select (select count(*) from merge_bot_tells) +
		(select count(*) from comments) + (select count(*) from events where type = 'comment.created') +
		(select count(*) from comment_mentions) + (select count(*) from comment_deliveries) +
		(select count(*) from delivery_intents)`
	before := apitest.CountRows(t, f.Database, written)
	if _, err := f.Database.Pool.Exec(t.Context(), `alter table delivery_intents add constraint planted_tell_intent_failure check (false) not valid`); err != nil {
		t.Fatal(err)
	}
	if told, err := teller.Tell(t.Context(), left); told || err == nil || !strings.Contains(err.Error(), "planted_tell_intent_failure") {
		t.Fatalf("Tell with an intent write refused = %t, %v", told, err)
	}
	if after := apitest.CountRows(t, f.Database, written); after != before {
		t.Fatalf("the refused intent left %d rows after rollback, want the %d there before", after, before)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `alter table delivery_intents drop constraint planted_tell_intent_failure`); err != nil {
		t.Fatal(err)
	}
	tellOnce(t, teller, left, true)
	tellOnce(t, teller, left, false)
	comment, _ := tellComment(t, f.Database, left)
	requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment), repairDelivery{"session:session-work", "steer"})
}

func TestMergeBotTellsAgainAfterATransientFailureToReadTheAgents(t *testing.T) {
	t.Parallel()
	f, teller, _ := newReporterCase(t)
	fault := delivery.MergeBotTellerRepairReadForTest(teller)
	raise := func(code string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, fmt.Sprintf(`do $$ begin raise exception 'planted read failure' using errcode = '%s'; end $$`, code))
			return err
		}
	}
	returns := func(err error) func(context.Context, pgx.Tx) error {
		return func(context.Context, pgx.Tx) error { return fmt.Errorf("planted read failure: %w", err) }
	}
	const written = `select (select count(*) from merge_bot_tells) +
		(select count(*) from comments) + (select count(*) from events where type = 'comment.created') +
		(select count(*) from comment_mentions) + (select count(*) from comment_deliveries) +
		(select count(*) from delivery_intents)`
	for _, c := range []struct {
		name  string
		fault func(context.Context, pgx.Tx) error
	}{
		{"query_canceled 57014", raise("57014")},
		{"deadlock_detected 40P01", raise("40P01")},
		{"serialization_failure 40001", raise("40001")},
		{"lock_not_available 55P03", raise("55P03")},
		{"transaction_timeout 25P04", raise("25P04")},
		{"too_many_connections 53300", raise("53300")},
		{"connection_failure 08006", raise("08006")},
		{"context canceled", returns(context.Canceled)},
		{"context deadline exceeded", returns(context.DeadlineExceeded)},
	} {
		left := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
		before := apitest.CountRows(t, f.Database, written)
		calls := 0
		*fault = func(ctx context.Context, tx pgx.Tx) error {
			calls++
			return c.fault(ctx, tx)
		}
		told, err := teller.Tell(t.Context(), left)
		*fault = nil
		if calls == 0 {
			t.Fatalf("Tell of a departure whose read of the agents ends with %s = %t, %v, and it never read the agents", c.name, told, err)
		}
		if told || err == nil || !strings.Contains(err.Error(), "planted read failure") {
			_, body := tellComment(t, f.Database, left)
			t.Fatalf("Tell after %d reads of the agents that end with %s = %t, %v; want the read's error and no comment. The comment is:\n%s", calls, c.name, told, err, body)
		}
		if after := apitest.CountRows(t, f.Database, written); after != before {
			t.Fatalf("a read of the agents that ends with %s left %d rows, want the %d there before", c.name, after, before)
		}
		tellOnce(t, teller, left, true)
		tellOnce(t, teller, left, false)
		comment, _ := tellComment(t, f.Database, left)
		requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment), repairDelivery{"session:session-work", "steer"})
	}
	left := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
	calls := 0
	*fault = func(ctx context.Context, tx pgx.Tx) error {
		calls++
		return raise("22P02")(ctx, tx)
	}
	tellOnce(t, teller, left, true)
	*fault = nil
	if calls == 0 {
		t.Fatal("the tell of a departure whose read of the agents ends with invalid_text_representation 22P02 never read the agents")
	}
	tellOnce(t, teller, left, false)
	comment, body := tellComment(t, f.Database, left)
	requireRepairDeliveries(t, repairDeliveries(t, f.Database, comment))
	if !strings.Contains(body, "left merge bot staging") || strings.Contains(body, "For session") {
		t.Fatalf("the comment after a read of the agents that ends with invalid_text_representation 22P02 is:\n%s\nwant the departure with no session line", body)
	}
}

func TestMergeBotTellsTheNewestProducerOfTheHeadWhileItsLaunchLives(t *testing.T) {
	t.Parallel()
	firstStart := time.Unix(1, 0)
	secondStart := firstStart.Add(time.Second)
	newAttempt := func(id, role string, started time.Time) report.TaskAttempt {
		return report.TaskAttempt{
			ID: id, Definition: report.AttemptPlanTask{Role: role}, StartedAt: &started,
			Launches: []report.AttemptLaunch{{Number: 1, Session: "session-" + id}},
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
	reporter := func() string {
		return workflow.PullAgents(apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead).Reporter
	}
	if got := reporter(); got != "session-new-producer" {
		t.Fatalf("the head's reporter = %q, want the newest producer", got)
	}
	ended := time.Unix(3, 0)
	for _, end := range []func(*report.AttemptLaunch){
		func(launch *report.AttemptLaunch) { launch.Retired = true },
		func(launch *report.AttemptLaunch) { launch.EndedAt = &ended },
		func(launch *report.AttemptLaunch) { launch.ScopeEndedAt = &ended },
	} {
		workflow.Attempts[1].Launches = []report.AttemptLaunch{{Number: 1, Session: "session-new-producer"}}
		end(&workflow.Attempts[1].Launches[0])
		if got := reporter(); got != "" {
			t.Fatalf("the head's reporter after its launch ended = %q, want none", got)
		}
	}
}

func TestMergeBotTellsASessionOnlyOfADepartureThatItsAgentRepairs(t *testing.T) {
	t.Parallel()
	f, teller, _ := newReporterCase(t)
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
		left := recordRepairStaging(t, f.Database, mergebot.ModeLand, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, tc.reason)
		left.UnknownCount = tc.unknowns
		_, deliveries := tellRepairCase(t, f, teller, left)
		var want []repairDelivery
		if tc.repairs {
			want = append(want, repairDelivery{"session:session-work", "steer"})
		}
		if !slices.Equal(deliveries, want) {
			t.Errorf("%s: the comment's deliveries = %+v, want %+v", tc.name, deliveries, want)
		}
	}
}

func TestMergeBotTellsNoSessionOfAStagingOutsideLandMode(t *testing.T) {
	t.Parallel()
	f, teller, _ := newReporterCase(t)
	for _, tc := range []struct {
		name, group, started, ended string
		repairs, stage              bool
	}{
		{"land", mergebot.ModeLand, mergebot.ModeLand, mergebot.ModeLand, true, false},
		{"stage", mergebot.ModeStage, mergebot.ModeStage, mergebot.ModeStage, false, true},
		{"started_in_stage", mergebot.ModeLand, mergebot.ModeStage, mergebot.ModeLand, false, true},
		{"ended_in_stage", mergebot.ModeLand, mergebot.ModeLand, mergebot.ModeStage, false, true},
		{"modes_unrecorded", mergebot.ModeLand, "", "", false, false},
	} {
		left := recordRepairStaging(t, f.Database, tc.group, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, mergebot.LeftOwnFailure)
		if _, err := f.Database.Pool.Exec(t.Context(), `update merge_bot_stagings set started_mode = nullif($3, ''), ended_mode = nullif($4, '')
			where repo = $1 and id = $2`, left.Repo, left.Staging, tc.started, tc.ended); err != nil {
			t.Fatal(err)
		}
		body, deliveries := tellRepairCase(t, f, teller, left)
		var want []repairDelivery
		if tc.repairs {
			want = append(want, repairDelivery{"session:session-work", "steer"})
		}
		if strings.Contains(body, "The merge bot is in stage mode:") != tc.stage ||
			strings.Contains(body, "For session session-work") != tc.repairs || !slices.Equal(deliveries, want) {
			t.Errorf("%s: the comment's deliveries = %+v, want %+v; its body misstates the mode or its recipient:\n%s", tc.name, deliveries, want, body)
		}
	}
}
