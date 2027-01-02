package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// Both outbox paths keep a bare native stamp pending past the duplicate window.
// Routine work, recorded retries, and adopted attempts still expire at their bounds.
func TestOutboxPathsApplyRetryExpiry(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"event batch", "intent pass"} {
		for _, prior := range []struct {
			name              string
			tried, routine    bool
			count             int
			lastError         any
			committed, opened int
			firstTryHours     int
			hours             int
		}{
			{name: "routine never tried", routine: true, committed: 25, hours: 24},
			{name: "older attempt adopted without a recorded try", committed: 23, opened: 73, hours: 72},
			{name: "deliberate never tried past the duplicate window", committed: 73, hours: 72},
			{name: "tried without a recorded answer", tried: true, committed: 73, hours: 24},
			{name: "tried with a recorded failure", tried: true, lastError: "service starting", committed: 73},
			{name: "late first 503 with a later send's outcome unknown", tried: true, committed: 73, firstTryHours: 30,
				count: 1, lastError: "service starting", hours: 72},
			{name: "older writer counted a retry", count: 3, lastError: "service starting", committed: 25},
			{
				name:  "adopted 50 hours after its attempt opened, tried at its adoption without a recorded answer",
				tried: true, committed: 23, opened: 73, hours: 72,
			},
		} {
			t.Run(path+"/"+prior.name, func(t *testing.T) {
				t.Parallel()
				const expiredSession, freshSession = "s-expired", "s-fresh"
				listener := newStandInListener(t, map[string]string{expiredSession: answersStored, freshSession: answersStored}, nil)
				rig := newRelayRig(t, listener)
				expiredPost := rig.mention(t, "The expired mention.", nil, "session:"+expiredSession)
				freshPost := rig.mention(t, "The fresh mention.", nil, "session:"+freshSession)
				expired := requireCommittedIntents(t, rig.database, expiredPost, 1)[0]
				if prior.routine {
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update comment_deliveries set requested_by = '{"kind":"system","id":"dispatch"}'
						where comment_id = $1 and attempt = 1
					`, expiredPost); err != nil {
						t.Fatalf("record the routine requester on the untried attempt: %v", err)
					}
				}
				fresh := requireCommittedIntents(t, rig.database, freshPost, 1)[0]
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update delivery_intents
					set created_at = now() - make_interval(hours => $4),
					    first_tried_at = case when $2 then now() - make_interval(hours => $4 - $6::integer) else null end,
					    last_error = $3, attempt_count = $5
					where id = $1
				`, expired.ID, prior.tried, prior.lastError, prior.committed, prior.count, prior.firstTryHours); err != nil {
					t.Fatalf("age the expired intent: %v", err)
				}
				if prior.opened != 0 {
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update comment_deliveries set created_at = now() - make_interval(hours => $3)
						where comment_id = $1 and target = $2 and attempt = 1
					`, expiredPost, "session:"+expiredSession, prior.opened); err != nil {
						t.Fatalf("open the adopted intent's attempt before its adoption: %v", err)
					}
				}
				if path == "intent pass" {
					// A fresh first attempt is eligible for the pass only after its event is published.
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update event_delivery_state set published_at = now()
						where id = any($1::bigint[])
					`, []int64{eventOfPost(t, rig.database, "comment.created", expiredPost), eventOfPost(t, rig.database, "comment.created", freshPost)}); err != nil {
						t.Fatalf("publish the events for the intent pass: %v", err)
					}
				}
				box := holding(t, rig.deps(t))
				unknown := prior.tried && prior.opened == 0 && prior.lastError == nil
				if path == "event batch" {
					if end := box.scan(context.Background(), unfenced{}); end.failed || end.fenced || end.natsLost {
						t.Fatalf("the event scan ended %+v", end)
					}
				} else {
					_, failed, fenced, _ := box.relayDueIntents(context.Background(), unfenced{}, false)
					if failed || fenced {
						t.Fatalf("the intent pass failed=%v fenced=%v", failed, fenced)
					}
				}

				// This same path and listener must take the fresh send; otherwise zero expired sends
				// would also be consistent with a test that never observed sends at all.
				if sends := listener.sendsUnder(fresh.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Fatalf("the fresh control's sends = %v, want one stored send", sends)
				}
				if got := intentByID(t, rig.database, fresh.ID); got.State != model.IntentSent {
					t.Fatalf("the fresh control's intent = %+v, want sent", got)
				}
				if sends := listener.sendsUnder(expired.DedupeID); len(sends) != 0 {
					t.Fatalf("the expired intent's sends = %v, want none", sends)
				}
				got := intentByID(t, rig.database, expired.ID)
				attempt := commentAttempt(t, rig.database, expiredPost, "session:"+expiredSession, 1)
				if unknown {
					if got.State != model.IntentPending || got.FirstTriedAt == nil || got.AttemptCount != 0 ||
						got.LastError != nil || attempt.state != model.DeliveryStatePending || attempt.failure != nil ||
						commentReceipts(t, rig.database, expiredPost, "session:"+expiredSession, 1) != 0 {
						t.Fatalf("expired intent = %+v, attempt = %+v; want the stamp preserved and both rows pending without a receipt", got, attempt)
					}
					return
				}
				if got.State != model.IntentFailed || got.LastError == nil || attempt.state != model.DeliveryStateFailed ||
					attempt.failure == nil || *attempt.failure != *got.LastError {
					t.Fatalf("expired intent = %+v, attempt = %+v; want both failed with the same reason", got, attempt)
				}
				if prior.tried && (prior.lastError == nil || prior.firstTryHours > 0) && !strings.Contains(*got.LastError, "may already have been delivered") {
					t.Fatalf("the prior send's outcome is unknown, but the failure says %q", *got.LastError)
				}
				if !prior.tried && prior.count == 0 && !strings.Contains(*got.LastError, "not sent") {
					t.Fatalf("the untried intent's failure = %q, want it to say not sent", *got.LastError)
				}
				if prior.lastError != nil && prior.firstTryHours == 0 && *got.LastError != prior.lastError.(string) {
					t.Fatalf("the expired intent's last error = %q, want %q verbatim", *got.LastError, prior.lastError)
				}
				if hours, named := boundHours(*got.LastError); prior.hours != 0 && (!named || hours != prior.hours) {
					t.Fatalf("the expired intent's failure = %q, want it to name its bound, %d hours", *got.LastError, prior.hours)
				}
				if receipts := commentReceipts(t, rig.database, expiredPost, "session:"+expiredSession, 1); receipts != 1 {
					t.Fatalf("the expired attempt has %d receipts, want one", receipts)
				}
			})
		}
	}
}

