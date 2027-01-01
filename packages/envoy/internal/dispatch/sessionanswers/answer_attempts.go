package sessionanswers

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// MessageReplacedUntried is the error of a message's attempt that a Retry in another mode replaced
// and that Dispatch never tried to send, as model.MessageSupersededByModeChange is that of one it may
// have sent. Its words are a stored format too.
const MessageReplacedUntried = "not sent: replaced by a retry in another mode"

// MessageReplacedErrors are both errors of an attempt that a Retry in another mode replaced: the
// message is still on its way, by a later attempt, so the answers list keeps it.
var MessageReplacedErrors = []string{model.MessageSupersededByModeChange, MessageReplacedUntried}

// MessageReplacedError is the one of MessageReplacedErrors for an attempt that Dispatch never tried
// to send (untried), or may have sent.
func MessageReplacedError(untried bool) string {
	if untried {
		return MessageReplacedUntried
	}
	return model.MessageSupersededByModeChange
}

// attemptKind is what the list reads of the delivery attempts of one kind of post: receipt, the
// type of their receipt event; posts, the table of the posts, and attempts, that of their
// attempts, whose column post holds the post's id; keyedByTarget, whether an attempt's key holds
// its target, as a mention's (comment_id, target, attempt) does and a message's (message_id,
// attempt) does not; and superseded, the errors of an attempt that a Retry in another mode replaced
// with a later one, which leaves the post on its way, or none for a kind that has no such error.
type attemptKind struct {
	receipt, posts, attempts, post string
	keyedByTarget                  bool
	superseded                     []string
}

var (
	mentionAttempts = attemptKind{
		receipt: "comment.delivery", posts: "comments", attempts: "comment_deliveries", post: "comment_id", keyedByTarget: true,
	}
	// A broadcast copy is a message of its own, which its intent names as the post.
	messageAttempts = attemptKind{
		receipt: "message.delivery", posts: "messages", attempts: "message_deliveries", post: "message_id",
		superseded: MessageReplacedErrors,
	}
)

// unsettled is the SQL predicate that the intent i of a post's own write still lists its post: its
// attempt has no receipt, or, of a kind with superseded, its receipt and each later attempt's is
// a superseded one. So it lists the post from the write's commit until an attempt's receipt
// decides the post's delivery: once an attempt is taken, the arm of the attempts lists the post,
// and once a receipt says that one failed, nothing does. Every writer of an attempt but one commits
// its new state with its receipt (comment.delivery, message.delivery), an event that names the
// post. The exception is an attempt that the relay ends as failed past its bound, because its rows
// cannot be read (api's endUnreadableIntent). It has no receipt, so a read as of a bound and a read
// at a cut go on listing its post, and a read of the attempts' states now does not. The test is of
// the attempts, never of the intent, which can settle with no event after another writer's receipt
// (api's SettleRelayIntent).
//
// As of the event id bound, where it is not empty, the receipts at or below it say which attempts
// had settled, whatever the attempts' states are now, each attempt's newest receipt its own. With
// no bound the attempts' states now say it, and at a cut (atCut) their shadow's: it holds the empty
// string as the state of an attempt that no receipt, and no reply that answered it, dates at the
// cut (asof's commentDeliveriesShadow and messageDeliveriesShadow).
//
// A mention's attempt is read by its primary key, and its state compared outside that read: with
// the comparison inside, as an exists, the planner reads the whole of the partial index of pending
// attempts, comment_deliveries_pending, for each intent. The order and the offset keep the read of
// a message's attempts a walk along their primary key: without them the planner reads every
// attempt of the table where a message holds many.
func (k attemptKind) unsettled(atCut bool, bound string) string {
	open := model.DeliveryStatePending
	if atCut {
		open = ""
	}
	asOfBound := bound != "" && !atCut
	if len(k.superseded) == 0 {
		if asOfBound {
			return `not exists (select from ` + k.receipts("settled_receipt", "i.post_id::text", "i.target", "i.attempt::text", bound) + `)`
		}
		return `(select own_attempt.state from ` + k.attempts + ` own_attempt
			where own_attempt.` + k.post + ` = i.post_id and own_attempt.target = i.target and own_attempt.attempt = i.attempt) = '` + open + `'`
	}
	replaced := func(failure string) string {
		return `coalesce(` + failure + ` in ('` + strings.Join(k.superseded, "', '") + `'), false)`
	}
	settled := `select walked.attempt = i.attempt as own,
			       walked.state = '` + model.DeliveryStateFailed + `' and ` + replaced("walked.error") + ` as superseded
			from (
				select attempt, state, error from ` + k.attempts + ` settled_attempt
				where settled_attempt.` + k.post + ` = i.post_id
				order by attempt offset 0
			) walked
			where walked.state <> '` + open + `'`
	if asOfBound {
		settled = `select distinct on (settled_receipt.payload->>'attempt') settled_receipt.payload->>'attempt' = i.attempt::text as own,
			       settled_receipt.payload->>'state' = '` + model.DeliveryStateFailed + `' and ` + replaced("settled_receipt.payload->>'error'") + ` as superseded
			from ` + k.postReceipts("settled_receipt", "i.post_id::text") + ` and settled_receipt.id <= ` + bound + `
			order by settled_receipt.payload->>'attempt', settled_receipt.id desc`
	}
	return `(
			select not coalesce(bool_or(own), false) or bool_and(superseded)
			from (
				` + settled + `
			) settled_attempts)`
}

