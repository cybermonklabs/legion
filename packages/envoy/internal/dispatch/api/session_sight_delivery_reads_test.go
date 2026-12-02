package api

// The reads of a delivery to a session the reader does not see (spec R7 of INFRA-6668): every one
// reads as a delivery to a session id that does not exist (delivery_sight.go), while the send and
// the stored attempt keep the true state.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// hiddenTitle is the title the stand-in listener gives sendsHidden in these rows, which no read of
// rlsOwner's may carry while she does not see the session.
const hiddenTitle = "The agent of HUSH"

// hiddenReadsSessions is sendsSessions with sendsHidden taking btw alone, so a steer mention of it is
// refused for its mode, and named hiddenTitle.
const hiddenReadsSessions = `[` +
	`{"session_id":"` + sendsOutside + `","title":"Bob's agent","capabilities":["btw","steer"]},` +
	`{"session_id":"` + sendsHidden + `","title":"` + hiddenTitle + `","capabilities":["btw"]}]`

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

// agentsListed reports whether login's agents list names session.
func (w *sendsWorld) agentsListed(t *testing.T, login, session string) bool {
	t.Helper()
	listed := decodeBody[[]agentResponse](t, w.asOK(t, login, http.MethodGet, "/api/v1/agents", nil, http.StatusOK))
	return slices.ContainsFunc(listed, func(row agentResponse) bool { return row.SessionID == session })
}

// mentionOn is login's comment on project's issue mentioning session in mode delivery, once its
// mention's send has settled, and its id.
func (w *sendsWorld) mentionOn(t *testing.T, login, project, session, delivery string) string {
	t.Helper()
	posted := w.as(t, login, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/comments", map[string]any{
		"body": "Over to " + session + ".", "mentions": []map[string]string{{"target": "session:" + session}}, "delivery": delivery,
	})
	if posted.Code != http.StatusCreated {
		t.Fatalf("a comment on %s mentioning %s: %d %s, want 201", w.issue[project], session, posted.Code, cutBody(posted.Body.String()))
	}
	w.awaitWork(t)
	return decodeBody[model.Comment](t, posted).ID
}

