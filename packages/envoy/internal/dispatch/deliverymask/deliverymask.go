// Package deliverymask is what a delivery to a session reads as for a reader that may not learn
// the session exists (spec R7 of INFRA-6668): the form of a delivery to a session id that does not
// exist. The api package masks what a request's viewer is answered (api/delivery_sight.go), and the
// outbox what a subject of the event bus carries (outbox/delivery_subjects.go); both decide which
// sessions are hidden and hand the set here. Nothing here reads who may see what, and nothing
// rewrites a stored row or event: the send, the stored attempt and every reader of it that delivers
// keep the true state.
//
// What a session id that does not exist reads is what Dispatch stores for one, field by field:
//   - a mention of session:<id> resolves to no session (the api's resolveDeliveryTarget answers
//     "no live session <id>", which resolveMentionTarget keeps as the resolve error and pins no
//     session for), sends with that failure and settles failed with it once the take-over window
//     ends: no session_id, envelope, duplicate or reply. A mention of a role whose holder the
//     reader may not learn of reads as a role nobody holds, which the listener refuses "no holder
//     for role <role>" (cmd/listener/role_holder.go, roleHolderRefusal) and which names no session.
//   - a message to session:<id> fails its send the same way, and Dispatch then queues it itself
//     (the api's mayQueueForUnknownSession and queueForUnknownSession): queued with no error, its
//     attempt still naming the id, unless the send asks for a running session (connected_only, or a
//     model or thinking switch: model.IsSessionSwitch), which keeps "no live session <id>", or the
//     message's project is private, which no session with no record sees and the withheld text
//     fails, or the server queues nothing for an unknown session. Its receipt names no title, and
//     nothing accepts it or replies to it. A message to a role whose holder the reader may not learn
//     of reads as one to a role nobody holds: failed with the listener's words, naming no session.
//
// A pending attempt stays pending, as a missing id's is until its send settles, and an attempt
// with no state, which a read at a past time leaves out, stays as it is.
package deliverymask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// NoLiveSessionPrefix begins the failure a delivery records when the listener holds no live
// session under the id it names, which follows it after a space (the api's resolveDeliveryTarget,
// and the listener's own 404 for a send).
const NoLiveSessionPrefix = "no live session"

// ProjectWithheldPrefix begins the failure a delivery records instead of its send to a session that
// does not see the delivery's project (WithheldText).
const ProjectWithheldPrefix = "withheld: "

// WithheldText is the failure a delivery to session of project records instead of its send where
// the session does not see project (the api's withheldFromSession).
func WithheldText(session, project string) string {
	return ProjectWithheldPrefix + "session " + session + " does not see project " + project + ", so nothing was sent"
}

// noRoleHolderText is the failure a delivery to role records where no session holds the role: the
// listener's own reason in its 404 to the role lookup (cmd/listener/role_holder.go,
// roleHolderRefusal), which the listener client carries as it is.
func noRoleHolderText(role string) string {
	return "no holder for role " + role
}

// missingTargetFailure is the failure a delivery to target records where no session the reader may
// learn of holds it: "no live session <id>" for a session route, and the listener's words for a
// role nobody holds for a role route.
func missingTargetFailure(target string) string {
	route, err := model.ParseRoute(target)
	if err != nil {
		return NoLiveSessionPrefix
	}
	if route.Kind == "role" {
		return noRoleHolderText(route.ID)
	}
	return NoLiveSessionPrefix + " " + route.ID
}

// mentionSession is the session a mention's attempt or mention row counts under
// (model.MentionSession): its pin, else the session its session:<id> target names.
func mentionSession(sessionID *string, target string) (string, bool) {
	return model.MentionSession(deref(sessionID), target)
}

// missingMention is attempt as a mention of its target reads where no session holds it.
func missingMention(attempt model.CommentDelivery) model.CommentDelivery {
	if attempt.State == "" {
		return attempt
	}
	failure := missingTargetFailure(attempt.Target)
	attempt.SessionID = nil
	attempt.EnvelopeID = nil
	attempt.Duplicate = false
	attempt.ReplyID = nil
	attempt.ResolveError = &failure
	if attempt.State == "pending" {
		attempt.Error = nil
		return attempt
	}
	attempt.State = "failed"
	attempt.Error = &failure
	return attempt
}

