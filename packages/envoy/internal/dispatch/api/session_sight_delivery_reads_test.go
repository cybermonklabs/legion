package api

// The reads of a delivery to a session the reader does not see: every one reads as a delivery to a
// session id that does not exist (delivery_sight.go), while the send and the stored attempt keep
// the true state.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/keyordertest"
)

// hiddenTitle is the title the stand-in listener gives sendsHidden in these rows, which no read of
// rlsOwner's may carry while she does not see the session.
const hiddenTitle = "The agent of HUSH"

// hiddenReadsSessions is sendsSessions with sendsHidden taking btw alone, so a steer mention of it is
// refused for its mode, and named hiddenTitle.
const hiddenReadsSessions = `[` +
	`{"session_id":"` + sendsOutside + `","title":"Bob's agent","capabilities":["btw","steer"]},` +
	`{"session_id":"` + sendsHidden + `","title":"` + hiddenTitle + `","capabilities":["btw"]}]`

// The sessions the stop rows name, each a session uuid, the only id the stop route takes
// (createAgentInterrupt): stopSeen has acted in rlsOpen and is tied to rlsMember, a person on no
// private project, so rlsMember and rlsOwner see it and read its conversation
// (access.SessionContentClause), and a message sent to it alone is theirs to read; stopHidden has
// acted in rlsHush, so rlsOwner sees it and rlsMember does not; no store holds stopUnknown; and
// stopStopper is rlsMember's own agent, the session his broker-issued token proves, which has
// acted in no project and whose listener record names none, so while rlsHush is private only a
// project it acts in shows it to a viewer but its own.
const (
	stopSeen    = "5f0c4e2a-7b1d-4c3e-9a6f-2d8b1e4c7a90"
	stopHidden  = "a3e1b7c9-2f4d-4e6a-8b0c-1d9e7f5a3b26"
	stopUnknown = "c7d2e9f1-4a6b-4c8d-9e0f-3b5a7c1d9e42"
	stopStopper = "e4b8c2d6-1a3f-4b5c-8d7e-9f0a1b2c3d4e"
)

// stopSessions is hiddenReadsSessions with stopSeen, stopHidden and stopStopper live and taking
// btw and steer.
const stopSessions = `[` +
	`{"session_id":"` + sendsOutside + `","title":"Bob's agent","capabilities":["btw","steer"]},` +
	`{"session_id":"` + sendsHidden + `","title":"` + hiddenTitle + `","capabilities":["btw"]},` +
	`{"session_id":"` + stopSeen + `","title":"The open agent","capabilities":["btw","steer"]},` +
	`{"session_id":"` + stopHidden + `","title":"The hushed agent","capabilities":["btw","steer"]},` +
	`{"session_id":"` + stopStopper + `","title":"Bob's stopping agent","capabilities":["btw","steer"]}]`

// newHiddenReadsWorld is a sends world (newSendsWorld) in which rlsOwner, every row's writer, does
// not see sendsHidden while rlsHush is private, which the row it serves proves through her agents
// list.
func newHiddenReadsWorld(t *testing.T) *sendsWorld {
	t.Helper()
	w := newSendsWorld(t, hiddenReadsSessions, nil)
	if w.agentsListed(t, rlsOwner, sendsHidden) {
		t.Fatalf("rlsOwner's agents list names %s while %s is private: the row proves nothing", sendsHidden, rlsHush)
	}
	return w
}

// newStopWorld is a sends world (newSendsWorldWith) whose server relays each stop request through
// stream, with stopSeen placed in rlsOpen and tied to rlsMember, and stopHidden placed in rlsHush,
// which the agents lists of rlsMember and rlsOwner prove.
func newStopWorld(t *testing.T, stream *agentstream.Memory) *sendsWorld {
	t.Helper()
	w := newSendsWorldWith(t, stopSessions, nil, stream)
	placeSessions(t, w.database, rlsOpen, stopSeen)
	placeSessions(t, w.database, rlsHush, stopHidden)
	w.exec(t, `insert into session_owners (session_id, login) values ($1, $2)`, stopSeen, rlsMember)
	for _, sight := range []struct {
		login, session string
		sees           bool
	}{{rlsMember, stopSeen, true}, {rlsMember, stopHidden, false}, {rlsOwner, stopSeen, true}, {rlsOwner, stopHidden, true}} {
		if got := w.agentsListed(t, sight.login, sight.session); got != sight.sees {
			t.Fatalf("%s's agents list names %s %t, want %t: the row proves nothing", sight.login, sight.session, got, sight.sees)
		}
	}
	return w
}

// stopAnswer is login's stop of session's turn turn on POST <prefix>/agents/{session_id}/interrupts,
// as its status and its body.
func (w *sendsWorld) stopAnswer(t *testing.T, login, prefix, session, turn string) string {
	t.Helper()
	response := w.as(t, login, http.MethodPost, prefix+"/agents/"+session+"/interrupts", map[string]string{"turn_id": turn})
	return fmt.Sprintf("%d %s", response.Code, strings.TrimSpace(response.Body.String()))
}

// answerStopped makes session answer each stop request as a stop of its turn that withdrew ids.
func answerStopped(t *testing.T, stream *agentstream.Memory, session string, ids ...string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": ids})
	if err != nil {
		t.Fatalf("encode the stop answer: %v", err)
	}
	stream.SetInterrupt(session, body)
}

