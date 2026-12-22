package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These rows cover the owner waits the short-transactions load cannot reach (UNDRIVEN_SITES).
// Each row holds the exact owner key its production function takes for HeldWaitSpan after the
// writer queues. A transaction with no xid can still span that entire wait; xact_start, sampled
// through a separate autocommit connection, distinguishes it from bounded pre-BEGIN tries.
func TestUndrivenOwnerWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s.
	for _, row := range []struct {
		name      string
		ready     func(*testing.T) lockedItemWrite
		statement string
	}{
		{"delivery-settle/claimCommentDeliveryAttempt", func(t *testing.T) lockedItemWrite { return readyMentionRetry(t, routeFixture{}) }, store.OwnerHoldStatement},
		{"delivery-settle/answerCommentDelivery", readyCommentReply, store.OwnerHoldStatement},
		{"delivery-settle/recordPendingMessageDelivery", func(t *testing.T) lockedItemWrite { return readyMessageRetry(t, routeFixture{}) }, store.OwnerHoldStatement},
		{"delivery-settle/answerMessageDelivery", readySessionReply, store.OwnerHoldStatement},
		{"check-result/recordResultUnderOwnerLocks", func(t *testing.T) lockedItemWrite { return readyResultHeldOnTheRecordingIssue(t, routeFixture{}) }, store.OwnerHashHoldStatement},
		{"check-result/retractCheckResultAs", readyHeldResultRetraction, store.OwnerHoldStatement},
		{"role-holders", func(t *testing.T) lockedItemWrite { return readyRoleHolders(t, routeFixture{}) }, store.OwnerHoldStatement},
		{"project-default-repository", func(t *testing.T) lockedItemWrite { return readyProjectDefaultRepository(t, routeFixture{}) }, store.OwnerHoldStatement},
		{"plan-and-steps/putIssuePlanFrom", readyHeldPlanRecord, store.OwnerHoldSharedStatement},
		{"plan-and-steps/writeIssueStep", readyHeldStepRecord, store.OwnerHoldSharedStatement},
		{"plan-and-steps/putIssueAttestation", readyHeldAttestation, store.OwnerHoldSharedStatement},
		{"plan-and-steps/recordPlanReview", func(t *testing.T) lockedItemWrite { return readyPlanReview(t, routeFixture{}) }, store.OwnerHoldStatement},
		{"decision-keep", readyHeldDecisionKeep, store.OwnerHoldStatement},
		{"premortem-convert", readyHeldPremortemConvert, store.OwnerHoldStatement},
	} {
		t.Run(row.name, func(t *testing.T) {
			write := row.ready(t)
			if !write.settlesPastTheRun {
				waitOutOwedSettlements(t, write.database)
			}
			_, samples := storetest.HoldPastTries(t, write.database, write.pid, storetest.HeldOwner(write.owner, row.statement), write.call)
			samples.RequireOutside(t, row.statement)
			write.wrote(t)
		})
	}
}

// oneConnectionServer is the direct-call counterpart of oneConnectionHandler. The server gets
// no other backend on which an unrelated settlement could satisfy the waiter's observation.
func oneConnectionServer(t *testing.T, deps Deps) (*server, uint32) {
	t.Helper()
	callStore, pid := oneConnectionStore(t, deps)
	deps.Store = callStore
	served := register(http.NewServeMux(), t.Context(), deps)
	testcleanup.Add(t, served.waitBackground)
	return served, pid
}

func readyHeldResultRetraction(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Retraction behind an owner", "A spec.\n")
	uploadDocument(t, fixture.handler, "/api/v1/issues/"+fixture.issueKey, "verification.md", twoChecks)
	result := recordResultAsSession(t, fixture.handler, fixture.issueKey, "ses-recorder", resultBody("k1", "pass", headCommit, nil))
	write := fixture.routeWrite(t, "the result's retraction", func(handler http.Handler) *httptest.ResponseRecorder {
		return retractAsPerson(t, handler, result.ID, "The run used the wrong commit.")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusCreated {
			t.Fatalf("retract after the hold: %d %s", answer.Code, answer.Body.String())
		}
		if retraction, found := storedRetraction(t, fixture.database, result.ID); !found || retraction.Reason != "The run used the wrong commit." {
			t.Fatalf("stored retraction = %+v, found %t", retraction, found)
		}
	})
	write.settlesPastTheRun = true
	return write
}

