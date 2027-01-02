package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func agentWrite(t *testing.T, rig *relayRig, method, path, session string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body of %s %s: %v", method, path, err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK && response.Code != http.StatusCreated {
		t.Fatalf("%s %s by %s: status=%d body=%s", method, path, session, response.Code, response.Body.String())
	}
	return response
}

func projectDocument(t *testing.T, rig *relayRig) string {
	t.Helper()
	created := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/projects/TT/artifacts",
		map[string]any{"name": "Runbook", "content": "# Runbook\n\nStep one.\n"})
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &answer); err != nil || created.Code != http.StatusCreated || answer.Artifact.ID == "" {
		t.Fatalf("create the project's document: status=%d body=%s: %v", created.Code, created.Body.String(), err)
	}
	return answer.Artifact.ID
}

func mentionOn(t *testing.T, rig *relayRig, comments, body, session string) string {
	t.Helper()
	return createdID(t, "the comment "+body, dispatchAs(t, rig.handler, http.MethodPost, comments,
		map[string]any{"body": body, "mentions": []map[string]any{{"target": "session:" + session}}}))
}

func answeredMention(t *testing.T, rig *relayRig, comments, session string) string {
	t.Helper()
	question := mentionOn(t, rig, comments, "Is step one right?", session)
	return createdID(t, "the answer to "+question, agentWrite(t, rig, http.MethodPost, "/api/v1/comments/"+question+"/reply", session,
		map[string]any{"attempt": 1, "body": "Step one is right."}))
}

func requireOnlySent(t *testing.T, rig *relayRig, session string, intent model.DeliveryIntent) {
	t.Helper()
	if sends := sendsOnLane(rig.listener.lanes.of(session)); !slices.Equal(sends, []string{sendOf(intent.DedupeID)}) {
		t.Fatalf("%s's subject holds the sends %v, want the later mention's alone, once", session, sends)
	}
}

