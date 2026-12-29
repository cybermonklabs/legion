package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestTaskReviewerReportDecidesAtBoundHead(t *testing.T) {
	for _, tc := range []struct {
		verdict, externalReview string
		decision                report.TaskDecision
		passStands              bool
	}{
		{verdict: "pass", externalReview: "changes_requested", decision: report.TaskPass, passStands: true},
		{verdict: "fail", externalReview: "approved", decision: report.TaskFail},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
			join := f.take(t, "join", f.team)
			joiner := f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
			attempt := f.take(t, "review", f.team)
			f.requireLaunchReady(t, attempt, true)
			reviewer := f.worker(t, "session-reviewer")
			binding := f.confirmAt(t, attempt, reviewer, taskWorkflowHead)

			requireUndecided := func(after string) {
				t.Helper()
				workflow := f.workflow(t)
				review := taskAttemptIn(t, workflow, attempt)
				if !review.Current || review.Decision != "" || review.Report != nil || review.PassStands || len(workflow.FailureRounds) != 0 ||
					taskSlotIn(t, workflow, "join").Attempt != join {
					t.Fatalf("%s settled the reviewer or returned its input: %+v", after, workflow)
				}
			}
			for _, github := range []struct {
				state, author string
				written       bool
			}{
				{state: "commented", author: "review-app[bot]"},
				{state: tc.externalReview, author: "another-reviewer", written: true},
			} {
				payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":%q,"number":"%d","review_id":"1","state":%q,"author":%q,"commit_id":%q,"head_sha":%q,"submitted_at":%q}`,
					settlementRepo, settlementPull, github.state, github.author, taskWorkflowHead, taskWorkflowHead, time.Now().UTC().Format(time.RFC3339Nano))
				if wrote, err := delivery.RecordWindowEnvelope(t.Context(), f.database.Pool, []string{settlementRepo}, payload); err != nil || wrote != github.written {
					t.Fatalf("GitHub %s recorded = %t, want %t: %v", github.state, wrote, github.written, err)
				}
				requireUndecided("GitHub " + github.state)
			}

			factsAt := func(head string) report.Facts {
				return report.Facts{Summary: "Review complete", Verdict: tc.verdict, Commit: head,
					Body: fmt.Sprintf(`{"head":%q,"note":"Reviewed the joined work."}`, head)}
			}
			assertRankRouteRefusal(t, f.submit(t, attempt, binding, reviewer, factsAt(lifecycleNextHead)),
				http.StatusBadRequest, "RUN_REPORT_INPUT")
			facts := factsAt(taskWorkflowHead)
			withoutCommit := facts
			withoutCommit.Commit = ""
			wantStatus(t, "refuse a new reviewer verdict without its reviewed commit",
				f.submit(t, attempt, binding, reviewer, withoutCommit), http.StatusBadRequest)
			wantStatus(t, "refuse the joiner's report for the reviewer's launch", f.submit(t, attempt, binding, joiner, facts), http.StatusForbidden)
			for _, verdict := range []string{"", "pending"} {
				bad := facts
				bad.Verdict = verdict
				wantStatus(t, fmt.Sprintf("refuse reviewer verdict %q", verdict), f.submit(t, attempt, binding, reviewer, bad), http.StatusBadRequest)
			}
			requireUndecided("refused reports")

			receipt := f.reportFor(t, attempt, binding, reviewer, facts)
			if !receipt.ForLaunch(f.issue.Key, attempt, 1, reviewer.Token) || receipt.HandoffID == "" {
				t.Fatalf("receipt = %+v, want a review handoff for the bound reviewer launch", receipt)
			}
			workflow := f.workflow(t)
			review := taskAttemptIn(t, workflow, attempt)
			if review.Definition.Role != "reviewer" || review.Decision != tc.decision || review.PassStands != tc.passStands || review.Report == nil ||
				review.Report.ID != receipt.ID || review.Report.Commit != taskWorkflowHead || review.Report.Verdict != tc.verdict {
				t.Fatalf("review = %+v, want the bound %s decision at %s from receipt %s", review, tc.verdict, taskWorkflowHead, receipt.ID)
			}
			input := taskSlotIn(t, workflow, "join").Attempt
			if tc.passStands {
				if input != join {
					t.Fatalf("a pass replaced the input %s with %s", join, input)
				}
			} else if input == join || !slices.Equal(taskAttemptIn(t, workflow, input).Findings, []string{receipt.ID}) {
				t.Fatalf("a fail did not return the input with its review receipt %s: %+v", receipt.ID, workflow)
			}

			path := "/api/v1/issues/" + f.issue.Key + "/handoffs/review/latest"
			handoff := decodeBody[model.Handoff](t, wantStatus(t, "read the authored reviewer handoff",
				dispatchRequest(t, f.handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
			if handoff.ID != receipt.HandoffID || handoff.Phase != "review" || handoff.Author.Kind != "session" || handoff.Author.ID != reviewer.Token || handoff.Body != facts.Body {
				t.Fatalf("handoff = %+v, want the original note from %s on receipt %s", handoff, reviewer.Token, receipt.ID)
			}
		})
	}
}