func readyHeldPlanRecord(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Plan behind an owner", "A spec.\n")
	id := uuid.NewString()
	write := fixture.routeWrite(t, "the run's plan", func(handler http.Handler) *httptest.ResponseRecorder {
		return putPlanRecord(t, handler, fixture.issueKey, id, defaultPlanBody(daemonSessionOf("LOCK"), 1))
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("write plan after the hold: %d %s", answer.Code, answer.Body.String())
		}
		plan, found, err := workflowstore.PlanOfIssue(context.Background(), fixture.database.Pool, fixture.issueKey, id)
		if err != nil || !found || plan.ID != id {
			t.Fatalf("stored plan = %+v, found %t, error %v", plan, found, err)
		}
	})
	write.settlesPastTheRun = true
	return write
}

func readyHeldStepRecord(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Step behind an owner", "A spec.\n")
	id := uuid.NewString()
	write := fixture.routeWrite(t, "the run's step", func(handler http.Handler) *httptest.ResponseRecorder {
		return putStep(t, handler, fixture.issueKey, id, implementerStart(daemonSessionOf("LOCK")))
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("write step after the hold: %d %s", answer.Code, answer.Body.String())
		}
		if step := stepOf(t, fixture.handler, fixture.issueKey, id); step.StartedAt == nil || !step.StartedAt.Equal(stepStart) {
			t.Fatalf("stored step = %+v, want its start", step)
		}
	})
	write.settlesPastTheRun = true
	return write
}

func readyHeldAttestation(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Attestation behind an owner", "A spec.\n")
	step := uuid.NewString()
	write := fixture.routeWrite(t, "the run's attestation", func(handler http.Handler) *httptest.ResponseRecorder {
		return putAttestationAt(t, handler, "/api/v2", fixture.issueKey, "1/a/c/1", attestationBody(daemonSessionOf("LOCK"), step, "pass"))
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("write attestation after the hold: %d %s", answer.Code, answer.Body.String())
		}
		attestations, err := workflowstore.IssueAttestations(context.Background(), fixture.database.Pool, fixture.issueKey)
		if err != nil || len(attestations) != 1 || attestations[0].Step != step {
			t.Fatalf("stored attestations = %+v, error %v, want the one of step %s", attestations, err, step)
		}
	})
	write.settlesPastTheRun = true
	return write
}

func readyHeldDecisionKeep(t *testing.T) lockedItemWrite {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	requireAgentWrite(t, "the agent's decision", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "choices.md", "content": keptDocument, "actor": sessionActor(),
	}), http.StatusCreated)
	choices := readDecisionDocument(t, database, issue.Key, "choices-md")
	document, err := served.loadArtifact(context.Background(), database.Pool, choices.id)
	if err != nil {
		t.Fatal(err)
	}
	decision, found, err := served.readDecisionNode(context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, document, "d1")
	if err != nil || !found {
		t.Fatalf("read d1: found %t, %v", found, err)
	}
	fixture := itemRowFixture{handler: handler, database: database, deps: deps, issueKey: issue.Key}
	return fixture.routeWrite(t, "the decision's keep", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+choices.id+"/blocks/d1/keep", map[string]any{"text_sha256": decision.TextSHA256}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("keep after the hold: %d %s", answer.Code, answer.Body.String())
		}
		if rows := countRows(t, database, `select count(*) from decision_keeps where artifact_id = $1 and block_id = 'd1' and kept_by = 'alice'`, choices.id); rows != 1 {
			t.Fatalf("the decision has %d keeps by alice, want one", rows)
		}
	})
}