// CommentSessions is every session comments' attempts and mention rows count under.
func CommentSessions(comments []*model.Comment) []string {
	ids := []string{}
	for _, comment := range comments {
		for _, attempt := range comment.Deliveries {
			if id, ok := mentionSession(attempt.SessionID, attempt.Target); ok {
				ids = append(ids, id)
			}
		}
		for _, mention := range comment.Mentions {
			if id, ok := mentionSession(mention.SessionID, mention.Target); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// MaskComments masks each attempt and mention row of comments whose session is hidden: the
// attempt as missingMention reads it, the row with no pin.
func MaskComments(hidden map[string]bool, comments []*model.Comment) {
	if hidden == nil {
		return
	}
	for _, comment := range comments {
		for index, attempt := range comment.Deliveries {
			if id, ok := mentionSession(attempt.SessionID, attempt.Target); ok && hidden[id] {
				comment.Deliveries[index] = missingMention(attempt)
			}
		}
		for index, mention := range comment.Mentions {
			if id, ok := mentionSession(mention.SessionID, mention.Target); ok && hidden[id] {
				comment.Mentions[index].SessionID = nil
			}
		}
	}
}

// MessageAttempt names one attempt of one message.
type MessageAttempt struct {
	MessageID string
	Attempt   int
}

// MessageFacts is what a send of one attempt to a session id that does not exist turns on
// (missingMessageOutcome): the attempt row's connected_only, the stored message a model or
// thinking switch is judged on (model.IsSessionSwitch), and the project of the message's issue with
// whether it is public, the one kind of project a session with no record sees.
type MessageFacts struct {
	ConnectedOnly bool
	Message       model.Message
	Project       string
	Public        bool
}

// messageFactsQuery reads MessageFacts for each attempt of $1 (message ids) and $2 (attempt
// numbers).
const messageFactsQuery = `
	select k.message_id::text, k.attempt, coalesce(d.connected_only is not null, false),
	       m.issue_key, m.broadcast_id, m.author, m.body,
	       coalesce(p.key, ''), coalesce(p.visibility = 'public', true)
	from unnest($1::uuid[], $2::int[]) as k (message_id, attempt)
	join messages m on m.id = k.message_id
	left join message_deliveries d on d.message_id = k.message_id and d.attempt = k.attempt
	left join issues i on i.key = m.issue_key
	left join projects p on p.key = i.project_key`

// querier is what ReadMessageFacts reads through: the api's request store and the outbox's pool
// alike.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ReadMessageFacts reads MessageFacts for attempts through q, in one statement that asks for each
// attempt once however often attempts names it, and reads nothing for none.
func ReadMessageFacts(ctx context.Context, q querier, attempts []MessageAttempt) (map[MessageAttempt]MessageFacts, error) {
	facts := make(map[MessageAttempt]MessageFacts, len(attempts))
	if len(attempts) == 0 {
		return facts, nil
	}
	asked := make(map[MessageAttempt]bool, len(attempts))
	messageIDs := make([]string, 0, len(attempts))
	numbers := make([]int32, 0, len(attempts))
	for _, attempt := range attempts {
		if asked[attempt] {
			continue
		}
		asked[attempt] = true
		messageIDs = append(messageIDs, attempt.MessageID)
		numbers = append(numbers, int32(attempt.Attempt))
	}
	rows, err := q.Query(ctx, messageFactsQuery, messageIDs, numbers)
	if err != nil {
		return nil, fmt.Errorf("read how a send to a session the reader may not learn of would settle: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key MessageAttempt
		var fact MessageFacts
		var author []byte
		if err := rows.Scan(&key.MessageID, &key.Attempt, &fact.ConnectedOnly,
			&fact.Message.IssueKey, &fact.Message.BroadcastID, &author, &fact.Message.Body,
			&fact.Project, &fact.Public); err != nil {
			return nil, fmt.Errorf("scan how a send to a session the reader may not learn of would settle: %w", err)
		}
		if err := json.Unmarshal(author, &fact.Message.Author); err != nil {
			return nil, fmt.Errorf("decode the author of message %s: %w", key.MessageID, err)
		}
		facts[key] = fact
	}
	return facts, rows.Err()
}

// missingMessageOutcome is how an attempt of a message to target in mode delivery, settled in
// state, reads where no session the reader may learn of holds target (the package comment): its
// state and its failure, "" for none. queues is whether the server that sent it queues a message
// for a session no store of the listener's holds.
func missingMessageOutcome(target, delivery, state string, fact MessageFacts, queues bool) (string, string) {
	if state == "" || state == "pending" {
		return state, ""
	}
	route, err := model.ParseRoute(target)
	if err != nil || route.Kind != "session" {
		return "failed", missingTargetFailure(target)
	}
	if !queues || fact.ConnectedOnly || model.IsSessionSwitch(fact.Message, delivery) {
		return "failed", missingTargetFailure(target)
	}
	if fact.Project != "" && !fact.Public {
		return "failed", WithheldText(route.ID, fact.Project)
	}
	return "queued", ""
}

// missingMessage is attempt, of a message to target, as it reads where no session the reader may
// learn of holds target (missingMessageOutcome): naming the session a session route names, and
// none for a role route, with nothing accepted or replied.
func missingMessage(target string, attempt model.MessageDelivery, fact MessageFacts, queues bool) model.MessageDelivery {
	if attempt.State == "" {
		return attempt
	}
	state, failure := missingMessageOutcome(target, attempt.Delivery, attempt.State, fact, queues)
	attempt.State = state
	attempt.Error = nil
	if failure != "" {
		// A failed send minted no envelope and repeated nothing.
		attempt.Error = &failure
		attempt.EnvelopeID = nil
		attempt.Duplicate = false
	}
	// A queued one keeps its envelope and its duplicate: the stream answers a repeat under the
	// attempt's key the same way whoever the key names, as the listener does for a session it
	// holds.
	if route, err := model.ParseRoute(target); err != nil || route.Kind != "session" {
		attempt.SessionID = ""
	}
	attempt.ReplyID = nil
	attempt.AcceptedAt = nil
	attempt.AcceptedAs = nil
	return attempt
}

// MessageSessions is every session messages' attempts name.
func MessageSessions(messages []*model.Message) []string {
	ids := []string{}
	for _, message := range messages {
		for _, attempt := range message.Deliveries {
			ids = append(ids, attempt.SessionID)
		}
	}
	return ids
}

// HiddenMessageAttempts is each attempt of messages whose session is hidden.
func HiddenMessageAttempts(hidden map[string]bool, messages []*model.Message) []MessageAttempt {
	keys := []MessageAttempt{}
	for _, message := range messages {
		for _, attempt := range message.Deliveries {
			if hidden[attempt.SessionID] {
				keys = append(keys, MessageAttempt{message.ID, attempt.Attempt})
			}
		}
	}
	return keys
}

// MaskMessages masks each attempt of messages whose session is hidden (missingMessage).
func MaskMessages(hidden map[string]bool, facts map[MessageAttempt]MessageFacts, queues bool, messages []*model.Message) {
	for _, message := range messages {
		for index, attempt := range message.Deliveries {
			if hidden[attempt.SessionID] {
				message.Deliveries[index] = missingMessage(deref(message.Target), attempt,
					facts[MessageAttempt{message.ID, attempt.Attempt}], queues)
			}
		}
	}
}

// Posted is what one event's payload holds of deliveries: the session a receipt names (a
// comment.delivery's pin, else the session its target names; a message.delivery's and a
// message.accepted's session_id), and the mention rows and attempts a comment or a message event
// carries with its post (model.CommentEventPayload and model.MessageEventPayload embed the post).
type Posted struct {
	receiptSession string
	receipt        bool
	// A message receipt's attempt, which the facts of a hidden one are read for.
	receiptAttempt MessageAttempt
	mentions       []model.Mention
	comments       []model.CommentDelivery
	messageID      string
	messageTarget  string
	messages       []model.MessageDelivery
}

// ReadPosted reads what payload, the payload of an event of eventType, holds of deliveries;
// nothing for an event of any other kind, and for a payload that does not decode.
func ReadPosted(eventType string, payload []byte) Posted {
	var found Posted
	switch {
	case eventType == "comment.delivery":
		var receipt model.CommentDeliveryEventPayload
		if json.Unmarshal(payload, &receipt) == nil {
			found.receiptSession, found.receipt = mentionSession(receipt.SessionID, receipt.Target)
		}
	case eventType == "message.delivery" || eventType == "message.accepted":
		var receipt struct {
			MessageID string `json:"message_id"`
			Attempt   int    `json:"attempt"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(payload, &receipt) == nil && receipt.SessionID != "" {
			found.receiptSession, found.receipt = receipt.SessionID, true
			found.receiptAttempt = MessageAttempt{receipt.MessageID, receipt.Attempt}
		}
	case strings.HasPrefix(eventType, "comment.") || strings.HasPrefix(eventType, "suggestion."):
		var post struct {
			Mentions   []model.Mention         `json:"mentions"`
			Deliveries []model.CommentDelivery `json:"deliveries"`
		}
		if json.Unmarshal(payload, &post) == nil {
			found.mentions, found.comments = post.Mentions, post.Deliveries
		}
	case strings.HasPrefix(eventType, "message."):
		var post struct {
			ID         string                  `json:"id"`
			Target     *string                 `json:"target"`
			Deliveries []model.MessageDelivery `json:"deliveries"`
		}
		if json.Unmarshal(payload, &post) == nil {
			found.messageID, found.messageTarget, found.messages = post.ID, deref(post.Target), post.Deliveries
		}
	}
	return found
}

// Sessions is every session found names.
func (found Posted) Sessions() []string {
	ids := []string{}
	if found.receipt {
		ids = append(ids, found.receiptSession)
	}
	for _, mention := range found.mentions {
		if id, ok := mentionSession(mention.SessionID, mention.Target); ok {
			ids = append(ids, id)
		}
	}
	for _, attempt := range found.comments {
		if id, ok := mentionSession(attempt.SessionID, attempt.Target); ok {
			ids = append(ids, id)
		}
	}
	for _, attempt := range found.messages {
		ids = append(ids, attempt.SessionID)
	}
	return ids
}

// HiddenAttempts is each message attempt found names whose session is hidden, which the facts of
// MaskPayload are read for.
func (found Posted) HiddenAttempts(eventType string, hidden map[string]bool) []MessageAttempt {
	keys := []MessageAttempt{}
	if found.receipt && eventType == "message.delivery" && hidden[found.receiptSession] {
		keys = append(keys, found.receiptAttempt)
	}
	for _, attempt := range found.messages {
		if hidden[attempt.SessionID] {
			keys = append(keys, MessageAttempt{found.messageID, attempt.Attempt})
		}
	}
	return keys
}

// MaskPayload is payload, the payload of event eventID of eventType, as a reader that may not learn
// of the hidden sessions reads it: rewritten where it names a delivery to one, with its other keys
// as stored so a key a later release adds stays, and drop for a message.accepted of one, since a
// session id that does not exist accepts nothing. rewritten is false, and the payload nil, where
// nothing it names is hidden.
func MaskPayload(
	eventType string, eventID int64, payload []byte, found Posted, hidden map[string]bool,
	facts map[MessageAttempt]MessageFacts, queues bool,
) (masked json.RawMessage, rewritten, drop bool, err error) {
	if found.receipt && hidden[found.receiptSession] && eventType == "message.accepted" {
		return nil, false, true, nil
	}
	var keys map[string]json.RawMessage
	decode := func() error {
		if keys != nil {
			return nil
		}
		return json.Unmarshal(payload, &keys)
	}
	set := func(key string, value any) error {
		if err := decode(); err != nil {
			return err
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		keys[key] = encoded
		return nil
	}
	if found.receipt && hidden[found.receiptSession] {
		if err := decode(); err != nil {
			return nil, false, false, fmt.Errorf("decode %s %d: %w", eventType, eventID, err)
		}
		switch eventType {
		case "comment.delivery":
			var receipt model.CommentDeliveryEventPayload
			if err := json.Unmarshal(payload, &receipt); err != nil {
				return nil, false, false, fmt.Errorf("decode comment.delivery %d: %w", eventID, err)
			}
			delete(keys, "duplicate")
			err = errors.Join(set("session_id", nil), set("state", "failed"),
				set("error", missingTargetFailure(receipt.Target)), set("reply_id", nil))
		case "message.delivery":
			var receipt model.MessageDeliveryEventPayload
			if err := json.Unmarshal(payload, &receipt); err != nil {
				return nil, false, false, fmt.Errorf("decode message.delivery %d: %w", eventID, err)
			}
			state, failure := missingMessageOutcome(receipt.Target, receipt.Delivery, receipt.State,
				facts[MessageAttempt{receipt.MessageID, receipt.Attempt}], queues)
			err = errors.Join(set("state", state), set("title", ""))
			if failure == "" {
				delete(keys, "error")
			} else {
				delete(keys, "duplicate")
				err = errors.Join(err, set("error", failure))
			}
			if route, parseErr := model.ParseRoute(receipt.Target); parseErr != nil || route.Kind != "session" {
				err = errors.Join(err, set("session_id", ""))
			}
		}
		if err != nil {
			return nil, false, false, fmt.Errorf("encode %s %d: %w", eventType, eventID, err)
		}
		rewritten = true
	}
	post := model.Comment{Mentions: slices.Clone(found.mentions), Deliveries: slices.Clone(found.comments)}
	if len(post.Mentions)+len(post.Deliveries) > 0 {
		MaskComments(hidden, []*model.Comment{&post})
		if !slices.Equal(mentionPins(post.Mentions), mentionPins(found.mentions)) {
			if err := set("mentions", post.Mentions); err != nil {
				return nil, false, false, fmt.Errorf("encode %s %d: %w", eventType, eventID, err)
			}
			rewritten = true
		}
		if !slices.EqualFunc(post.Deliveries, found.comments, sameCommentAttempt) {
			if err := set("deliveries", post.Deliveries); err != nil {
				return nil, false, false, fmt.Errorf("encode %s %d: %w", eventType, eventID, err)
			}
			rewritten = true
		}
	}
	if len(found.messages) > 0 {
		target := found.messageTarget
		message := model.Message{ID: found.messageID, Target: &target, Deliveries: slices.Clone(found.messages)}
		MaskMessages(hidden, facts, queues, []*model.Message{&message})
		if !slices.EqualFunc(message.Deliveries, found.messages, sameMessageAttempt) {
			if err := set("deliveries", message.Deliveries); err != nil {
				return nil, false, false, fmt.Errorf("encode %s %d: %w", eventType, eventID, err)
			}
			rewritten = true
		}
	}
	if !rewritten {
		return nil, false, false, nil
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return nil, false, false, fmt.Errorf("encode %s %d: %w", eventType, eventID, err)
	}
	return encoded, true, false, nil
}

// mentionPins is each mention row's pin, "" for none, which is all a mask changes of a row.
func mentionPins(mentions []model.Mention) []string {
	pins := make([]string, len(mentions))
	for index, mention := range mentions {
		pins[index] = deref(mention.SessionID)
	}
	return pins
}

// sameCommentAttempt and sameMessageAttempt report whether a mask left an attempt as it was: the
// fields a mask changes are the ones compared.
func sameCommentAttempt(a, b model.CommentDelivery) bool {
	return a.State == b.State && deref(a.Error) == deref(b.Error) && deref(a.ResolveError) == deref(b.ResolveError) &&
		deref(a.SessionID) == deref(b.SessionID) && deref(a.EnvelopeID) == deref(b.EnvelopeID) &&
		a.Duplicate == b.Duplicate && deref(a.ReplyID) == deref(b.ReplyID)
}

func sameMessageAttempt(a, b model.MessageDelivery) bool {
	return a.State == b.State && deref(a.Error) == deref(b.Error) && a.SessionID == b.SessionID &&
		deref(a.EnvelopeID) == deref(b.EnvelopeID) && a.Duplicate == b.Duplicate &&
		deref(a.ReplyID) == deref(b.ReplyID) && (a.AcceptedAt == nil) == (b.AcceptedAt == nil)
}

// deref is the text value points to, "" for nil.
func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