func TestTaskPlanReviewReportRequiresItsBoundCommit(t *testing.T) {
	for _, roleType := range []string{"review", "reviewing"} {
		t.Run(roleType, func(t *testing.T) {
			f := newTaskSettlementFixture(t, map[string]any{"id": "audit", "role": "auditor", "type": roleType})
			attempt := f.take(t, "audit", f.team)
			f.requireLaunchReady(t, attempt, true)
			worker := f.worker(t, "session-auditor")
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)

			facts := report.Facts{Summary: "Audited the checked revision", Verdict: "pass"}
			wantStatus(t, "refuse a configured reviewer's report without the reviewed commit",
				f.submit(t, attempt, binding, worker, facts), http.StatusBadRequest)
			facts.Commit = lifecycleNextHead
			// A current checker that names another commit is an input error (taskReportDecision).
			requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
			facts.Commit = taskWorkflowHead
			receipt := f.reportFor(t, attempt, binding, worker, facts)
			audit := taskAttemptIn(t, f.workflow(t), attempt)
			if audit.Definition.Role != "auditor" || audit.Definition.Type != roleType || audit.Decision != "pass" ||
				audit.Report == nil || audit.Report.ID != receipt.ID || audit.Report.Commit != taskWorkflowHead {
				t.Fatalf("audit = %+v, want the configured reviewer's pass at %s from receipt %s", audit, taskWorkflowHead, receipt.ID)
			}
		})
	}
}

func TestOrdinaryReviewerStillRequiresItsCommitWithACustomType(t *testing.T) {
	t.Parallel()
	attempt := &workflowstore.TaskAttempt{
		TaskKey:    "audit",
		Definition: report.AttemptPlanTask{Role: "reviewer", Type: "production"},
	}
	placement := &report.Placement{Revision: taskWorkflowHead}
	_, _, _, err := taskReportDecision(&workflowstore.TaskWorkflow{}, attempt, placement, report.Facts{Verdict: "pass"}, true, true)
	if err == nil || !strings.Contains(err.Error(), "a review task requires the commit it reviewed") {
		t.Fatalf("ordinary reviewer report without its commit: %v", err)
	}
}

