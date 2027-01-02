//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type receiptAttempt struct {
	Attempt        int        `json:"attempt"`
	SessionID      *string    `json:"session_id"`
	State          string     `json:"state"`
	AcceptedAt     *time.Time `json:"accepted_at"`
	WriteReceipt   *string    `json:"write_receipt"`
	WriteReceiptAt *time.Time `json:"write_receipt_at"`
}

func receiptOf(attempt receiptAttempt) string {
	if attempt.WriteReceipt == nil {
		return "<null>"
	}
	return *attempt.WriteReceipt
}

var promised = map[string]any{"write_receipt": "required"}

func reportReceipt(t *testing.T, rig *testserver.DirectPostRig, post string, attempt int, state, session string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.BearerRequest(t, rig.Handler, http.MethodPut, fmt.Sprintf("/api/v2/comments/%s/deliveries/%d/state", post, attempt),
		map[string]any{"state": state, "actor": apitest.SessionActorOf(session)})
}

func readAttempt(t *testing.T, rig *testserver.DirectPostRig, post string) receiptAttempt {
	t.Helper()
	read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/comments/"+post, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("alice's read of %s: status=%d body=%s", post, read.Code, read.Body.String())
	}
	deliveries := apitest.DecodeBody[struct {
		Deliveries []receiptAttempt `json:"deliveries"`
	}](t, read).Deliveries
	if len(deliveries) != 1 {
		t.Fatalf("alice's read of %s holds the attempts %+v, want one", post, deliveries)
	}
	return deliveries[0]
}

func receiptEvents(t *testing.T, rig *testserver.DirectPostRig, post string) string {
	t.Helper()
	receipts := []string{}
	for _, event := range commentEvents(t, rig.Database, "comment.written", post) {
		receipts = append(receipts, fmt.Sprint(event.payload["write_receipt"]))
	}
	return fmt.Sprint(receipts)
}

// TestATakeThatPromisesAReceiptIsPendingUntilTheSessionReportsThePostWritten: a take that promises a
// receipt holds the attempt pending; the accepting session's receipt then records that the post is
// saved in its conversation, once, and tells the page. The same receipt again answers the attempt as
// stored and writes nothing.
func TestATakeThatPromisesAReceiptIsPendingUntilTheSessionReportsThePostWritten(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send S saves"))

	took := rig.Take(t, post, 1, apitest.DirectSession, promised)
	if took.Code != http.StatusOK {
		t.Fatalf("a take with write_receipt required: status=%d body=%s", took.Code, took.Body.String())
	}
	pending := apitest.DecodeBody[receiptAttempt](t, took)
	if receiptOf(pending) != "pending" || pending.WriteReceiptAt == nil || pending.AcceptedAt == nil {
		t.Fatalf("the take answered %+v, want it accepted with write_receipt pending and its time", pending)
	}
	if got := readAttempt(t, rig, post); receiptOf(got) != "pending" {
		t.Fatalf("alice reads attempt 1's write_receipt as %s, want pending", receiptOf(got))
	}
	if events := commentEvents(t, rig.Database, "comment.written", post); len(events) != 0 {
		t.Fatalf("the take appended comment.written %+v, want none before a receipt", events)
	}

	written := reportReceipt(t, rig, post, 1, "written", apitest.DirectSession)
	if written.Code != http.StatusOK {
		t.Fatalf("S's write receipt: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := apitest.DecodeBody[receiptAttempt](t, written)
	if receiptOf(stored) != "written" || stored.WriteReceiptAt == nil || stored.WriteReceiptAt.Before(*pending.WriteReceiptAt) ||
		stored.State != pending.State || stored.AcceptedAt == nil || !stored.AcceptedAt.Equal(*pending.AcceptedAt) {
		t.Fatalf("the receipt answered %+v, want write_receipt written at or after %v, state and take unchanged", stored, pending.WriteReceiptAt)
	}
	if got := readAttempt(t, rig, post); receiptOf(got) != "written" || got.WriteReceiptAt == nil ||
		!got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("alice reads attempt 1 as %+v, want write_receipt written at %v", got, stored.WriteReceiptAt)
	}
	events := commentEvents(t, rig.Database, "comment.written", post)
	if len(events) != 1 {
		t.Fatalf("comment.written events = %+v, want one", events)
	}
	if payload := events[0].payload; payload["write_receipt"] != "written" || payload["session_id"] != apitest.DirectSession ||
		payload["attempt"] != float64(1) || payload["target"] != "session:"+apitest.DirectSession ||
		payload["direct_session_id"] != apitest.DirectSession || payload["write_receipt_at"] == nil || events[0].issue != nil ||
		events[0].actorID != apitest.DirectSession {
		t.Fatalf("comment.written = %+v, want S's receipt of attempt 1 written with its time, in S's conversation", events[0])
	}

	again := reportReceipt(t, rig, post, 1, "written", apitest.DirectSession)
	if again.Code != http.StatusOK {
		t.Fatalf("the same receipt again: status=%d body=%s, want 200", again.Code, again.Body.String())
	}
	if repeated := apitest.DecodeBody[receiptAttempt](t, again); receiptOf(repeated) != "written" ||
		repeated.WriteReceiptAt == nil || !repeated.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("the repeat answered %+v, want the first receipt's time %v", repeated, stored.WriteReceiptAt)
	}
	if after := commentEvents(t, rig.Database, "comment.written", post); len(after) != 1 {
		t.Fatalf("the repeated receipt left %d comment.written events, want the first one only", len(after))
	}
}

