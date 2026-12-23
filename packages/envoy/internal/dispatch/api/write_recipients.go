package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

const RecipientPreference = `return=representation; include="dispatch-recipients"`
const canonicalWriteValueHeader = "Dispatch-Canonical-Write-Value"

// The space-bearing prefix is stripped by deployed readers before they copy stored headers.
const storedWriteRecipients = storedSuccessorValue + "write recipients"

const WriteRecipientAnswerDescription = "The optional write_recipients member names receiving people, sessions and addressed roles. " +
	"It is a write-time routing snapshot, not a delivery receipt. A known empty audience means nobody. " +
	"Unknown and absent audiences never mean nobody. Claims and routes can change before publication, whose record remains authoritative. " +
	"For an array or bodiless success, Prefer: " + RecipientPreference + " requests an object with value holding the original answer and optional write_recipients beside it. " +
	"A negotiated bodiless 204 becomes 200 with value null. Without that preference, the original array or 204 is unchanged. " +
	"Preference changes neither the write's idempotency identity nor its canonical recovery answer."

// Broadcast responses already use recipients for their delivery-copy array.
type writeRecipientFields struct {
	Recipients *model.WriteRecipients `json:"write_recipients,omitempty"`
}

type writeEmptyResponse struct {
	Value *struct{} `json:"value"`
	writeRecipientFields
}

// writeValueResponse is negotiated only for writes whose original answer is not an object.
// Keeping the canonical form independent of Prefer lets one key serve either client version.
type writeValueResponse struct {
	Value any `json:"value"`
	writeRecipientFields
}

type writeEventCapture struct {
	mu       sync.Mutex
	ids      []int64
	closed   bool
	complete bool
}

func (capture *writeEventCapture) observe(id int64) {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if capture.closed {
		return
	}
	if !slices.Contains(capture.ids, id) {
		capture.ids = append(capture.ids, id)
	}
}

func (capture *writeEventCapture) finish() []int64 {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.closed = true
	return capture.ids
}

// writeCaptureKey is the context key under which nameWriteRecipients keeps its request's capture,
// so the write it wraps can say the capture misses events (partialWriteRecipients).
type writeCaptureKey struct{}

// partialWriteRecipients marks the audience the write of ctx's request names as unknown: the events
// this request observes name only some of the people and sessions the write reaches, since an
// earlier attempt committed some of them (a resumed status change), a step that runs after the
// answer appends them (a new deploy's fan-out, a Rewrite's run), or the write reaches a session
// with no event at all (a Define's side question, a stop of a session's turn). A context that
// carries no capture (nameWriteRecipients) is left as it is.
func partialWriteRecipients(ctx context.Context) {
	if capture, ok := ctx.Value(writeCaptureKey{}).(*writeEventCapture); ok {
		capture.markPartial()
	}
}

// markPartial marks the audience the capture names as unknown (partialWriteRecipients), under the
// capture's lock.
func (capture *writeEventCapture) markPartial() {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.complete = false
}

// reportsWriteRecipients is whether route's answer names who its write reaches: every route but a
// GET, a test hook and a computation that stores nothing (apiRoute.storesNothing). The handler
// chain (routeHandler) and its OpenAPI answer (openAPIEmitter.responses) each ask it, so the
// answers and the documents agree.
func reportsWriteRecipients(route apiRoute) bool {
	return route.Method != http.MethodGet && !route.storesNothing && !strings.Contains(route.Pattern, "/_test")
}

func (s *server) nameWriteRecipients(next http.HandlerFunc, previous ...*model.WriteRecipients) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		capture := &writeEventCapture{complete: w.Header().Get(contracts.IdempotencyReplayedHeader) != "?1"}
		if len(previous) > 0 && previous[0] != nil {
			// A replay names the audience from the events its first answer named, and an audience
			// that answer called unknown stays unknown: those events are not all the write reached
			// its audience through (partialWriteRecipients).
			capture.ids, capture.complete = previous[0].EventIDs, previous[0].Known
		}
		r = r.WithContext(context.WithValue(events.WithCommittedObserver(r.Context(), capture.observe), writeCaptureKey{}, capture))
		defer capture.finish()
		writer := &writeRecipientWriter{ResponseWriter: w, server: s, request: r, capture: capture}
		next(writer, r)
		writer.answerNamed()
	}
}

