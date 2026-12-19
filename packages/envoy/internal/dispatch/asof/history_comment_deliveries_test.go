package asof_test

import (
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// deliveryTarget is the session the posts' mentions and messages go to.
const deliveryTarget = "session:reader"

// seedCommentDelivery writes POSTS-1's comment A, which mentions the session reader, and the
// first attempt of that mention, which the comment's create inserts at 09:00, pending.
func seedCommentDelivery(w world) {
	w.t.Helper()
	seedPostsOwners(w)
	commentPost.create(postA, issueOwned(postsIssue), "A @reader", postsMade)(w)
	insertCommentAttempt(w, postA, 1, "09:00:00")
}

func insertCommentAttempt(w world, comment string, attempt int, clock string) {
	w.t.Helper()
	w.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at) values ($1, $2, $3, 'btw', 'pending', $4)`,
		comment, deliveryTarget, attempt, postsClock(clock))
}

// commentReceipt is the comment.delivery receipt of the comment's attempt
// (model.CommentDeliveryEventPayload).
func commentReceipt(comment string, attempt int, state string) model.CommentDeliveryEventPayload {
	session := "reader"
	return model.CommentDeliveryEventPayload{CommentID: comment, Target: deliveryTarget, Attempt: attempt, Delivery: "btw", SessionID: &session, State: state}
}

// receivingComment is a send's settle of the attempt of comment A at clock and its receipt
// (deliveryOutcome): the row's state, session and envelope, then comment.delivery on POSTS-1.
func receivingComment(attempt int, state, clock string) historyStep {
	return func(w world) {
		w.t.Helper()
		w.exec(`update comment_deliveries set state = $3, session_id = 'reader', envelope_id = 'envelope-1'
			where comment_id = $1 and target = $4 and attempt = $2`, postA, attempt, state, deliveryTarget)
		w.event(issueOwned(postsIssue), "comment.delivery", sessionActor("sender"), commentReceipt(postA, attempt, state), postsClock(clock))
	}
}

// replyingTo is the reply that answers the first attempt of the comment mentioned at clock, owned
// by o: the reply's row, the attempt's reply and state, then its creating event of kind
// (comment.answered for a delivery callback's reply, api/comment_delivery.go).
func replyingTo(mentioned, reply string, o owner, kind, clock string) historyStep {
	return func(w world) {
		w.t.Helper()
		at := postsClock(clock)
		commentPost.insertRow(w, reply, o, "Done.", at)
		w.exec(`update comment_deliveries set reply_id = $2, state = 'sent', session_id = 'reader' where comment_id = $1 and attempt = 1`, mentioned, reply)
		w.event(o, kind, sessionActor("reader"), commentPost.payload(reply, o, "Done.", time.Time{}, time.Time{}), at)
	}
}

// commentDeliveryAt pins the state of comment's first attempt at clock, none where the shadow
// holds no such attempt.
func commentDeliveryAt(comment, clock, want string) historyPin {
	return historyPin{cut: postsCut(clock),
		read: `select coalesce((select state from comment_deliveries where comment_id = $1 and attempt = 1), 'none')`,
		args: []any{comment}, want: want}
}

// invalidReceipt is a row of TestAHistoryRowCommitsWithItsWrite whose receipt holds a value of no
// type its column takes in each member the history casts, which it records as null and which
// raise nothing.
func invalidReceipt(name string) historyCommitRow {
	return historyCommitRow{
		name: name,
		write: historyWrite{issueOwned(postsIssue), "comment.delivery", map[string]any{
			"comment_id": "not-a-uuid", "target": deliveryTarget, "attempt": "first", "reply_id": "none", "duplicate": "twice", "state": "sent",
		}},
		recorded: true,
		columns:  map[string]any{"comment_id": nil, "attempt": nil, "reply_id": nil, "duplicate": nil, "target": deliveryTarget, "state": "sent"},
	}
}

func init() {
	issue := issueOwned(postsIssue)
	document := artifactOwned(postsDocument)
	nothing := func(world) {}
	set := func(statement string, args ...any) historyStep {
		return func(w world) { w.exec(statement, args...) }
	}
	state := `select state from comment_deliveries where comment_id = $1`
	withReceipt := func(w world) { seedCommentDelivery(w); receivingComment(1, "queued", "10:00:00")(w) }
	registerHistory(historyEntity{
		table: "comment_deliveries",
		// The receipts, and the creating events of the replies that date an attempt.
		types: slices.Concat(asof.CommentDeliveryTypes(), asof.CommentCreatedTypes()),
		// A receipt is read on the mentioned comment's owner (ownedBy), a reply's creating event by
		// the reply's id in its payload, whatever owns it.
		owners: func(row string) string {
			return row + ".issue_key is not null or " + row + ".artifact_id is not null or " + row + ".payload->>'id' is not null"
		},
		ownerColumns: []string{"issue_key", "artifact_id"},
		keys:         []string{"comment_id", "target", "attempt"},
		times:        `select created_at from public.comment_deliveries`,
		seed:         seedCommentDelivery,
		eventOf: func(kind string) historyWrite {
			if kind == "comment.delivery" {
				return historyWrite{issue, kind, commentReceipt(postA, 1, "queued")}
			}
			return historyWrite{issue, kind, commentPost.payload(postB, issue, "Done.", time.Time{}, time.Time{})}
		},
		commits: []historyCommitRow{
			{
				name: "a receipt records the attempt it dates and how it settled",
				write: historyWrite{issue, "comment.delivery", func() model.CommentDeliveryEventPayload {
					receipt := commentReceipt(postA, 1, "failed")
					reply := postC
					receipt.Error, receipt.ReplyID = "boom", &reply
					return receipt
				}()},
				recorded: true,
				columns: map[string]any{"comment_id": postA, "target": deliveryTarget, "attempt": "1", "delivery": "btw", "session_id": "reader",
					"state": "failed", "error": "boom", "reply_id": postC, "duplicate": nil, "issue_key": postsIssue},
			},
			{
				name:     "a reply's creating event on the project's document records the reply",
				write:    historyWrite{document, "comment.created", commentPost.payload(postD, document, "Done.", time.Time{}, time.Time{})},
				recorded: true,
				columns:  map[string]any{"comment_id": postD, "artifact_id": postsDocument, "issue_key": nil, "target": nil, "attempt": nil, "state": nil},
			},
			{
				name:     "a receipt of the project document's comment records it under the document",
				write:    historyWrite{document, "comment.delivery", commentReceipt(postD, 1, "sent")},
				recorded: true,
				columns: map[string]any{"comment_id": postD, "artifact_id": postsDocument, "issue_key": nil, "target": deliveryTarget,
					"attempt": "1", "state": "sent"},
			},
			{
				name:  "a receipt no owner holds records nothing",
				write: historyWrite{owner{}, "comment.delivery", commentReceipt(postA, 1, "sent")},
			},
			{
				// The shadow compared the receipt's comment id and attempt with the row's as text, so an
				// id in upper case or an attempt written 01 matched no attempt.
				name: "a receipt whose comment id and attempt are no uuid's and no integer's own text names no attempt",
				write: historyWrite{issue, "comment.delivery", map[string]any{
					"comment_id": strings.ToUpper(postA), "target": deliveryTarget, "attempt": "01", "state": "sent",
				}},
				recorded: true,
				columns:  map[string]any{"comment_id": nil, "attempt": nil, "target": deliveryTarget, "state": "sent"},
				filled:   true,
			},
			{
				// -0 is an integer's text but not its own, so the shadow matched it with no attempt,
				// attempt 0 among them.
				name: "a receipt whose attempt is written -0 names no attempt",
				write: historyWrite{issue, "comment.delivery", map[string]any{
					"comment_id": postA, "target": deliveryTarget, "attempt": "-0", "state": "sent",
				}},
				recorded: true,
				columns:  map[string]any{"comment_id": postA, "attempt": nil, "target": deliveryTarget, "state": "sent"},
				filled:   true,
			},
			{
				name:     "a reply's creating event whose id is no uuid's own lower-case text names no reply",
				write:    historyWrite{issue, "comment.created", commentPost.payload(strings.ToUpper(postB), issue, "Done.", time.Time{}, time.Time{})},
				recorded: true,
				columns:  map[string]any{"comment_id": nil, "target": nil, "attempt": nil},
				filled:   true,
			},
			invalidReceipt("a receipt whose values fit no column records them as null"),
			invalidReceipt("a receipt whose values fit no column records them as null again, on the plan the first one cached"),
		},
		reads: []historyReadRow{
			{"the state of the attempt's newest receipt at the cut", func(w world) historyRead {
				id := w.event(issue, "comment.delivery", sessionActor("sender"), commentReceipt(postA, 1, "queued"), postsClock("10:00:00"))
				return historyRead{
					event: id, change: `update comment_deliveries_history set state = 'failed' where event_id = $1`,
					cut: postsCut("10:30:00"), read: state, args: []any{postA}, payload: "queued", history: "failed",
				}
			}},
			{"the reply's creating event that dates the attempt", func(w world) historyRead {
				commentPost.insertRow(w, postB, issue, "Done.", postsClock("10:00:00"))
				w.exec(`update comment_deliveries set reply_id = $2 where comment_id = $1`, postA, postB)
				id := w.event(issue, "comment.created", sessionActor("reader"), commentPost.payload(postB, issue, "Done.", time.Time{}, time.Time{}), postsClock("10:00:00"))
				return historyRead{
					event: id, change: `update comment_deliveries_history set created_at = '2026-11-10T11:00:00Z' where event_id = $1`,
					cut: postsCut("10:30:00"), read: state, args: []any{postA}, payload: "sent", history: "",
				}
			}},
		},
		workload: []historyWorkloadRow{
			{
				// Row 5: a receipt and a reply, neither of which inserts an attempt.
				name: "5 a receipt and a reply date an attempt they insert no row of",
				steps: []historyStep{seedCommentDelivery, receivingComment(1, "queued", "10:05:00"),
					replyingTo(postA, postB, issue, "comment.answered", "10:10:00")},
				pins: []historyPin{commentDeliveryAt(postA, "08:30:00", "none"), commentDeliveryAt(postA, "09:30:00", ""),
					commentDeliveryAt(postA, "10:07:00", "queued"), commentDeliveryAt(postA, "10:12:00", "sent")},
			},
			{
				// The newest receipt at the cut is the one that committed last, whatever its start.
				name:     "receipts whose later one began first",
				steps:    []historyStep{seedCommentDelivery, receivingComment(1, "queued", "10:30:00"), receivingComment(1, "failed", "10:10:00")},
				straddle: 2,
				pins:     []historyPin{commentDeliveryAt(postA, "10:20:00", "failed"), commentDeliveryAt(postA, "11:00:00", "failed")},
			},
			{
				// Row 6: each type of the when list, the reply created twice over, and the sender's
				// lease, which appends no event.
				name: "6 an event of each type of the when list, and the lease written with none",
				steps: []historyStep{seedCommentDelivery, receivingComment(1, "queued", "10:00:00"),
					replyingTo(postA, postB, issue, "comment.created", "10:00:01"),
					func(w world) {
						w.event(issue, "comment.answered", sessionActor("reader"), commentPost.payload(postB, issue, "Done.", time.Time{}, time.Time{}), postsClock("10:00:02"))
					},
					set(`update comment_deliveries set claimed_at = '2026-11-10T10:00:03Z' where comment_id = $1`, postA)},
				pins: []historyPin{commentDeliveryAt(postA, "10:00:00", "queued"), commentDeliveryAt(postA, "10:00:01", "sent")},
			},
			{
				// Row 7: written after the trigger, the release before's receipt, which writes no
				// history row.
				name:  "7 a receipt as the release before writes it",
				steps: []historyStep{seedCommentDelivery, receivingComment(1, "sent", "10:00:00")},
				pins:  []historyPin{commentDeliveryAt(postA, "09:59:59", ""), commentDeliveryAt(postA, "10:00:00", "sent")},
			},
			{
				// Row 8: two receipts of one transaction start, the second after the trigger in the
				// straddling run.
				name:     "8 two receipts of the attempt at one created_at",
				steps:    []historyStep{seedCommentDelivery, receivingComment(1, "queued", "10:00:00"), receivingComment(1, "sent", "10:00:00")},
				straddle: 2,
				pins:     []historyPin{commentDeliveryAt(postA, "09:59:59", ""), commentDeliveryAt(postA, "10:00:00", "sent")},
			},
			{
				// Row 11: comment.created on the issue and on the project's document, each a reply
				// that dates an attempt of its owner's comment.
				name: "11 comment.created replies on the issue and on the project's document",
				steps: []historyStep{seedCommentDelivery,
					func(w world) {
						commentPost.create(postD, document, "D @reader", "08:30:00")(w)
						insertCommentAttempt(w, postD, 1, "09:00:00")
					},
					replyingTo(postA, postB, issue, "comment.created", "10:00:00"),
					replyingTo(postD, postC, document, "comment.created", "10:05:00")},
				pins: []historyPin{commentDeliveryAt(postA, "10:02:00", "sent"), commentDeliveryAt(postD, "10:02:00", ""),
					commentDeliveryAt(postD, "10:05:00", "sent")},
				check: func(w world) {
					for _, reply := range []struct{ what, where string }{
						{"the issue's reply", `h.kind = 'comment.created' and h.issue_key = '` + postsIssue + `' and h.comment_id = '` + postB + `'`},
						{"the document's reply", `h.kind = 'comment.created' and h.artifact_id = '` + postsDocument + `' and h.comment_id = '` + postC + `'`},
					} {
						var count int
						if err := w.database.Pool.QueryRow(w.t.Context(), `select count(*) from public.comment_deliveries_history h where `+reply.where).Scan(&count); err != nil {
							w.t.Fatalf("count the history rows of %s: %v", reply.what, err)
						}
						if count != 1 {
							w.t.Errorf("comment_deliveries: the history holds %d rows of %s, want 1", count, reply.what)
						}
					}
				},
			},
			{
				// A receipt whose attempt is written -0 dates no attempt, though the comment has an
				// attempt 0: the shadow compared the attempt as text.
				name: "a receipt whose attempt is written -0 beside an attempt 0",
				steps: []historyStep{seedCommentDelivery,
					func(w world) { insertCommentAttempt(w, postA, 0, "09:00:00") },
					func(w world) {
						w.event(issue, "comment.delivery", sessionActor("sender"), map[string]any{
							"comment_id": postA, "target": deliveryTarget, "attempt": "-0", "delivery": "btw", "session_id": "reader", "state": "sent",
						}, postsClock("10:00:00"))
					}},
				pins: []historyPin{{cut: postsCut("10:30:00"),
					read: `select coalesce((select state from comment_deliveries where comment_id = $1 and attempt = 0), 'none')`,
					args: []any{postA}, want: ""}},
			},
		},
		rules: []historyRuleRow{
			{
				name: "an attempt no event dates is in the shadow from its insert",
				seed: seedCommentDelivery, cut: postsCut("09:30:00"),
				read: `select count(*)::text from comment_deliveries where comment_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "inserted before the cut", vary: nothing, want: "1"},
					{name: "inserted after the cut", vary: set(`update comment_deliveries set created_at = '2026-11-10T10:00:00Z' where comment_id = $1`, postA), want: "0"},
				},
			},
			{
				name: "an attempt is its row's comment's",
				seed: func(w world) {
					seedCommentDelivery(w)
					commentPost.create(postB, issue, "B @reader", "08:30:00")(w)
				},
				cut:  postsCut("09:30:00"),
				read: `select count(*)::text from comment_deliveries where comment_id = $1`, args: []any{postB},
				variants: []historyRuleVariant{
					{name: "comment A's", vary: nothing, want: "0"},
					{name: "moved to comment B", vary: set(`update comment_deliveries set comment_id = $2 where comment_id = $1`, postA, postB), want: "1"},
				},
			},
			{
				name: "a receipt dates an attempt of its comment's owner",
				seed: withReceipt, cut: postsCut("10:30:00"), read: state, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "the comment on the receipt's issue", vary: nothing, want: "queued"},
					{name: "the comment on another issue", vary: set(`update comments set issue_key = $2 where id = $1`, postA, postsIssueTwo), want: ""},
				},
			},
			{
				name: "a receipt dates the attempt of its number",
				seed: withReceipt, cut: postsCut("10:30:00"), read: state, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "the receipt's attempt", vary: nothing, want: "queued"},
					{name: "another attempt", vary: set(`update comment_deliveries set attempt = 2 where comment_id = $1`, postA), want: ""},
				},
			},
			{
				name: "a receipt dates the attempt of its target",
				seed: withReceipt, cut: postsCut("10:30:00"), read: state, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "the receipt's target", vary: nothing, want: "queued"},
					{name: "another target", vary: set(`update comment_deliveries set target = 'session:other' where comment_id = $1`, postA), want: ""},
				},
			},
			{
				name: "a receipt that names no delivery dates the row's",
				seed: func(w world) {
					seedCommentDelivery(w)
					w.event(issue, "comment.delivery", sessionActor("sender"), map[string]any{
						"comment_id": postA, "target": deliveryTarget, "attempt": 1, "state": "sent", "session_id": "reader",
					}, postsClock("10:00:00"))
				},
				cut:  postsCut("10:30:00"),
				read: `select delivery from comment_deliveries where comment_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "as inserted", vary: nothing, want: "btw"},
					{name: "changed with no event", vary: set(`update comment_deliveries set delivery = 'steer' where comment_id = $1`, postA), want: "steer"},
				},
			},
			{
				name: "a dated attempt's envelope and resolve error are the row's",
				seed: withReceipt, cut: postsCut("10:30:00"),
				read: `select concat_ws('|', coalesce(envelope_id, '-'), coalesce(resolve_error, '-')) from comment_deliveries where comment_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "as settled", vary: nothing, want: "envelope-1|-"},
					{name: "changed with no event", vary: set(`update comment_deliveries set envelope_id = 'envelope-9', resolve_error = 'gone' where comment_id = $1`, postA), want: "envelope-9|gone"},
				},
			},
			{
				name: "an attempt a reply dates holds the row's session",
				seed: func(w world) {
					seedCommentDelivery(w)
					replyingTo(postA, postB, issue, "comment.created", "10:00:00")(w)
				},
				cut:  postsCut("10:30:00"),
				read: `select coalesce(session_id, '-') from comment_deliveries where comment_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "as the reply left it", vary: nothing, want: "reader"},
					{name: "changed with no event", vary: set(`update comment_deliveries set session_id = 'other' where comment_id = $1`, postA), want: "other"},
				},
			},
			{
				name: "the row's reply decides the state, the error and the reply",
				seed: func(w world) {
					seedCommentDelivery(w)
					receipt := commentReceipt(postA, 1, "failed")
					reply := postC
					receipt.Error, receipt.ReplyID = "boom", &reply
					w.event(issue, "comment.delivery", sessionActor("sender"), receipt, postsClock("10:00:00"))
					replyingTo(postA, postB, issue, "comment.created", "10:05:00")(w)
				},
				cut: postsCut("10:30:00"),
				read: `select concat_ws('|', state, coalesce(error, '-'), coalesce(reply_id::text, '-')) from comment_deliveries
					where comment_id = $1`,
				args: []any{postA},
				variants: []historyRuleVariant{
					{name: "the row names the reply", vary: nothing, want: "sent|-|" + postB},
					{name: "the row names none", vary: set(`update comment_deliveries set reply_id = null where comment_id = $1`, postA), want: "failed|boom|" + postC},
				},
			},
			{
				name: "a sender's lease is null at every cut",
				seed: seedCommentDelivery, cut: postsCut("09:30:00"),
				read: `select coalesce(claimed_at::text, 'null') from comment_deliveries where comment_id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "unleased", vary: nothing, want: "null"},
					{name: "leased", vary: set(`update comment_deliveries set claimed_at = '2026-11-10T09:15:00Z' where comment_id = $1`, postA), want: "null"},
				},
			},
		},
		shapes: map[string][]historyShapeColumn{
			"comment.delivery": {{"comment_id", []string{"comment_id"}}, {"target", []string{"target"}}, {"attempt", []string{"attempt"}},
				{"delivery", []string{"delivery"}}, {"session_id", []string{"session_id"}}, {"state", []string{"state"}}, {"error", []string{"error"}},
				{"reply_id", []string{"reply_id"}}, {"duplicate", []string{"duplicate"}}},
			"comment.created":  {{"comment_id", []string{"id"}}},
			"comment.answered": {{"comment_id", []string{"id"}}},
		},
	})
}
