package asof_test

import (
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// seedMessageDelivery writes POSTS-1's message A to the session reader and its first attempt,
// which the message's send inserts at 09:00, pending.
func seedMessageDelivery(w world) {
	w.t.Helper()
	seedPostsOwners(w)
	messagePost.create(postA, issueOwned(postsIssue), "A", postsMade)(w)
	insertMessageAttempt(w, postA, 1, "09:00:00")
}

func insertMessageAttempt(w world, message string, attempt int, clock string) {
	w.t.Helper()
	w.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, created_at)
		values ($1, $2, 'btw', 'reader', 'pending', $3, $4)`, message, attempt, w.encode(alice), postsClock(clock))
}

// messageReceipt is the message.delivery receipt of the message's attempt
// (model.MessageDeliveryEventPayload).
func messageReceipt(message string, attempt int, state string) model.MessageDeliveryEventPayload {
	return model.MessageDeliveryEventPayload{MessageID: message, Attempt: attempt, Delivery: "btw", SessionID: "reader", Target: deliveryTarget, State: state}
}

// receivingMessage is a send's settle of the attempt of message at clock and its receipt, on o:
// the message's issue, or no owner for a direct message.
func receivingMessage(o owner, message string, attempt int, state, clock string) historyStep {
	return func(w world) {
		w.t.Helper()
		w.exec(`update message_deliveries set state = $3, envelope_id = 'envelope-1' where message_id = $1 and attempt = $2`, message, attempt, state)
		w.event(o, "message.delivery", sessionActor("sender"), messageReceipt(message, attempt, state), postsClock(clock))
	}
}

// replyingToMessage is the session's reply to message A at clock (message_delivery.go): the reply's
// row, whose created_at is its event's, the attempt's reply and state, then message.answered.
func replyingToMessage(reply, clock string) historyStep {
	return func(w world) {
		w.t.Helper()
		at := postsClock(clock)
		w.exec(`insert into messages (id, issue_key, author, body, in_reply_to, created_at) values ($1, $2, $3, 'Done.', $4, $5)`,
			reply, postsIssue, w.encode(sessionActor("reader")), postA, at)
		w.exec(`update message_deliveries set reply_id = $2, state = 'sent' where message_id = $1 and attempt = 1`, postA, reply)
		w.event(issueOwned(postsIssue), "message.answered", sessionActor("reader"), messagePost.payload(reply, issueOwned(postsIssue), "Done.", time.Time{}, time.Time{}), at)
	}
}

// messageDeliveryAt pins the state of message's first attempt at clock, none where the shadow
// holds no such attempt.
func messageDeliveryAt(message, clock, want string) historyPin {
	return historyPin{cut: postsCut(clock),
		read: `select coalesce((select state from message_deliveries where message_id = $1 and attempt = 1), 'none')`,
		args: []any{message}, want: want}
}

// invalidMessageReceipt is a row of TestAHistoryRowCommitsWithItsWrite whose receipt holds a value
// of no type its column takes in each member the history casts, which it records as null and which
// raise nothing.
func invalidMessageReceipt(name string) historyCommitRow {
	return historyCommitRow{
		name: name,
		write: historyWrite{issueOwned(postsIssue), "message.delivery", map[string]any{
			"message_id": "not-a-uuid", "attempt": "first", "duplicate": "twice", "state": "sent",
		}},
		recorded: true,
		columns:  map[string]any{"message_id": nil, "attempt": nil, "duplicate": nil, "state": "sent"},
	}
}

func init() {
	issue := issueOwned(postsIssue)
	direct := owner{}
	nothing := func(world) {}
	set := func(statement string, args ...any) historyStep {
		return func(w world) { w.exec(statement, args...) }
	}
	state := `select state from message_deliveries where message_id = $1`
	withReceipt := func(w world) { seedMessageDelivery(w); receivingMessage(issue, postA, 1, "queued", "10:00:00")(w) }
	failed := func(message string) model.MessageDeliveryEventPayload {
		receipt := messageReceipt(message, 1, "failed")
		receipt.Error = "boom"
		return receipt
	}
	registerHistory(historyEntity{
		table: "message_deliveries",
		types: asof.MessageDeliveryTypes(),
		// An issue message's receipt is its issue's event; a direct message's is an event of no
		// owner, seq 0.
		owners: func(row string) string {
			return row + ".issue_key is not null or (" + row + ".issue_key is null and " + row + ".seq = 0 and " +
				row + ".artifact_id is null and " + row + ".project_key is null)"
		},
		ownerColumns: []string{"issue_key", "artifact_id", "project_key"},
		keys:         []string{"message_id", "attempt"},
		times: `select created_at from public.message_deliveries
			union all select accepted_at from public.message_deliveries
			union all select withdrawn_at from public.message_deliveries
			union all select command_outcome_at from public.message_deliveries
			union all select created_at from public.messages`,
		seed: func(w world) {
			seedMessageDelivery(w)
			messagePost.create(postB, direct, "B", postsMade)(w)
		},
		eventOf: func(kind string) historyWrite {
			return historyWrite{issue, kind, messageReceipt(postA, 1, "queued")}
		},
		commits: []historyCommitRow{
			{
				name:     "a receipt of an issue message records the attempt it dates and how it settled",
				write:    historyWrite{issue, "message.delivery", failed(postA)},
				recorded: true,
				columns: map[string]any{"message_id": postA, "attempt": "1", "delivery": "btw", "session_id": "reader", "state": "failed",
					"error": "boom", "duplicate": nil, "issue_key": postsIssue},
			},
			{
				name:     "a direct message's receipt, of no owner and seq 0, records it",
				write:    historyWrite{direct, "message.delivery", messageReceipt(postB, 1, "sent")},
				recorded: true,
				columns:  map[string]any{"message_id": postB, "issue_key": nil, "artifact_id": nil, "project_key": nil, "state": "sent"},
			},
			{
				name:  "a receipt a project owns records nothing",
				write: historyWrite{projectOwned(postsProject), "message.delivery", messageReceipt(postA, 1, "sent")},
			},
			{
				// The shadow compared the receipt's message id and attempt with the row's as text, so an
				// id in upper case or an attempt written 01 matched no attempt.
				name: "a receipt whose message id and attempt are no uuid's and no integer's own text names no attempt",
				write: historyWrite{issue, "message.delivery", map[string]any{
					"message_id": strings.ToUpper(postA), "attempt": "01", "state": "sent",
				}},
				recorded: true,
				columns:  map[string]any{"message_id": nil, "attempt": nil, "state": "sent"},
				filled:   true,
			},
			{
				// -0 is an integer's text but not its own, so the shadow matched it with no attempt,
				// attempt 0 among them.
				name: "a receipt whose attempt is written -0 names no attempt",
				write: historyWrite{issue, "message.delivery", map[string]any{
					"message_id": postA, "attempt": "-0", "state": "sent",
				}},
				recorded: true,
				columns:  map[string]any{"message_id": postA, "attempt": nil, "state": "sent"},
				filled:   true,
			},
			invalidMessageReceipt("a receipt whose values fit no column records them as null"),
			invalidMessageReceipt("a receipt whose values fit no column records them as null again, on the plan the first one cached"),
		},
		reads: []historyReadRow{
			{"the state of the attempt's newest receipt at the cut", func(w world) historyRead {
				id := w.event(issue, "message.delivery", sessionActor("sender"), messageReceipt(postA, 1, "queued"), postsClock("10:00:00"))
				return historyRead{
					event: id, change: `update message_deliveries_history set state = 'failed' where event_id = $1`,
					cut: postsCut("10:30:00"), read: state, args: []any{postA}, payload: "queued", history: "failed",
				}
			}},
			{"the error of the attempt's newest receipt at the cut", func(w world) historyRead {
				id := w.event(issue, "message.delivery", sessionActor("sender"), failed(postA), postsClock("10:00:00"))
				return historyRead{
					event: id, change: `update message_deliveries_history set error = 'gone' where event_id = $1`,
					cut: postsCut("10:30:00"), read: `select error from message_deliveries where message_id = $1`, args: []any{postA},
					payload: "boom", history: "gone",
				}
			}},
		},
		workload: []historyWorkloadRow{
			{
				// Row 5: a receipt and a reply, neither of which inserts an attempt.
				name:  "5 a receipt and a reply date an attempt they insert no row of",
				steps: []historyStep{seedMessageDelivery, receivingMessage(issue, postA, 1, "queued", "10:05:00"), replyingToMessage(postC, "10:10:00")},
				pins: []historyPin{messageDeliveryAt(postA, "08:30:00", "none"), messageDeliveryAt(postA, "09:30:00", ""),
					messageDeliveryAt(postA, "10:07:00", "queued"), messageDeliveryAt(postA, "10:12:00", "sent")},
			},
			{
				// The newest receipt at the cut is the one that committed last, whatever its start.
				name: "receipts whose later one began first",
				steps: []historyStep{seedMessageDelivery, receivingMessage(issue, postA, 1, "queued", "10:30:00"),
					receivingMessage(issue, postA, 1, "failed", "10:10:00")},
				straddle: 2,
				pins:     []historyPin{messageDeliveryAt(postA, "10:20:00", "failed"), messageDeliveryAt(postA, "11:00:00", "failed")},
			},
			{
				// Row 6: the when list's one type, and the attempt's writes that append no event of
				// it: the sender's lease, the accept (whose message.accepted the shadow does not
				// read), the command's outcome and the withdrawal.
				name: "6 a receipt, and the attempt's writes that append no receipt",
				steps: []historyStep{seedMessageDelivery, receivingMessage(issue, postA, 1, "sent", "10:00:00"),
					set(`update message_deliveries set claimed_at = '2026-11-10T10:00:01Z' where message_id = $1`, postA),
					func(w world) {
						w.exec(`update message_deliveries set accepted_at = '2026-11-10T10:00:02Z', accepted_as = 'user_turn' where message_id = $1`, postA)
						w.event(issue, "message.accepted", sessionActor("reader"), map[string]any{"message_id": postA, "attempt": 1}, postsClock("10:00:02"))
					},
					set(`update message_deliveries set command_outcome = 'ran', command_outcome_at = '2026-11-10T10:00:03Z' where message_id = $1`, postA),
					set(`update message_deliveries set withdrawn_at = '2026-11-10T10:00:04Z' where message_id = $1`, postA)},
				pins: []historyPin{messageDeliveryAt(postA, "10:00:00", "sent")},
			},
			{
				// Row 7: written after the trigger, the release before's receipt, which writes no
				// history row.
				name:  "7 a receipt as the release before writes it",
				steps: []historyStep{seedMessageDelivery, receivingMessage(issue, postA, 1, "sent", "10:00:00")},
				pins:  []historyPin{messageDeliveryAt(postA, "09:59:59", ""), messageDeliveryAt(postA, "10:00:00", "sent")},
			},
			{
				// Row 8: two receipts of one transaction start, the second after the trigger in the
				// straddling run.
				name: "8 two receipts of the attempt at one created_at",
				steps: []historyStep{seedMessageDelivery, receivingMessage(issue, postA, 1, "queued", "10:00:00"),
					receivingMessage(issue, postA, 1, "sent", "10:00:00")},
				straddle: 2,
				pins:     []historyPin{messageDeliveryAt(postA, "09:59:59", ""), messageDeliveryAt(postA, "10:00:00", "sent")},
			},
			{
				// Row 11: message.delivery of an issue message, its issue's event, and of a direct
				// message, an event of no owner.
				name: "11 receipts of an issue message and of a direct message",
				steps: []historyStep{seedMessageDelivery, receivingMessage(issue, postA, 1, "queued", "10:00:00"),
					func(w world) {
						messagePost.create(postB, direct, "B", "08:30:00")(w)
						insertMessageAttempt(w, postB, 1, "09:00:00")
					},
					receivingMessage(direct, postB, 1, "sent", "10:05:00")},
				pins: []historyPin{messageDeliveryAt(postA, "10:02:00", "queued"), messageDeliveryAt(postB, "10:02:00", ""),
					messageDeliveryAt(postB, "10:05:00", "sent")},
				check: func(w world) {
					for _, receipt := range []struct{ what, where string }{
						{"the issue message's receipt", `h.issue_key = '` + postsIssue + `' and h.message_id = '` + postA + `'`},
						{"the direct message's receipt", `h.issue_key is null and h.event_seq = 0 and h.message_id = '` + postB + `'`},
					} {
						var count int
						if err := w.database.Pool.QueryRow(w.t.Context(), `select count(*) from public.message_deliveries_history h where `+receipt.where).Scan(&count); err != nil {
							w.t.Fatalf("count the history rows of %s: %v", receipt.what, err)
						}
						if count != 1 {
							w.t.Errorf("message_deliveries: the history holds %d rows of %s, want 1", count, receipt.what)
						}
					}
				},
			},
			{
				// A receipt whose attempt is written -0 dates no attempt, though the message has an
				// attempt 0: the shadow compared the attempt as text.
				name: "a receipt whose attempt is written -0 beside an attempt 0",
				steps: []historyStep{seedMessageDelivery,
					func(w world) { insertMessageAttempt(w, postA, 0, "09:00:00") },
					func(w world) {
						w.event(issue, "message.delivery", sessionActor("sender"), map[string]any{
							"message_id": postA, "attempt": "-0", "delivery": "btw", "session_id": "reader", "target": deliveryTarget, "state": "sent",
						}, postsClock("10:00:00"))
					}},
				pins: []historyPin{{cut: postsCut("10:30:00"),
					read: `select coalesce((select state from message_deliveries where message_id = $1 and attempt = 0), 'none')`,
					args: []any{postA}, want: ""}},
			},
		},
		rules: []historyRuleRow{
			{
				name: "an attempt no event dates is in the shadow from its insert",
				seed: seedMessageDelivery, cut: postsCut("09:30:00"),
				read: `select count(*)::text from message_deliveries where message_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "inserted before the cut", vary: nothing, want: "1"},
					{name: "inserted after the cut", vary: set(`update message_deliveries set created_at = '2026-11-10T10:00:00Z' where message_id = $1`, postA), want: "0"},
				},
			},
			{
				name: "an attempt is its row's message's",
				seed: func(w world) {
					seedMessageDelivery(w)
					messagePost.create(postB, issue, "B", "08:30:00")(w)
				},
				cut:  postsCut("09:30:00"),
				read: `select count(*)::text from message_deliveries where message_id = $1`, args: []any{postB},
				variants: []historyRuleVariant{
					{name: "message A's", vary: nothing, want: "0"},
					{name: "moved to message B", vary: set(`update message_deliveries set message_id = $2 where message_id = $1`, postA, postB), want: "1"},
				},
			},
			{
				name: "a receipt dates an attempt of its message's issue",
				seed: withReceipt, cut: postsCut("10:30:00"), read: state, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "an issue message", vary: nothing, want: "queued"},
					{name: "a message of no issue", vary: set(`update messages set issue_key = null, target = $2 where id = $1`, postA, deliveryTarget), want: ""},
				},
			},
			{
				name: "a receipt dates the attempt of its number",
				seed: withReceipt, cut: postsCut("10:30:00"), read: state, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "the receipt's attempt", vary: nothing, want: "queued"},
					{name: "another attempt", vary: set(`update message_deliveries set attempt = 2 where message_id = $1`, postA), want: ""},
				},
			},
			{
				name: "a reply dates the attempt from its row's created_at",
				seed: func(w world) {
					seedMessageDelivery(w)
					w.event(issue, "message.delivery", sessionActor("sender"), failed(postA), postsClock("09:30:00"))
					replyingToMessage(postC, "10:00:00")(w)
				},
				cut: postsCut("10:30:00"),
				read: `select concat_ws('|', state, coalesce(error, '-'), coalesce(reply_id::text, '-')) from message_deliveries
					where message_id = $1`,
				args: []any{postA},
				variants: []historyRuleVariant{
					{name: "replied before the cut", vary: nothing, want: "sent|-|" + postC},
					{name: "replied after the cut", vary: set(`update messages set created_at = '2026-11-10T11:00:00Z' where id = $1`, postC), want: "failed|boom|-"},
				},
			},
			{
				name: "a receipt that names no delivery or session dates the row's",
				seed: func(w world) {
					seedMessageDelivery(w)
					w.event(issue, "message.delivery", sessionActor("sender"), map[string]any{
						"message_id": postA, "attempt": 1, "state": "sent", "target": deliveryTarget,
					}, postsClock("10:00:00"))
				},
				cut:  postsCut("10:30:00"),
				read: `select concat_ws('|', delivery, session_id) from message_deliveries where message_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "as inserted", vary: nothing, want: "btw|reader"},
					{name: "changed with no event", vary: set(`update message_deliveries set delivery = 'steer', session_id = 'other' where message_id = $1`, postA), want: "steer|other"},
				},
			},
			{
				name: "a dated attempt's envelope and requester are the row's",
				seed: withReceipt, cut: postsCut("10:30:00"),
				read: `select concat_ws('|', coalesce(envelope_id, '-'), coalesce(requested_by->>'id', '-')) from message_deliveries where message_id = $1`,
				args: []any{postA},
				variants: []historyRuleVariant{
					{name: "as settled", vary: nothing, want: "envelope-1|alice"},
					{name: "changed with no event", vary: set(`update message_deliveries set envelope_id = 'envelope-9', requested_by = '{"kind":"user","id":"bob"}' where message_id = $1`, postA), want: "envelope-9|bob"},
				},
			},
			{
				name: "an attempt's urgency and connected_only are the row's",
				seed: seedMessageDelivery, cut: postsCut("09:30:00"),
				read: `select concat_ws('|', coalesce(urgency, '-'), coalesce(connected_only, '-')) from message_deliveries where message_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "as inserted", vary: nothing, want: "-|-"},
					{name: "changed with no event", vary: set(`update message_deliveries set urgency = 'high', connected_only = 'connected_only' where message_id = $1`, postA), want: "high|connected_only"},
				},
			},
			{
				name: "an accept is the row's from its accepted_at",
				seed: func(w world) {
					seedMessageDelivery(w)
					w.exec(`update message_deliveries set accepted_at = '2026-11-10T10:00:00Z', accepted_as = 'user_turn' where message_id = $1`, postA)
				},
				cut:  postsCut("10:30:00"),
				read: `select concat_ws('|', coalesce(to_char(accepted_at at time zone 'UTC', 'HH24:MI'), '-'), coalesce(accepted_as, '-')) from message_deliveries where message_id = $1`,
				args: []any{postA},
				variants: []historyRuleVariant{
					{name: "accepted before the cut", vary: nothing, want: "10:00|user_turn"},
					{name: "accepted after the cut", vary: set(`update message_deliveries set accepted_at = '2026-11-10T11:00:00Z' where message_id = $1`, postA), want: "-|-"},
				},
			},
			{
				name: "a withdrawal is the row's from its withdrawn_at",
				seed: func(w world) {
					seedMessageDelivery(w)
					w.exec(`update message_deliveries set withdrawn_at = '2026-11-10T10:00:00Z' where message_id = $1`, postA)
				},
				cut:  postsCut("10:30:00"),
				read: `select coalesce(to_char(withdrawn_at at time zone 'UTC', 'HH24:MI'), '-') from message_deliveries where message_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "withdrawn before the cut", vary: nothing, want: "10:00"},
					{name: "withdrawn after the cut", vary: set(`update message_deliveries set withdrawn_at = '2026-11-10T11:00:00Z' where message_id = $1`, postA), want: "-"},
				},
			},
			{
				name: "a command's outcome is the row's from its command_outcome_at",
				seed: func(w world) {
					seedMessageDelivery(w)
					w.exec(`update message_deliveries set accepted_at = '2026-11-10T09:30:00Z', accepted_as = 'user_turn', command_outcome = 'ran',
						command_outcome_at = '2026-11-10T10:00:00Z' where message_id = $1`, postA)
				},
				cut:  postsCut("10:30:00"),
				read: `select concat_ws('|', coalesce(command_outcome, '-'), coalesce(to_char(command_outcome_at at time zone 'UTC', 'HH24:MI'), '-')) from message_deliveries where message_id = $1`,
				args: []any{postA},
				variants: []historyRuleVariant{
					{name: "recorded before the cut", vary: nothing, want: "ran|10:00"},
					{name: "recorded after the cut", vary: set(`update message_deliveries set command_outcome_at = '2026-11-10T11:00:00Z' where message_id = $1`, postA), want: "-|-"},
				},
			},
			{
				name: "a sender's lease is null at every cut",
				seed: seedMessageDelivery, cut: postsCut("09:30:00"),
				read: `select coalesce(claimed_at::text, 'null') from message_deliveries where message_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "unleased", vary: nothing, want: "null"},
					{name: "leased", vary: set(`update message_deliveries set claimed_at = '2026-11-10T09:15:00Z' where message_id = $1`, postA), want: "null"},
				},
			},
		},
		shapes: map[string][]historyShapeColumn{
			"message.delivery": {{"message_id", []string{"message_id"}}, {"attempt", []string{"attempt"}}, {"delivery", []string{"delivery"}},
				{"session_id", []string{"session_id"}}, {"state", []string{"state"}}, {"error", []string{"error"}}, {"duplicate", []string{"duplicate"}}},
		},
	})
}