// stopRecipients is the write_recipients member of a stop's answer whose stopper may read the
// message.withdrawn events of the messages ids and no other event the stop stored: unknown, since a
// stop reaches its session with no event (partialWriteRecipients), naming no recipient, since no
// source names one for a message.withdrawn (outbox.SelectWriteDestinations) and a server with no
// selector names none (Deps.ResolveWriteDestinations), and naming those events, read as the owner,
// in id order.
func (w *sendsWorld) stopRecipients(t *testing.T, ids ...string) string {
	t.Helper()
	var events []int64
	if err := w.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(id order by id), '{}') from events
		where type = 'message.withdrawn' and payload->>'message_id' = any($1::text[])
	`, ids).Scan(&events); err != nil {
		t.Fatalf("read the message.withdrawn events of %v: %v", ids, err)
	}
	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatalf("encode the event ids %v: %v", events, err)
	}
	return `{"known":false,"items":[],"event_ids":` + string(encoded) + `}`
}

// retitle renames project's issue as rlsOwner (retitleIssue).
func (w *sendsWorld) retitle(t *testing.T, project, title string) string {
	t.Helper()
	return w.retitleIssue(t, w.issue[project], title)
}

// socketReceipts is each payload of a comment.delivery receipt of the comment id among read's
// events, in the order the socket sent them.
func socketReceipts(t *testing.T, read feedRead, id string) []map[string]any {
	t.Helper()
	receipts := []map[string]any{}
	for _, event := range read.events {
		if event.Type != "comment.delivery" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the receipt of event %d: %v", event.ID, err)
		}
		if payload["comment_id"] == id {
			receipts = append(receipts, payload)
		}
	}
	return receipts
}

// eventsRead is project's issue's event feed as login reads it, GET /api/v1/issues/{key}/events,
// each event's payload as the bytes the route answered.
func (w *sendsWorld) eventsRead(t *testing.T, login, project string) []socketEvent {
	t.Helper()
	return decodeBody[[]socketEvent](t, w.asOK(t, login, http.MethodGet, "/api/v1/issues/"+w.issue[project]+"/events", nil, http.StatusOK))
}

// payloadsOf is the payload of each of events of kind about the post id, in events' order: a post
// event's own id, or a receipt's comment_id or message_id.
func payloadsOf(t *testing.T, events []socketEvent, kind, id string) []json.RawMessage {
	t.Helper()
	payloads := []json.RawMessage{}
	for _, event := range events {
		if event.Type != kind {
			continue
		}
		var post struct {
			ID        string `json:"id"`
			CommentID string `json:"comment_id"`
			MessageID string `json:"message_id"`
		}
		if err := json.Unmarshal(event.Payload, &post); err != nil {
			t.Fatalf("decode the payload of event %d: %v", event.ID, err)
		}
		if post.ID == id || post.CommentID == id || post.MessageID == id {
			payloads = append(payloads, event.Payload)
		}
	}
	return payloads
}

// commentListed is the attempts of comment id that login reads in project's issue's comment list,
// GET /api/v1/issues/{key}/comments.
func (w *sendsWorld) commentListed(t *testing.T, login, project, id string) []model.CommentDelivery {
	t.Helper()
	for _, read := range decodeBody[[]shapedComment](t, w.asOK(t, login, http.MethodGet, "/api/v1/issues/"+w.issue[project]+"/comments", nil, http.StatusOK)) {
		if read.ID == id {
			return read.Deliveries
		}
	}
	t.Fatalf("%s's comment list on %s holds no comment %s", login, w.issue[project], id)
	return nil
}

// messageTo is login's message on project's issue to route (session:<id> or role:<name>) in btw,
// once its send has settled, and its id.
func (w *sendsWorld) messageTo(t *testing.T, login, project, route string) string {
	t.Helper()
	_, name, _ := strings.Cut(route, ":")
	posted := w.as(t, login, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/messages", map[string]any{
		"body": "A note for " + name + ".", "target": route, "delivery": "btw",
	})
	if posted.Code != http.StatusCreated {
		t.Fatalf("a message on %s to %s: %d %s, want 201", w.issue[project], route, posted.Code, cutBody(posted.Body.String()))
	}
	w.awaitWork(t)
	return decodeBody[model.Message](t, posted).ID
}

// commentDeliveriesRead is the attempts of comment id that login reads on GET /api/v1/comments/{id}.
func (w *sendsWorld) commentDeliveriesRead(t *testing.T, login, id string) []model.CommentDelivery {
	t.Helper()
	return decodeBody[commentRead](t, w.asOK(t, login, http.MethodGet, "/api/v1/comments/"+id, nil, http.StatusOK)).Comment.Deliveries
}

// messageDeliveriesRead is the attempts of message id that login reads on GET /api/v1/messages/{id}.
func (w *sendsWorld) messageDeliveriesRead(t *testing.T, login, id string) []model.MessageDelivery {
	t.Helper()
	return decodeBody[messageRead](t, w.asOK(t, login, http.MethodGet, "/api/v1/messages/"+id, nil, http.StatusOK)).Message.Deliveries
}

// receiptsRead is each payload of a receipt of kind (comment.delivery, message.delivery,
// message.withdrawn) that login reads in project's issue's event feed for the post id (its
// comment_id or message_id).
func (w *sendsWorld) receiptsRead(t *testing.T, login, project, kind, id string) []map[string]any {
	t.Helper()
	events := decodeBody[[]model.Event](t, w.asOK(t, login, http.MethodGet, "/api/v1/issues/"+w.issue[project]+"/events", nil, http.StatusOK))
	key := map[string]string{"comment.delivery": "comment_id", "message.delivery": "message_id", "message.withdrawn": "message_id"}[kind]
	return payloadsAbout(events, kind, key, id)
}

// asIDOf writes session's id as <id> in text, so a read about one id and a read about another
// compare as what each tells its reader.
func asIDOf(text, session string) string {
	return strings.ReplaceAll(text, session, "<id>")
}

// mentionReadShape is what attempt tells its reader of the session session.
func mentionReadShape(attempt model.CommentDelivery, session string) string {
	text := func(value *string) string {
		if value == nil {
			return "<none>"
		}
		return asIDOf(*value, session)
	}
	return fmt.Sprintf("target=%s delivery=%s state=%s error=%s resolve_error=%s session=%s envelope=%t duplicate=%t reply=%t",
		asIDOf(attempt.Target, session), attempt.Delivery, attempt.State, text(attempt.Error), text(attempt.ResolveError),
		text(attempt.SessionID), attempt.EnvelopeID != nil, attempt.Duplicate, attempt.ReplyID != nil)
}

// messageReadShape is what attempt tells its reader of the session session.
func messageReadShape(attempt model.MessageDelivery, session string) string {
	failure := "<none>"
	if attempt.Error != nil {
		failure = asIDOf(*attempt.Error, session)
	}
	return fmt.Sprintf("delivery=%s state=%s error=%s session=%s envelope=%t duplicate=%t reply=%t accepted=%t withdrawn=%t",
		attempt.Delivery, attempt.State, failure, asIDOf(attempt.SessionID, session), attempt.EnvelopeID != nil,
		attempt.Duplicate, attempt.ReplyID != nil, attempt.AcceptedAt != nil || attempt.AcceptedAs != nil, attempt.WithdrawnAt != nil)
}

// messageRetryShape is messageReadShape without the envelope and the duplicate, which the stream
// answers for a repeat under one attempt's key: a Retry in the same mode repeats that key, and the
// copy Dispatch queues for an id no store holds is answered duplicate by the stream, as a session
// the listener holds is by the listener (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts). The
// stand-in listener keeps no keys, so it answers every repeat as a first send.
func messageRetryShape(attempt model.MessageDelivery, session string) string {
	attempt.EnvelopeID, attempt.Duplicate = nil, false
	return messageReadShape(attempt, session)
}

// receiptShape is what a receipt's payload tells its reader of the session session: every key but
// the post's own id, each value with the session's id written as <id>.
func receiptShape(t *testing.T, payload map[string]any, session string) string {
	t.Helper()
	keys := []string{}
	for key := range payload {
		if key != "comment_id" && key != "message_id" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for index, key := range keys {
		value, err := json.Marshal(payload[key])
		if err != nil {
			t.Fatalf("encode %s: %v", key, err)
		}
		parts[index] = key + "=" + asIDOf(string(value), session)
	}
	return strings.Join(parts, " ")
}

// sameReads fails t unless each of hidden, the reads about hiddenName, which their reader may not
// learn of, and missing, the same reads about missingName, which nothing holds, tell their reader
// the same (shape, which is handed the name each read is about), as what names the reads.
func sameReads[T any](t *testing.T, what, hiddenName, missingName string, hidden, missing []T, shape func(T, string) string) {
	t.Helper()
	if len(hidden) == 0 || len(hidden) != len(missing) {
		t.Fatalf("%s: %d reads about %s and %d about %s, want the same number and at least one", what, len(hidden), hiddenName, len(missing), missingName)
	}
	for index := range hidden {
		if got, want := shape(hidden[index], hiddenName), shape(missing[index], missingName); got != want {
			t.Errorf("%s about %s, which its reader may not learn of, reads\n  %s\nwhere the same about %s, which nothing holds, reads\n  %s", what, hiddenName, got, missingName, want)
		}
	}
}

// keyOrder is the shape sameReads compares raw payloads by: the order each lists its keys in, at
// every depth (keyordertest.Of), whatever name the read is about.
func keyOrder(t *testing.T) func(json.RawMessage, string) string {
	return func(raw json.RawMessage, _ string) string { return keyordertest.Of(t, raw) }
}

// noHiddenTitle fails t if body, a read of rlsOwner's, names sendsHidden's title or what it takes.
func noHiddenTitle(t *testing.T, what, body string) {
	t.Helper()
	if strings.Contains(body, hiddenTitle) || strings.Contains(body, "does not advertise") {
		t.Errorf("%s names %s's title or capabilities: %s", what, sendsHidden, cutBody(body))
	}
}

// TestADeliveryToAHiddenSessionReadsAsAMissingOne holds the delivery reads: with rlsHush private,
// rlsOwner, a full member, does not see sendsHidden (newHiddenReadsWorld), and every read of hers
// about a delivery to it reads as the same read about sendsUnknown, an id no store holds: a btw
// mention on a public issue on the comment and in its receipt, whose event payloads list their keys
// as the missing id's do (M1), a steer mention it does not advertise, which names neither its title
// nor what it takes (M2), a message and every route that answers a delivery's state (M3). The send
// and a reader who sees the session are unchanged (M4), and with no private project every reader
// reads the true state (M5). A broadcast's answer to its writer lists the session as left out, as
// it lists an id no store holds, sends it nothing as it sends such an id nothing, and stays readable
// to its writer (M6), and the answers route answers its id as it answers an id that does not exist
// (M7). A live socket's events view, subscribed again after the access change that ended it, reads
// the delivery as a missing one, in its replay and as it is relayed live, where its payloads list
// their keys as the missing id's do too (M8); each reader of an issue's comment list and feed reads
// the mention as its own sight reads it, whichever reader reads first (M9); a mention of a role
// whose holder the reader does not see reads as a mention of a role nobody holds (M10); the
// payloads of an edited or a deleted comment, suggestion or message about such a session or such a
// role list their keys as the same post's about a missing id or a role nobody holds do (M11); the
// frame Dispatch sends a mentioned session, or a role's holder, carries another session its reader
// does not see as the same frame about a missing id does, and truly once its reader sees it (M12).
// A stop of the session's turn answers as a stop of an id
// that does not exist, and sends the session no stop request (M13); a stop's withdrawal is stored
// as the session made it, of messages its stopper need not author or see, while its answer names
// only the messages he sees and answers one he does not see as an id no message holds, he reads
// nothing of that one's withdrawal, and its sender reads it (M14); a stop through a broker-issued
// token that proves the stopper's own session records that session as one that acted in the
// project of a withdrawn message he sees and in no project of one he does not see, so his browser
// still lists the session and stops it, as the live writer records the session's projects and once
// they are filled again from the stored events (M14b); and a withdrawal the session made reads as
// none, on its attempt and in the events (M15).
func TestADeliveryToAHiddenSessionReadsAsAMissingOne(t *testing.T) {
	t.Parallel()
	t.Run("M1_a_btw_mention_reads_as_a_missing_session", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		hidden := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsHidden, "btw")
		missing := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsUnknown, "btw")
		if state, _ := w.lastAttempt(t, "comment_deliveries", "comment_id", hidden); state == "failed" {
			t.Fatalf("the mention of %s is stored failed, want it sent or queued: the row proves nothing", sendsHidden)
		}
		sameReads(t, "the comment's deliveries", sendsHidden, sendsUnknown,
			w.commentDeliveriesRead(t, rlsOwner, hidden), w.commentDeliveriesRead(t, rlsOwner, missing), mentionReadShape)
		shape := func(payload map[string]any, session string) string { return receiptShape(t, payload, session) }
		sameReads(t, "the comment.delivery receipt", sendsHidden, sendsUnknown, w.receiptsRead(t, rlsOwner, rlsOpen, "comment.delivery", hidden),
			w.receiptsRead(t, rlsOwner, rlsOpen, "comment.delivery", missing), shape)
		// The feed's raw bodies list each payload's keys, at every depth, as the same payload about
		// sendsUnknown does, so the order of its keys tells no more than its values do.
		events := w.eventsRead(t, rlsOwner, rlsOpen)
		for _, kind := range []string{"comment.created", "comment.delivery"} {
			sameReads(t, "the key order of the "+kind+" payload", sendsHidden, sendsUnknown,
				payloadsOf(t, events, kind, hidden), payloadsOf(t, events, kind, missing), keyOrder(t))
		}
	})
	t.Run("M2_an_unadvertised_mode_names_no_title", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		hidden := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsHidden, "steer")
		missing := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsUnknown, "steer")
		if _, failure := w.lastAttempt(t, "comment_deliveries", "comment_id", hidden); !strings.Contains(failure, hiddenTitle) {
			t.Fatalf("the steer mention of %s is stored failing %q, want it to name the title %q: the row proves nothing", sendsHidden, failure, hiddenTitle)
		}
		noHiddenTitle(t, "GET /api/v1/comments/{id}", w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/comments/"+hidden, nil, http.StatusOK).Body.String())
		noHiddenTitle(t, "GET /api/v2/comments/{id}", w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/comments/"+hidden, nil, http.StatusOK).Body.String())
		noHiddenTitle(t, "the issue's event feed", w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+w.issue[rlsOpen]+"/events", nil, http.StatusOK).Body.String())
		noHiddenTitle(t, "the event log", w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/events/log", nil, http.StatusOK).Body.String())
		sameReads(t, "the steer comment's deliveries", sendsHidden, sendsUnknown,
			w.commentDeliveriesRead(t, rlsOwner, hidden), w.commentDeliveriesRead(t, rlsOwner, missing), mentionReadShape)
	})
	t.Run("M3_a_message_and_every_delivery_route_read_as_a_missing_session", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		open := w.issue[rlsOpen]
		hidden := w.messageTo(t, rlsOwner, rlsOpen, "session:"+sendsHidden)
		missing := w.messageTo(t, rlsOwner, rlsOpen, "session:"+sendsUnknown)
		if state, _ := w.lastAttempt(t, "message_deliveries", "message_id", hidden); state != "sent" {
			t.Fatalf("the message to %s is stored %s, want sent: the row proves nothing", sendsHidden, state)
		}
		// The message: GET /api/v1/messages/{id}, GET /api/v2/messages/{id}, the issue's message list
		// and its message.delivery receipt.
		sameReads(t, "GET /api/v1/messages/{id}", sendsHidden, sendsUnknown,
			w.messageDeliveriesRead(t, rlsOwner, hidden), w.messageDeliveriesRead(t, rlsOwner, missing), messageReadShape)
		v2 := func(id string) []model.MessageDelivery {
			return decodeBody[messageThreadV2](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/messages/"+id, nil, http.StatusOK)).Deliveries
		}
		sameReads(t, "GET /api/v2/messages/{id}", sendsHidden, sendsUnknown, v2(hidden), v2(missing), messageReadShape)
		listed := map[string][]model.MessageDelivery{}
		for _, read := range decodeBody[[]messageRead](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+open+"/messages", nil, http.StatusOK)) {
			listed[read.Message.ID] = read.Message.Deliveries
		}
		sameReads(t, "GET /api/v1/issues/{key}/messages", sendsHidden, sendsUnknown, listed[hidden], listed[missing], messageReadShape)
		shape := func(payload map[string]any, session string) string { return receiptShape(t, payload, session) }
		sameReads(t, "the message.delivery receipt", sendsHidden, sendsUnknown, w.receiptsRead(t, rlsOwner, rlsOpen, "message.delivery", hidden),
			w.receiptsRead(t, rlsOwner, rlsOpen, "message.delivery", missing), shape)
		// A Retry of the message, in v1 and v2: its answer and the message it leaves.
		for _, route := range []string{"/api/v1/messages/", "/api/v2/messages/"} {
			retry := func(id string) []model.MessageDelivery {
				answer := decodeBody[model.MessageDelivery](t, w.asOK(t, rlsOwner, http.MethodPost, route+id+"/deliveries", map[string]any{"delivery": "btw"}, http.StatusCreated))
				w.awaitWork(t)
				return []model.MessageDelivery{answer}
			}
			sameReads(t, "POST "+route+"{id}/deliveries", sendsHidden, sendsUnknown, retry(hidden), retry(missing), messageRetryShape)
		}
		sameReads(t, "GET /api/v1/messages/{id} after its Retries", sendsHidden, sendsUnknown,
			w.messageDeliveriesRead(t, rlsOwner, hidden), w.messageDeliveriesRead(t, rlsOwner, missing), messageRetryShape)
		// A mention's routes: GET /api/v1/comments/{id}, GET /api/v2/comments/{id}, the issue's
		// comment list in v1 and v2, and a Retry of the mention in v1 and v2.
		hiddenMention := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsHidden, "btw")
		missingMention := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsUnknown, "btw")
		commentV2 := func(id string) []model.CommentDelivery {
			return decodeBody[commentReadV2](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/comments/"+id, nil, http.StatusOK)).Deliveries
		}
		sameReads(t, "GET /api/v2/comments/{id}", sendsHidden, sendsUnknown, commentV2(hiddenMention), commentV2(missingMention), mentionReadShape)
		commentsListed := map[string][]model.CommentDelivery{}
		for _, read := range decodeBody[[]shapedComment](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+open+"/comments", nil, http.StatusOK)) {
			commentsListed[read.ID] = read.Deliveries
		}
		sameReads(t, "GET /api/v1/issues/{key}/comments", sendsHidden, sendsUnknown,
			commentsListed[hiddenMention], commentsListed[missingMention], mentionReadShape)
		commentsListedV2 := map[string][]model.CommentDelivery{}
		for _, read := range decodeBody[page[shapedComment]](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/issues/"+open+"/comments", nil, http.StatusOK)).Items {
			commentsListedV2[read.ID] = read.Deliveries
		}
		sameReads(t, "GET /api/v2/issues/{key}/comments", sendsHidden, sendsUnknown,
			commentsListedV2[hiddenMention], commentsListedV2[missingMention], mentionReadShape)
		for _, route := range []string{"/api/v1/comments/", "/api/v2/comments/"} {
			retry := func(id, session string) []model.CommentDelivery {
				answer := decodeBody[model.CommentDelivery](t, w.asOK(t, rlsOwner, http.MethodPost, route+id+"/deliveries",
					map[string]any{"target": "session:" + session, "delivery": "btw"}, http.StatusCreated))
				w.awaitWork(t)
				return []model.CommentDelivery{answer}
			}
			sameReads(t, "POST "+route+"{id}/deliveries", sendsHidden, sendsUnknown,
				retry(hiddenMention, sendsHidden), retry(missingMention, sendsUnknown), mentionReadShape)
		}
		sameReads(t, "GET /api/v1/comments/{id} after its Retries", sendsHidden, sendsUnknown,
			w.commentDeliveriesRead(t, rlsOwner, hiddenMention), w.commentDeliveriesRead(t, rlsOwner, missingMention), mentionReadShape)
		noHiddenTitle(t, "the event log", w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/events/log", nil, http.StatusOK).Body.String())
	})
	t.Run("M4_the_send_and_a_seeing_reader_are_unchanged", func(t *testing.T) {
		t.Parallel()
		// sendsHidden acts in rlsHush here, so rlsOwner, who sees rlsHush, sees it, and rlsMember,
		// a full member rlsHush's list does not name, does not: rlsMember writes, and rlsOwner is
		// the reader who sees the session.
		w := newSendsWorld(t, hiddenReadsSessions, nil)
		placeSessions(t, w.database, rlsHush, sendsHidden)
		if w.agentsListed(t, rlsMember, sendsHidden) || !w.agentsListed(t, rlsOwner, sendsHidden) {
			t.Fatalf("%s, which acted in %s, is listed to rlsMember %t and to rlsOwner %t, want only rlsOwner: the row proves nothing",
				sendsHidden, rlsHush, w.agentsListed(t, rlsMember, sendsHidden), w.agentsListed(t, rlsOwner, sendsHidden))
		}
		comment := w.mention(t, rlsMember, rlsOpen, "session:"+sendsHidden, "btw")
		message := w.messageTo(t, rlsMember, rlsOpen, "session:"+sendsHidden)
		if sent := w.listener.sentTo(sendsHidden); sent != 2 {
			t.Errorf("the listener was asked for %d sends to %s, want the mention's and the message's", sent, sendsHidden)
		}
		state, failure := w.lastAttempt(t, "comment_deliveries", "comment_id", comment)
		if state != "sent" || failure != "" {
			t.Errorf("the mention of %s is stored %s %q, want sent", sendsHidden, state, failure)
		}
		if read := w.commentDeliveriesRead(t, rlsOwner, comment); len(read) != 1 || read[0].State != "sent" || deref(read[0].SessionID) != sendsHidden {
			t.Errorf("rlsOwner, who sees %s, reads the mention's attempts %+v, want it sent to %s", sendsHidden, read, sendsHidden)
		}
		state, _ = w.lastAttempt(t, "message_deliveries", "message_id", message)
		if read := w.messageDeliveriesRead(t, rlsOwner, message); state != "sent" || len(read) != 1 || read[0].State != "sent" {
			t.Errorf("rlsOwner, who sees %s, reads the message's attempts %+v, stored %s, want both sent", sendsHidden, read, state)
		}
		receipts := w.receiptsRead(t, rlsOwner, rlsOpen, "message.delivery", message)
		if len(receipts) != 1 || receipts[0]["state"] != "sent" || receipts[0]["title"] != hiddenTitle {
			t.Errorf("rlsOwner reads the message.delivery receipts %v, want one sent, titled %q", receipts, hiddenTitle)
		}
		// The writer, who does not see the session, reads the same attempts masked: the mask is
		// the reader's, not the store's.
		if read := w.commentDeliveriesRead(t, rlsMember, comment); len(read) != 1 || read[0].State != "failed" ||
			deref(read[0].Error) != deliverymask.NoLiveSessionPrefix+" "+sendsHidden || read[0].SessionID != nil {
			t.Errorf("rlsMember, who does not see %s, reads the mention's attempts %+v, want it failed with no live session and no session", sendsHidden, read)
		}
	})
	t.Run("M5_all_public_unchanged", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		w.exec(t, `update projects set visibility = 'public' where key = $1`, rlsHush)
		w.exec(t, `update people set member_kind = 'full' where member_kind = 'restricted'`)
		if !w.agentsListed(t, rlsOwner, sendsHidden) {
			t.Fatalf("with no private project rlsOwner's agents list does not name %s: the control proves nothing", sendsHidden)
		}
		comment := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsHidden, "btw")
		steer := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsHidden, "steer")
		message := w.messageTo(t, rlsOwner, rlsOpen, "session:"+sendsHidden)
		if read := w.commentDeliveriesRead(t, rlsOwner, comment); len(read) != 1 || read[0].State != "sent" || deref(read[0].SessionID) != sendsHidden {
			t.Errorf("with no private project rlsOwner reads the mention's attempts %+v, want it sent to %s", read, sendsHidden)
		}
		if read := w.commentDeliveriesRead(t, rlsOwner, steer); len(read) != 1 || !strings.Contains(deref(read[0].Error), hiddenTitle) {
			t.Errorf("with no private project rlsOwner reads the steer mention's attempts %+v, want its true failure naming %q", read, hiddenTitle)
		}
		if read := w.messageDeliveriesRead(t, rlsOwner, message); len(read) != 1 || read[0].State != "sent" {
			t.Errorf("with no private project rlsOwner reads the message's attempts %+v, want it sent", read)
		}
		if receipts := w.receiptsRead(t, rlsOwner, rlsOpen, "message.delivery", message); len(receipts) != 1 || receipts[0]["title"] != hiddenTitle {
			t.Errorf("with no private project rlsOwner reads the message.delivery receipts %v, want one titled %q", receipts, hiddenTitle)
		}
	})
	t.Run("M6_a_broadcast_treats_the_session_as_missing", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		if !w.agentsListed(t, rlsOwner, sendsOutside) {
			t.Fatalf("rlsOwner does not see %s, the broadcasts' other recipient: the row proves nothing", sendsOutside)
		}
		broadcast := func(session string) broadcastCreated {
			answer := decodeBody[broadcastCreated](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/broadcasts", map[string]any{
				"body": "A note for everyone.", "delivery": "btw", "session_ids": []string{sendsOutside, session},
			}, http.StatusCreated))
			w.awaitWork(t)
			return answer
		}
		hidden, missing := broadcast(sendsHidden), broadcast(sendsUnknown)
		recipients := func(answer broadcastCreated) []string {
			ids := []string{}
			for _, recipient := range answer.Recipients {
				ids = append(ids, recipient.SessionID)
			}
			return ids
		}
		if got, want := recipients(hidden), recipients(missing); !slices.Equal(got, want) || !slices.Equal(want, []string{sendsOutside}) {
			t.Errorf("the broadcast naming %s answers the recipients %v, and the one naming %s %v; want %s alone in both", sendsHidden, got, sendsUnknown, want, sendsOutside)
		}
		exclusion := func(exclusion broadcastExclusion, session string) string {
			return asIDOf(exclusion.SessionID, session) + " title=" + exclusion.Title + " reason=" + asIDOf(exclusion.Reason, session)
		}
		sameReads(t, "the broadcast's Excluded", sendsHidden, sendsUnknown, hidden.Excluded, missing.Excluded, exclusion)
		if sent := w.listener.sentTo(sendsHidden); sent != 0 {
			t.Errorf("the listener was asked for %d sends to %s, want none: a session id that does not exist is sent nothing", sent, sendsHidden)
		}
		if sent := w.listener.sentTo(sendsOutside); sent != 2 {
			t.Errorf("the listener was asked for %d sends to %s, want one for each broadcast", sent, sendsOutside)
		}
		read := decodeBody[broadcastRead](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/broadcasts/"+hidden.ID, nil, http.StatusOK))
		if !slices.Equal(func() []string {
			ids := []string{}
			for _, recipient := range read.Recipients {
				ids = append(ids, recipient.SessionID)
			}
			return ids
		}(), []string{sendsOutside}) {
			t.Errorf("rlsOwner reads her broadcast naming %s with the recipients %+v, want %s alone", sendsHidden, read.Recipients, sendsOutside)
		}
	})
	t.Run("M7_the_answers_route_reads_the_session_as_missing", func(t *testing.T) {
		t.Parallel()
		// sendsHidden acts in rlsHush, so rlsOwner sees it and rlsMember does not (M4's world).
		w := newSendsWorld(t, hiddenReadsSessions, nil)
		placeSessions(t, w.database, rlsHush, sendsHidden)
		if w.agentsListed(t, rlsMember, sendsHidden) || !w.agentsListed(t, rlsOwner, sendsHidden) {
			t.Fatalf("%s is listed to rlsMember %t and to rlsOwner %t, want only rlsOwner: the row proves nothing",
				sendsHidden, w.agentsListed(t, rlsMember, sendsHidden), w.agentsListed(t, rlsOwner, sendsHidden))
		}
		w.mention(t, rlsMember, rlsOpen, "session:"+sendsHidden, "btw")
		answers := func(login, route, session string) map[string]any {
			return decodeBody[map[string]any](t, w.asOK(t, login, http.MethodGet, route+session+"/answers", nil, http.StatusOK))
		}
		for _, route := range []string{"/api/v1/agents/", "/api/v2/agents/"} {
			if seen := answers(rlsOwner, route, sendsHidden); seen["total"] == float64(0) || seen["total"] == nil {
				t.Fatalf("rlsOwner, who sees %s, reads %s%s/answers total %v, want the mention it was sent: the row proves nothing", sendsHidden, route, sendsHidden, seen["total"])
			}
			shape := func(answer map[string]any, session string) string {
				delete(answer, "since")
				delete(answer, "from")
				encoded, _ := json.Marshal(answer)
				return asIDOf(string(encoded), session)
			}
			sameReads(t, "GET "+route+"{session_id}/answers", sendsHidden, sendsUnknown, []map[string]any{answers(rlsMember, route, sendsHidden)},
				[]map[string]any{answers(rlsMember, route, sendsUnknown)}, shape)
		}
	})
	t.Run("M8_the_live_socket_reads_as_a_missing_session", func(t *testing.T) {
		t.Parallel()
		// sendsHidden acts in rlsHush, so rlsMover sees it while rlsHush's list names him, and not
		// once the owner takes him off it.
		w := newSendsWorld(t, hiddenReadsSessions, nil)
		seedPeople(t, w.database, rlsMover)
		placeSessions(t, w.database, rlsHush, sendsHidden)
		w.listMover(t, rlsHush)
		url, _ := serveSockets(t, w.rlsServer)
		client := openLiveSocketAt(t, gws.DefaultDialer, url+liveSocketPattern+"?web_build=dev", asUser(rlsMover)).servedBy(w.database).read()
		since := subscribeEvents(t, client, "e", nil)
		hidden := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsHidden, "btw")
		missing := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsUnknown, "btw")
		seen := feedUntil(t, client, "e", w.retitle(t, rlsOpen, "M8: OPEN retitled while mo sees the session"))
		requireMarker(t, "mo's feed while he sees "+sendsHidden, seen)
		if receipts := socketReceipts(t, seen, hidden); len(receipts) != 1 || receipts[0]["state"] != "sent" || receipts[0]["session_id"] != sendsHidden {
			t.Fatalf("mo, who sees %s, is sent the receipts %v of its mention, want one sent to it: the row proves nothing", sendsHidden, receipts)
		}
		w.unlistMover(t, rlsHush)
		ended := feedUntil(t, client, "e", w.retitle(t, rlsOpen, "M8: OPEN retitled after mo lost HUSH"))
		requireEndedBehind(t, "mo's feed after he lost "+rlsHush, ended)
		subscribeEventsStart(t, client, "e", &since)
		again := feedUntil(t, client, "e", w.retitle(t, rlsOpen, "M8: OPEN retitled after the resubscribe"))
		requireMarker(t, "mo's feed after the resubscribe", again)
		shape := func(payload map[string]any, session string) string { return receiptShape(t, payload, session) }
		sameReads(t, "the comment.delivery receipt on the live socket after the resubscribe", sendsHidden, sendsUnknown,
			socketReceipts(t, again, hidden), socketReceipts(t, again, missing), shape)
		// A delivery written while the view is open reaches it live, through the relay
		// (maskRelayedEvents) rather than the replay, and reads the same way: its payloads, which
		// the relay reads from the event table as the replay does (readEventRows) and the mask
		// answers in jsonb's key order, list their keys as the missing id's do too.
		liveHidden := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsHidden, "btw")
		liveMissing := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsUnknown, "btw")
		live := feedUntil(t, client, "e", w.retitle(t, rlsOpen, "M8: OPEN retitled after the live mentions"))
		requireMarker(t, "mo's feed after the live mentions", live)
		sameReads(t, "the comment.delivery receipt relayed live", sendsHidden, sendsUnknown,
			socketReceipts(t, live, liveHidden), socketReceipts(t, live, liveMissing), shape)
		for _, kind := range []string{"comment.created", "comment.delivery"} {
			sameReads(t, "the key order of the "+kind+" payload relayed live", sendsHidden, sendsUnknown,
				payloadsOf(t, live.events, kind, liveHidden), payloadsOf(t, live.events, kind, liveMissing), keyOrder(t))
		}
	})
	t.Run("M9_each_reader_reads_its_own_sight_whichever_reads_first", func(t *testing.T) {
		t.Parallel()
		// M4's world: rlsOwner sees sendsHidden and rlsMember does not.
		w := newSendsWorld(t, hiddenReadsSessions, nil)
		placeSessions(t, w.database, rlsHush, sendsHidden)
		if w.agentsListed(t, rlsMember, sendsHidden) || !w.agentsListed(t, rlsOwner, sendsHidden) {
			t.Fatalf("%s is listed to rlsMember %t and to rlsOwner %t, want only rlsOwner: the row proves nothing",
				sendsHidden, w.agentsListed(t, rlsMember, sendsHidden), w.agentsListed(t, rlsOwner, sendsHidden))
		}
		// sent reports whether login's read of the attempts tells of a send to sendsHidden.
		sent := func(attempts []model.CommentDelivery) bool {
			return len(attempts) == 1 && attempts[0].State == "sent" && deref(attempts[0].SessionID) == sendsHidden
		}
		receiptSent := func(receipts []map[string]any) bool {
			return len(receipts) == 1 && receipts[0]["state"] == "sent" && receipts[0]["session_id"] == sendsHidden
		}
		for _, order := range [][2]string{{rlsOwner, rlsMember}, {rlsMember, rlsOwner}} {
			first, second := order[0], order[1]
			comment := w.mention(t, rlsOwner, rlsOpen, "session:"+sendsHidden, "btw")
			for _, list := range []struct {
				name string
				read func(login string) bool
			}{
				{"GET /api/v1/issues/{key}/comments", func(login string) bool { return sent(w.commentListed(t, login, rlsOpen, comment)) }},
				{"GET /api/v1/issues/{key}/events", func(login string) bool {
					return receiptSent(w.receiptsRead(t, login, rlsOpen, "comment.delivery", comment))
				}},
			} {
				for _, login := range []string{first, second} {
					if got := list.read(login); got != (login == rlsOwner) {
						t.Errorf("%s, read by %s with %s reading first: the mention reads sent %t, want %t, as %s sees %s",
							list.name, login, first, got, login == rlsOwner, login, sendsHidden)
					}
				}
			}
		}
	})
	t.Run("M10_a_role_mention_reads_as_a_role_nobody_holds", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		w.listener.hold("reviewer", sendsHidden)
		held := w.mention(t, rlsOwner, rlsOpen, "role:reviewer", "btw")
		unheld := w.mention(t, rlsOwner, rlsOpen, "role:tester", "btw")
		if state, _ := w.lastAttempt(t, "comment_deliveries", "comment_id", held); state != "sent" {
			t.Fatalf("the mention of role:reviewer, which %s holds, is stored %s, want sent: the row proves nothing", sendsHidden, state)
		}
		// Each read about role:reviewer, whose holder rlsOwner does not see, and the same read about
		// role:tester, which nobody holds, are compared with the role's name written as <id>.
		shape := func(payload map[string]any, role string) string { return receiptShape(t, payload, role) }
		sameReads(t, "the comment's deliveries", "reviewer", "tester",
			w.commentDeliveriesRead(t, rlsOwner, held), w.commentDeliveriesRead(t, rlsOwner, unheld), mentionReadShape)
		sameReads(t, "the comment.delivery receipt", "reviewer", "tester", w.receiptsRead(t, rlsOwner, rlsOpen, "comment.delivery", held),
			w.receiptsRead(t, rlsOwner, rlsOpen, "comment.delivery", unheld), shape)
		if failure := deref(w.commentDeliveriesRead(t, rlsOwner, held)[0].Error); failure != "no holder for role reviewer" {
			t.Errorf("the mention of role:reviewer fails %q for rlsOwner, want %q", failure, "no holder for role reviewer")
		}
		// A message to each role reads the same way on the message and in its receipt.
		heldMessage := w.messageTo(t, rlsOwner, rlsOpen, "role:reviewer")
		unheldMessage := w.messageTo(t, rlsOwner, rlsOpen, "role:tester")
		if state, _ := w.lastAttempt(t, "message_deliveries", "message_id", heldMessage); state != "sent" {
			t.Fatalf("the message to role:reviewer, which %s holds, is stored %s, want sent: the row proves nothing", sendsHidden, state)
		}
		sameReads(t, "the message's deliveries", "reviewer", "tester",
			w.messageDeliveriesRead(t, rlsOwner, heldMessage), w.messageDeliveriesRead(t, rlsOwner, unheldMessage), messageReadShape)
		sameReads(t, "the message.delivery receipt", "reviewer", "tester", w.receiptsRead(t, rlsOwner, rlsOpen, "message.delivery", heldMessage),
			w.receiptsRead(t, rlsOwner, rlsOpen, "message.delivery", unheldMessage), shape)
	})
	t.Run("M11_an_edited_post_keeps_the_missing_ones_key_order", func(t *testing.T) {
		t.Parallel()
		// A read encodes again each event of an edited or a deleted post whose kind carries the
		// post's body (attachPostMarks, postBodyEventKinds), and the mask answers it in jsonb's key
		// order whether or not it names a session. Each kind of post is written about sendsHidden
		// and about sendsUnknown, and about role:reviewer, which sendsHidden holds, and
		// role:tester, which nobody holds, and of each its author edits one and deletes another.
		w := newHiddenReadsWorld(t)
		w.listener.hold("reviewer", sendsHidden)
		// post is rlsOwner's post of kind on rlsOpen's issue about route, once its sends have
		// settled, and its id: a comment that mentions route, the same comment carrying a
		// suggestion that she rejects (suggestion.rejected, which the API allows without an anchor
		// and before an edit or a delete), or a message whose target is route.
		post := func(kind, route string) string {
			switch kind {
			case "comment":
				return w.mention(t, rlsOwner, rlsOpen, route, "btw")
			case "message":
				return w.messageTo(t, rlsOwner, rlsOpen, route)
			}
			_, name, _ := strings.Cut(route, ":")
			id := w.commentWith(t, rlsOwner, rlsOpen, map[string]any{
				"body": "Over to " + name + ".", "mentions": []map[string]string{{"target": route}}, "delivery": "btw",
				"suggestion": map[string]string{"replace_with": "A sentence " + name + " would write."},
			})
			w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/comments/"+id+"/reject", nil, http.StatusOK)
			return id
		}
		// corrected is the post its author edits and the post she deletes.
		type corrected struct{ edited, deleted string }
		kinds := []struct {
			name, route, family string
			// also is every kind of event the post carries beside its family's created, edited or
			// deleted and delivery.
			also []string
		}{
			{"comment", "/api/v1/comments/", "comment", nil},
			{"suggestion", "/api/v1/comments/", "comment", []string{"suggestion.rejected"}},
			{"message", "/api/v1/messages/", "message", nil},
		}
		type written struct {
			kind                    int
			hiddenName, missingName string
			hidden, missing         corrected
		}
		posts := []written{}
		for _, pair := range []struct{ hiddenName, missingName, hiddenRoute, missingRoute string }{
			{sendsHidden, sendsUnknown, "session:" + sendsHidden, "session:" + sendsUnknown},
			{"reviewer", "tester", "role:reviewer", "role:tester"},
		} {
			for index, kind := range kinds {
				write := func(route string) corrected { return corrected{post(kind.name, route), post(kind.name, route)} }
				posts = append(posts, written{index, pair.hiddenName, pair.missingName, write(pair.hiddenRoute), write(pair.missingRoute)})
			}
		}
		for _, group := range posts {
			route := kinds[group.kind].route
			for _, side := range []corrected{group.hidden, group.missing} {
				w.asOK(t, rlsOwner, http.MethodPatch, route+side.edited, map[string]any{"body": "Over to whoever reads this, edited."}, http.StatusOK)
				w.asOK(t, rlsOwner, http.MethodDelete, route+side.deleted, nil, http.StatusOK)
			}
		}
		events := w.eventsRead(t, rlsOwner, rlsOpen)
		// requireMarked fails t unless every payload of kind read of the post id carries mark, so
		// the payloads compared below are those of a post the read marks as corrected.
		requireMarked := func(t *testing.T, kind, id, mark string) {
			t.Helper()
			created := payloadsOf(t, events, kind, id)
			if len(created) == 0 {
				t.Fatalf("the feed holds no %s of %s: the row proves nothing", kind, id)
			}
			for _, raw := range created {
				var payload map[string]any
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Fatalf("decode the %s of %s: %v", kind, id, err)
				}
				if payload[mark] == nil {
					t.Fatalf("the %s of %s reads with no %s: the row proves nothing", kind, id, mark)
				}
			}
		}
		for _, group := range posts {
			kind := kinds[group.kind]
			for _, correction := range []struct {
				mark, event     string
				hidden, missing string
			}{
				{"edited_at", "edited", group.hidden.edited, group.missing.edited},
				{"deleted_at", "deleted", group.hidden.deleted, group.missing.deleted},
			} {
				created := kind.family + ".created"
				requireMarked(t, created, correction.hidden, correction.mark)
				requireMarked(t, created, correction.missing, correction.mark)
				for _, event := range append([]string{created, kind.family + "." + correction.event, kind.family + ".delivery"}, kind.also...) {
					sameReads(t, "the key order of the "+event+" payload of a "+kind.name+" read with its "+correction.mark, group.hiddenName, group.missingName,
						payloadsOf(t, events, event, correction.hidden), payloadsOf(t, events, event, correction.missing), keyOrder(t))
				}
			}
		}
	})
	t.Run("M12_a_mention_frame_follows_its_recipients_sight", func(t *testing.T) {
		t.Parallel()
		// A frame Dispatch sends itself is a copy bound for one destination, so it carries
		// another session as the outbox's copy there does (deliverymask.Readers): sendsOutside's
		// own subject, whose reader is rlsMember, the person it is tied to; and the kept lane of
		// role:reviewer, which sendsOutside holds, whose reader is whoever holds the role next.
		// sendsHidden acts in rlsHush here, so rlsOwner, every comment's writer, sees it and her
		// comment keeps its pin, while rlsMember, a full member rlsHush's list does not name, does
		// not see it. Each frame of a comment that mentions sendsHidden beside the frame's
		// recipient is compared with the same frame of a comment that mentions sendsUnknown there.
		w := newHiddenReadsWorld(t)
		placeSessions(t, w.database, rlsHush, sendsHidden)
		if w.agentsListed(t, rlsMember, sendsHidden) || !w.agentsListed(t, rlsOwner, sendsHidden) {
			t.Fatalf("%s, which acted in %s, is listed to rlsMember %t and to rlsOwner %t, want only rlsOwner: the row proves nothing",
				sendsHidden, rlsHush, w.agentsListed(t, rlsMember, sendsHidden), w.agentsListed(t, rlsOwner, sendsHidden))
		}
		w.listener.hold("reviewer", sendsOutside)
		both := func(route, other string) string {
			return w.commentWith(t, rlsOwner, rlsOpen, map[string]any{
				"body":     "Over to both of you.",
				"mentions": []map[string]string{{"target": route}, {"target": "session:" + other}},
				"delivery": "btw",
			})
		}
		pinned := func(mentions json.RawMessage) bool {
			return strings.Contains(string(mentions), `"session_id":"`+sendsHidden+`"`)
		}
		for _, route := range []string{"session:" + sendsOutside, "role:reviewer"} {
			hidden, missing := both(route, sendsHidden), both(route, sendsUnknown)
			if read := w.commentDeliveriesRead(t, rlsOwner, hidden); !slices.ContainsFunc(read, func(attempt model.CommentDelivery) bool {
				return deref(attempt.SessionID) == sendsHidden
			}) {
				t.Fatalf("rlsOwner, who sees %s, reads the attempts %+v of the comment on %s, want one pinned to it: the row proves nothing", sendsHidden, read, route)
			}
			hiddenFrames, missingFrames := w.mentionFrames(t, sendsOutside, hidden), w.mentionFrames(t, sendsOutside, missing)
			sameReads(t, "the mentions of the frame sent on "+route, sendsHidden, sendsUnknown, hiddenFrames, missingFrames,
				func(frame sentMentionFrame, name string) string { return asIDOf(string(frame.mentions), name) })
			sameReads(t, "the key order of the frame sent on "+route, sendsHidden, sendsUnknown, hiddenFrames, missingFrames,
				func(frame sentMentionFrame, _ string) string { return keyordertest.Of(t, frame.payload) })
			for _, frame := range hiddenFrames {
				if frame.role != routeRole(route) {
					t.Errorf("the frame sent on %s was marked with role %q, want %q", route, frame.role, routeRole(route))
				}
				if pinned(frame.mentions) {
					t.Errorf("the frame sent on %s carries %s's pin, which its reader may not learn of: %s", route, sendsHidden, frame.mentions)
				}
			}
		}
		// Once sendsOutside is tied to rlsOwner, who sees sendsHidden, its frame carries
		// sendsHidden's pin, as the stored comment does, also where the comment's writer is
		// rlsMember, who does not see sendsHidden and whose own answer reads its mention unpinned:
		// the frame is judged by its reader's sight, not by its writer's.
		w.exec(t, `update session_owners set login = $2 where session_id = $1`, sendsOutside, rlsOwner)
		seen := w.commentWith(t, rlsMember, rlsOpen, map[string]any{
			"body":     "Over to both of you.",
			"mentions": []map[string]string{{"target": "session:" + sendsOutside}, {"target": "session:" + sendsHidden}},
			"delivery": "btw",
		})
		for _, frame := range w.mentionFrames(t, sendsOutside, seen) {
			if !pinned(frame.mentions) {
				t.Errorf("the frame sent to %s, tied to rlsOwner, who sees %s, carries no pin of it: %s", sendsOutside, sendsHidden, frame.mentions)
			}
		}
	})
	t.Run("M13_a_stop_of_the_session_answers_as_a_stop_of_a_missing_one", func(t *testing.T) {
		t.Parallel()
		// stopHidden answers a stop as a live session with nothing to stop does, and nobody listens
		// for stopUnknown. rlsMember, who does not see stopHidden, stops each on both routes.
		stream := agentstream.NewMemory()
		stream.SetInterrupt(stopHidden, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		w := newStopWorld(t, stream)
		const turn = "turn-of-the-session"
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			missing := w.stopAnswer(t, rlsMember, prefix, stopUnknown, turn)
			if !strings.HasPrefix(missing, "409 ") || !strings.Contains(missing, "no session is listening for the stop request") {
				t.Fatalf("rlsMember's stop of %s on %s answers %s, want 409 naming no session listening: the row proves nothing", stopUnknown, prefix, missing)
			}
			sameReads(t, "POST "+prefix+"/agents/{session_id}/interrupts", stopHidden, stopUnknown,
				[]string{w.stopAnswer(t, rlsMember, prefix, stopHidden, turn)}, []string{missing}, asIDOf)
		}
		if sent := stream.Interrupts(stopHidden); len(sent) != 0 {
			t.Errorf("rlsMember's stops sent %s the stop requests %v, want none: nothing is sent to a session id that does not exist", stopHidden, sent)
		}
		// rlsOwner, who sees stopHidden, stops its turn: the session is live, and her stop reaches it.
		if answer := w.stopAnswer(t, rlsOwner, "/api/v1", stopHidden, turn); !strings.HasPrefix(answer, "200 ") || !slices.Equal(stream.Interrupts(stopHidden), []string{turn}) {
			t.Fatalf("rlsOwner's stop of %s answers %s and sent it %v, want 200 and one request: the row proves nothing", stopHidden, answer, stream.Interrupts(stopHidden))
		}
	})
	t.Run("M14_the_attempt_and_the_log_hold_the_sessions_withdrawal_and_the_answer_what_its_stopper_sees", func(t *testing.T) {
		t.Parallel()
		// rlsMember stops stopSeen's turn, and the session withdraws messages of rlsOwner's, none of
		// them his: one on rlsOpen's issue and one sent to the session alone, which he sees, and one on
		// rlsHush's issue, which the session was sent while it saw rlsHush and he does not see. The
		// session is the authority on its own queue, so each withdrawal is stored as it made it, and
		// his answer names only the messages he sees.
		stream := agentstream.NewMemory()
		w := newStopWorld(t, stream)
		// The stops' write answers read their events through the selector production runs. The
		// row's session S is sendsOutside: tied to rlsMember, its credential's list names rlsHush,
		// and it has acted in rlsOpen alone, so rlsMember, who does not see rlsHush, still sees it.
		// No source names a recipient of a message.withdrawn, S included, so this row is a
		// regression row for the two stops' alike answers and no witness of the rule that leaves
		// out a recipient only an event its reader may not read reached.
		w.served.deps.ResolveWriteDestinations = func(ctx context.Context, system *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
			return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: system}, ids)
		}
		if !w.agentsListed(t, rlsMember, sendsOutside) {
			t.Fatalf("rlsMember's agents list leaves out %s while %s is private: the row proves nothing", sendsOutside, rlsHush)
		}
		open := w.messageTo(t, rlsOwner, rlsOpen, "session:"+stopSeen)
		direct := decodeBody[model.Message](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/agents/"+stopSeen+"/messages",
			map[string]any{"body": "A note for the open agent alone.", "delivery": "btw"}, http.StatusCreated)).ID
		w.awaitWork(t)
		hushed := w.storedMessage(t, rlsHush, "session:"+stopSeen, stopSeen, "failed").ID
		missing := uuid.NewString()
		for _, read := range []struct {
			id   string
			sees bool
		}{{open, true}, {direct, true}, {hushed, false}} {
			if code := w.as(t, rlsMember, http.MethodGet, "/api/v1/messages/"+read.id, nil).Code; (code == http.StatusOK) != read.sees {
				t.Fatalf("rlsMember reads message %s with status %d, want it read %t: the row proves nothing", read.id, code, read.sees)
			}
		}
		const turn = "turn-of-the-open-session"
		withdraw := func(ids ...string) string {
			answerStopped(t, stream, stopSeen, ids...)
			return w.stopAnswer(t, rlsMember, "/api/v1", stopSeen, turn)
		}
		// The stop whose session withdraws the hidden message answers as the one whose session
		// withdraws an id no message holds.
		sameReads(t, "the stop that withdraws the message", hushed, missing, []string{withdraw(hushed)}, []string{withdraw(missing)}, asIDOf)
		// The stop of all four answers the two messages he sees, and its write_recipients names their
		// withdrawals alone.
		got := withdraw(open, hushed, direct, missing)
		if want := fmt.Sprintf(`200 {"turn_id":%q,"outcome":"stopped","withdrawn":[%q,%q],"write_recipients":%s}`, turn, open, direct, w.stopRecipients(t, open, direct)); got != want {
			t.Errorf("rlsMember's stop answers\n  %s\nwant the two messages he sees withdrawn, and their withdrawals alone named\n  %s", got, want)
		}
		// The rows as they are stored, read as the owner: a withdrawal on the latest attempt to the
		// session of each message the session withdrew, the hidden one included, and one quiet
		// message.withdrawn of his for each, the hidden one's written by the first stop.
		marked := map[string]bool{}
		rows, err := w.database.Pool.Query(context.Background(), `
			select message_id::text, withdrawn_at is not null from message_deliveries
			where message_id = any($1::uuid[]) and session_id = $2`, []string{open, direct, hushed}, stopSeen)
		if err != nil {
			t.Fatalf("read the attempts to %s: %v", stopSeen, err)
		}
		for rows.Next() {
			var id string
			var withdrawn bool
			if err := rows.Scan(&id, &withdrawn); err != nil {
				t.Fatalf("scan an attempt to %s: %v", stopSeen, err)
			}
			marked[id] = withdrawn
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the attempts to %s: %v", stopSeen, err)
		}
		if want := map[string]bool{open: true, direct: true, hushed: true}; !maps.Equal(marked, want) {
			t.Errorf("the attempts to %s are stored withdrawn %v, want %v", stopSeen, marked, want)
		}
		var recorded []string
		if err := w.database.Pool.QueryRow(context.Background(), `
			select coalesce(array_agg((payload->>'message_id') || ' by ' || (actor->>'id') order by id), '{}')
			from events where type = 'message.withdrawn'`).Scan(&recorded); err != nil {
			t.Fatalf("read the message.withdrawn events: %v", err)
		}
		if want := []string{hushed + " by " + rlsMember, open + " by " + rlsMember, direct + " by " + rlsMember}; !slices.Equal(recorded, want) {
			t.Errorf("the event log holds the withdrawals %v, want %v", recorded, want)
		}
		// rlsMember still reads nothing of the hidden message: not the message, and no
		// message.withdrawn of it in the event log he reads, once that log holds his two others.
		if code := w.as(t, rlsMember, http.MethodGet, "/api/v1/messages/"+hushed, nil).Code; code == http.StatusOK {
			t.Errorf("rlsMember reads message %s on rlsHush's issue after the stops, want it read as a missing one", hushed)
		}
		withdrawals := func(events []model.Event, id string) int {
			count := 0
			for _, event := range events {
				if payload, _ := event.Payload.(map[string]any); event.Type == "message.withdrawn" && payload["message_id"] == id {
					count++
				}
			}
			return count
		}
		logged := awaitHorizonRead(t, w.database, "rlsMember's event log", func() []model.Event {
			return decodeBody[[]model.Event](t, w.asOK(t, rlsMember, http.MethodGet, "/api/v1/events/log?after=0", nil, http.StatusOK))
		}, func(events []model.Event) bool {
			return withdrawals(events, open) > 0 && withdrawals(events, direct) > 0
		}, func(events []model.Event) string {
			return fmt.Sprintf("%d events, %d message.withdrawn of %s and %d of %s", len(events), withdrawals(events, open), open, withdrawals(events, direct), direct)
		})
		if count := withdrawals(logged, hushed); count != 0 {
			t.Errorf("rlsMember's event log holds %d message.withdrawn of message %s on rlsHush's issue, want none", count, hushed)
		}
		// rlsOwner, who sees rlsHush and sent the hidden message, reads its attempt to stopSeen
		// withdrawn and one message.withdrawn of it.
		if read := w.messageDeliveriesRead(t, rlsOwner, hushed); len(read) != 1 || read[0].WithdrawnAt == nil {
			t.Errorf("rlsOwner reads the attempts %+v of her message %s to %s on rlsHush's issue, want one withdrawn", read, hushed, stopSeen)
		}
		if receipts := w.receiptsRead(t, rlsOwner, rlsHush, "message.withdrawn", hushed); len(receipts) != 1 {
			t.Errorf("rlsOwner reads %d message.withdrawn of her message %s on rlsHush's issue, want one", len(receipts), hushed)
		}
	})
	t.Run("M14b_a_stop_through_a_broker_token_ties_its_session_to_no_project_its_stopper_does_not_see", func(t *testing.T) {
		t.Parallel()
		// rlsMember stops stopSeen's turn through a broker-issued token of his own that proves
		// stopStopper, his agent, and the session withdraws rlsOwner's messages on rlsOpen's issue,
		// which he sees, and on rlsHush's, which he does not. The withdrawal of the one he sees
		// records stopStopper as a session that acted in rlsOpen; that of the one he does not see
		// records it in no project, so his browser still lists stopStopper and stops it, both as the
		// live writer left the session's projects and once the fill has filled them again from the
		// stored events (access.FillSessionProjects), where every act is stored before the fill's
		// line and so records its pair unless it names no session.
		stream := agentstream.NewMemory()
		stream.SetInterrupt(stopStopper, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		w := newStopWorld(t, stream)
		broker, caller := ciphertokentest.NewStubBroker(t), newBrokerCaller(t)
		tokens := newRLSServer(t, w.database, rlsServerConfig{broker: broker, agentStream: stream})
		const token = "a-broker-token-of-bobs-stopping-agent"
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Session, answer.Person = stopStopper, rlsMember
		broker.Says(token, answer)
		open := w.messageTo(t, rlsOwner, rlsOpen, "session:"+stopSeen)
		hushed := w.storedMessage(t, rlsHush, "session:"+stopSeen, stopSeen, "failed").ID
		const turn = "turn-of-the-open-session"
		answerStopped(t, stream, stopSeen, open, hushed)
		stopped := tokens.serve(t, caller.presenting(t, http.MethodPost, "/api/v1/agents/"+stopSeen+"/interrupts", token, map[string]string{"turn_id": turn}))
		if got, want := fmt.Sprintf("%d %s", stopped.Code, strings.TrimSpace(stopped.Body.String())),
			fmt.Sprintf(`200 {"turn_id":%q,"outcome":"stopped","withdrawn":[%q],"write_recipients":%s}`, turn, open, w.stopRecipients(t, open)); got != want {
			t.Fatalf("rlsMember's stop through his broker-issued token answers\n  %s\nwant the message he sees withdrawn, and its withdrawal alone named\n  %s", got, want)
		}
		tokens.awaitWork(t)
		var withdrawn bool
		if err := w.database.Pool.QueryRow(context.Background(), `
			select withdrawn_at is not null from message_deliveries where message_id = $1::uuid and session_id = $2
		`, hushed, stopSeen).Scan(&withdrawn); err != nil || !withdrawn {
			t.Fatalf("the attempt of %s to %s is stored withdrawn %t (%v), want withdrawn: the row proves nothing", hushed, stopSeen, withdrawn, err)
		}
		untied := func(after string) {
			t.Helper()
			if pairs := actsPairs(t, w.database, stopStopper); pairs != rlsOpen {
				t.Errorf("%s, session_projects records %q for %s, the session rlsMember's token proved, want %s alone", after, pairs, stopStopper, rlsOpen)
			}
			if !w.agentsListed(t, rlsMember, stopStopper) {
				t.Errorf("%s, rlsMember's agents list leaves out %s, the session his token proved", after, stopStopper)
			}
			if answer := w.stopAnswer(t, rlsMember, "/api/v1", stopStopper, turn); !strings.HasPrefix(answer, "200 ") {
				t.Errorf("%s, rlsMember's stop of %s, the session his token proved, answers %s, want 200", after, stopStopper, answer)
			}
		}
		untied("after the stop")
		w.exec(t, `delete from session_projects_filled`)
		actsFill(t, w.database)
		untied("once the session projects are filled again")
	})
	t.Run("M15_a_withdrawal_by_the_session_reads_as_none", func(t *testing.T) {
		t.Parallel()
		// rlsOwner, who sees stopHidden, stops its turn, and it withdraws her message to it on
		// rlsOpen's issue. rlsMember reads that message and the issue's events as he reads her message
		// there to stopUnknown, which no stop withdraws.
		stream := agentstream.NewMemory()
		w := newStopWorld(t, stream)
		hidden := w.messageTo(t, rlsOwner, rlsOpen, "session:"+stopHidden)
		missing := w.messageTo(t, rlsOwner, rlsOpen, "session:"+stopUnknown)
		answerStopped(t, stream, stopHidden, hidden)
		answer := w.stopAnswer(t, rlsOwner, "/api/v1", stopHidden, "turn")
		if want := `200 {"turn_id":"turn","outcome":"stopped","withdrawn":["` + hidden + `"],"write_recipients":` + w.stopRecipients(t, hidden) + `}`; answer != want {
			t.Fatalf("rlsOwner's stop of %s answers %s, want %s: the row proves nothing", stopHidden, answer, want)
		}
		if read := w.messageDeliveriesRead(t, rlsOwner, hidden); len(read) != 1 || read[0].WithdrawnAt == nil {
			t.Fatalf("rlsOwner reads the attempts %+v of her message to %s, want one withdrawn: the row proves nothing", read, stopHidden)
		}
		if receipts := w.receiptsRead(t, rlsOwner, rlsOpen, "message.withdrawn", hidden); len(receipts) != 1 {
			t.Fatalf("rlsOwner reads %d message.withdrawn of her message to %s, want one: the row proves nothing", len(receipts), stopHidden)
		}
		sameReads(t, "the message's deliveries", stopHidden, stopUnknown,
			w.messageDeliveriesRead(t, rlsMember, hidden), w.messageDeliveriesRead(t, rlsMember, missing), messageReadShape)
		if hiddenReceipts, missingReceipts := w.receiptsRead(t, rlsMember, rlsOpen, "message.withdrawn", hidden),
			w.receiptsRead(t, rlsMember, rlsOpen, "message.withdrawn", missing); len(hiddenReceipts) != len(missingReceipts) {
			t.Errorf("rlsMember reads %d message.withdrawn of the message to %s, %v, and %d of the one to %s, want as many",
				len(hiddenReceipts), stopHidden, hiddenReceipts, len(missingReceipts), stopUnknown)
		}
	})
}

// sentMentionFrame is one frame the stand-in listener took for a comment's mention: the role its send
// was marked with, its event's payload, and that payload's mentions.
type sentMentionFrame struct {
	role     string
	payload  json.RawMessage
	mentions json.RawMessage
}

// mentionFrames is each frame the stand-in listener took to session for comment id's mentions, in
// the order it took them, failing t for none.
func (w *sendsWorld) mentionFrames(t *testing.T, session, id string) []sentMentionFrame {
	t.Helper()
	w.listener.Lock()
	sends := slices.Clone(w.listener.sends)
	w.listener.Unlock()
	frames := []sentMentionFrame{}
	for _, send := range sends {
		if send.target != session || len(send.frame) == 0 {
			continue
		}
		var frame struct {
			Event struct {
				Payload json.RawMessage `json:"payload"`
			} `json:"event"`
			Delivery struct {
				CommentID string `json:"comment_id"`
			} `json:"delivery"`
		}
		// The send carries its frame as a string of JSON (the listener's payload).
		var carried string
		if err := json.Unmarshal(send.frame, &carried); err != nil {
			t.Fatalf("decode the payload of a send to %s: %v", session, err)
		}
		if err := json.Unmarshal([]byte(carried), &frame); err != nil {
			t.Fatalf("decode a frame sent to %s: %v", session, err)
		}
		if frame.Delivery.CommentID != id {
			continue
		}
		var post struct {
			Mentions json.RawMessage `json:"mentions"`
		}
		if err := json.Unmarshal(frame.Event.Payload, &post); err != nil {
			t.Fatalf("decode the payload of a frame sent to %s: %v", session, err)
		}
		frames = append(frames, sentMentionFrame{role: send.role, payload: frame.Event.Payload, mentions: post.Mentions})
	}
	if len(frames) == 0 {
		t.Fatalf("the listener took no frame to %s for comment %s: the row proves nothing", session, id)
	}
	return frames
}