func TestTaskReviewerReportReplaysImportedReceiptWithoutCommit(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	worker := rig.worker(t, "session-imported-reviewer")
	importID, planID, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	facts := report.Facts{Summary: "Previously accepted review", Verdict: "pass"}
	old := report.Receipt{ID: uuid.NewString(), Issue: rig.issue.Key, Run: attempt, Launch: 1,
		Session: worker.Token, Status: report.Applied, Facts: facts}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "review", "role": "reviewer"}}},
		"attempts": []map[string]any{{"id": attempt, "task": "review", "team_run": uuid.NewString(), "current": true,
			"report": old, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": report.Placement{Workspace: "issue", PlaceKey: "default/review", Revision: taskWorkflowHead}}}}},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 1)
	requireImportedTaskReportReplay(t, rig, binding, worker, old)
	workflow := rig.snapshot(t)
	if len(workflow.Attempts) != 1 || workflow.Attempts[0].Decision != "pass" || workflow.Attempts[0].Report == nil ||
		workflow.Attempts[0].Report.ID != old.ID {
		t.Fatalf("attempts = %+v, want the imported pass from receipt %s", workflow.Attempts, old.ID)
	}
}

func requireImportedTaskReportReplay(t *testing.T, rig taskWorkflowRig, binding string, worker tourCaller, old report.Receipt) {
	t.Helper()
	key := uuid.NewString()
	submission := report.Submission{Launch: old.Launch, BindingID: binding, Facts: old.Facts}
	send := func() *httptest.ResponseRecorder {
		return rig.serve(rig.reportRequest(t, old.Run, worker, submission, key))
	}
	first := wantStatus(t, "acknowledge the imported report on its original launch", send(), http.StatusOK)
	receipt := decodeBody[report.Receipt](t, first)
	if receipt.ID != old.ID || receipt.Status != report.Accepted || !receipt.ForLaunch(old.Issue, old.Run, old.Launch, old.Session) ||
		!receipt.Facts.SameAs(old.Facts) {
		t.Fatalf("submission receipt = %+v, want acceptance of the imported report %+v", receipt, old)
	}
	replay := wantStatus(t, "retry the same keyed acknowledgement", send(), http.StatusOK)
	if !replayed(replay) || replay.Body.String() != first.Body.String() {
		t.Fatalf("replay = %s, want the first acceptance %s", replay.Body, first.Body)
	}
	current := decodeBody[report.Receipt](t, wantStatus(t, "read the imported receipt's current disposition",
		rig.call(t, http.MethodGet, "/runs/"+old.Run+"/reports/"+old.ID, worker, nil), http.StatusOK))
	if current.ID != old.ID || current.Status != old.Status || !current.ForLaunch(old.Issue, old.Run, old.Launch, old.Session) ||
		!current.Facts.SameAs(old.Facts) {
		t.Fatalf("current receipt = %+v, want the imported receipt %+v", current, old)
	}
}

func TestImportedSideReviewFinishesWithoutDecidingEitherPull(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repo, sideHead = "acme/widgets", "2222222222222222222222222222222222222222"
	worker, sideWorker := rig.worker(t, "session-retained-reviewer"), rig.worker(t, "session-side-reviewer")
	importID, planID, attempt, binding, sideAttempt := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	placement := func(pull int, head string) report.Placement {
		return report.Placement{Workspace: "issue", PlaceKey: "default/review", Repository: repo, PullRequest: pull, Revision: head}
	}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "review", "role": "reviewer"}, {"id": "side", "role": "reviewer"},
		}},
		"attempts": []map[string]any{
			{"id": attempt, "task": "review", "team_run": uuid.NewString(), "current": true, "legacy_task": "default", "legacy_place": 4,
				"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding, "placement": placement(42, taskWorkflowHead)}}},
			{"id": sideAttempt, "task": "side", "team_run": uuid.NewString(), "current": true,
				"launches": []map[string]any{{"number": 1, "session": sideWorker.Token, "binding_id": uuid.NewString(), "placement": placement(77, sideHead)}}},
		},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 1)
	facts := report.Facts{Summary: "Reviewed the assigned pull.", Verdict: "pass", Commit: sideHead,
		Body:        `{"head":"2222222222222222222222222222222222222222","review":"Reviewed #77."}`,
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: 77}}
	wantStatus(t, "a worker cannot attach a side review to the original launch", rig.submit(t, attempt, binding, worker, facts), http.StatusBadRequest)
	submit := func(key string) *report.Receipt {
		response := rig.serve(rig.reportRequest(t, attempt, rig.daemon,
			report.Submission{Launch: 1, BindingID: binding, Session: worker.Token, Facts: facts}, key))
		receipt := decodeBody[report.Receipt](t, wantStatus(t, "retain the original review at its assigned pull", response, http.StatusOK))
		if !receipt.ForLaunch(rig.issue.Key, attempt, 1, worker.Token) || receipt.Status != report.Historical || !receipt.Facts.SameAs(facts) {
			t.Fatalf("side review receipt = %+v, want the original launch and historical work on #77", receipt)
		}
		return &receipt
	}
	key := uuid.NewString()
	first := submit(key)
	for _, retryKey := range []string{key, uuid.NewString()} {
		if replay := submit(retryKey); first.ID != replay.ID {
			t.Fatalf("review report ids = %s and %s, want one original receipt", first.ID, replay.ID)
		}
	}
	var retired bool
	var reports int
	if err := rig.database.Pool.QueryRow(t.Context(), `select retired,
		(select count(*) from workflow_run_reports where issue_key=$1 and run_id=$2::uuid)
		from workflow_run_launches where issue_key=$1 and run_id=$2::uuid and launch=1`,
		rig.issue.Key, attempt).Scan(&retired, &reports); err != nil || !retired || reports != 1 {
		t.Fatalf("original reviewer launch retired=%t, reports=%d, error=%v", retired, reports, err)
	}
	for _, row := range rig.snapshot(t).Attempts {
		if (row.ID == attempt || row.ID == sideAttempt) && (row.Decision != "" || row.Report != nil) {
			t.Fatalf("the side report changed workflow decision for attempt %s: %+v", row.ID, row)
		}
	}
}

