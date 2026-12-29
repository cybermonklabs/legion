package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskInputStandingChangesOweNoticesToExactRunningAttempts(t *testing.T) {
	t.Parallel()
	dependent := func(id, input string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{input}}
	}
	f := newTaskSettlementFixture(t, joinedTask(), dependent("middle", "join"),
		dependent("direct", "join"), dependent("indirect", "middle"), dependent("unconfirmed", "join"),
		map[string]any{"id": "unrelated", "role": "reviewer"}, reviewOfJoin("pass"), reviewOfJoin("fail"), reviewOfJoin("recheck"))
	source := f.take(t, "join", f.team)
	producer := f.reportJoin(t, source, taskWorkflowHead, taskWorkflowHead)
	middle := f.take(t, "middle", f.team)
	bridge := f.worker(t, "session-middle")
	f.reportReview(t, middle, f.confirmAt(t, middle, bridge, taskWorkflowHead), bridge, "pass")

	want := make(map[string]string)
	for _, task := range []string{"direct", "indirect", "unrelated"} {
		attempt := f.take(t, task, f.team)
		session := "session-" + task
		if task == "direct" {
			session = tourRecipient
		}
		worker := f.worker(t, session)
		f.confirmAt(t, attempt, worker, taskWorkflowHead)
		if task != "unrelated" {
			want[worker.Token] = attempt
		}
	}
	f.take(t, "unconfirmed", f.team)
	if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
		t.Fatalf("notice before standing changed = %+v", notices)
	}

	first := f.take(t, "pass", f.team)
	checker := f.worker(t, "session-attester")
	binding := f.confirmAt(t, first, checker, taskWorkflowHead)
	receipt := f.reportReview(t, first, binding, checker, "pass")
	if attempt := taskAttemptIn(t, f.workflow(t), first); !attempt.PassStands || len(attempt.Independent) != 1 {
		t.Fatalf("the initial attestation did not stand independently: %+v", attempt)
	}
	assertTaskNoticeDeliveries(t, taskNoticeDeliveries(t, f), want, source, taskWorkflowHead, "attested", receipt.ID)

	failure := f.take(t, "fail", f.team)
	failing := f.worker(t, "session-failing")
	failed := f.reportReview(t, failure, f.confirmAt(t, failure, failing, taskWorkflowHead), failing, "fail")
	after := f.workflow(t)
	next := taskSlotIn(t, after, "join").Attempt
	if next == "" || next == source || len(after.FailureRounds) != 0 {
		t.Fatalf("the failure did not reopen the source and finish its round: %s to %s, rounds %+v", source, next, after.FailureRounds)
	}
	for session, attempt := range want {
		input := source
		if session == "session-indirect" {
			input = middle
		}
		wantInputs := []workflowstore.AttemptInput{{Attempt: input}}
		if a := taskAttemptIn(t, after, attempt); !a.Current || len(a.Launches) != 1 ||
			a.LatestLaunch().Retired || !slices.Equal(a.Inputs, wantInputs) {
			t.Fatalf("noticing a failed input changed its running dependent: %+v", a)
		}
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 4 {
		t.Fatalf("notices after both changes = %+v, want exactly four", notices)
	}
	assertTaskNoticeDeliveries(t, notices[2:], want, source, taskWorkflowHead, "failed", failed.ID)

	wantStatus(t, "replay the original attestation submission", f.submit(t, first, binding, checker,
		report.Facts{Summary: "Review pass", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	if notices := taskNoticeDeliveries(t, f); len(notices) != 4 {
		t.Fatalf("replayed report added a dependent notice: %+v", notices)
	}

	f.reportFor(t, next, f.confirmAt(t, next, producer, taskWorkflowHead), producer,
		report.Facts{Summary: "Fixed work", Verdict: "pass", Commit: lifecycleNextHead})
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	recheck := f.take(t, "recheck", f.team)
	revision := f.reportFor(t, recheck, f.confirmAt(t, recheck, checker, lifecycleNextHead), checker,
		report.Facts{Summary: "Revised work passes", Verdict: "pass", Commit: lifecycleNextHead, Body: "{}"})
	notices = taskNoticeDeliveries(t, f)
	if len(notices) != 6 {
		t.Fatalf("notices after attesting the revised input = %+v, want two more for the original dependents", notices)
	}
	assertTaskNoticeDeliveries(t, notices[4:], want, next, lifecycleNextHead, "attested", revision.ID)
	direct := slices.IndexFunc(notices[4:], func(n taskNoticeDelivery) bool {
		return n.Target == "session:"+tourRecipient
	})
	if direct < 0 {
		t.Fatal("the revised input did not owe the direct dependent a notice")
	}
	post := notices[4+direct].ID
	relaySeededIntents(t, f.served, f.database, post)
	delivery, err := loadCommentDelivery(t.Context(), f.database.Pool, post, "session:"+tourRecipient, 1)
	if err != nil || delivery.State != model.DeliveryStateSent || deref(delivery.SessionID) != tourRecipient || delivery.EnvelopeID == nil {
		t.Fatalf("relay delivery of %s = %+v, %v, want a sent envelope for %s", post, delivery, err, tourRecipient)
	}
}

func TestTaskInputFailureFromCheckSettlementOwesOneNotice(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t, joinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"join"}})
	source := f.take(t, "join", f.team)
	f.reportJoin(t, source, taskWorkflowHead, taskWorkflowHead)
	dependent := f.take(t, "dependent", f.team)
	worker := f.worker(t, "session-dependent")
	f.confirmAt(t, dependent, worker, taskWorkflowHead)
	attempt := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	proof := checkStateAt{check: "functional-proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	receipt := f.reportFor(t, attempt, binding, tester, report.Facts{Summary: "Test recorded", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
		t.Fatalf("a pending check sent a notice: %+v", notices)
	}

	proof.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, proof)
	f.requireStoredDecision(t, receipt.ID, "fail")
	f.publishAt(t, taskWorkflowHead, nil, proof)
	assertTaskNoticeDeliveries(t, taskNoticeDeliveries(t, f), map[string]string{worker.Token: dependent},
		source, taskWorkflowHead, "failed", receipt.ID)
}