func TestAQueuedDeliberatePostRetriesItsLateFirst503AfterRestart(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"message", "mention"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			const session = "s-aged-deliberate"
			listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
			rig := newRelayRig(t, listener)
			post := func(body string) model.DeliveryIntent {
				t.Helper()
				var id string
				if kind == "message" {
					id = rig.directMessage(t, session, body)
				} else {
					id = rig.mention(t, body, nil, "session:"+session)
				}
				return requireCommittedIntents(t, rig.database, id, 1)[0]
			}
			first, waiting, later := post("First post."), post("Waiting deliberate post."), post("Later deliberate post.")
			for _, intent := range []model.DeliveryIntent{first, waiting, later} {
				execOne(t, rig, "publish the event before relaying its send", `
					update events set published_at = now() where id = $1
				`, *intent.EventID)
			}
			pass := func(box *Outbox) {
				t.Helper()
				if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
					t.Fatalf("the relay pass failed=%t fenced=%t", failed, fenced)
				}
			}
			verifySend := func(sends []standInSend, index int, intent model.DeliveryIntent, answer string) {
				t.Helper()
				if len(sends) <= index || sends[index].key != intent.DedupeID ||
					sends[index].session != session || sends[index].answered != answer {
					t.Fatalf("listener requests %v, want request %d under %q to %s with %s", sends, index+1, intent.DedupeID, session, answer)
				}
			}

			box := holding(t, rig.deps(t))
			pass(box)
			sends := listener.allSends()
			verifySend(sends, 0, first, sendOutage)
			if len(sends) != 1 {
				t.Fatalf("listener requests %v, want only the predecessor's 503", sends)
			}
			if before := intentByID(t, rig.database, waiting.ID); before.FirstTriedAt != nil || before.AttemptCount != 0 || before.State != model.IntentPending {
				t.Fatalf("the waiting post left %+v, want it pending with no try", before)
			}
			ageIntent(t, rig.database, first.ID, 25*time.Hour)
			ageIntent(t, rig.database, waiting.ID, 25*time.Hour)
			pass(box)
			sends = listener.allSends()
			verifySend(sends, 1, waiting, sendOutage)
			after := intentByID(t, rig.database, waiting.ID)
			if len(sends) != 2 || after.State != model.IntentPending || after.AttemptCount != 1 ||
				after.FirstTriedAt == nil || after.FirstTriedAt.Before(after.CreatedAt.Add(24*time.Hour)) ||
				after.NextAttemptAt == nil || after.LastError == nil || !strings.Contains(*after.LastError, "service starting") {
				t.Fatalf("the late first 503 left %+v with listener requests %v, want one counted retry still pending ahead of the later post", after, sends)
			}
			if prior := intentByID(t, rig.database, first.ID); prior.State != model.IntentFailed || prior.AttemptCount != 1 {
				t.Fatalf("the predecessor left %+v, want its early counted retry to expire without another send", prior)
			}

			_, restarted := relayAPI(t, rig.database, rig.broker, listener.url)
			deps := rig.deps(t)
			deps.Intents = restarted.RelayIntent
			successor := holding(t, deps)
			dueIntent(t, rig.database, waiting.ID)
			pass(successor)
			sends = listener.allSends()
			verifySend(sends, 2, waiting, sendOutage)
			if retried := intentByID(t, rig.database, waiting.ID); len(sends) != 3 ||
				retried.State != model.IntentPending || retried.AttemptCount != 2 ||
				retried.FirstTriedAt == nil || !retried.FirstTriedAt.Equal(*after.FirstTriedAt) {
				t.Fatalf("the successor's refusal left %+v with listener requests %v, want the same stamp and a second counted retry", retried, sends)
			}

			listener.answer(session, answersStored)
			dueIntent(t, rig.database, waiting.ID)
			pass(successor)
			sends = listener.allSends()
			verifySend(sends, 3, waiting, sendStored)
			verifySend(sends, 4, later, sendStored)
			if len(sends) != 5 {
				t.Fatalf("listener requests %v, want three refusals and two stored sends", sends)
			}
			rig.requireSentInOrder(t, session, []model.DeliveryIntent{waiting, later})
		})
	}
}