// messageTo is login's message on project's issue to session in btw, once its send has settled,
// and its id.
func (w *sendsWorld) messageTo(t *testing.T, login, project, session string) string {
	t.Helper()
	posted := w.as(t, login, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/messages", map[string]any{
		"body": "A note for " + session + ".", "target": "session:" + session, "delivery": "btw",
	})
	if posted.Code != http.StatusCreated {
		t.Fatalf("a message on %s to %s: %d %s, want 201", w.issue[project], session, posted.Code, cutBody(posted.Body.String()))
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

// receiptsRead is each payload of a receipt of kind (comment.delivery, message.delivery) that
// login reads in project's issue's event feed for the post id (its comment_id or message_id).
func (w *sendsWorld) receiptsRead(t *testing.T, login, project, kind, id string) []map[string]any {
	t.Helper()
	events := decodeBody[[]model.Event](t, w.asOK(t, login, http.MethodGet, "/api/v1/issues/"+w.issue[project]+"/events", nil, http.StatusOK))
	key := map[string]string{"comment.delivery": "comment_id", "message.delivery": "message_id"}[kind]
	receipts := []map[string]any{}
	for _, event := range events {
		payload, _ := event.Payload.(map[string]any)
		if event.Type == kind && payload[key] == id {
			receipts = append(receipts, payload)
		}
	}
	return receipts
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
	return fmt.Sprintf("delivery=%s state=%s error=%s session=%s envelope=%t duplicate=%t reply=%t accepted=%t",
		attempt.Delivery, attempt.State, failure, asIDOf(attempt.SessionID, session), attempt.EnvelopeID != nil,
		attempt.Duplicate, attempt.ReplyID != nil, attempt.AcceptedAt != nil || attempt.AcceptedAs != nil)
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

// sameReads fails t unless each of hidden, the reads about sendsHidden, and missing, the same reads
// about sendsUnknown, which no store holds, tell their reader the same (shape), as what names
// the reads.
func sameReads[T any](t *testing.T, what string, hidden, missing []T, shape func(T, string) string) {
	t.Helper()
	if len(hidden) == 0 || len(hidden) != len(missing) {
		t.Fatalf("%s: %d reads about %s and %d about %s, want the same number and at least one", what, len(hidden), sendsHidden, len(missing), sendsUnknown)
	}
	for index := range hidden {
		if got, want := shape(hidden[index], sendsHidden), shape(missing[index], sendsUnknown); got != want {
			t.Errorf("%s about %s, which rlsOwner does not see, reads\n  %s\nwhere the same about %s, which does not exist, reads\n  %s", what, sendsHidden, got, sendsUnknown, want)
		}
	}
}

// noHiddenTitle fails t if body, a read of rlsOwner's, names sendsHidden's title or what it takes.
func noHiddenTitle(t *testing.T, what, body string) {
	t.Helper()
	if strings.Contains(body, hiddenTitle) || strings.Contains(body, "does not advertise") {
		t.Errorf("%s names %s's title or capabilities: %s", what, sendsHidden, cutBody(body))
	}
}

// TestADeliveryToAHiddenSessionReadsAsAMissingOne holds spec R7's delivery reads: with rlsHush
// private, rlsOwner, a full member, does not see sendsHidden (newHiddenReadsWorld), and every read
// of hers about a delivery to it reads as the same read about sendsUnknown, an id no store holds: a
// btw mention on a public issue on the comment and in its receipt (M1), a steer mention it does not
// advertise, which names neither its title nor what it takes (M2), a message and every route that
// answers a delivery's state (M3). The send and a reader who sees the session are unchanged (M4),
// and with no private project every reader reads the true state (M5). A broadcast's answer to its
// writer lists the session as left out, as it lists an id no store holds, sends it nothing as it
// sends such an id nothing, and stays readable to its writer (M6), and the answers route answers its id as it answers an id that does not
// exist (M7).
func TestADeliveryToAHiddenSessionReadsAsAMissingOne(t *testing.T) {
	t.Parallel()
	t.Run("M1_a_btw_mention_reads_as_a_missing_session", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		hidden := w.mentionOn(t, rlsOwner, rlsOpen, sendsHidden, "btw")
		missing := w.mentionOn(t, rlsOwner, rlsOpen, sendsUnknown, "btw")
		if state, _ := w.lastAttempt(t, "comment_deliveries", "comment_id", hidden); state == "failed" {
			t.Fatalf("the mention of %s is stored failed, want it sent or queued: the row proves nothing", sendsHidden)
		}
		sameReads(t, "the comment's deliveries", w.commentDeliveriesRead(t, rlsOwner, hidden), w.commentDeliveriesRead(t, rlsOwner, missing), mentionReadShape)
		shape := func(payload map[string]any, session string) string { return receiptShape(t, payload, session) }
		sameReads(t, "the comment.delivery receipt", w.receiptsRead(t, rlsOwner, rlsOpen, "comment.delivery", hidden),
			w.receiptsRead(t, rlsOwner, rlsOpen, "comment.delivery", missing), shape)
	})
	t.Run("M2_an_unadvertised_mode_names_no_title", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		hidden := w.mentionOn(t, rlsOwner, rlsOpen, sendsHidden, "steer")
		missing := w.mentionOn(t, rlsOwner, rlsOpen, sendsUnknown, "steer")
		if _, failure := w.lastAttempt(t, "comment_deliveries", "comment_id", hidden); !strings.Contains(failure, hiddenTitle) {
			t.Fatalf("the steer mention of %s is stored failing %q, want it to name the title %q: the row proves nothing", sendsHidden, failure, hiddenTitle)
		}
		noHiddenTitle(t, "GET /api/v1/comments/{id}", w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/comments/"+hidden, nil, http.StatusOK).Body.String())
		noHiddenTitle(t, "GET /api/v2/comments/{id}", w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/comments/"+hidden, nil, http.StatusOK).Body.String())
		noHiddenTitle(t, "the issue's event feed", w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+w.issue[rlsOpen]+"/events", nil, http.StatusOK).Body.String())
		noHiddenTitle(t, "the event log", w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/events/log", nil, http.StatusOK).Body.String())
		sameReads(t, "the steer comment's deliveries", w.commentDeliveriesRead(t, rlsOwner, hidden), w.commentDeliveriesRead(t, rlsOwner, missing), mentionReadShape)
	})
	t.Run("M3_a_message_and_every_delivery_route_read_as_a_missing_session", func(t *testing.T) {
		t.Parallel()
		w := newHiddenReadsWorld(t)
		open := w.issue[rlsOpen]
		hidden := w.messageTo(t, rlsOwner, rlsOpen, sendsHidden)
		missing := w.messageTo(t, rlsOwner, rlsOpen, sendsUnknown)
		if state, _ := w.lastAttempt(t, "message_deliveries", "message_id", hidden); state != "sent" {
			t.Fatalf("the message to %s is stored %s, want sent: the row proves nothing", sendsHidden, state)
		}
		// The message: GET /api/v1/messages/{id}, GET /api/v2/messages/{id}, the issue's message list
		// and its message.delivery receipt.
		sameReads(t, "GET /api/v1/messages/{id}", w.messageDeliveriesRead(t, rlsOwner, hidden), w.messageDeliveriesRead(t, rlsOwner, missing), messageReadShape)
		v2 := func(id string) []model.MessageDelivery {
			return decodeBody[messageThreadV2](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/messages/"+id, nil, http.StatusOK)).Deliveries
		}
		sameReads(t, "GET /api/v2/messages/{id}", v2(hidden), v2(missing), messageReadShape)
		listed := map[string][]model.MessageDelivery{}
		for _, read := range decodeBody[[]messageRead](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+open+"/messages", nil, http.StatusOK)) {
			listed[read.Message.ID] = read.Message.Deliveries
		}
		sameReads(t, "GET /api/v1/issues/{key}/messages", listed[hidden], listed[missing], messageReadShape)
		shape := func(payload map[string]any, session string) string { return receiptShape(t, payload, session) }
		sameReads(t, "the message.delivery receipt", w.receiptsRead(t, rlsOwner, rlsOpen, "message.delivery", hidden),
			w.receiptsRead(t, rlsOwner, rlsOpen, "message.delivery", missing), shape)
		// A Retry of the message, in v1 and v2: its answer and the message it leaves.
		for _, route := range []string{"/api/v1/messages/", "/api/v2/messages/"} {
			retry := func(id string) []model.MessageDelivery {
				answer := decodeBody[model.MessageDelivery](t, w.asOK(t, rlsOwner, http.MethodPost, route+id+"/deliveries", map[string]any{"delivery": "btw"}, http.StatusCreated))
				w.awaitWork(t)
				return []model.MessageDelivery{answer}
			}
			sameReads(t, "POST "+route+"{id}/deliveries", retry(hidden), retry(missing), messageRetryShape)
		}
		sameReads(t, "GET /api/v1/messages/{id} after its Retries", w.messageDeliveriesRead(t, rlsOwner, hidden), w.messageDeliveriesRead(t, rlsOwner, missing), messageRetryShape)
		// A mention's routes: GET /api/v1/comments/{id}, GET /api/v2/comments/{id}, the issue's
		// comment list in v1 and v2, and a Retry of the mention in v1 and v2.
		hiddenMention := w.mentionOn(t, rlsOwner, rlsOpen, sendsHidden, "btw")
		missingMention := w.mentionOn(t, rlsOwner, rlsOpen, sendsUnknown, "btw")
		commentV2 := func(id string) []model.CommentDelivery {
			return decodeBody[commentReadV2](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/comments/"+id, nil, http.StatusOK)).Deliveries
		}
		sameReads(t, "GET /api/v2/comments/{id}", commentV2(hiddenMention), commentV2(missingMention), mentionReadShape)
		commentsListed := map[string][]model.CommentDelivery{}
		for _, read := range decodeBody[[]shapedComment](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+open+"/comments", nil, http.StatusOK)) {
			commentsListed[read.ID] = read.Deliveries
		}
		sameReads(t, "GET /api/v1/issues/{key}/comments", commentsListed[hiddenMention], commentsListed[missingMention], mentionReadShape)
		commentsListedV2 := map[string][]model.CommentDelivery{}
		for _, read := range decodeBody[page[shapedComment]](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/issues/"+open+"/comments", nil, http.StatusOK)).Items {
			commentsListedV2[read.ID] = read.Deliveries
		}
		sameReads(t, "GET /api/v2/issues/{key}/comments", commentsListedV2[hiddenMention], commentsListedV2[missingMention], mentionReadShape)
		for _, route := range []string{"/api/v1/comments/", "/api/v2/comments/"} {
			retry := func(id, session string) []model.CommentDelivery {
				answer := decodeBody[model.CommentDelivery](t, w.asOK(t, rlsOwner, http.MethodPost, route+id+"/deliveries",
					map[string]any{"target": "session:" + session, "delivery": "btw"}, http.StatusCreated))
				w.awaitWork(t)
				return []model.CommentDelivery{answer}
			}
			sameReads(t, "POST "+route+"{id}/deliveries", retry(hiddenMention, sendsHidden), retry(missingMention, sendsUnknown), mentionReadShape)
		}
		sameReads(t, "GET /api/v1/comments/{id} after its Retries", w.commentDeliveriesRead(t, rlsOwner, hiddenMention), w.commentDeliveriesRead(t, rlsOwner, missingMention), mentionReadShape)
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
		comment := w.mentionOn(t, rlsMember, rlsOpen, sendsHidden, "btw")
		message := w.messageTo(t, rlsMember, rlsOpen, sendsHidden)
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
			deref(read[0].Error) != noLiveSessionPrefix+" "+sendsHidden || read[0].SessionID != nil {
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
		comment := w.mentionOn(t, rlsOwner, rlsOpen, sendsHidden, "btw")
		steer := w.mentionOn(t, rlsOwner, rlsOpen, sendsHidden, "steer")
		message := w.messageTo(t, rlsOwner, rlsOpen, sendsHidden)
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
		sameReads(t, "the broadcast's Excluded", hidden.Excluded, missing.Excluded, exclusion)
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
		w.mentionOn(t, rlsMember, rlsOpen, sendsHidden, "btw")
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
			sameReads(t, "GET "+route+"{session_id}/answers", []map[string]any{answers(rlsMember, route, sendsHidden)},
				[]map[string]any{answers(rlsMember, route, sendsUnknown)}, shape)
		}
	})
}