// TestATakeWithoutTheReceiptMemberLeavesTheReceiptUnknown: a plugin that predates receipts takes with
// no write_receipt member: its attempt stays unknown, null, which no reader takes as written or as
// not written. A second take that adds the promise, under another key, is refused 409
// ACCEPT_ALREADY_ACCEPTED as every second take is, and writes nothing, so the plugin counts on no
// receipt. A receipt the session sends later is still the truth and is stored.
func TestATakeWithoutTheReceiptMemberLeavesTheReceiptUnknown(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send an older plugin takes"))

	took := rig.Take(t, post, 1, apitest.DirectSession, nil)
	if took.Code != http.StatusOK {
		t.Fatalf("an older plugin's take: status=%d body=%s", took.Code, took.Body.String())
	}
	if attempt := apitest.DecodeBody[receiptAttempt](t, took); attempt.WriteReceipt != nil || attempt.WriteReceiptAt != nil ||
		attempt.AcceptedAt == nil {
		t.Fatalf("an older plugin's take answered %+v, want it accepted with write_receipt and its time null", attempt)
	}
	before := acceptedOf(t, rig.Database, post)
	late := rig.Take(t, post, 1, apitest.DirectSession, promised)
	if late.Code != http.StatusConflict || apitest.RefusalCode(late.Body.Bytes()) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Fatalf("a second take that adds the promise: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", late.Code, late.Body.String())
	}
	if after := acceptedOf(t, rig.Database, post); after != before {
		t.Fatalf("the second take wrote: before %s, after %s", before, after)
	}
	if got := readAttempt(t, rig, post); got.WriteReceipt != nil || got.WriteReceiptAt != nil {
		t.Fatalf("alice reads attempt 1 as %+v, want write_receipt null", got)
	}
	if events := commentEvents(t, rig.Database, "comment.written", post); len(events) != 0 {
		t.Fatalf("a take without a promise appended comment.written %+v", events)
	}

	written := reportReceipt(t, rig, post, 1, "written", apitest.DirectSession)
	if written.Code != http.StatusOK {
		t.Fatalf("a receipt for an attempt taken with no promise: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	if got := apitest.DecodeBody[receiptAttempt](t, written); receiptOf(got) != "written" || got.WriteReceiptAt == nil {
		t.Fatalf("the receipt answered %+v, want write_receipt written", got)
	}
}