func TestDeliberateMailToAnAlreadyVacantRoleWaitsForItsFirstHolder(t *testing.T) {
	t.Parallel()
	role, holder := contracts.ControllerRoleToken("unclaimed"), "s-first-holder"
	clock := clocktest.Held()
	listener := newStandInListener(t, map[string]string{holder: answersStored}, nil)
	rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = clock })
	post := createdID(t, "the message to the unclaimed role", dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+relayIssue+"/messages", map[string]any{
			"body": "For the first reviewer.", "target": "role:" + role, "delivery": "steer",
		}))
	intent := requireCommittedIntents(t, rig.database, post, 1)[0]
	execOne(t, rig, "publish the message's event", `update events set published_at = now() where id = $1`, *intent.EventID)
	box := holding(t, rig.deps(t))
	pass := func() {
		t.Helper()
		if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
			t.Fatalf("the relay pass failed=%t fenced=%t", failed, fenced)
		}
	}
	pass()
	waiting := intentByID(t, rig.database, intent.ID)
	if waiting.State != model.IntentPending || waiting.AttemptCount != 1 || waiting.LastError == nil ||
		!strings.Contains(*waiting.LastError, "no holder for role") || len(listener.allSends()) != 0 {
		t.Fatalf("opening lookup for the vacant role left %+v and sends %v, want a pending recorded refusal", waiting, listener.allSends())
	}
	clock.StepWall(26 * time.Hour)
	listener.moveRole(role, holder)
	dueIntent(t, rig.database, intent.ID)
	pass()
	rig.requireSentInOrder(t, holder, []model.DeliveryIntent{intent})
	sends := listener.allSends()
	if len(sends) != 1 || sends[0].key != intent.DedupeID || sends[0].role != role || sends[0].answered != sendStored {
		t.Fatalf("hour 26: listener sends %v, want one stored send for the original role and key", sends)
	}
}