// The answer route appends a comment.answered and no comment.created. The relay sends the mention
// that an edit adds to such a comment, even after its first day. An older adopted attempt
// past its original window expires instead. The later mention follows in all cases.
func TestAMentionAnEditAddsToAnAnswerHoldsNoLaterMention(t *testing.T) {
	t.Parallel()
	const answerer, named = "s-answers", "s-named"
	for _, onDocument := range []bool{false, true} {
		for _, row := range []struct {
			name    string
			age     time.Duration
			adopted bool
		}{
			{name: "fresh"},
			{name: "native past its first day", age: model.IntentMaxRetryAge},
			{name: "adopted past its original window", adopted: true},
		} {
			name := "on an issue"
			if onDocument {
				name = "on a project's document"
			}
			name += ", " + row.name
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newRelayRig(t, newStandInListener(t, map[string]string{answerer: answersStored, named: answersStored}, nil))
				comments := "/api/v1/issues/" + relayIssue + "/comments"
				if onDocument {
					comments = "/api/v1/artifacts/" + projectDocument(t, rig) + "/comments"
				}
				answer := answeredMention(t, rig, comments, answerer)
				agentWrite(t, rig, http.MethodPatch, "/api/v1/comments/"+answer, answerer,
					map[string]any{"body": "Step one is right. [named](dispatch://agent/" + named + ") wrote it."})
				later := mentionOn(t, rig, comments, "And step two?", named)
				added := requireCommittedIntents(t, rig.database, answer, 1)[0]
				next := requireCommittedIntents(t, rig.database, later, 1)[0]
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update event_delivery_state set attempt_count = 1, next_attempt_at = now(), publish_error = 'no rows in result set' where id = $1
				`, *added.EventID); err != nil {
					t.Fatalf("back the edit's event off as a build that could not send it left it: %v", err)
				}
				if row.age != 0 {
					ageIntent(t, rig.database, added.ID, row.age)
				}
				if row.adopted {
					execOne(t, rig, "date the older attempt outside its original window", `
						update comment_deliveries set created_at = now() - make_interval(secs => $3)
						where comment_id = $1 and target = $2 and attempt = 1
					`, answer, "session:"+named, model.IntentSendWindow.Seconds())
				}

				rig.runRelay(t, nil)

				settled := awaitIntentSettled(t, rig.database, added.ID)
				awaitIntentSettled(t, rig.database, next.ID)
				waitFor(t, "the edit's event to be published", func() bool { return publishedAt(t, rig.database, *added.EventID) != nil })
				if receipts := commentReceipts(t, rig.database, answer, "session:"+named, 1); receipts != 1 {
					t.Errorf("the log holds %d receipts of the added mention's attempt, want 1", receipts)
				}
				if !row.adopted {
					if settled.State != model.IntentSent || settled.FirstTriedAt == nil {
						t.Errorf("the added mention settled as %+v, want its first send recorded", settled)
					}
					rig.requireSentInOrder(t, named, []model.DeliveryIntent{added, next})
					return
				}
				if settled.State != model.IntentFailed {
					t.Errorf("the added mention past its original window settled as %+v, want failed", settled)
				}
				requireOnlySent(t, rig, named, next)
			})
		}
	}
}

// A comment.created whose actor no build can decode stands for whatever a frame needs and never
// gets. Once its day ends the relay records a refusal and a receipt. The later readable
// mention still sends at that age.
func TestAMentionWhoseFrameCannotBeBuiltEndsWithItsDay(t *testing.T) {
	t.Parallel()
	const named = "s-named"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{named: answersStored}, nil))
	comments := "/api/v1/issues/" + relayIssue + "/comments"
	comment := createdID(t, "the comment", dispatchAs(t, rig.handler, http.MethodPost, comments, map[string]any{"body": "Nobody yet."}))
	outbox, _ := rig.runRelay(t, nil)
	created := eventOfPost(t, rig.database, "comment.created", comment)
	waitFor(t, "the comment's event to be published", func() bool { return publishedAt(t, rig.database, created) != nil })
	if _, err := rig.database.Pool.Exec(t.Context(), `update events set actor = '{"kind": 5}' where id = $1`, created); err != nil {
		t.Fatalf("leave the comment's event with an actor no build decodes: %v", err)
	}
	if edited := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "[named](dispatch://agent/" + named + ") please look."}); edited.Code != http.StatusOK {
		t.Fatalf("edit the comment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	added := intentsOfPost(t, rig.database, comment)[0]
	later := mentionOn(t, rig, comments, "And this one?", named)
	waitFor(t, "the edit's event to be backed off", func() bool {
		var failure *string
		if err := rig.database.Pool.QueryRow(t.Context(), `select publish_error from event_delivery where id = $1`, *added.EventID).Scan(&failure); err != nil {
			t.Fatalf("read the failure of the edit's event: %v", err)
		}
		return strings.Contains(columnText(failure), "cannot unmarshal number")
	})
	if sends := rig.listener.allSends(); len(sends) > 0 {
		t.Fatalf("the listener took %v while the first mention's frame could not be built, want nothing", sends)
	}

	if read := intentByID(t, rig.database, added.ID); read.FirstTriedAt != nil || read.AttemptCount != 0 {
		t.Fatalf("the damaged frame was never sent, want its earlier decode failure without a first try: %+v", read)
	}
	next := intentsOfPost(t, rig.database, later)[0]
	ageIntent(t, rig.database, added.ID, model.IntentMaxRetryAge)
	ageIntent(t, rig.database, next.ID, model.IntentMaxRetryAge)
	if outcome, err := rig.relay(t.Context(), intentByID(t, rig.database, added.ID), nil, model.Fence{}); err != nil ||
		!outcome.Settled || outcome.State != model.IntentRefused {
		t.Fatalf("the old unreadable first attempt returned %+v, %v, want an explicit refusal without a send", outcome, err)
	}
	if settled := awaitIntentSettled(t, rig.database, added.ID); settled.State != model.IntentRefused ||
		settled.FirstTriedAt != nil || !strings.Contains(columnText(settled.LastError), "cannot unmarshal number") ||
		!strings.Contains(columnText(settled.LastError), comment) {
		t.Fatalf("the unreadable mention settled as %+v, want a refusal naming the copy and its decode error with no first try", settled)
	}
	if receipts := commentReceipts(t, rig.database, comment, "session:"+named, 1); receipts != 1 {
		t.Fatalf("the log holds %d receipts of its attempt, want 1", receipts)
	}
	dueNow(t, rig.database, *added.EventID)
	outbox.signal()
	if sent := awaitIntentSettled(t, rig.database, next.ID); sent.State != model.IntentSent || sent.FirstTriedAt == nil {
		t.Fatalf("the readable deliberate mention at the same age settled as %+v, want its first send", sent)
	}
	requireOnlySent(t, rig, named, next)
}

// A comment whose comment.created no build decodes can itself be read, so its end has a receipt.
// A first relay after its day records a refusal without stamping a first send. The later
// readable mention still sends.
func TestAMentionFirstTriedAfterItsDayWhoseFrameCannotBeBuiltEndsWithItsReceipt(t *testing.T) {
	t.Parallel()
	const named = "s-named"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{named: answersStored}, nil))
	comments := "/api/v1/issues/" + relayIssue + "/comments"
	comment, later := mentionOn(t, rig, comments, "The first.", named), mentionOn(t, rig, comments, "The later one.", named)
	first := requireCommittedIntents(t, rig.database, comment, 1)[0]
	next := requireCommittedIntents(t, rig.database, later, 1)[0]
	execOne(t, rig, "give the comment's event an actor that no build decodes",
		`update events set actor = '{"kind": 5}' where id = $1`, *first.EventID)
	execOne(t, rig, "publish the comment's event", `update event_delivery_state set published_at = now() where id = $1`, *first.EventID)
	ageIntent(t, rig.database, first.ID, 30*time.Hour)

	rig.runRelay(t, nil)

	settled := awaitIntentSettled(t, rig.database, first.ID)
	if failure := columnText(settled.LastError); settled.State != model.IntentRefused || settled.FirstTriedAt != nil ||
		!strings.Contains(failure, "cannot unmarshal number") || !strings.Contains(failure, comment) {
		t.Errorf("the unreadable mention first selected after 30 hours settled as %+v with %q, want an explicit refusal and no first try", settled, failure)
	}
	if receipts := commentReceipts(t, rig.database, comment, "session:"+named, 1); receipts != 1 {
		t.Errorf("the log holds %d receipts of its attempt, want 1", receipts)
	}
	awaitIntentSettled(t, rig.database, next.ID)
	requireOnlySent(t, rig, named, next)
}

const unreadableResolver = `update comments set resolved = true, resolved_at = now(), resolved_by = '5' where id = $1`

func execOne(t *testing.T, rig *relayRig, what, statement string, args ...any) {
	t.Helper()
	if tag, err := rig.database.Pool.Exec(t.Context(), statement, args...); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("%s: rows=%d err=%v", what, tag.RowsAffected(), err)
	}
}

// A row of the post or of its attempt that this build cannot decode, such as one that a later
// build wrote, leaves no receipt to write. Past its day the intent and its attempt then end
// without one, the later copy of the session goes out, and a Retry once the row can be read is a
// new attempt that is sent.
func TestAnIntentPastItsDayWhoseRowsCannotBeReadEndsWithNoReceipt(t *testing.T) {
	t.Parallel()
	const named = "s-named"
	const target = "session:" + named
	const unreadableRequester = `update comment_deliveries set requested_by = '5' where comment_id = $1`
	const readableRequester = `update comment_deliveries set requested_by = null where comment_id = $1`
	commented := func(t *testing.T, rig *relayRig, body string) string {
		t.Helper()
		return mentionOn(t, rig, "/api/v1/issues/"+relayIssue+"/comments", body, named)
	}
	for name, row := range map[string]struct {
		post                  func(t *testing.T, rig *relayRig, body string) string
		spoil, right, failure string
	}{
		"a comment": {
			post:    commented,
			spoil:   unreadableResolver,
			right:   `update comments set resolved_by = '{"kind": "user", "id": "alice"}' where id = $1`,
			failure: "cannot unmarshal number",
		},
		"a comment's attempt": {
			post:    commented,
			spoil:   `update comment_deliveries set created_at = 'infinity' where comment_id = $1`,
			right:   `update comment_deliveries set created_at = now() where comment_id = $1`,
			failure: "cannot scan Infinity",
		},
		"a direct post's attempt": {
			post: func(t *testing.T, rig *relayRig, body string) string {
				t.Helper()
				return rig.directPost(t, named, body)
			},
			spoil:   unreadableRequester,
			right:   readableRequester,
			failure: "cannot unmarshal number",
		},
		"the attempt of a message the build before wrote": {
			post: func(t *testing.T, rig *relayRig, body string) string {
				t.Helper()
				return rig.baseDirectMessage(t, named, body)
			},
			spoil:   unreadableRequester,
			right:   readableRequester,
			failure: "cannot unmarshal number",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t, newStandInListener(t, map[string]string{named: answersStored}, nil))
			first, later := row.post(t, rig, "The first."), row.post(t, rig, "The later one.")
			unreadable := requireCommittedIntents(t, rig.database, first, 1)[0]
			next := requireCommittedIntents(t, rig.database, later, 1)[0]
			execOne(t, rig, "leave a value that no build decodes", row.spoil, first)
			execOne(t, rig, "leave the failure of an earlier send",
				`update delivery_intents set first_tried_at = now(), last_error = 'listener unavailable' where id = $1`, unreadable.ID)
			ageIntent(t, rig.database, unreadable.ID, model.IntentMaxRetryAge)

			rig.runRelay(t, nil)

			settled := awaitIntentSettled(t, rig.database, unreadable.ID)
			failure := columnText(settled.LastError)
			if settled.State != model.IntentFailed || !strings.HasPrefix(failure, "listener unavailable; ") || !strings.Contains(failure, row.failure) {
				t.Errorf("the intent whose rows cannot be read settled %s with %q, want failed with the earlier error and then %q",
					settled.State, failure, row.failure)
			}
			if attempt := commentAttempt(t, rig.database, first, target, 1); attempt.state != model.DeliveryStateFailed || attempt.claimedAt != nil || columnText(attempt.failure) != failure {
				t.Errorf("its attempt reads %s with %q and the claim %v, want failed with the intent's error and no claim",
					attempt.state, columnText(attempt.failure), attempt.claimedAt)
			}
			if receipts := commentReceipts(t, rig.database, first, target, 1); receipts != 0 {
				t.Errorf("the log holds %d receipts of its attempt, want none", receipts)
			}
			awaitIntentSettled(t, rig.database, next.ID)
			requireOnlySent(t, rig, named, next)

			execOne(t, rig, "put the row right", row.right, first)
			retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+first+"/deliveries",
				map[string]any{"delivery": "steer", "target": target})
			if attempt := createdAttempt(t, "the Retry", retried); attempt != 2 {
				t.Fatalf("the Retry took attempt %d, want a new attempt 2", attempt)
			}
			intents := intentsOfPost(t, rig.database, first)
			if len(intents) != 2 {
				t.Fatalf("after the Retry the post holds the intents %+v, want attempt 2's beside attempt 1's", intents)
			}
			awaitIntentSettled(t, rig.database, intents[1].ID)
			rig.requireSentInOrder(t, named, []model.DeliveryIntent{next, intents[1]})
		})
	}
}

// The ordinary copy of an event waits for the mention of the same session, so it goes out only
// once the attempt's row has ended.
func TestAnUnreadableMentionPastItsDayFreesTheSessionsOwnCopy(t *testing.T) {
	t.Parallel()
	const named = "s-named"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{named: answersStored}, nil))
	ask := seedAsk(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: named}, "Is step one right?")
	comment := rig.mention(t, "It is right.", map[string]any{"ask_id": ask})
	if edited := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "It is right. [named](dispatch://agent/" + named + ") wrote it."}); edited.Code != http.StatusOK {
		t.Fatalf("edit the comment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	later := mentionOn(t, rig, "/api/v1/issues/"+relayIssue+"/comments", "And step two?", named)
	unreadable := requireCommittedIntents(t, rig.database, comment, 1)[0]
	next := requireCommittedIntents(t, rig.database, later, 1)[0]
	execOne(t, rig, "leave a resolver that no build decodes", unreadableResolver, comment)
	execOne(t, rig, "record a prior unconfirmed try", `update delivery_intents set first_tried_at = now() where id = $1`, unreadable.ID)
	ageIntent(t, rig.database, unreadable.ID, model.IntentMaxRetryAge)

	rig.runRelay(t, nil)

	refused := awaitIntentSettled(t, rig.database, unreadable.ID)
	attempt := commentAttempt(t, rig.database, comment, "session:"+named, 1)
	namedRefusal := "earlier delivery unconfirmed: Dispatch could not decode comment " + comment + " attempt 1 for session:" + named
	if refused.State != model.IntentRefused || refused.LastError == nil || !strings.HasPrefix(*refused.LastError, namedRefusal) ||
		attempt.state != model.DeliveryStateFailed || attempt.failure == nil || *attempt.failure != *refused.LastError {
		t.Fatalf("unreadable intent %s and attempt: %+v, %+v, want the same named refusal", unreadable.ID, refused, attempt)
	}
	if sends := rig.listener.sendsUnder(unreadable.DedupeID); len(sends) != 0 {
		t.Fatalf("unreadable copy %s made requests: %v", unreadable.DedupeID, sends)
	}
	waitFor(t, "the edit's event to be published", func() bool { return publishedAt(t, rig.database, *unreadable.EventID) != nil })
	awaitIntentSettled(t, rig.database, next.ID)
	lane := rig.listener.lanes.of(named)
	edit := envelopeKey(*unreadable.EventID)
	if countOfCopies(lane, edit) != 1 || indexOf(lane, edit) > indexOf(lane, sendOf(next.DedupeID)) {
		t.Errorf("%s's subject holds %+v, want the edit's own copy once and then the later mention", named, lane)
	}
	requireOnlySent(t, rig, named, next)
}

// Another sender's claim keeps both the attempt and its intent pending, since that sender may
// still settle them. They end once the claim has lapsed.
func TestAnUnreadableAttemptAnotherSenderHoldsEndsOnceItsClaimLapses(t *testing.T) {
	t.Parallel()
	const named = "s-named"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{named: answersStored}, nil))
	comment := mentionOn(t, rig, "/api/v1/issues/"+relayIssue+"/comments", "The first.", named)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	execOne(t, rig, "leave a resolver that no build decodes", unreadableResolver, comment)
	execOne(t, rig, "claim the attempt as another sender", `update comment_deliveries set claimed_at = now() where comment_id = $1`, comment)
	ageIntent(t, rig.database, intent.ID, model.IntentMaxRetryAge)

	outbox, _ := rig.runRelay(t, nil)

	waitFor(t, "a try that could not decode the held attempt's comment", func() bool {
		var failure *string
		if err := rig.database.Pool.QueryRow(context.Background(), `select publish_error from event_delivery where id = $1`, *intent.EventID).Scan(&failure); err != nil {
			t.Fatalf("read the failure of the comment's event: %v", err)
		}
		return strings.Contains(columnText(failure), "cannot unmarshal number")
	})
	if held := intentByID(t, rig.database, intent.ID); held.State != model.IntentPending {
		t.Fatalf("the intent of an attempt that another sender holds reads %+v, want pending", held)
	}
	if held := commentAttempt(t, rig.database, comment, "session:"+named, 1); held.state != model.DeliveryStatePending || held.claimedAt == nil {
		t.Fatalf("the attempt that another sender holds reads %+v, want pending with its claim", held)
	}

	execOne(t, rig, "let the claim lapse",
		`update comment_deliveries set claimed_at = claimed_at - interval '1 hour' where comment_id = $1`, comment)
	dueIntent(t, rig.database, intent.ID)
	outbox.signal()

	if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentRefused ||
		settled.FirstTriedAt != nil || !strings.Contains(columnText(settled.LastError), comment) {
		t.Fatalf("the intent settled as %+v once the claim lapsed, want the unreadable-copy refusal and no first try", settled)
	}
	if ended := commentAttempt(t, rig.database, comment, "session:"+named, 1); ended.state != model.DeliveryStateFailed {
		t.Fatalf("the attempt reads %+v once the claim had lapsed, want failed", ended)
	}
	if receipts := commentReceipts(t, rig.database, comment, "session:"+named, 1); receipts != 0 {
		t.Fatalf("the unreadable post produced %d receipts, want none besides its recorded refusal", receipts)
	}
	if sends := rig.listener.sendsUnder(intent.DedupeID); len(sends) != 0 {
		t.Fatalf("the unreadable post reached the listener: %v", sends)
	}
}

// A failure of the database can pass, so it ends no intent alone: the next try writes the
// attempt's end and its receipt.
func TestAnIntentPastItsWindowTriesAgainAfterTheDatabaseFailedOnce(t *testing.T) {
	t.Parallel()
	const named = "s-named"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{named: answersStored}, nil))
	comment := mentionOn(t, rig, "/api/v1/issues/"+relayIssue+"/comments", "The first.", named)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	for _, statement := range []string{
		`create sequence settle_tries`,
		`create function fail_first_settle() returns trigger language plpgsql as $$ begin
			if nextval('settle_tries') = 1 then
				raise exception 'the server is shutting down' using errcode = 'admin_shutdown';
			end if;
			return new;
		end $$`,
		`create trigger fail_first_settle before update of state on comment_deliveries
			for each row when (new.state = 'failed') execute function fail_first_settle()`,
	} {
		if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the first settle fail on the database: %v", err)
		}
	}
	execOne(t, rig, "date the older attempt outside its original window", `
		update comment_deliveries set created_at = now() - make_interval(secs => $3)
		where comment_id = $1 and target = $2 and attempt = 1
	`, comment, "session:"+named, model.IntentSendWindow.Seconds())

	rig.runRelay(t, nil)

	if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentFailed {
		t.Fatalf("the intent past its window settled as %+v, want failed", settled)
	}
	var tries int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select last_value from settle_tries`).Scan(&tries); err != nil || tries != 2 {
		t.Errorf("the attempt's end was written in %d tries (%v), want 2: one that the database failed and one that it took", tries, err)
	}
	if attempt := commentAttempt(t, rig.database, comment, "session:"+named, 1); attempt.state != model.DeliveryStateFailed {
		t.Errorf("the attempt reads %s, want failed", attempt.state)
	}
	if receipts := commentReceipts(t, rig.database, comment, "session:"+named, 1); receipts != 1 {
		t.Errorf("the log holds %d receipts of the attempt, want 1", receipts)
	}
}