func TestASubmittedReviewsDuplicateWebhookDoesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	seedExec(t, f.database, "complete attribution of the fixture pull",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, settlementRepo, settlementPull)
	join := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	f.reportFor(t, join, f.confirmAt(t, join, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead,
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull}})
	attempt := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	binding := f.confirmAt(t, attempt, reviewer, taskWorkflowHead)

	receipt := f.reportReview(t, attempt, binding, reviewer, "pass")
	repositories := []string{settlementRepo}
	if err := delivery.ConfigureTaskReadinessRepositories(ctx, f.database.Pool, repositories); err != nil {
		t.Fatalf("configure the pull's readiness repository: %v", err)
	}
	seedExec(t, f.database, "hold a GitHub review reading on the reported head", `
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main',
			'review', 'REVIEW_REQUIRED', 'read_at', clock_timestamp()))
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
		settlementRepo, settlementPull, taskWorkflowHead)

	callers, err := f.database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	f.settler.leases, err = callers.For("check states")
	if err != nil {
		t.Fatalf("reserve the check-state settler's caller: %v", err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the GitHub intake's callers: %v", err)
	}
	_, uri := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	intakeCtx, cancel := context.WithCancel(ctx)
	stop, err := delivery.StartIntakes(intakeCtx, delivery.IntakeDeps{
		Connect: func(name string) (*bus.Client, error) {
			return bus.Connect([]string{uri}, bus.WithName(name))
		},
		Pool:        f.database.Pool,
		Leases:      leases,
		GitHub:      f.served.deps.GitHub,
		Broker:      f.served.deps.Events,
		Attributor:  f.served.deps.Attributor,
		WindowRepos: repositories,
	})
	if err != nil {
		cancel()
		t.Fatalf("start the GitHub intakes: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
	testwait.Until(t, "the GitHub delivery durable to bind", func() (bool, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		bound := err == nil && info.PushBound
		return bound, bound
	})

	settle := func() {
		t.Helper()
		ran, failed, owed := f.settler.settle(poolguard.WithTransactionTracking(ctx), f.issue.Key)
		if !ran || failed || owed {
			t.Fatalf("settle check states: ran=%t, failed=%t, owed=%t", ran, failed, owed)
		}
	}
	readiness := func(wantPending bool) *time.Time {
		t.Helper()
		var invalidated *time.Time
		var pending bool
		err := f.database.Pool.QueryRow(ctx, `
			select facts.github_readiness_invalidated_at, owed.pending
			from pull_request_window_facts facts
			join workflow_task_github_readiness_owed owed on owed.repository = facts.repo
				and owed.number = facts.number and owed.head = facts.head_sha
			where owed.issue_key = $1 and facts.repo = $2 and facts.number = $3 and facts.head_sha = $4`,
			f.issue.Key, settlementRepo, settlementPull, taskWorkflowHead).Scan(&invalidated, &pending)
		if err != nil || pending != wantPending {
			t.Fatalf("readiness at %s#%d@%s: invalidated=%v pending=%t, want pending=%t: %v",
				settlementRepo, settlementPull, taskWorkflowHead, invalidated, pending, wantPending, err)
		}
		return invalidated
	}
	settle()
	if at := readiness(false); at != nil {
		t.Fatalf("readiness was already invalidated before the GitHub review at %s", at)
	}

	at := time.Now().UTC()
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":%q,"number":"%d","review_id":"17","state":"changes_requested","author":"another-reviewer","commit_id":%q,"head_sha":%q,"submitted_at":%q}`,
		settlementRepo, settlementPull, taskWorkflowHead, taskWorkflowHead, at.Format(time.RFC3339Nano))
	owner, repo, _ := strings.Cut(settlementRepo, "/")
	deliveryID := uuid.NewString()
	envelope := contracts.Envelope{
		Source: "github", SourceEventID: deliveryID, DedupeKey: "github." + deliveryID,
		Topic:   contracts.GithubResourceSubject(owner, repo, "pr", fmt.Sprint(settlementPull)) + ".review",
		Payload: payload, IssuedAt: at.UnixMilli(),
	}
	publishReview := func(after uint64) uint64 {
		t.Helper()
		message := envelope
		message.EventID, message.TraceID = uuid.NewString(), uuid.NewString()
		stored, err := publisher.PublishStoredAck(testwait.Context(t), message.Topic, message, uuid.NewString())
		if err != nil || stored.Duplicate || stored.Sequence <= after {
			t.Fatalf("store a new copy of GitHub delivery %s after sequence %d: %+v, %v", deliveryID, after, stored, err)
		}
		testwait.Until(t, fmt.Sprintf("the GitHub intake to acknowledge stream sequence %d", stored.Sequence), func() (uint64, bool) {
			info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
			if err != nil {
				return 0, false
			}
			return info.AckFloor.Stream, info.AckFloor.Stream >= stored.Sequence && info.NumAckPending == 0
		})
		return stored.Sequence
	}
	readPosition := func() int64 {
		t.Helper()
		var seq int64
		if err := f.database.Pool.QueryRow(ctx, `select stream_seq from merge_window_event_positions where repo = $1`,
			settlementRepo).Scan(&seq); err != nil {
			t.Fatalf("read the merge window's stream position: %v", err)
		}
		return seq
	}
	var standingReceipt *report.Receipt
	requireStandingPass := func(stage string) {
		t.Helper()
		workflow := f.workflow(t)
		got := taskAttemptIn(t, workflow, attempt)
		if got.Report == nil || got.Report.ID != receipt.ID || !got.Report.ForLaunch(f.issue.Key, attempt, 1, reviewer.Token) ||
			!got.Report.Facts.SameAs(receipt.Facts) || got.Decision != report.TaskPass || !got.PassStands ||
			!slices.Equal(got.Inputs, []workflowstore.AttemptInput{{Attempt: join, Attests: true}}) ||
			len(workflow.FailureRounds) != 0 || taskSlotIn(t, workflow, "join").Attempt != join ||
			taskSlotIn(t, workflow, "review").Attempt != attempt {
			t.Fatalf("%s changed the standing task receipt or its input: %+v", stage, workflow)
		}
		if standingReceipt == nil {
			standingReceipt = got.Report
		} else if !reflect.DeepEqual(got.Report, standingReceipt) {
			t.Fatalf("%s changed the persisted receipt from %+v to %+v", stage, standingReceipt, got.Report)
		}
	}
	requireStandingPass("before GitHub delivery")
	before := lastEventID(t, f.database)
	first := publishReview(0)
	if seq := readPosition(); seq != int64(first) {
		t.Fatalf("the first GitHub delivery left stream position at %d, want %d", seq, first)
	}
	invalidated := readiness(true)
	if invalidated == nil {
		t.Fatal("the first GitHub review owed readiness without invalidating the prior reading")
	}
	var claimed bool
	if err := f.database.Pool.QueryRow(ctx, `select exists (
		select from applied_deliveries where delivery_id = $1 and effect = 'merge_window')`, deliveryID).Scan(&claimed); err != nil || !claimed {
		t.Fatalf("the first GitHub review did not claim the window effect for %s: %v", deliveryID, err)
	}
	requireStandingPass("the first GitHub review")
	if wakes := countRows(t, f.database, `select count(*) from events where issue_key = $1 and id > $2 and type = $3`,
		f.issue.Key, before, report.TaskGitHubReadinessChangedEvent); wakes != 0 {
		t.Fatalf("the first GitHub delivery published %d readiness wakes before settlement, want none", wakes)
	}

	settle()
	settled := readiness(false)
	if settled == nil || !settled.Equal(*invalidated) {
		t.Fatalf("settling the first review changed its invalidation from %v to %v", invalidated, settled)
	}
	wantWake := report.TaskGitHubReadinessWake{Repository: settlementRepo, Number: settlementPull, Head: taskWorkflowHead}
	var wake report.TaskGitHubReadinessWake
	var wakes int
	if err := f.database.Pool.QueryRow(ctx, `select count(*), (array_agg(payload order by id))[1]
		from events where issue_key = $1 and id > $2 and type = $3`,
		f.issue.Key, before, report.TaskGitHubReadinessChangedEvent).Scan(&wakes, &wake); err != nil || wakes != 1 || wake != wantWake {
		t.Fatalf("settling the first review published %d readiness wakes with first payload %+v, want one %+v: %v", wakes, wake, wantWake, err)
	}
	requireStandingPass("settling the first GitHub review")

	before = lastEventID(t, f.database)
	publishReview(first)
	if replayed := readiness(false); replayed == nil || !replayed.Equal(*settled) {
		t.Fatalf("the duplicate GitHub delivery invalidated readiness again: first %v, replay %v", settled, replayed)
	}
	if seq := readPosition(); seq != int64(first) {
		t.Fatalf("the duplicate GitHub delivery changed stream position from %d to %d", first, seq)
	}
	var events int
	if err := f.database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and id > $2 and type = any($3)`,
		f.issue.Key, before, []string{report.TaskGitHubReadinessChangedEvent, report.TaskChangedEvent, report.Event}).Scan(&events); err != nil || events != 0 {
		t.Fatalf("the duplicate GitHub delivery published %d readiness or task events, want none: %v", events, err)
	}
	requireStandingPass("the duplicate GitHub delivery")
}