func TestVacantRoleKeepsDeliberateMailThroughItsOriginalWindow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		returns       time.Duration
		routine       bool
		answerCrosses bool
		older         bool
		uncertain     bool
	}{
		{name: "holder returns at hour 26", returns: 26 * time.Hour},
		{name: "holder returns at hour 73", returns: 73 * time.Hour},
		{name: "the final refusal arrives past hour 72", returns: 72*time.Hour - time.Minute, answerCrosses: true},
		{name: "expiry of a counted refusal without a first try time", returns: 73 * time.Hour, older: true},
		{name: "expiry after a later unconfirmed store", returns: 73 * time.Hour, uncertain: true},
		{name: "routine refusal still ends after an hour", routine: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			role := contracts.ControllerRoleToken("vacant")
			const oldHolder, nextHolder = "s-before-gap", "s-after-gap"
			clock := clocktest.Held()
			started := clock.Now()
			listener := newStandInListenerWithRefusal(t, map[string]string{
				oldHolder: answersRoleNotKept, nextHolder: answersStored,
			}, map[string]string{role: oldHolder}, func(listenerwire.SendRequest) bool {
				if row.answerCrosses && clock.Now().Sub(started) > 46*time.Hour {
					clock.StepWall(2 * time.Minute)
				}
				return false
			})
			rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = clock })
			message := createdID(t, "the message addressed to the role", dispatchAs(t, rig.handler, http.MethodPost,
				"/api/v1/issues/"+relayIssue+"/messages", map[string]any{
					"body": "Read this after taking the role.", "target": "role:" + role, "delivery": "steer",
				}))
			intent := requireCommittedIntents(t, rig.database, message, 1)[0]
			if row.routine {
				execOne(t, rig, "record a system requester before the routine intent is selected", `
					update message_deliveries set requested_by = '{"kind":"system","id":"dispatch"}'
					where message_id = $1 and attempt = 1
				`, message)
			}
			execOne(t, rig, "publish the message's event", `update events set published_at = now() where id = $1`, *intent.EventID)

			box := holding(t, rig.deps(t))
			pass := func() {
				t.Helper()
				if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
					t.Fatalf("the relay pass failed=%t fenced=%t", failed, fenced)
				}
			}
			clock.StepWall(2 * time.Hour)
			pass()
			sends := listener.allSends()
			if len(sends) != 1 || sends[0].role != role || sends[0].session != oldHolder ||
				sends[0].key != intent.DedupeID || sends[0].answered != sendRoleNotKept || listener.holderOf(role) != "" {
				t.Fatalf("UNKNOWN: listener requests %v, holder %q; want one role_not_kept 404 for %s under %s",
					sends, listener.holderOf(role), role, intent.DedupeID)
			}
			first := intentByID(t, rig.database, intent.ID)
			if first.LastError == nil || !strings.Contains(*first.LastError, "nothing was kept") {
				t.Fatalf("UNKNOWN: the relay did not record the listener refusal: %+v", first)
			}
			t.Logf("hour 2: reached HTTP 404 role_not_kept for %s under %s, relay state %s", role, intent.DedupeID, first.State)
			if row.routine {
				if first.State != model.IntentFailed {
					t.Fatalf("the routine intent after the 404 is %+v, want a failed attempt with the listener's explanation", first)
				}
				return
			}
			if first.State != model.IntentPending || first.AttemptCount != 1 || first.NextAttemptAt == nil {
				t.Fatalf("hour 2 role_not_kept ended the deliberate send: state=%s, tries=%d, next=%v; want it owed under %s",
					first.State, first.AttemptCount, first.NextAttemptAt, intent.DedupeID)
			}

			clock.StepWall(-2 * time.Hour)
			ageIntent(t, rig.database, intent.ID, 25*time.Hour)
			execOne(t, rig, "move the original attempt's creation along with the intent", `
				update message_deliveries set created_at = created_at - interval '25 hours'
				where message_id = $1 and attempt = 1
			`, message)
			if row.older {
				execOne(t, rig, "make the refusal predate first try stamps",
					`update delivery_intents set first_tried_at = null where id = $1`, intent.ID)
			}
			var pastBound bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select `+model.IntentPastBoundSQL("d")+` from delivery_intents d where id = $1
			`, intent.ID).Scan(&pastBound); err != nil || pastBound {
				t.Fatalf("hour 25: the selector marked the recorded role refusal expired=%t, err=%v; want it still eligible", pastBound, err)
			}
			secondAnswer := sendRoleNotKept
			if row.uncertain {
				listener.mu.Lock()
				listener.answers[oldHolder] = answersMaybeStored
				listener.mu.Unlock()
				secondAnswer = sendMaybeStored
			}
			dueIntent(t, rig.database, intent.ID)
			pass()
			sends = listener.allSends()
			vacant := intentByID(t, rig.database, intent.ID)
			if vacant.State != model.IntentPending || vacant.AttemptCount != 2 || vacant.NextAttemptAt == nil ||
				len(sends) != 2 || sends[1].answered != secondAnswer || sends[1].key != intent.DedupeID {
				t.Fatalf("hour 25: the vacant role left state=%s, tries=%d, next=%v and sends %v; want another refused try under the same key",
					vacant.State, vacant.AttemptCount, vacant.NextAttemptAt, sends)
			}
			if row.older && vacant.FirstTriedAt != nil {
				t.Errorf("the older counted refusal acquired a first try time at %s", vacant.FirstTriedAt)
			}

			clock.StepWall(row.returns - 25*time.Hour)
			if !row.answerCrosses {
				listener.moveRole(role, nextHolder)
			}
			dueIntent(t, rig.database, intent.ID)
			pass()
			if row.returns == 26*time.Hour {
				sends := listener.allSends()
				final := intentByID(t, rig.database, intent.ID)
				received := sendsOnLane(listener.lanes.of(nextHolder))
				if len(sends) != 3 || sends[2].key != intent.DedupeID ||
					(final.State != model.IntentSent && final.State != model.IntentKept) ||
					len(received) != 1 || received[0] != sendOf(intent.DedupeID) {
					t.Fatalf("hour 26 listener requests %v, want one recovery send under the original key", sends)
				}
				t.Logf("hour 26: holder %s received one copy under %s", nextHolder, intent.DedupeID)
				return
			}
			final := intentByID(t, rig.database, intent.ID)
			finalSends := listener.allSends()
			wantSends := 2
			if row.answerCrosses {
				wantSends = 3
				if len(finalSends) != 3 || finalSends[2].answered != sendRoleNotKept || finalSends[2].key != intent.DedupeID {
					t.Fatalf("UNKNOWN: the clock did not cross the key window on a real refusal: %v", finalSends)
				}
			}
			if len(finalSends) != wantSends || len(sendsOnLane(listener.lanes.of(nextHolder))) != 0 || final.State != model.IntentFailed {
				t.Fatalf("listener requests %v and intent state %s, want %d sends and a recorded failure",
					finalSends, final.State, wantSends)
			}
			read := dispatchAs(t, rig.handler, http.MethodGet, "/api/v1/messages/"+message, nil)
			var messageView struct {
				Message struct {
					Deliveries []struct{ State, Error string }
				}
			}
			if err := json.Unmarshal(read.Body.Bytes(), &messageView); err != nil || read.Code != http.StatusOK {
				t.Fatalf("read the expired message's delivery: HTTP %d %s, decode error %v", read.Code, read.Body, err)
			}
			deliveries := messageView.Message.Deliveries
			if len(deliveries) != 1 || deliveries[0].State != "failed" {
				t.Fatalf("the expired message reads %+v, want one failed delivery", deliveries)
			}
			failure := deliveries[0].Error
			if row.uncertain {
				if failure != contracts.StoreUnconfirmedCause {
					t.Fatalf("the expired delivery says %q, want the original unconfirmed-store cause", failure)
				}
				comments := undeliveredRecords(t, rig.database, relayIssue)
				if len(comments) != 1 || !strings.Contains(comments[0].body, "does not know whether") ||
					!strings.Contains(comments[0].body, "72 hours") {
					t.Fatalf("expiry recorded %+v, want an undelivered comment with uncertainty and the key window", comments)
				}
			} else if !strings.Contains(failure, "72 hours") || !strings.Contains(failure, "nothing was kept") ||
				strings.Contains(failure, "may already have been delivered") {
				t.Fatalf("the expired message reads %q, want the known refusal and 72-hour limit", failure)
			}
			t.Logf("GET /api/v1/messages/%s shows a failed delivery: %s", message, deliveries[0].Error)
		})
	}
}

// Deliberate mail to a project's controller role first tried 30 hours after its write keeps the key window
// from its write, and mail to any other role ends RoleMaxTryAge after that first try: in the relay's
// deadline (RetryDeadline) and in the pass's SQL bound (IntentPastBoundSQL) alike, 80 hours after the write.
func TestOnlyAControllerRoleKeepsItsWindowAfterALateFirstTry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		role        string
		keepsWindow bool
	}{
		{name: "a project's controller role", role: contracts.ControllerRoleToken("window"), keepsWindow: true},
		{name: "another role", role: "reviewer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const holder = "s-role-holder"
			rig := newRelayRig(t, newStandInListener(t, map[string]string{holder: answersStored}, map[string]string{row.role: holder}))
			message := createdID(t, "the message addressed to the role", dispatchAs(t, rig.handler, http.MethodPost,
				"/api/v1/issues/"+relayIssue+"/messages", map[string]any{
					"body": "Read this after a late first try.", "target": "role:" + row.role, "delivery": "steer",
				}))
			intent := requireCommittedIntents(t, rig.database, message, 1)[0]
			execOne(t, rig, "write the message 80 hours back and first try it 30 hours after its write", `
				update delivery_intents set created_at = now() - interval '80 hours', first_tried_at = now() - interval '50 hours'
				where id = $1
			`, intent.ID)
			execOne(t, rig, "move the attempt's creation along with the write", `
				update message_deliveries set created_at = now() - interval '80 hours' where message_id = $1 and attempt = 1
			`, message)
			aged := intentByID(t, rig.database, intent.ID)
			if aged.ControllerDelivery != contracts.ControllerDeliveryDeliberate || aged.FirstTriedAt == nil {
				t.Fatalf("UNKNOWN: the message to %s reads the class %q and the first try %v, want %q and a first try",
					row.role, aged.ControllerDelivery, aged.FirstTriedAt, contracts.ControllerDeliveryDeliberate)
			}
			want := aged.FirstTriedAt.Add(model.RoleMaxTryAge)
			if row.keepsWindow {
				want = aged.WindowBound(aged.CreatedAt)
			}
			if got := aged.RetryDeadline(aged.CreatedAt, time.Now()); !got.Equal(want) {
				t.Errorf("the relay's deadline for the message to %s is %v, want %v", row.role, got, want)
			}
			var pastBound bool
			if err := rig.database.Pool.QueryRow(t.Context(),
				`select `+model.IntentPastBoundSQL("d")+` from delivery_intents d where id = $1`, intent.ID).Scan(&pastBound); err != nil {
				t.Fatalf("read the pass's bound of the message to %s: %v", row.role, err)
			}
			if pastBound != row.keepsWindow {
				t.Errorf("80 hours after its write and 50 after its first try, the pass reads the message to %s past its bound: %t, want %t",
					row.role, pastBound, row.keepsWindow)
			}
		})
	}
}

func TestDeliberateRoleRetryKeepsTheOriginalKeyAndAttemptHistory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                            string
		mention, older, outage, noSteer bool
	}{
		{name: "message after the former holder disappears"},
		{name: "mention after the former holder disappears", mention: true},
		{name: "registered former holder loses steer", noSteer: true},
		{name: "older counted attempt without a first try time", older: true},
		{name: "older outage meets its first vacancy", older: true, outage: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			role := contracts.ControllerRoleToken("returning")
			const former, successor = "s-forgotten-holder", "s-current-holder"
			listener := newStandInListener(t, map[string]string{former: answersRoleNotKept, successor: answersStored},
				map[string]string{role: former})
			clock := clocktest.Held()
			rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = clock })
			const body = "Read this when you take the role."
			var post string
			if row.mention {
				post = rig.mention(t, body, nil, "role:"+role)
			} else {
				post = createdID(t, "the role message", dispatchAs(t, rig.handler, http.MethodPost,
					"/api/v1/issues/"+relayIssue+"/messages",
					map[string]any{"body": body, "target": "role:" + role, "delivery": "steer"}))
			}
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			execOne(t, rig, "publish the source event", `update events set published_at = now() where id = $1`, *intent.EventID)
			triesBefore := 0
			if row.outage {
				execOne(t, rig, "record an outage from a writer without first try timestamps", `
					update delivery_intents set attempt_count = 1, last_error = 'envoy listener: service starting'
					where id = $1
				`, intent.ID)
				triesBefore = 1
			}
			box := holding(t, rig.deps(t))
			pass := func() {
				t.Helper()
				if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
					t.Fatalf("the relay pass failed=%t fenced=%t", failed, fenced)
				}
			}
			clock.StepWall(2 * time.Hour)
			pass()
			first := intentByID(t, rig.database, intent.ID)
			requests := listener.allSends()
			if first.State != model.IntentPending || first.AttemptCount != triesBefore+1 || len(requests) != 1 ||
				requests[0].session != former || requests[0].key != intent.DedupeID || requests[0].answered != sendRoleNotKept {
				t.Fatalf("UNKNOWN: the first marked send did not retain the known 404 under the original key: %+v, %v", first, requests)
			}
			switch {
			case row.outage:
				if first.FirstTriedAt != nil {
					t.Errorf("the first vacancy recorded a new first try time on an older outage: %s", first.FirstTriedAt)
				}
			case row.older:
				execOne(t, rig, "make the counted refusal predate first try stamps",
					`update delivery_intents set first_tried_at = null where id = $1`, intent.ID)
			case row.noSteer:
				listener.mu.Lock()
				listener.answers[former] = answersBtwOnly
				listener.mu.Unlock()
			default:
				listener.mu.Lock()
				delete(listener.answers, former)
				listener.mu.Unlock()
			}
			listener.moveRole(role, successor)
			clock.StepWall(24 * time.Hour)
			dueIntent(t, rig.database, intent.ID)
			pass()
			final := intentByID(t, rig.database, intent.ID)
			requests = listener.allSends()
			received := sendsOnLane(listener.lanes.of(successor))
			if len(requests) != 2 || requests[1].key != intent.DedupeID || requests[1].session != former || requests[1].role != role ||
				(final.State != model.IntentSent && final.State != model.IntentKept) ||
				len(received) != 1 || received[0] != sendOf(intent.DedupeID) {
				if final.LastError != nil {
					t.Logf("recorded retry error: %s", *final.LastError)
				}
				t.Fatalf("hour 26 after the role changed holders: state=%s, listener requests=%v, successor deliveries=%v",
					final.State, requests, received)
			}
			if row.older && final.FirstTriedAt != nil {
				t.Fatalf("the older counted attempt acquired a first try time at %s", final.FirstTriedAt)
			}
		})
	}
}

// A native deliberate intent remains eligible for its first send after its first day,
// and both native and adopted intents stop at their respective duplicate windows.
func TestIntentRechecksExpiryAfterWaitingForItsTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		held    time.Duration
		adopted bool
		expired bool
	}{
		{name: "inside its first day"},
		{name: "held across its first day", held: model.IntentMaxRetryAge + time.Hour},
		{name: "native held past the duplicate window", held: model.IntentSendWindow + time.Hour, expired: true},
		{name: "adopted held past its window", held: 23 * time.Hour, adopted: true, expired: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "s-turn-boundary"
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			clock := clocktest.Held()
			rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Clock = clock })
			post := rig.mention(t, "A mention waiting for its turn.", nil, "session:"+session)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			if row.adopted {
				execOne(t, rig, "open the older attempt 50 hours before adoption", `
					update comment_deliveries set created_at = now() - interval '50 hours'
					where comment_id = $1 and target = $2 and attempt = 1
				`, post, "session:"+session)
			}
			before := model.NewSendTurn(nil)
			t.Cleanup(func() { before.Release(false) })
			result := make(chan struct {
				outcome model.IntentOutcome
				err     error
			}, 1)
			go func() {
				outcome, err := rig.relay(t.Context(), intent, model.NewSendTurn(before), model.Fence{})
				result <- struct {
					outcome model.IntentOutcome
					err     error
				}{outcome, err}
			}()
			waitFor(t, "the relay to prepare the mention while its turn is held", func() bool {
				attempt := commentAttempt(t, rig.database, post, "session:"+session, 1)
				return attempt.sessionID != nil && *attempt.sessionID == session
			})
			if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 0 {
				t.Fatalf("the listener took %v while the turn was held", sends)
			}
			clock.StepWall(row.held)
			before.Release(true)
			answer := testwait.Receive(t, "the relay after its turn opens", result)
			if answer.err != nil || !answer.outcome.Settled {
				t.Fatalf("relay outcome = %+v, %v; want settled", answer.outcome, answer.err)
			}
			sends := listener.sendsUnder(intent.DedupeID)
			got := intentByID(t, rig.database, intent.ID)
			if row.expired {
				if len(sends) != 0 || got.State != model.IntentFailed {
					t.Fatalf("past the boundary sends = %v, intent = %+v; want no send and failed", sends, got)
				}
				if got.LastError == nil {
					t.Fatalf("the failed intent records no failure, want one that names its window, 72 hours")
				}
				if hours, named := boundHours(*got.LastError); !named || hours != 72 {
					t.Fatalf("the failure reads %q, want it to name its window, 72 hours", *got.LastError)
				}
			} else if len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent {
				t.Fatalf("inside the boundary sends = %v, intent = %+v; want one stored send", sends, got)
			}
			if receipts := commentReceipts(t, rig.database, post, "session:"+session, 1); receipts != 1 {
				t.Fatalf("the attempt has %d receipts, want one", receipts)
			}
		})
	}
}

// The successor preserves a message's unknown outcome after its duplicate window.
// The message holds its lane while it can still send and releases it after the window.
func TestExpiredPreviouslyTriedMessageRetainsUncertainOutcome(t *testing.T) {
	t.Parallel()
	const session = "s-expired-message"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	expiredPost := rig.directMessage(t, session, "A message whose answer was lost.")
	freshPost := rig.directMessage(t, session, "A fresh message to the same session.")
	expired := requireCommittedIntents(t, rig.database, expiredPost, 1)[0]
	fresh := requireCommittedIntents(t, rig.database, freshPost, 1)[0]
	outcome, err := rig.relay(t.Context(), expired, nil, holdLostAfterTheSend(listener, expired.DedupeID))
	if err == nil || outcome.Settled {
		t.Fatalf("the prior relay answered %+v, %v, want its settlement fenced", outcome, err)
	}
	if sends := listener.sendsUnder(expired.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
		t.Fatalf("the prior relay's sends = %v, want one stored send before settlement was fenced", sends)
	}
	execOne(t, rig, "back off the earlier message within its send window", `
		update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1
	`, expired.ID)
	if held := intentByID(t, rig.database, expired.ID); held.State != model.IntentPending || held.FirstTriedAt == nil {
		t.Fatalf("the prior try left intent %+v, want pending with its first-try time", held)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update event_delivery_state set published_at = now() where id = any($1::bigint[])
	`, []int64{eventOfPost(t, rig.database, "comment.created", expiredPost), eventOfPost(t, rig.database, "comment.created", freshPost)}); err != nil {
		t.Fatalf("publish the messages' events: %v", err)
	}
	box := holding(t, rig.deps(t))
	if _, failed, fenced, _ := box.relayDueIntents(context.Background(), unfenced{}, false); failed || fenced {
		t.Fatalf("the intent pass failed=%v fenced=%v", failed, fenced)
	}
	if sends := listener.allSends(); len(sends) != 1 || sends[0].key != expired.DedupeID {
		t.Fatalf("listener requests %v, want the fresh message held behind an uncertain send still within its window", sends)
	}
	ageIntent(t, rig.database, expired.ID, 73*time.Hour)
	beforeExpiry := intentByID(t, rig.database, expired.ID)
	if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
		t.Fatalf("the pass after the duplicate window failed=%v fenced=%v", failed, fenced)
	}
	if sends := listener.sendsUnder(fresh.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
		t.Fatalf("the fresh control's sends = %v, want one stored send", sends)
	}
	if sends := listener.sendsUnder(expired.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
		t.Fatalf("the expired message's sends = %v, want only the prior stored send", sends)
	}
	got := intentByID(t, rig.database, expired.ID)