func readyHeldPremortemConvert(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Pre-mortem behind an owner", "A spec.\n")
	capture := readPremortemCapture(t)
	document := uploadDocument(t, fixture.handler, "/api/v1/issues/"+fixture.issueKey, "wait-premortem.md", capture.Document.Markdown)
	entries := make([]PremortemEntry, len(capture.Risks))
	for index, risk := range capture.Risks {
		entries[index] = PremortemEntry{Risk: risk.Index, Checks: []string{}, Reason: "No check covers this risk."}
	}
	return fixture.routeWrite(t, "the converted pre-mortem", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/artifacts/"+document.Artifact.Slug+"/premortem-convert", map[string]any{"prevented_by": entries}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("convert after the hold: %d %s", answer.Code, answer.Body.String())
		}
		report := decodeBody[PremortemReport](t, answer)
		if report.Lens.Address == nil || len(report.Risks) != len(entries) {
			t.Fatalf("conversion report = %+v, want its lens and risks", report)
		}
		if rows := countRows(t, fixture.database, `select count(*) from artifact_retirements where artifact_id = $1`, document.Artifact.ID); rows != 1 {
			t.Fatal("the converted pre-mortem is not retired")
		}
	})
}

func TestUndrivenDeliverySettleWaitsOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks HeldWaitTransactionBound over a hold longer than 5 s.
	entered, release := make(chan struct{}, 1), make(chan struct{})
	sessions := `[{"session_id":"s1","title":"planner","capabilities":["btw"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			entered <- struct{}{}
			<-release
			_, _ = w.Write([]byte(`{"event_id":"held-settle-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	var released sync.Once
	releaseListener := func() { released.Do(func() { close(release) }) }
	defer releaseListener()
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "LOCK", "Held delivery settle", "A spec.\n")
	callHandler, pid := oneConnectionHandler(t, deps)
	answered := startJSONRequest(t, t.Context(), callHandler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	})
	testwait.Receive(t, "the message to reach its listener before settling", entered)
	answer, samples := storetest.HoldPastTries(t, database, pid, storetest.HeldOwner(store.IssueOwner(issue.Key), store.OwnerHoldStatement), func() *httptest.ResponseRecorder {
		releaseListener()
		return <-answered
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if answer.Code != http.StatusCreated {
		t.Fatalf("send after the hold: %d %s", answer.Code, answer.Body.String())
	}
	message := decodeBody[model.Message](t, answer)
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatalf("settled message deliveries = %+v, want sent", message.Deliveries)
	}
	if rows := countRows(t, database, `select count(*) from message_deliveries where message_id = $1 and state = 'sent'`, message.ID); rows != 1 {
		t.Fatalf("stored sent attempts = %d, want one", rows)
	}
}

func TestUndrivenDirectOwnerWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound over a hold longer than 5 s.
	t.Run("unsubscribe", testHeldSubscriptionCompletion)
	t.Run("undeliverable-mention", testHeldUndeliverableMention)
	t.Run("withdrawals", testHeldWithdrawals)
	t.Run("ask-rewrite/startAskRewrite", testHeldRewriteStart)
	t.Run("ask-rewrite/writeRunRewritePrepared", func(t *testing.T) { testHeldRewriteWrite(t, rewriteFirstWrite) })
	t.Run("ask-rewrite/applyAskRewriteRefine", func(t *testing.T) { testHeldRewriteWrite(t, rewriteRefineWrite) })
	t.Run("ask-rewrite/writeAskRewriteFailure", func(t *testing.T) { testHeldRewriteWrite(t, rewriteFailureWrite) })
	t.Run("closed-issue-asks", testHeldClosedIssueAskSweep)
	t.Run("issue-ask-repair", testHeldIssueAskRepair)
	t.Run("parent-status-fix", testHeldParentStatusFix)
	t.Run("answer-agreement", testHeldAnswerAgreement)
}