// TestAReceiptIsRefusedFromAnotherSessionBeforeTheTakeAndForAnUnknownPromise: only the session that
// took the attempt reports its post written, and only after the take. A promise names one value,
// required, and an empty one is not a left-out member: either is 400 INVALID_INPUT and writes
// nothing. The take's own checks come first, so another session's take with an unknown promise is
// 403 ACCEPT_FORBIDDEN.
func TestAReceiptIsRefusedFromAnotherSessionBeforeTheTakeAndForAnUnknownPromise(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send S takes later"))

	for _, state := range []string{"written", "not_written"} {
		early := reportReceipt(t, rig, post, 1, state, apitest.DirectSession)
		if early.Code != http.StatusConflict || apitest.RefusalCode(early.Body.Bytes()) != "WRITE_RECEIPT_UNACCEPTED" {
			t.Fatalf("%s before any take: status=%d body=%s, want 409 WRITE_RECEIPT_UNACCEPTED", state, early.Code, early.Body.String())
		}
	}
	for _, promise := range []string{"maybe", ""} {
		refused := rig.Take(t, post, 1, apitest.DirectSession, map[string]any{"write_receipt": promise})
		if refused.Code != http.StatusBadRequest || apitest.RefusalCode(refused.Body.Bytes()) != "INVALID_INPUT" {
			t.Fatalf("a take promising %q: status=%d body=%s, want 400 INVALID_INPUT", promise, refused.Code, refused.Body.String())
		}
	}
	stranger := rig.Take(t, post, 1, apitest.StrangerSession, map[string]any{"write_receipt": "maybe"})
	if stranger.Code != http.StatusForbidden || apitest.RefusalCode(stranger.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("T's take promising \"maybe\": status=%d body=%s, want 403 ACCEPT_FORBIDDEN", stranger.Code, stranger.Body.String())
	}
	if got := readAttempt(t, rig, post); got.AcceptedAt != nil || got.WriteReceipt != nil {
		t.Fatalf("a refused take or receipt wrote attempt 1: %+v", got)
	}
	if events := commentEvents(t, rig.Database, "comment.accepted", post); len(events) != 0 {
		t.Fatalf("refused takes appended comment.accepted %+v", events)
	}

	if took := rig.Take(t, post, 1, apitest.DirectSession, promised); took.Code != http.StatusOK {
		t.Fatalf("S's take: status=%d body=%s", took.Code, took.Body.String())
	}
	other := reportReceipt(t, rig, post, 1, "written", apitest.StrangerSession)
	if other.Code != http.StatusForbidden || apitest.RefusalCode(other.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("T's receipt: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", other.Code, other.Body.String())
	}
	missing := reportReceipt(t, rig, post, 9, "written", apitest.DirectSession)
	if missing.Code != http.StatusNotFound || apitest.RefusalCode(missing.Body.Bytes()) != "DELIVERY_NOT_FOUND" {
		t.Fatalf("a receipt for an attempt the post does not have: status=%d body=%s, want 404 DELIVERY_NOT_FOUND", missing.Code, missing.Body.String())
	}
	if got := readAttempt(t, rig, post); receiptOf(got) != "pending" {
		t.Fatalf("after the refused receipts attempt 1 reads %s, want pending", receiptOf(got))
	}
	if events := commentEvents(t, rig.Database, "comment.written", post); len(events) != 0 {
		t.Fatalf("refused receipts appended comment.written %+v", events)
	}
}