func TestTaskAcceptanceDoesNotAnnounceAnAttestation(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t, joinedTask(),
		map[string]any{"id": "accept", "role": "acceptance", "attests": []string{"join"}},
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"join"}})
	source := f.take(t, "join", f.team)
	f.reportJoin(t, source, taskWorkflowHead, taskWorkflowHead)
	dependent := f.take(t, "dependent", f.team)
	worker := f.worker(t, "session-dependent")
	f.confirmAt(t, dependent, worker, taskWorkflowHead)

	owner := f.worker(t, "session-architect")
	wantStatus(t, "the daemon names the architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	accept := f.take(t, "accept", f.team)
	f.reportFor(t, accept, f.confirmAt(t, accept, owner, taskWorkflowHead), owner,
		report.Facts{Summary: "Accepted the work", Verdict: "pass", Commit: taskWorkflowHead})
	if a := taskAttemptIn(t, f.workflow(t), accept); !a.PassStands {
		t.Fatalf("the acceptance itself did not stand: %+v", a)
	}
	if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
		t.Fatalf("acceptance announced an independent attestation: %+v", notices)
	}
}

func TestTaskInputPassRevocationOwesNoticeWithoutAFailureReport(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t, joinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"test"}})
	source := f.take(t, "join", f.team)
	f.reportJoin(t, source, taskWorkflowHead, taskWorkflowHead)
	attempt := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	pass := checkStateAt{check: "functional-proof", state: "yes", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, pass)
	receipt := f.reportFor(t, attempt, binding, tester, report.Facts{Summary: "Test passed", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "pass")
	dependent := f.take(t, "dependent", f.team)
	worker := f.worker(t, "session-dependent")
	f.confirmAt(t, dependent, worker, taskWorkflowHead)

	pass.state, pass.reason = "no", "no_result"
	f.publishAt(t, taskWorkflowHead, nil, pass)
	if a := taskAttemptIn(t, f.workflow(t), attempt); a.PassStands || !a.Current || a.Decision == "fail" {
		t.Fatalf("test report %+v, want a retained result that no longer stands and no failure", a)
	}
	assertTaskNoticeDeliveries(t, taskNoticeDeliveries(t, f), map[string]string{worker.Token: dependent},
		attempt, taskWorkflowHead, "lost standing", receipt.ID)
}

type taskNoticeDelivery struct {
	ID     string
	Target string
	Body   string
	Type   string
	Mode   string
}

func taskNoticeDeliveries(t *testing.T, f taskSettlementFixture) []taskNoticeDelivery {
	t.Helper()
	rows, err := f.database.Pool.Query(t.Context(), `
		select c.id::text, i.target, c.body, event.type, i.delivery
		from delivery_intents i
		join comments c on c.id = i.post_id
		join comment_mentions m on m.comment_id = c.id and m.target = i.target
		join comment_deliveries d on d.comment_id = c.id and d.target = i.target and d.attempt = i.attempt and d.state = 'pending'
		join events event on event.id = i.event_id and event.issue_key = c.issue_key
		  and event.payload->>'id' = c.id::text
		where c.issue_key = $1 and i.post_kind = 'comment' and i.state = 'pending'
		order by event.seq
	`, f.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[taskNoticeDelivery])
	if err != nil {
		t.Fatal(err)
	}
	return notices
}

func assertTaskNoticeDeliveries(t *testing.T, got []taskNoticeDelivery, want map[string]string, input, revision, status, receipt string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s input notices = %+v, want one durable message per running dependent %v", status, got, want)
	}
	seen := make(map[string]bool)
	for _, notice := range got {
		session, routed := strings.CutPrefix(notice.Target, "session:")
		attempt, expected := want[session]
		if !routed || !expected || seen[session] || notice.Type != "comment.created" || notice.Mode != "aside" {
			t.Fatalf("%s input delivered to the wrong recipient or without its source event: %+v", status, notice)
		}
		seen[session] = true
		for _, part := range []string{attempt, input, revision, status, receipt} {
			if !strings.Contains(notice.Body, part) {
				t.Fatalf("notice to %s = %q, want it to include %q", session, notice.Body, part)
			}
		}
	}
}

func TestTaskNoticeMessagesTakeTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newStoreWriterRig(t)
	for _, tc := range []struct {
		name  string
		issue *string
	}{
		{name: "issue notices", issue: &rig.issue},
		{name: "direct notices"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := graphstore.LatestEvent
			steps := rig.objectNodeSteps("the notice", "comments", "insert into comments (")
			if tc.issue != nil {
				steps = append([]storeStep{ownerLockStep(store.IssueOwner(*tc.issue))}, steps...)
			} else if err := rig.database.Pool.QueryRow(ctx, `
				select id from events where issue_key = $1 order by id desc limit 1`, rig.issue).Scan(&cause); err != nil {
				t.Fatalf("read a committed cause for the direct notices: %v", err)
			}
			writer := storeWriter{
				name:  tc.name,
				steps: steps,
				ready: func(t *testing.T, _ context.Context) storeWriterRun {
					notices := []taskNoticeMessage{
						{session: "s1", body: "First task notice."},
						{session: "s2", body: "Second task notice."},
					}
					return storeWriterRun{write: func() error {
						appended, err := writeTaskNoticeBatch(ctx, rig.callStore, rig.direct.deps.Events, tc.issue, cause, notices)
						if err != nil {
							return err
						}
						if len(appended) != len(notices) || appended[0].ID >= appended[1].ID {
							return fmt.Errorf("appended events = %+v, want two events in write order", appended)
						}
						for i, notice := range notices {
							event := appended[i]
							payload, ok := event.Payload.(model.CommentEventPayload)
							if !ok || len(payload.Mentions) != 1 || payload.Mentions[0].Target != "session:"+notice.session || payload.Body != notice.body {
								return fmt.Errorf("event %d has payload %+v, want the notice to %s", event.ID, event.Payload, notice.session)
							}
							wantCause := cause
							if wantCause == graphstore.LatestEvent {
								wantCause = event.ID
							}
							var nodeCause int64
							err := rig.database.Pool.QueryRow(ctx, `
								select source_event from graph_nodes where kind = 'comment' and id = $1`,
								payload.ID).Scan(&nodeCause)
							if err != nil || nodeCause != wantCause {
								return fmt.Errorf("notice %s has node cause %d (%v), want %d", payload.ID, nodeCause, err, wantCause)
							}
						}
						return nil
					}}
				},
			}
			requireTheWrittenOrderAdmits(t, writer)
			requireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}

// TestTaskSystemNoticeIsADirectPost keeps a cancelled worker's notice in its own conversation,
// with the system as author. A writer that leaves it on the message side fails the event check;
// treating every direct author as a person lets the take succeed instead of refusing it.
func TestTaskSystemNoticeIsADirectPost(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	body := directText("The task was cancelled")
	emitted, err := writeTaskNoticeBatch(t.Context(), rig.database, rig.served.deps.Events, nil, graphstore.LatestEvent,
		[]taskNoticeMessage{{session: directSession, body: body}})
	if err != nil || len(emitted) != 1 {
		t.Fatalf("write the worker's notice: events=%+v err=%v", emitted, err)
	}
	event := emitted[0]
	payload, ok := event.Payload.(model.CommentEventPayload)
	if !ok || event.Type != "comment.created" || event.Notify || payload.Author.Kind != "system" ||
		payload.Author.ID != "dispatch-task-workflow" || deref(payload.DirectSessionID) != directSession ||
		payload.IssueKey != nil || payload.ArtifactID != nil || payload.Body != body {
		t.Fatalf("the worker's notice is not its system-authored direct post: %+v", event)
	}
	relaySeededIntents(t, rig.served, rig.database, payload.ID)
	read := bearerRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+payload.ID+"?session="+directSession, nil)
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), body) {
		t.Fatalf("the worker cannot read its notice: %d %s", read.Code, read.Body.String())
	}
	outside := bearerRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+payload.ID+"?session="+strangerSession, nil)
	requireDirectRefusal(t, "another session's read of the notice", outside, http.StatusForbidden, "THREAD_FORBIDDEN", body)
	taken := bearerRequest(t, rig.handler, http.MethodPut, "/api/v2/comments/"+payload.ID+"/deliveries/1/state",
		map[string]any{"state": "accepted", "actor": sessionActorOf(directSession)})
	requireDirectRefusal(t, "the worker's take of a system notice", taken, http.StatusConflict, "ACCEPT_NOT_WRITTEN_BY_PERSON", body)
	answered := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+payload.ID+"/direct-replies",
		sessionAnswerOf(directSession, "The cancellation is understood."))
	if answered.Code != http.StatusCreated {
		t.Fatalf("the worker cannot answer the system's notice: %d %s", answered.Code, answered.Body.String())
	}
}

func writeTaskNoticeBatch(ctx context.Context, database *store.Store, broker *events.Broker, issue *string, cause int64, notices []taskNoticeMessage) ([]model.Event, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	appended, err := appendTaskNoticeMessages(ctx, tx, broker, issue, cause, notices)
	if err != nil {
		return nil, err
	}
	return appended, tx.Commit(ctx)
}