<<<<<<< HEAD
	attempt := messageAttempt(t, rig.database, expiredPost, 1)
	if got.State != model.IntentPending || got.FirstTriedAt == nil || beforeExpiry.FirstTriedAt == nil ||
		!got.FirstTriedAt.Equal(*beforeExpiry.FirstTriedAt) || got.AttemptCount != 0 || got.LastError != nil ||
		attempt.state != model.DeliveryStatePending || attempt.failure != nil ||
		attempt.sessionID == nil || *attempt.sessionID != session {
		t.Fatalf("expired intent = %+v, attempt = %+v; want the prior recipient and both rows still pending", got, attempt)
	}
	if settled := intentByID(t, rig.database, fresh.ID); settled.State != model.IntentSent {
		t.Fatalf("the fresh message left %+v, want it settled sent", settled)
	}
	if sends := sendsOnLane(listener.lanes.of(session)); len(sends) != 2 ||
		sends[0] != sendOf(expired.DedupeID) || sends[1] != sendOf(fresh.DedupeID) {
		t.Fatalf("the session received %v, want each message once in order", sends)
	}
	var receipts int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from events
		where type = 'message.delivery' and payload->>'message_id' = $1 and payload->>'attempt' = '1'
	`, expiredPost).Scan(&receipts); err != nil {
		t.Fatalf("count the message's delivery receipts: %v", err)
	}
	if receipts != 0 {
		t.Fatalf("the expired message has %d delivery receipts, want none", receipts)
=======
	attempt := commentAttempt(t, rig.database, expiredPost, "session:"+expiredSession, 1)
	if got.State != model.IntentFailed || got.LastError == nil ||
		!strings.Contains(*got.LastError, "may already have been delivered") ||
		attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != *got.LastError ||
		attempt.sessionID == nil || *attempt.sessionID != expiredSession {
		t.Fatalf("expired intent = %+v, attempt = %+v; want the prior recipient and the same uncertain failure", got, attempt)
	}
	if receipts := commentReceiptsIn(t, rig.database, expiredPost, "session:"+expiredSession, 1, model.DeliveryStateFailed); receipts != 1 {
		t.Fatalf("the expired message has %d failed receipts, want one", receipts)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	}
}

// A post meant only for a session running now asks for it with connected_only, or is a typed /model
// or /effort to that session, which carries no mark. Where nobody tried it for more than 24 hours
// from its write, it settles failed, naming those hours, and is not sent; an hour short of them it
// is sent. An ordinary post an hour past them is still inside its window and is sent. So is an
// issue comment's mention, which has neither form: a comment with no connected_only to ask by, whose
// text is words, whatever it says. So is a message with connected_only whose attempt an older build
// left as long ago with no intent: its day counts from its adoption.
func TestAPostForARunningSessionIsNotSentAfterItsFirstDay(t *testing.T) {
	t.Parallel()
	direct := func(version, route, body string, connectedOnly bool) func(*testing.T, *relayRig, string) string {
		return func(t *testing.T, rig *relayRig, session string) string {
			t.Helper()
			return createdID(t, "the post "+body, dispatchAs(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/"+session+"/"+route,
				map[string]any{"body": body, "delivery": "steer", "connected_only": connectedOnly}))
		}
	}
	const marked, typedModel, typedEffort = "Only if you are running now.", "/model claude-opus", "/effort high"
	posts := []struct {
		name       string
		write      func(*testing.T, *relayRig, string) string
		forRunning bool
	}{
		{"a direct post with connected_only", direct("v2", "comments", marked, true), true},
		{"a direct post that types /model", direct("v2", "comments", typedModel, false), true},
		{"a direct post that types /effort", direct("v2", "comments", typedEffort, false), true},
		{"a post through the message route with connected_only", direct("v1", "messages", marked, true), true},
		{"a post through the message route that types /model", direct("v1", "messages", typedModel, false), true},
		{"an old message that types /model", func(t *testing.T, rig *relayRig, session string) string {
			return rig.baseDirectMessage(t, session, typedModel)
		}, true},
		{"an ordinary direct post", direct("v2", "comments", "An ordinary post.", false), false},
		{"an issue comment's mention that reads /model", func(t *testing.T, rig *relayRig, session string) string {
			return rig.mention(t, typedModel, nil, "session:"+session)
		}, false},
	}
	for _, path := range []string{"event batch", "intent pass"} {
		for _, hours := range []int{23, 25} {
			t.Run(fmt.Sprintf("%s, %d hours after the write", path, hours), func(t *testing.T) {
				t.Parallel()
				session := func(index int) string { return fmt.Sprintf("s-running-%d", index) }
				const leftSession = "s-left"
				answers := map[string]string{leftSession: answersStored}
				for index := range posts {
					answers[session(index)] = answersStored
				}
				listener := newStandInListener(t, answers, nil)
				rig := newRelayRig(t, listener)
				intents := make([]model.DeliveryIntent, len(posts))
				for index, post := range posts {
					intents[index] = requireCommittedIntents(t, rig.database, post.write(t, rig, session(index)), 1)[0]
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update delivery_intents set created_at = now() - make_interval(hours => $2) where id = $1
					`, intents[index].ID, hours); err != nil {
						t.Fatalf("date the intent of %s: %v", post.name, err)
					}
					if path == "intent pass" {
						if _, err := rig.database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = now() where id = $1`,
							*intents[index].EventID); err != nil {
							t.Fatalf("publish the event of %s for the intent pass: %v", post.name, err)
						}
					}
				}
				left := rig.baseDirectMessage(t, leftSession, marked)
				execOne(t, rig, "take away the intent that an older build does not write", `delete from delivery_intents where post_id = $1`, left)
				execOne(t, rig, "mark and age the attempt that an older build left", `
					update comment_deliveries set connected_only = 'connected_only',
					       created_at = now() - make_interval(hours => $2), claimed_at = now() - make_interval(hours => $2)
					where comment_id = $1
				`, left, hours)
				t.Cleanup(runOn(t, New(rig.deps(t))))

				adopted := testwait.Until(t, "the outbox to adopt the attempt that an older build left", func() (model.DeliveryIntent, bool) {
					intents := intentsOfPost(t, rig.database, left)
					if len(intents) == 0 {
						return model.DeliveryIntent{}, false
					}
					return intents[0], true
				})
				if got, sends := awaitIntentSettled(t, rig.database, adopted.ID), listener.sendsUnder(adopted.DedupeID); !adopted.ConnectedOnly ||
					len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent {
					t.Errorf("the message with connected_only that an older build left: sends = %v, adopted %+v, settled %+v; want one stored send",
						sends, adopted, got)
				}
				for index, post := range posts {
					got := awaitIntentSettled(t, rig.database, intents[index].ID)
					sends, attempt := listener.sendsUnder(got.DedupeID), commentAttempt(t, rig.database, got.PostID, got.Target, 1)
					if !post.forRunning || hours < 24 {
						if len(sends) != 1 || sends[0].answered != sendStored || got.State != model.IntentSent || attempt.state != model.DeliveryStateSent {
							t.Errorf("%s: sends = %v, intent = %+v, attempt = %+v; want one stored send", post.name, sends, got, attempt)
						}
						continue
					}
					if len(sends) != 0 || got.State != model.IntentFailed || got.LastError == nil ||
						attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != *got.LastError {
						t.Errorf("%s: sends = %v, intent = %+v, attempt = %+v; want no send and both failed with one reason",
							post.name, sends, got, attempt)
						continue
					}
					if bound, named := boundHours(*got.LastError); !strings.Contains(*got.LastError, "not sent") || !named || bound != 24 {
						t.Errorf("%s failed with %q, want it not sent within 24 hours", post.name, *got.LastError)
					}
				}
			})
		}
	}
}

var boundHoursPattern = regexp.MustCompile(`\b(\d+) hours\b`)

func boundHours(failure string) (hours int, named bool) {
	match := boundHoursPattern.FindStringSubmatch(failure)
	if match == nil {
		return 0, false
	}
	hours, err := strconv.Atoi(match[1])
	return hours, err == nil
}