// postReceipts is the from item and where clause, under the alias alias, of the receipts of the
// kind of the post that the SQL expression post (text) names, as their payloads carry it. They are
// read through events_delivery_receipts (migration 20261224210000) by the post, and by the id
// where the caller bounds it, whose predicate the where clause states.
func (k attemptKind) postReceipts(alias, post string) string {
	return `events ` + alias + `
			where ` + alias + `.type = '` + k.receipt + `' and ` + receiptPost(alias) + ` is not null
			  and ` + receiptPost(alias) + ` = ` + post
}

// receipts is the from item and where clause, under the alias alias, of the receipts at or below
// the event id bound of the attempt that the SQL expressions post, target and attempt key, each
// as its receipt's payload carries it (text), target read only of a kind keyed by it
// (postReceipts).
func (k attemptKind) receipts(alias, post, target, attempt, bound string) string {
	from := k.postReceipts(alias, post) + ` and ` + alias + `.payload->>'attempt' = ` + attempt
	if k.keyedByTarget {
		from += ` and ` + alias + `.payload->>'target' = ` + target
	}
	return from + ` and ` + alias + `.id <= ` + bound
}

// takenAt is the SQL predicate that holds where the attempt that the SQL expressions post, target
// and attempt key (text, as its receipts carry them) was taken for the session $1 as of the event
// id bound: its latest receipt at or below bound is sent, or queued for a session that is not
// running, and names the session.
func (k attemptKind) takenAt(post, target, attempt, bound string) string {
	return `exists (
			select from (
				select attempt_receipt.payload->>'state' as state, attempt_receipt.payload->>'session_id' as session_id
				from ` + k.receipts("attempt_receipt", post, target, attempt, bound) + `
				order by attempt_receipt.id desc limit 1
			) attempt_at_bound
			where attempt_at_bound.state in ` + model.DeliveryTakenStatesSQL + ` and attempt_at_bound.session_id = $1)`
}

// movedAttempt is the SQL predicate that a receipt after the position names the attempt that the
// SQL expressions post, target and attempt key (text), as moved_attempts holds it (movedAttempts).
func (k attemptKind) movedAttempt(post, target, attempt string) string {
	condition := `moved.type = '` + k.receipt + `' and moved.post = ` + post + ` and moved.attempt = ` + attempt
	if k.keyedByTarget {
		condition += ` and moved.target = ` + target
	}
	return `exists (select from moved_attempts moved where ` + condition + `)`
}

// takenAtBound is the select of the posts of the kind that a receipt after the event id bound names
// (moved_attempts) and that an attempt took for the session $1 as of bound, each attempt by its own
// key: an attempt such a receipt names counts where its latest receipt at or below bound took it
// (takenAt), and any other attempt of the post where it is taken for the session now, read by the
// post's id, which its own table gives for the id as text, along the attempts' primary key. A
// receipt of one attempt says nothing of another's state, which can have changed with no receipt
// (a reply that takes a role's kept copy for its holder): the other attempt is in its state of now.
// The offsets and the order keep that read a walk of each moved post's attempts along the primary
// key: pulled up into a join, the planner reads every attempt of the session through its index on
// session_id, and unordered, every attempt of the table where a post holds many.
func (k attemptKind) takenAtBound(bound string) string {
	key := "attempt"
	if k.keyedByTarget {
		key = "target, attempt"
	}
	return `select moved_attempt.post from moved_attempts moved_attempt
		where moved_attempt.type = '` + k.receipt + `'
		  and ` + k.takenAt("moved_attempt.post", "moved_attempt.target", "moved_attempt.attempt", bound) + `
		union
		select moved_post.post
		from (select distinct post from moved_attempts where type = '` + k.receipt + `') moved_post
		where exists (
			select from (
				select ` + key + `, session_id, state from ` + k.attempts + ` unmoved_attempt
				where unmoved_attempt.` + k.post + ` = (select unmoved_post.id from ` + k.posts + ` unmoved_post where unmoved_post.id::text = moved_post.post)
				order by ` + key + ` offset 0
			) unmoved
			where unmoved.session_id = $1 and unmoved.state in ` + model.DeliveryTakenStatesSQL + `
			  and not ` + k.movedAttempt("moved_post.post", "unmoved.target", "unmoved.attempt::text") + `
			offset 0)`
}

// failedCommandAt is the SQL predicate that the accepted attempt of a command, which the SQL
// expressions post and attempt key (text) and whose command_outcome_at is the expression outcomeAt,
// had failed with an outcome or stopped as of the event id bound: its latest receipt at or below
// bound is failed, and that receipt's error is the stopped one or the attempt's outcome dates at or
// before that receipt. The session's failure records its outcome in the transaction that commits
// its receipt, and both take that transaction's now() (api's answerMessageDelivery), so an outcome
// dated after the receipt is one a later write recorded, which the attempt did not hold when that
// receipt failed it.
func failedCommandAt(post, attempt, outcomeAt, bound string) string {
	return `coalesce((
			select command_receipt.payload->>'state' = 'failed'
			       and (` + outcomeAt + ` <= command_receipt.created_at or command_receipt.payload->>'error' = '` + stoppedBeforeCommand + `')
			from ` + messageAttempts.receipts("command_receipt", post, "", attempt, bound) + `
			order by command_receipt.id desc limit 1), false)`
}

// receiptPost is the SQL expression, on the receipt event that the alias receipt names
// (comment.delivery or message.delivery), of the post its attempt delivers, which
// events_delivery_receipts keys.
func receiptPost(receipt string) string {
	return `coalesce(` + receipt + `.payload->>'comment_id', ` + receipt + `.payload->>'message_id')`
}