func testHeldSubscriptionCompletion(t *testing.T) {
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "LOCK", "Complete a removal", "A spec.\n")
	ctx := context.Background()
	own, actor := issueOwner(issue.Key), model.Actor{Kind: "user", ID: "alice"}
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	request, err := served.appendEvent(ctx, seed, own.event("subscription.remove_requested", actor, subscriptionRemovedPayload{
		SessionID: "s1", By: actor, Topics: []string{"notifications.dispatch.issue." + issue.Key}, Pending: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	call, pid := oneConnectionServer(t, deps)
	type answer struct {
		event *model.Event
		err   error
	}
	got, samples := storetest.HoldPastTries(t, database, pid, storetest.HeldOwner(store.IssueOwner(issue.Key), store.OwnerHoldStatement), func() answer {
		event, err := call.completeSubscriptionRemoval(ctx, own, "s1", request.ID, actor)
		return answer{event, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got.err != nil || got.event == nil || got.event.Type != "subscription.removed" {
		t.Fatalf("completion = %+v, %v", got.event, got.err)
	}
	if rows := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'subscription.removed'`, issue.Key); rows != 1 {
		t.Fatalf("stored removals = %d, want one", rows)
	}
}

func testHeldUndeliverableMention(t *testing.T) {
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	rig := sweepRig{t: t, database: database}
	issue := createTestIssue(t, handler, "LOCK", "A gone mention")
	gone := rig.strandMentions(issue, 1, "10 minutes", false)
	ctx := context.Background()
	owed, _, err := served.undeliverableDeliveries(ctx)
	if err != nil || len(owed) != 1 {
		t.Fatalf("undeliverable attempts = %+v, %v", owed, err)
	}
	call, pid := oneConnectionServer(t, deps)
	type answer struct {
		settled bool
		err     error
	}
	got, samples := storetest.HoldPastTries(t, database, pid, storetest.HeldOwner(store.IssueOwner(issue), store.OwnerHoldStatement), func() answer {
		settled, err := call.settleUndeliverableMention(ctx, owed[0])
		return answer{settled, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got.err != nil || !got.settled {
		t.Fatalf("settle = %t, %v", got.settled, got.err)
	}
	if failed := rig.count(`select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'failed'`, gone); failed != 1 {
		t.Fatalf("failed attempts = %d, want one", failed)
	}
}

func testHeldWithdrawals(t *testing.T) {
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: itemRowSessionListener(t, "btw").URL, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "LOCK", "Withdraw after a hold", "A spec.\n")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "Queued work", "target": "session:s1", "delivery": "btw"}, "alice")
	ctx := context.Background()
	press := &pressTime{done: make(chan struct{})}
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&press.at); err != nil {
		t.Fatal(err)
	}
	close(press.done)
	call, pid := oneConnectionServer(t, deps)
	type answer struct {
		ids    []string
		counts withdrawalCounts
		err    error
	}
	got, samples := storetest.HoldPastTries(t, database, pid, storetest.HeldOwner(store.IssueOwner(issue.Key), store.OwnerHoldStatement), func() answer {
		ids, counts, err := call.recordWithdrawals(ctx, model.Actor{Kind: "user", ID: "alice"}, "s1", "held-turn", []string{message.ID}, press)
		return answer{ids, counts, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got.err != nil || len(got.ids) != 1 || got.ids[0] != message.ID || got.counts.recorded != 1 {
		t.Fatalf("withdrawal = %+v", got)
	}
	if rows := countRows(t, database, `select count(*) from message_deliveries where message_id = $1 and withdrawn_at is not null`, message.ID); rows != 1 {
		t.Fatalf("withdrawn attempts = %d, want one", rows)
	}
}

func testHeldAnswerAgreement(t *testing.T) {
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "LOCK", "Agree with an answer", "A spec.\n")
	askID := openAskAs(t, handler, issue.Key, "session-asking", "Which transport?")
	browserAnswer(t, handler, askID, "alice", "Yes", nil)
	event := answerEventIDsOf(t, database, askID)[0]
	call, pid := oneConnectionServer(t, deps)
	type answer struct {
		agreement answerAgreement
		err       error
	}
	got, samples := storetest.HoldPastTries(t, database, pid, storetest.HeldOwner(store.IssueOwner(issue.Key), store.OwnerHoldStatement), func() answer {
		agreement, err := call.writeAnswerAgreement(context.Background(), "alice", nil, askID, event, true)
		return answer{agreement, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got.err != nil || !got.agreement.Agreed || got.agreement.AgreedAt == nil {
		t.Fatalf("agreement = %+v, %v", got.agreement, got.err)
	}
	if rows := countRows(t, database, `select count(*) from answer_agreements where login = 'alice' and ask_id = $1`, askID); rows != 1 {
		t.Fatalf("stored marks = %d, want one", rows)
	}
}

func testHeldRewriteStart(t *testing.T) {
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{settle: time.Hour})
	id := rig.ask(rewriteQuestion)
	call, pid := oneConnectionServer(t, rig.served.deps)
	type answer struct {
		value   askRewriteAnswer
		project string
		found   bool
		err     error
	}
	got, samples := storetest.HoldPastTries(t, rig.database, pid, storetest.HeldOwner(store.IssueOwner(rig.issue), store.OwnerHoldStatement), func() answer {
		value, project, found, err := call.startAskRewrite(context.Background(), model.Actor{Kind: "user", ID: "alice"}, id, call.deps.RewriteDefine.config.Model)
		return answer{value, project, found, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got.err != nil || !got.found || !got.value.Started {
		t.Fatalf("start rewrite = %+v", got)
	}
	if rows := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1`, id); rows != 1 {
		t.Fatalf("stored rewrite runs = %d, want one", rows)
	}
	if rows := countRows(t, rig.database, `select count(*) from events where type = 'ask.rewriting' and payload->>'id' = $1`, id); rows != 1 {
		t.Fatalf("stored rewrite start events = %d, want one", rows)
	}
}

func testHeldRewriteWrite(t *testing.T, write rewriteRunWrite) {
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "Write a rewrite after a hold", "A spec.\n")
	id := createSessionAsk(t, fixture.handler, fixture.issueKey, "Which region?")
	call, pid := oneConnectionServer(t, fixture.deps)
	run, check := readyRewriteRunWrite(t, context.Background(), call, fixture, id, write)
	got, samples := storetest.HoldPastTries(t, fixture.database, pid, storetest.HeldOwner(store.IssueOwner(fixture.issueKey), store.OwnerHoldStatement), run)
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got != nil {
		t.Fatal(got)
	}
	check()
}

// rewriteRunWrite is one of the writes a person's Rewrite's run makes into its ask under the ask's
// owner: its first rewrite (applyAskRewrite), the refine that read the asking session's answer
// over that first rewrite (applyAskRewriteRefine), or its failure (writeAskRewriteFailure).
type rewriteRunWrite int

const (
	rewriteFirstWrite rewriteRunWrite = iota
	rewriteRefineWrite
	rewriteFailureWrite
)

// readyRewriteRunWrite stores a run of alice's Rewrite of the ask id as rewriting, and for the
// refine writes the run's first rewrite through call too. It answers write, through call on ctx,
// as one call that fails where it refused or wrote nothing, and a check of what it left: the run's
// state, the ask's question, and whether the run's row holds a refine.
func readyRewriteRunWrite(t *testing.T, ctx context.Context, call *server, fixture itemRowFixture, id string, write rewriteRunWrite) (func() error, func()) {
	t.Helper()
	ask, err := call.loadAsk(ctx, fixture.database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	original, err := encodeJSON(askWordingRead(ask))
	if err != nil {
		t.Fatal(err)
	}
	run := askRewriteRun{askID: id, run: uuid.NewString(), person: model.Actor{Kind: "user", ID: "alice"}}
	if _, err := fixture.database.Pool.Exec(ctx, `insert into ask_rewrites (ask_id, run, state, asked_by, original) values ($1, $2, 'rewriting', '{"kind":"user","id":"alice"}', $3)`, id, run.run, original); err != nil {
		t.Fatal(err)
	}
	read := reviewer.Text{Body: ask.Question, Options: ask.Options, Multiple: ask.Multiple}
	first := read
	first.Body = "Which deployment region should we use?"
	edit := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.person}
	question := first.Body
	var applied askRewriteWrite
	if write == rewriteRefineWrite {
		var reason string
		if applied, reason, err = call.applyAskRewrite(ctx, run, read, first, edit); err != nil || reason != "" || applied.at.IsZero() {
			t.Fatalf("the run's first rewrite = %+v, %q, %v", applied, reason, err)
		}
		question = "Which deployment region should the service run in?"
	}
	do := func() error {
		var (
			written askRewriteWrite
			reason  string
			err     error
		)
		switch write {
		case rewriteFailureWrite:
			return call.writeAskRewriteFailure(ctx, run, "The model refused the rewrite.")
		case rewriteRefineWrite:
			refined := first
			refined.Body = question
			refine := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.person, AgentAnswer: true, Original: &applied.original}
			written, reason, err = call.applyAskRewriteRefine(ctx, run, applied, refined, refine)
		default:
			written, reason, err = call.applyAskRewrite(ctx, run, read, first, edit)
		}
		switch {
		case err != nil:
			return err
		case reason != "":
			return fmt.Errorf("rewrite refused: %s", reason)
		case written.at.IsZero():
			return errors.New("the rewrite wrote nothing")
		}
		return nil
	}
	check := func() {
		t.Helper()
		var (
			state     string
			refinedAt *time.Time
		)
		if err := fixture.database.Pool.QueryRow(context.Background(), `select state, refined_at from ask_rewrites where ask_id = $1`, id).Scan(&state, &refinedAt); err != nil {
			t.Fatal(err)
		}
		if write == rewriteFailureWrite {
			if state != model.RewriteFailed {
				t.Fatalf("rewrite state = %q, want %q", state, model.RewriteFailed)
			}
			return
		}
		if got := fixture.askQuestion(t, id); got != question {
			t.Fatalf("rewritten question = %q, want %q", got, question)
		}
		if state != model.RewriteRewritten || (refinedAt != nil) != (write == rewriteRefineWrite) {
			t.Fatalf("rewrite state = %q, refined at %v", state, refinedAt)
		}
	}
	return do, check
}

func testHeldClosedIssueAskSweep(t *testing.T) {
	heldClosedIssueAskSweep(t, func(fixture itemRowFixture) storetest.HeldWaitLock {
		return storetest.HeldOwner(store.IssueOwner(fixture.issueKey), store.OwnerHoldStatement)
	})
}

// TestUndrivenRoomWaitsStayOutsideTheirTransactions holds, for HeldWaitSpan, the room lock of a
// document a writer of an issue's ask states writes after it holds the issue's owner
// (beginAskStatesWrite): the closed issue's final sweep and the repair of a closed issue's asks.
// Each waits for that room before its transaction begins, and its transaction's own lock of the
// room, taken with the document's head (readFork), is granted at once.
func TestUndrivenRoomWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound over a hold longer than 5 s.
	t.Run("closed-issue-asks", func(t *testing.T) {
		heldClosedIssueAskSweep(t, func(fixture itemRowFixture) storetest.HeldWaitLock {
			return storetest.HeldKey(store.RoomKey(fixture.artifactID))
		})
	})
	t.Run("issue-ask-repair", func(t *testing.T) {
		heldIssueAskRepair(t, func(_, document string) storetest.HeldWaitLock {
			return storetest.HeldKey(store.RoomKey(document))
		})
	})
}

// An ask-state write whose hold cannot be read - the issue's documents for the sweep
// (askStatesHold), its closed state for the repair (repairHold) - answers that read's failure and
// begins no transaction, rather than beginning without the hold it needs and waiting for its owner
// or its rooms inside. Each read is made to fail by renaming the table or the column it reads in
// the test's own database, and the name is given back once the begin has answered.
func TestAnAskStatesWriteWhoseHoldCannotBeReadBeginsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		hold         func(*server) askStatesHolder
		unread, mend string
		code         string
	}{
		{
			"askStatesHold", func(s *server) askStatesHolder { return s.askStatesHold },
			`alter table artifact_retirements rename to artifact_retirements_unread`,
			`alter table artifact_retirements_unread rename to artifact_retirements`, "42P01",
		},
		{
			"repairHold", func(s *server) askStatesHolder { return s.repairHold },
			`alter table issues rename column closed_at to closed_at_unread`,
			`alter table issues rename column closed_at_unread to closed_at`, "42703",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "A hold that cannot be read", "A spec.\n")
			call, _ := oneConnectionServer(t, fixture.deps)
			ctx := context.Background()
			if _, err := fixture.database.Pool.Exec(ctx, row.unread); err != nil {
				t.Fatalf("make the hold's read fail: %v", err)
			}
			tx, reserved, err := call.beginAskStatesWrite(ctx, fixture.issueKey, row.hold(call))
			if _, mended := fixture.database.Pool.Exec(ctx, row.mend); mended != nil {
				t.Fatalf("give the name back: %v", mended)
			}
			if tx != nil {
				_ = tx.Rollback(ctx)
				reserved.Release()
				t.Fatal("the write began its transaction although its hold could not be read")
			}
			if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != row.code {
				t.Fatalf("the begin answered %v, want the hold's read failing with SQLSTATE %s", err, row.code)
			}
		})
	}
}