type writeRecipientWriter struct {
	http.ResponseWriter
	server  *server
	request *http.Request
	capture *writeEventCapture
	// named is the success answer that names its write's recipients, held from writeJSON until
	// the handler has returned (answerNamed).
	named *namedAnswer
}

// namedAnswer is a success answer writeJSON holds for answerNamed: the handler's status, its body
// as encoded when the handler answered, and the events the answer names and whether they are all
// the write reached, as they stood then. A handler that changes what it answered with before it
// returns changes none of them.
type namedAnswer struct {
	status            int
	encoded           []byte
	ids               []int64
	complete          bool
	object, preferred bool
}

func (w *writeRecipientWriter) WriteHeader(status int) {
	if status == http.StatusNoContent {
		w.writeJSON(status, nil)
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the writer this one
// names recipients for, so a handler's flush reaches the connection and a request its client
// closed is logged as one.
func (w *writeRecipientWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func wantsWriteRecipients(r *http.Request) bool {
	for _, value := range r.Header.Values("Prefer") {
		for _, preference := range strings.Split(value, ",") {
			if strings.TrimSpace(preference) == RecipientPreference {
				return true
			}
		}
	}
	return false
}

func (w *writeRecipientWriter) writeJSON(status int, body any) {
	if status < 200 || status >= 300 {
		WriteJSON(w.ResponseWriter, status, body)
		return
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		w.server.writeHandlerError(w.ResponseWriter, w.request, err)
		return
	}
	ids := w.capture.finish()
	if w.Header().Get(contracts.IdempotencyReplayedHeader) == "?1" {
		var hydrated struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		if json.Unmarshal(encoded, &hydrated) == nil && hydrated.Recipients != nil {
			WriteJSON(w.ResponseWriter, status, body)
			return
		}
	}
	object := len(encoded) > 0 && encoded[0] == '{'
	_, keepsAnswer := w.ResponseWriter.(*keyedAnswer)
	preferred := wantsWriteRecipients(w.request)
	if !object && !keepsAnswer && !preferred {
		mergeWriteVary(w.Header(), []string{"Prefer"})
		if status == http.StatusNoContent {
			w.ResponseWriter.WriteHeader(status)
		} else {
			WriteJSON(w.ResponseWriter, status, body)
		}
		return
	}
	w.named = &namedAnswer{status: status, encoded: encoded, ids: ids, complete: w.capture.complete, object: object, preferred: preferred}
}

// answerNamed writes the success answer writeJSON held, with the audience of the events it named.
// nameWriteRecipients calls it once the handler has returned, because reading that audience asks
// the Envoy listener (writeRecipients), and a handler can write its answer while a transaction of
// its own is still open: the read runs after every transaction the handler opened has ended.
func (w *writeRecipientWriter) answerNamed() {
	answer := w.named
	if answer == nil {
		return
	}
	w.named = nil
	recipients := w.server.writeRecipients(w.request.Context(), answer.ids)
	if !answer.complete {
		recipients.Known = false
	}
	if answer.object {
		WriteJSON(w.ResponseWriter, answer.status, recipientJSON{body: answer.encoded, recipients: recipients})
		return
	}
	mergeWriteVary(w.Header(), []string{"Prefer"})
	// An answer a keyedAnswer holds - every write attempt's, and a keyed request's - keeps its
	// canonical value, and the recipients beside it, which deliverWriteAnswer negotiates once the
	// answer is chosen.
	if keyed, keepsAnswer := w.ResponseWriter.(*keyedAnswer); keepsAnswer {
		keyed.recipients = recipients
		if answer.status == http.StatusNoContent {
			w.ResponseWriter.WriteHeader(answer.status)
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.ResponseWriter.WriteHeader(answer.status)
			if _, err := w.ResponseWriter.Write(append(answer.encoded, '\n')); err != nil {
				slog.Warn("dispatch: write json failed", "error", err)
			}
		}
		return
	}
	if answer.preferred {
		w.Header().Set("Preference-Applied", RecipientPreference)
	}
	status := answer.status
	if status == http.StatusNoContent {
		status = http.StatusOK
	}
	WriteJSON(w.ResponseWriter, status, writeValueResponse{Value: json.RawMessage(answer.encoded), writeRecipientFields: writeRecipientFields{Recipients: recipients}})
}

type recipientJSON struct {
	body       json.RawMessage
	recipients *model.WriteRecipients
}

func (answer recipientJSON) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(answer.recipients)
	if err != nil {
		return nil, err
	}
	key := `"write_recipients":`
	if len(answer.body) > 2 {
		key = "," + key
	}
	return slices.Concat(answer.body[:len(answer.body)-1], []byte(key), encoded, []byte("}")), nil
}

func (s *server) writeRecipients(ctx context.Context, ids []int64) *model.WriteRecipients {
	answer := &model.WriteRecipients{Known: true, Items: []model.WriteRecipient{}, EventIDs: ids}
	if answer.EventIDs == nil {
		answer.EventIDs = []int64{}
	}
	if len(ids) == 0 {
		return answer
	}
	if s.deps.ResolveWriteDestinations == nil {
		answer.Known = false
		return answer
	}
	selected, err := s.deps.ResolveWriteDestinations(ctx, ids)
	answer.Known = err == nil
	seen := map[string]int{}
	add := func(item model.WriteRecipient) {
		for _, attempt := range item.Attempts {
			if item.Kind == "role" && attempt.SessionID == nil && !attempt.Kept {
				answer.Known = false
			}
		}
		key := item.Kind + ":" + item.ID
		if index, exists := seen[key]; exists {
			answer.Items[index].Attempts = mergeWriteRecipientAttempts(answer.Items[index].Attempts, item.Attempts)
			return
		}
		seen[key] = len(answer.Items)
		answer.Items = append(answer.Items, item)
	}
	for _, event := range selected {
		for _, item := range event.Items {
			add(item)
		}
		for _, subject := range event.Subjects {
			if s.deps.Envoy == nil {
				answer.Known = false
				continue
			}
			interests, err := s.deps.Envoy.ListInterests(ctx, subject)
			if err != nil {
				answer.Known = false
				continue
			}
			for _, interest := range interests {
				if event.Event.Actor.Kind == "session" && interest.SessionID == event.Event.Actor.ID {
					continue
				}
				if slices.ContainsFunc(interest.Topics, func(topic string) bool {
					return topicMatchesSubject(topic, subject)
				}) {
					add(model.WriteRecipient{Kind: "session", ID: interest.SessionID, State: "subscribed"})
				}
			}
		}
		if err := s.addRecordedWriteRecipients(ctx, event.Event, add); err != nil {
			answer.Known = false
		}
	}
	// A session reached both through a role and its own subscription is named once. The
	// addressed role keeps its holder information, so it does not need a second session row.
	holders := map[string]int{}
	for index, item := range answer.Items {
		if item.Kind != "role" {
			continue
		}
		if item.SessionID != nil && item.State != "skipped" {
			holders[*item.SessionID] = index
		}
		for _, attempt := range item.Attempts {
			if attempt.SessionID != nil {
				holders[*attempt.SessionID] = index
			}
		}
	}
	for _, item := range answer.Items {
		if item.Kind != "session" {
			continue
		}
		if index, found := holders[item.ID]; found {
			role := &answer.Items[index]
			role.Attempts = mergeWriteRecipientAttempts(role.Attempts, item.Attempts)
			if role.State == "attempted" && (item.State == "routed" || item.State == "subscribed") {
				role.State = item.State
			}
		}
	}
	answer.Items = slices.DeleteFunc(answer.Items, func(item model.WriteRecipient) bool {
		_, held := holders[item.ID]
		return item.Kind == "session" && held
	})
	return answer
}

var inboxRecipientPersonQuery = `select ` + inboxsql.AskedOfPersonExpression + ` from asks a` + inboxsql.AskedOfPersonJoins + `
	where a.id = $1 and ` + inboxsql.InboxOpenAsk

var inboxRecipientVisibleQuery = `select exists (select 1 from asks a` + inboxsql.AskedOfPersonJoins + `
	where a.id = $2 and ` + inboxsql.InboxListedAsks("$1", "$3") + ` and ` + inboxsql.AskedOfPersonExpression + ` = $4)`

func (s *server) addRecordedWriteRecipients(ctx context.Context, event model.Event, add func(model.WriteRecipient)) error {
	payload, _ := event.Payload.(map[string]any)
	id, _ := payload["id"].(string)
	if (event.Type == "comment.created" && id != "") || event.Type == "comment.delivery" {
		commentID, filter := id, ""
		args := []any{id}
		if event.Type == "comment.delivery" {
			commentID, _ = payload["comment_id"].(string)
			target, _ := payload["target"].(string)
			attempt, _ := payload["attempt"].(float64)
			if commentID == "" || target == "" || attempt == 0 {
				return errors.New("comment delivery event has no attempt identity")
			}
			filter, args = " and target = $2 and attempt = $3", []any{commentID, target, int(attempt)}
		}
		rows, err := s.deps.Store.Pool.Query(ctx, `select target, session_id, state, attempt, delivery from comment_deliveries where comment_id = $1`+filter+` order by target, attempt`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			attempt := model.WriteRecipientAttempt{ItemID: commentID}
			if err := rows.Scan(&attempt.Target, &attempt.SessionID, &attempt.State, &attempt.Attempt, &attempt.Delivery); err != nil {
				rows.Close()
				return err
			}
			attempt.Kept = attempt.State == "queued"
			recipient := model.WriteRecipient{Kind: "session", ID: strings.TrimPrefix(attempt.Target, "session:"), State: "attempted", Attempts: []model.WriteRecipientAttempt{attempt}}
			if role, ok := strings.CutPrefix(attempt.Target, "role:"); ok {
				recipient.Kind, recipient.ID, recipient.SessionID = "role", role, attempt.SessionID
			}
			add(recipient)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if (event.Type == "message.created" && id != "") || event.Type == "message.delivery" {
		messageID, filter := id, ""
		args := []any{id}
		if event.Type == "message.delivery" {
			messageID, _ = payload["message_id"].(string)
			attempt, _ := payload["attempt"].(float64)
			if messageID == "" || attempt == 0 {
				return errors.New("message delivery event has no attempt identity")
			}
			filter, args = " and d.attempt = $2", []any{messageID, int(attempt)}
		}
		rows, err := s.deps.Store.Pool.Query(ctx, `select coalesce(m.target, ''), d.session_id, d.state, d.attempt, d.delivery from messages m join message_deliveries d on d.message_id = m.id where m.id = $1`+filter+` order by d.attempt`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			attempt := model.WriteRecipientAttempt{ItemID: messageID}
			var session string
			if err := rows.Scan(&attempt.Target, &session, &attempt.State, &attempt.Attempt, &attempt.Delivery); err != nil {
				rows.Close()
				return err
			}
			if session != "" {
				attempt.SessionID = new(session)
			}
			attempt.Kept = attempt.State == "queued"
			recipient := model.WriteRecipient{Kind: "session", ID: strings.TrimPrefix(attempt.Target, "session:"), State: "attempted", Attempts: []model.WriteRecipientAttempt{attempt}}
			if role, ok := strings.CutPrefix(attempt.Target, "role:"); ok {
				recipient.Kind, recipient.ID, recipient.SessionID = "role", role, attempt.SessionID
			}
			add(recipient)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if err := s.addHumanWriteRecipients(ctx, event, payload, add); err != nil {
		return err
	}
	askID := ""
	if strings.HasPrefix(event.Type, "ask.") {
		askID = id
	} else {
		askID, _ = payload["ask_id"].(string)
	}
	if askID == "" {
		return nil
	}
	pool := s.deps.Store.Pool
	var person *string
	err := pool.QueryRow(ctx, inboxRecipientPersonQuery, askID).Scan(&person)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if person == nil {
		return nil
	}
	viewer, err := access.RecordedViewer(ctx, pool, model.Actor{Kind: "user", ID: *person})
	if err != nil {
		return err
	}
	var visible bool
	if err := pool.QueryRow(ctx, inboxRecipientVisibleQuery,
		"", askID, access.VisibilityArgument(viewer), *person).Scan(&visible); err != nil {
		return err
	}
	if visible {
		add(model.WriteRecipient{Kind: "person", ID: *person, State: "inbox"})
	}
	return nil
}

func takeStoredWriteRecipients(headers http.Header) *model.WriteRecipients {
	values := headers[storedWriteRecipients]
	delete(headers, storedWriteRecipients)
	var recipients *model.WriteRecipients
	if len(values) == 1 {
		_ = json.Unmarshal([]byte(values[0]), &recipients)
	}
	return recipients
}

// mergeWriteVary adds the members of lines to header's Vary, each once whatever its case, and
// keeps every member header already names: the layers outside a write's answer
// (compressAnswers, varyOnDisplayTrees) named on the client's header what every answer's body
// depends on. Each member goes on a Vary line of its own.
func mergeWriteVary(header http.Header, lines []string) {
	var members []string
	for _, group := range [2][]string{header.Values("Vary"), lines} {
		for _, line := range group {
			for member := range strings.SplitSeq(line, ",") {
				member = strings.TrimSpace(member)
				if member != "" && !slices.ContainsFunc(members, func(existing string) bool {
					return strings.EqualFold(existing, member)
				}) {
					members = append(members, member)
				}
			}
		}
	}
	if len(members) > 0 {
		header["Vary"] = members
	}
}

// deliverWriteAnswer applies representation negotiation after the keyed layer stored its
// canonical answer. Prefer is not part of a write's identity or recovery point. The answer's
// headers go on the client's with its Vary merged into the client's (mergeWriteVary), so the Vary
// values the layers outside the answer named stay.
func deliverWriteAnswer(w http.ResponseWriter, r *http.Request, status int, headers http.Header, body []byte, recipients *model.WriteRecipients) error {
	for key, values := range headers {
		switch {
		case strings.EqualFold(key, canonicalWriteValueHeader), key == storedWriteRecipients:
		case strings.EqualFold(key, "Vary"):
			mergeWriteVary(w.Header(), values)
		default:
			w.Header()[key] = values
		}
	}
	w.Header().Del(canonicalWriteValueHeader)
	nonObject := status >= 200 && status < 300 &&
		(status == http.StatusNoContent || recipients != nil || bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")))
	if nonObject {
		mergeWriteVary(w.Header(), []string{"Prefer"})
		w.Header().Del("Preference-Applied")
		if wantsWriteRecipients(r) {
			if recipients == nil {
				recipients = &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}
			}
			value := json.RawMessage(body)
			if status == http.StatusNoContent {
				status, value = http.StatusOK, json.RawMessage("null")
			}
			encoded, err := json.Marshal(writeValueResponse{Value: value, writeRecipientFields: writeRecipientFields{Recipients: recipients}})
			if err != nil {
				return err
			}
			body = append(encoded, '\n')
			w.Header().Set("Content-Type", "application/json")
			w.Header().Del("Content-Length")
			w.Header().Set("Preference-Applied", RecipientPreference)
		}
	}
	w.WriteHeader(status)
	if status == http.StatusNoContent {
		return nil
	}
	_, err := w.Write(body)
	return err
}

// copyAnswerHeaders puts an answer's headers on the client's. Each header but Vary replaces the
// client's, and Vary is merged into the client's (mergeWriteVary), so none of the values the
// layers outside the answer named is replaced.
func copyAnswerHeaders(client, answer http.Header) {
	for key, values := range answer {
		if strings.EqualFold(key, "Vary") {
			mergeWriteVary(client, values)
		} else {
			client[key] = values
		}
	}
}

// refreshWriteRecipients is body, a kept answer, with the value of its write_recipients member read
// again (replayedWriteRecipients), and every other byte as the key kept it, its members' order and
// its last newline among them: a replay whose audience has not moved since is its first answer
// byte for byte. A body whose top level holds no such member, or holds null there, is answered as
// it is.
func (s *server) refreshWriteRecipients(ctx context.Context, body []byte) []byte {
	start, end, found := topLevelMember(body, "write_recipients")
	if !found {
		return body
	}
	var stored *model.WriteRecipients
	if json.Unmarshal(body[start:end], &stored) != nil || stored == nil {
		return body
	}
	fresh, err := json.Marshal(s.replayedWriteRecipients(ctx, stored))
	if err != nil {
		return body
	}
	return slices.Concat(body[:start], fresh, body[end:])
}

// replayedWriteRecipients is the audience a replay of an answer answers, where that answer stored
// the audience stored: read again from the event ids stored names against the routing as it stands
// now (writeRecipients), and unknown where stored called it unknown, since those ids need not name
// every event the write reaches its audience through (partialWriteRecipients). Every replay that
// reads a stored audience again reads it here: a kept answer's (refreshWriteRecipients) and a
// recovered create's (writeRefreshed). A replay that runs the write again seeds its capture with
// the stored audience instead, since it can observe more events (nameWriteRecipients).
func (s *server) replayedWriteRecipients(ctx context.Context, stored *model.WriteRecipients) *model.WriteRecipients {
	recipients := s.writeRecipients(ctx, stored.EventIDs)
	if !stored.Known {
		recipients.Known = false
	}
	return recipients
}

// topLevelMember is where the value of the member name of body, one JSON object, lies:
// body[start:end], and found false where body is no object or holds no such member at its top
// level.
func topLevelMember(body []byte, name string) (start, end int, found bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return 0, 0, false
	}
	var value json.RawMessage
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil || decoder.Decode(&value) != nil {
			return 0, 0, false
		}
		if key == name {
			offset := int(decoder.InputOffset())
			return offset - len(value), offset, true
		}
	}
	return 0, 0, false
}

func (s *server) recoveredPostRecipients(ctx context.Context, fresh any, current map[string]json.RawMessage) *model.WriteRecipients {
	kind := ""
	switch fresh.(type) {
	case shapedComment, model.Comment:
		kind = "comment.created"
	case shapedMessage, model.Message:
		kind = "message.created"
	default:
		return nil
	}
	var id string
	var issue, artifact *string
	_ = json.Unmarshal(current["id"], &id)
	_ = json.Unmarshal(current["issue_key"], &issue)
	_ = json.Unmarshal(current["artifact_id"], &artifact)
	var eventID int64
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select id from events where issue_key is not distinct from $2
		  and artifact_id is not distinct from $3::uuid and type = $4 and payload->>'id' = $1
		order by id desc limit 1
	`, id, issue, artifact, kind).Scan(&eventID)
	if err != nil {
		return &model.WriteRecipients{Known: false, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	}
	return s.writeRecipients(ctx, []int64{eventID})
}

func (s *server) addHumanWriteRecipients(ctx context.Context, event model.Event, payload map[string]any, add func(model.WriteRecipient)) error {
	id, _ := payload["id"].(string)
	if id == "" {
		return nil
	}
	comment := model.Comment{ID: id}
	if ask, _ := payload["ask_id"].(string); ask != "" {
		comment.AskID = &ask
	}
	if reply, _ := payload["reply_to"].(string); reply != "" {
		comment.ReplyTo = &reply
	}
	thread := commentThread(comment)
	message := event.Type == "message.created" || event.Type == "message.answered"
	if event.Type == "comment.created" || event.Type == "comment.answered" || event.Type == "ask.answered" || message {
		writer := ""
		if event.Actor.Kind == "user" {
			writer = model.CanonicalLogin(event.Actor.ID)
		}
		if event.Type == "ask.answered" {
			if answer, ok := payload["answer"].(map[string]any); ok {
				if user, _ := answer["user"].(string); user != "" {
					writer = model.CanonicalLogin(user)
				}
			}
		}
		prefix, threadID := "", "$1::uuid"
		if message {
			prefix, threadID, thread = messageThreadCTE, "(select id from thread where in_reply_to is null)", id
		}
		// The Inbox retains a thread until dismissal. Its latest reply can change before this
		// snapshot, so matching only this event's timestamp would lose a receiving person.
		rows, err := s.deps.Store.Pool.Query(ctx, prefix+`
			select u.login
			from user_threads u
			join projects project on project.key = u.project_key
			left join people person on person.email = u.login
			where u.thread_id = `+threadID+` and u.replied_at is not null
			  and u.login <> $2 and u.dismissed_at is null
			  and `+accessrule.PersonSeesProjectSQL("u.login", "person.member_kind", "project")+`
			order by u.login
		`, thread, writer)
		if err != nil {
			return err
		}
		for rows.Next() {
			var login string
			if err := rows.Scan(&login); err != nil {
				rows.Close()
				return err
			}
			add(model.WriteRecipient{Kind: "person", ID: login, State: "inbox"})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if event.IssueKey == nil && event.Actor.Kind == "session" && message {
		rootFilter := strings.NewReplacer("$1", "lower(root.author->>'id')", "$3", "null").Replace(inboxsql.MyAgentRootFilter("root"))
		rows, err := s.deps.Store.Pool.Query(ctx, messageThreadCTE+`
			select lower(root.author->>'id') from messages root join thread on thread.id = root.id
			where `+rootFilter+`
		`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var login string
			if err := rows.Scan(&login); err != nil {
				rows.Close()
				return err
			}
			add(model.WriteRecipient{Kind: "person", ID: login, State: "inbox"})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func mergeWriteRecipientAttempts(existing, incoming []model.WriteRecipientAttempt) []model.WriteRecipientAttempt {
	for _, next := range incoming {
		index := slices.IndexFunc(existing, func(prior model.WriteRecipientAttempt) bool {
			return prior.ItemID == next.ItemID && prior.Target == next.Target && prior.Attempt == next.Attempt
		})
		if index >= 0 {
			existing[index] = next
		} else {
			existing = append(existing, next)
		}
	}
	return existing
}