// TestAReceiptAlreadyWrittenStaysWrittenAfterAnotherPromisingTake: a receipt only goes forward. A
// second take that promises a receipt after the session reported the post written is refused 409
// ACCEPT_ALREADY_ACCEPTED and leaves the receipt written at its time, and the step of a receipt
// keeps written over a proposed pending.
func TestAReceiptAlreadyWrittenStaysWrittenAfterAnotherPromisingTake(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send S saves once"))

	if took := rig.Take(t, post, 1, apitest.DirectSession, promised); took.Code != http.StatusOK {
		t.Fatalf("S's take: status=%d body=%s", took.Code, took.Body.String())
	}
	written := reportReceipt(t, rig, post, 1, "written", apitest.DirectSession)
	if written.Code != http.StatusOK {
		t.Fatalf("S's receipt: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := apitest.DecodeBody[receiptAttempt](t, written)

	again := rig.Take(t, post, 1, apitest.DirectSession, promised)
	if again.Code != http.StatusConflict || apitest.RefusalCode(again.Body.Bytes()) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Fatalf("a promising take after the receipt: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", again.Code, again.Body.String())
	}
	var stepped string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		update comment_deliveries set `+model.WriteReceiptStepSQL("'pending'")+`
		where comment_id = $1 and attempt = 1 returning write_receipt
	`, post).Scan(&stepped); err != nil {
		t.Fatalf("propose pending over written: %v", err)
	}
	if stepped != "written" {
		t.Fatalf("the receipt rule moved written to %q, want written kept", stepped)
	}
	if got := readAttempt(t, rig, post); receiptOf(got) != "written" || got.WriteReceiptAt == nil || !got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("attempt 1 reads %+v, want written at %v", got, stored.WriteReceiptAt)
	}
	if events := commentEvents(t, rig.Database, "comment.written", post); len(events) != 1 {
		t.Fatalf("comment.written events = %d, want the one receipt", len(events))
	}
}

// TestTheReceiptOfACarriedPostOutlastsAWriteOfItsMessage: a post the release before wrote as a
// message is taken and reported written on its comment like any other. The bridge that copies the
// message's attempt onto the comment's names its columns, so a later write of the message's attempt
// leaves the receipt as it is.
func TestTheReceiptOfACarriedPostOutlastsAWriteOfItsMessage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.CarriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+apitest.DirectSession, apitest.DirectSession, "sent",
		apitest.DirectText("A Send the release before wrote"))

	if took := rig.Take(t, post, 1, apitest.DirectSession, promised); took.Code != http.StatusOK {
		t.Fatalf("S's take of the carried post: status=%d body=%s", took.Code, took.Body.String())
	}
	written := reportReceipt(t, rig, post, 1, "written", apitest.DirectSession)
	if written.Code != http.StatusOK {
		t.Fatalf("S's receipt for the carried post: status=%d body=%s", written.Code, written.Body.String())
	}
	stored := apitest.DecodeBody[receiptAttempt](t, written)
	apitest.SeedExec(t, rig.Database, "write the message's attempt as the release before writes it",
		`update message_deliveries set state = 'sent', error = null, envelope_id = 'envelope-again' where message_id = $1 and attempt = 1`, post)
	if got := readAttempt(t, rig, post); receiptOf(got) != "written" || got.WriteReceiptAt == nil ||
		!got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("after a write of the message's attempt alice reads %+v, want written at %v", got, stored.WriteReceiptAt)
	}
}

func failedAttemptTimes(t *testing.T, delivery map[string]any) string {
	t.Helper()
	written := func(member string) string {
		value, held := delivery[member]
		if !held {
			return "left out"
		}
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(value))
		if err != nil {
			t.Fatalf("the attempt %v holds no time in %s: %v", delivery, member, err)
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	return "first try " + written("first_tried_at") + ", stop " + written("stopped_at")
}

// TestTheWrittenAnswerCarriesAFailedAttemptsTimes: a receipt for an attempt the relay failed after
// the take answers with the two times every read of that attempt gives, the first receipt and its
// repeat alike.
func TestTheWrittenAnswerCarriesAFailedAttemptsTimes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send whose attempt fails"))
	if took := rig.Take(t, post, 1, apitest.DirectSession, promised); took.Code != http.StatusOK {
		t.Fatalf("S's take: status=%d body=%s", took.Code, took.Body.String())
	}
	for _, failed := range []struct{ statement, state string }{
		{`update comment_deliveries set state = $2, error = 'refused' where comment_id = $1 and attempt = 1`, model.DeliveryStateFailed},
		{`update delivery_intents set state = $2, attempt_count = 1, last_error = 'refused',
		         first_tried_at = '2026-01-02T03:04:05Z', settled_at = '2026-01-02T03:04:06Z'
		  where post_id = $1 and attempt = 1`, model.IntentFailed},
	} {
		tag, err := rig.Database.Pool.Exec(t.Context(), failed.statement, post, failed.state)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v, %d rows, want one", failed.statement, err, tag.RowsAffected())
		}
	}
	const want = "first try 2026-01-02T03:04:05Z, stop 2026-01-02T03:04:06Z"
	for _, call := range []string{"the receipt", "the receipt again"} {
		answer := reportReceipt(t, rig, post, 1, "written", apitest.DirectSession)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", call, answer.Code, answer.Body.String())
		}
		if got := failedAttemptTimes(t, apitest.DecodeBody[map[string]any](t, answer)); got != want {
			t.Fatalf("%s answered %q, want %q", call, got, want)
		}
	}
}

// TestASavedTakeStoresTheReceiptWritten: a session that reports a post saved says its conversation
// already has it, so the take stores the receipt written with its time and appends one
// comment.written beside its comment.accepted. The same take again under its Idempotency-Key gets
// the first answer from the key, and one under another key is 409 ACCEPT_ALREADY_ACCEPTED; neither
// writes anything.
func TestASavedTakeStoresTheReceiptWritten(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send S reports saved"))
	token := rig.SessionToken(apitest.DirectSession, false)
	path := "/api/v2/comments/" + post + "/deliveries/1/state"
	body := map[string]any{"state": "saved", "actor": apitest.SessionActorOf(apitest.DirectSession)}
	key := uuid.NewString()

	first := rig.SendUnderKey(t, token, http.MethodPut, path, key, body)
	if first.Code != http.StatusOK {
		t.Fatalf("S's saved take: status=%d body=%s", first.Code, first.Body.String())
	}
	saved := apitest.DecodeBody[receiptAttempt](t, first)
	if receiptOf(saved) != "written" || saved.WriteReceiptAt == nil || saved.AcceptedAt == nil {
		t.Fatalf("the saved take answered %+v, want it accepted with write_receipt written and its time", saved)
	}
	if got := readAttempt(t, rig, post); receiptOf(got) != "written" || got.WriteReceiptAt == nil || !got.WriteReceiptAt.Equal(*saved.WriteReceiptAt) {
		t.Fatalf("alice reads attempt 1 as %+v, want written at %v", got, saved.WriteReceiptAt)
	}
	written := commentEvents(t, rig.Database, "comment.written", post)
	if len(written) != 1 || written[0].payload["write_receipt"] != "written" || written[0].actorID != apitest.DirectSession ||
		written[0].payload["session_id"] != apitest.DirectSession || written[0].payload["attempt"] != float64(1) {
		t.Fatalf("comment.written events = %+v, want S's one written of attempt 1", written)
	}
	if accepted := commentEvents(t, rig.Database, "comment.accepted", post); len(accepted) != 1 {
		t.Fatalf("comment.accepted events = %+v, want one", accepted)
	}
	held := acceptedOf(t, rig.Database, post) + " " + receiptEvents(t, rig, post)

	again := rig.SendUnderKey(t, token, http.MethodPut, path, key, body)
	if repeated := apitest.DecodeBody[receiptAttempt](t, again); again.Code != http.StatusOK || !apitest.Replayed(again) ||
		receiptOf(repeated) != "written" || repeated.WriteReceiptAt == nil || !repeated.WriteReceiptAt.Equal(*saved.WriteReceiptAt) ||
		repeated.AcceptedAt == nil || !repeated.AcceptedAt.Equal(*saved.AcceptedAt) {
		t.Fatalf("the saved take again under its key: status=%d replayed=%t body=%s, want the first answer %s",
			again.Code, apitest.Replayed(again), again.Body.String(), first.Body.String())
	}
	other := rig.SendUnderKey(t, token, http.MethodPut, path, uuid.NewString(), body)
	if other.Code != http.StatusConflict || apitest.RefusalCode(other.Body.Bytes()) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Fatalf("the saved take under another key: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", other.Code, other.Body.String())
	}
	if now := acceptedOf(t, rig.Database, post) + " " + receiptEvents(t, rig, post); now != held {
		t.Fatalf("the repeats wrote: before %s, after %s", held, now)
	}
	if got := readAttempt(t, rig, post); receiptOf(got) != "written" || !got.WriteReceiptAt.Equal(*saved.WriteReceiptAt) {
		t.Fatalf("after the repeats attempt 1 reads %+v, want written at %v", got, saved.WriteReceiptAt)
	}
}

// TestARefusedSavedTakeWritesNoReceipt: a saved take that a check of the take refuses stores no
// receipt and appends no comment.written: another session's, one for an attempt the post does not
// have, and one for an attempt a retry superseded.
func TestARefusedSavedTakeWritesNoReceipt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	for _, row := range []struct {
		name    string
		attempt int
		session string
		retried bool
		status  int
		code    string
	}{
		{"another session's", 1, apitest.StrangerSession, false, http.StatusForbidden, "ACCEPT_FORBIDDEN"},
		{"one for an attempt the post does not have", 9, apitest.DirectSession, false, http.StatusNotFound, "DELIVERY_NOT_FOUND"},
		{"one for an attempt a retry superseded", 1, apitest.DirectSession, true, http.StatusConflict, "ACCEPT_SUPERSEDED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send a saved take of "+row.name+" names"))
			if row.retried {
				rig.RequireRetried(t, "alice's retry", post, rig.Retry(t, post, "steer", "alice"))
			}
			refused := apitest.BearerRequest(t, rig.Handler, http.MethodPut, fmt.Sprintf("/api/v2/comments/%s/deliveries/%d/state", post, row.attempt),
				map[string]any{"state": "saved", "actor": apitest.SessionActorOf(row.session)})
			if refused.Code != row.status || apitest.RefusalCode(refused.Body.Bytes()) != row.code {
				t.Fatalf("the saved take: status=%d body=%s, want %d %s", refused.Code, refused.Body.String(), row.status, row.code)
			}
			var receipts string
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select count(*) filter (where write_receipt is not null or accepted_at is not null)::text
				from comment_deliveries where comment_id = $1`, post).Scan(&receipts); err != nil {
				t.Fatalf("read the attempts of %s: %v", post, err)
			}
			if receipts != "0" {
				t.Fatalf("the refused saved take left %s attempts taken or holding a receipt, want none", receipts)
			}
			if events := receiptEvents(t, rig, post); events != "[]" {
				t.Fatalf("the refused saved take appended comment.written %s", events)
			}
		})
	}
}