// heldClosedIssueAskSweep runs a closed issue's final sweep (sweepClosedIssueAsksTx) on a
// connection of its own while another session holds the lock that held picks from the issue's
// fixture, past HeldWaitSpan, requires the sweep to have waited on that lock's hold statement with
// no transaction of its own open, and that it wrote the issue's ask block resolved once the lock
// was given back.
func heldClosedIssueAskSweep(t *testing.T, held func(itemRowFixture) storetest.HeldWaitLock) {
	fixture := newItemRowFixture(t, testServerOptions{}, "A closed issue's sweep", closeDecision)
	registerTwoBuilds(t, fixture.database)
	awaitIndexedAskBlock(t, fixture.handler, fixture.artifactID, "close-decision", "Ship it?")
	awaitSettled(t, fixture.database, fixture.artifactID)
	id := requireBlockAsk(t, fixture.handler, fixture.issueKey, fixture.artifactID, "close-decision")
	ctx := context.Background()
	// A close by an older build withdrew the row but left its document's block open.
	resolution, err := encodeJSON(model.AskResolution{Kind: model.AskResolutionWithdrawn, Reason: "Issue closed.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.Pool.Exec(ctx, `update asks set state = 'resolved', resolution = $2 where id = $1`, id, resolution); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, fixture.issueKey); err != nil {
		t.Fatal(err)
	}
	call, pid := oneConnectionServer(t, fixture.deps)
	counted := &countedAskStateWrites{API: call.deps.Docs}
	call.deps.Docs = counted
	lock := held(fixture)
	got, samples := storetest.HoldPastTries(t, fixture.database, pid, lock, func() error {
		return call.sweepClosedIssueAsksTx(ctx, fixture.issueKey, nil, model.Actor{Kind: "user", ID: "alice"})
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatal(got)
	}
	if counted.writes.Load() == 0 {
		t.Fatal("the closed issue's sweep wrote no ask states")
	}
	markdown, _, err := fixture.deps.Docs.TextWithToken(ctx, fixture.artifactID)
	if err != nil || !strings.Contains(markdown, `state="resolved"`) {
		t.Fatalf("the sweep's stored block state = %q, %v, want resolved", markdown, err)
	}
}

func testHeldIssueAskRepair(t *testing.T) {
	heldIssueAskRepair(t, func(key, _ string) storetest.HeldWaitLock {
		return storetest.HeldOwner(store.IssueOwner(key), store.OwnerHoldStatement)
	})
}

// heldIssueAskRepair runs the ask repair of a closed issue whose close withdrew none of its asks
// (repairIssueAsksOf) on a connection of its own while another session holds the lock that held
// picks from the issue's key and its spec's document id, past HeldWaitSpan, requires the repair to
// have waited on that lock's hold statement with no transaction of its own open, and that it
// withdrew the issue's ask once the lock was given back.
func heldIssueAskRepair(t *testing.T, held func(key, document string) storetest.HeldWaitLock) {
	fixture := newRepairFixture(t)
	issue := createInteractionIssue(t, fixture.handler, "LOCK", "An older close", "Context.\n")
	id := createSessionAsk(t, fixture.handler, issue.Key, "Which region?")
	actor := model.Actor{Kind: "user", ID: "alice"}
	closeWithoutWithdrawing(t, fixture, issue.Key, &actor, time.Now().Add(-time.Hour))
	call, pid := oneConnectionServer(t, fixture.deps)
	type answer struct {
		repaired IssueAskRepair
		err      error
	}
	lock := held(issue.Key, issue.PrimaryArtifactID)
	got, samples := storetest.HoldPastTries(t, fixture.database, pid, lock, func() answer {
		repaired, err := call.repairIssueAsksOf(context.Background(), issue.Key, nil)
		return answer{repaired, err}
	})
	samples.RequireOutside(t, lock.Statement)
	if got.err != nil || got.repaired.Withdrawn != 1 {
		t.Fatalf("repair = %+v, %v", got.repaired, got.err)
	}
	requireWithdrawn(t, fixture.handler, issue.Key, id, actor)
}

func testHeldParentStatusFix(t *testing.T) {
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "A done parent", "A spec.\n")
	created := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LOCK", "title": "Open child", "parent": fixture.issueKey, "force": true}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create child: %d %s", created.Code, created.Body.String())
	}
	child := decodeBody[model.Issue](t, created)
	ctx := context.Background()
	if _, err := fixture.database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, fixture.issueKey); err != nil {
		t.Fatal(err)
	}
	issues, err := readParentStatusFixIssues(ctx, fixture.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	steps := parentStatusFixSteps(issues)
	if len(steps) != 1 || steps[0].key != child.Key {
		t.Fatalf("fix's initial plan = %+v, want the child's unlink", steps)
	}
	call, pid := oneConnectionServer(t, fixture.deps)
	type answer struct {
		steps  []parentStatusFixStep
		locked bool
		err    error
	}
	// This site plans under the child's owner and rolls back: its witness is its SELECT of issues in
	// another virtualtransaction than its waits, with no write (storetest.HeldWaitLock.ReadingOnly).
	held := storetest.HeldOwner(store.IssueOwner(child.Key), store.OwnerHashHoldStatement).ReadingOnly("api.planParentStatusFixUnderLocks")
	got, samples := storetest.HoldPastTries(t, fixture.database, pid, held, func() answer {
		steps, locked, err := call.planParentStatusFixUnderLocks(ctx, steps)
		return answer{steps, locked, err}
	})
	samples.RequireOutside(t, store.OwnerHashHoldStatement)
	if read := samples.Transactions; read == nil || !strings.Contains(read.ReadQuery, "select key, status, parent_key from issues") {
		t.Fatalf("the fix's read witness = %+v, want its SELECT of the issues it plans for", read)
	}
	if got.err != nil || !got.locked || len(got.steps) != 1 || got.steps[0].key != child.Key || !got.steps[0].reparent {
		t.Fatalf("fix's locked plan = %+v", got)
	}
	// This site only plans and rolls back. Apply its returned production step after that
	// transaction ends, to check that the plan is usable and its unlink becomes visible.
	if _, err := call.writeIssueAgainOnStale(ctx, got.steps[0].call(ctx)); err != nil {
		t.Fatalf("apply planned unlink: %v", err)
	}
	var parent *string
	if err := fixture.database.Pool.QueryRow(ctx, `select parent_key from issues where key = $1`, child.Key).Scan(&parent); err != nil || parent != nil {
		t.Fatalf("child's parent after planned unlink = %v, %v", parent, err)
	}
}
