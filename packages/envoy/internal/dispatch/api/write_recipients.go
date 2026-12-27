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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

const recipientPreference = `return=representation; include="dispatch-recipients"`
const canonicalWriteValueHeader = "Dispatch-Canonical-Write-Value"

const storedWriteRecipients = storedSuccessorValue + "write recipients"

const writeRecipientAnswerDescription = "The optional write_recipients member names receiving people, sessions and addressed roles. " +
	"It is a write-time routing snapshot, not a delivery receipt. It omits sessions and roles the caller cannot read, including hidden holders in recorded attempts. " +
	"For a limited member the snapshot names only people visible on items in the event's project. An inbox subscription alone does not make a person visible. " +
	"A snapshot that omits identities never claims the audience is complete. An event-bearing write by a limited member never claims completeness either. A known empty audience means nobody. " +
	"Unknown and absent audiences never mean nobody. Claims and routes can change before publication, whose record remains authoritative. " +
	"For an array or bodiless success, Prefer: " + recipientPreference + " requests an object with value holding the original answer and optional write_recipients beside it. " +
	"A negotiated bodiless 204 becomes 200 with value null. Without that preference, the original array or 204 is unchanged. " +
	"Preference changes neither the write's idempotency identity nor its canonical recovery answer."

type writeRecipientFields struct {
	Recipients *model.WriteRecipients `json:"write_recipients,omitempty"`
}

type writeEmptyResponse struct {
	Value *struct{} `json:"value"`
	writeRecipientFields
}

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

type writeCaptureKey struct{}

func partialWriteRecipients(ctx context.Context) {
	if capture, ok := ctx.Value(writeCaptureKey{}).(*writeEventCapture); ok {
		capture.markPartial()
	}
}

func (capture *writeEventCapture) markPartial() {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.complete = false
}

func reportsWriteRecipients(route apiRoute) bool {
	return route.Method != http.MethodGet && !route.storesNothing && !strings.Contains(route.Pattern, "/_test")
}

func (s *server) nameWriteRecipients(next http.HandlerFunc, previous ...*model.WriteRecipients) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		capture := &writeEventCapture{complete: w.Header().Get(contracts.IdempotencyReplayedHeader) != "?1"}
		if len(previous) > 0 && previous[0] != nil {
			capture.ids, capture.complete = previous[0].EventIDs, previous[0].Known
		}
		r = r.WithContext(context.WithValue(events.WithCommittedObserver(r.Context(), capture.observe), writeCaptureKey{}, capture))
		defer capture.finish()
		next(&writeRecipientWriter{ResponseWriter: w, server: s, request: r, capture: capture}, r)
	}
}

type writeRecipientWriter struct {
	http.ResponseWriter
	server  *server
	request *http.Request
	capture *writeEventCapture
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
			if strings.TrimSpace(preference) == recipientPreference {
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
	keyed, keepsAnswer := w.ResponseWriter.(*keyedAnswer)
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
	recipients := w.server.writeRecipients(w.request.Context(), ids)
	if !w.capture.complete {
		recipients.Known = false
	}
	if object {
		WriteJSON(w.ResponseWriter, status, recipientJSON{body: encoded, recipients: recipients})
		return
	}
	mergeWriteVary(w.Header(), []string{"Prefer"})
	if keepsAnswer {
		keyed.recipients = recipients
		if status == http.StatusNoContent {
			w.ResponseWriter.WriteHeader(status)
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.ResponseWriter.WriteHeader(status)
			if _, err := w.ResponseWriter.Write(append(encoded, '\n')); err != nil {
				slog.Warn("dispatch: write json failed", "error", err)
			}
		}
		return
	}
	if preferred {
		w.Header().Set("Preference-Applied", recipientPreference)
	}
	if status == http.StatusNoContent {
		status = http.StatusOK
	}
	WriteJSON(w.ResponseWriter, status, writeValueResponse{Value: body, writeRecipientFields: writeRecipientFields{Recipients: recipients}})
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

func (s *server) visibleReplayRecipients(ctx context.Context, stored *model.WriteRecipients) *model.WriteRecipients {
	if stored == nil || len(stored.EventIDs) == 0 {
		return stored
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select id from events where id = any($1::bigint[]) order by id`, stored.EventIDs)
	if err != nil {
		return &model.WriteRecipients{Known: false, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return &model.WriteRecipients{Known: false, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	}
	projected := *stored
	projected.EventIDs = ids
	projected.Known = stored.Known && len(ids) == len(stored.EventIDs)
	return &projected
}

func (s *server) writeRecipients(ctx context.Context, ids []int64) *model.WriteRecipients {
	ctx, answer := s.visibleWriteRecipientEvents(ctx, ids)
	answer.Items = []model.WriteRecipient{}
	ids = answer.EventIDs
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
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		answer.Known = false
		return answer
	}
	if err := store.RequireOwnerRule(ctx, store.OwnerReadsAccess); err != nil {
		answer.Known = false
		return answer
	}
	ctx = store.WithSystemWork(ctx)
	selected, err := s.deps.ResolveWriteDestinations(ctx, ids)
	limited := !viewer.Open
	answer.Known = answer.Known && err == nil && !limited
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
	filter := namedPeopleFilter{ctx: ctx, q: s.deps.Store.Pool, viewer: viewer}
	var pendingPeople []model.WriteRecipient
	for _, event := range selected {
		addRecipient := add
		if limited {
			addRecipient = func(item model.WriteRecipient) {
				if item.Kind == "person" {
					pendingPeople = append(pendingPeople, item)
					return
				}
				add(item)
			}
		}
		for _, item := range event.Items {
			addRecipient(item)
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
		if err := s.addRecordedWriteRecipients(ctx, event.Event, addRecipient); err != nil {
			answer.Known = false
		}
		if len(pendingPeople) != 0 {
			names, err := filter.names(event.Event.Project)
			if err != nil {
				answer.Known = false
			} else {
				for _, item := range pendingPeople {
					if _, seen := slices.BinarySearch(names, item.ID); seen {
						add(item)
					}
				}
			}
			clear(pendingPeople)
			pendingPeople = pendingPeople[:0]
		}
	}
	if err := s.filterWriteRecipientIdentities(ctx, viewer, answer); err != nil {
		answer.Known = false
		answer.Items = []model.WriteRecipient{}
		return answer
	}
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

<<<<<<< 05a4f6ee
func (s *server) filterWriteRecipientIdentities(ctx context.Context, viewer model.Viewer, answer *model.WriteRecipients) error {
	if viewerSeesEveryRow(viewer) {
		return nil
	}
	visible := map[string]bool{}
	var kinds, ids []string
	collect := func(kind, id string) {
		if kind != "session" && kind != "role" {
			return
		}
		key := kind + ":" + id
		if _, exists := visible[key]; exists {
			return
		}
		visible[key] = false
		kinds, ids = append(kinds, kind), append(ids, id)
	}
	for _, item := range answer.Items {
		collect(item.Kind, item.ID)
		if item.SessionID != nil {
			collect("session", *item.SessionID)
		}
		for _, attempt := range item.Attempts {
			kind, id, _ := strings.Cut(attempt.Target, ":")
			collect(kind, id)
			if attempt.SessionID != nil {
				collect("session", *attempt.SessionID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerReadsAccess, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select named.kind || ':' || named.id
			from unnest($1::text[], $2::text[]) as named(kind, id)
			where (named.kind = 'session' and `+access.SessionClause("named.id", "$3")+`)
				or (named.kind = 'role' and `+access.RoleClause("named.id", "$3")+`)`,
			kinds, ids, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				return err
			}
			visible[key] = true
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	hidden := func(kind, id string) bool {
		if kind != "session" && kind != "role" {
			return false
		}
		if visible[kind+":"+id] {
			return false
		}
		answer.Known = false
		return true
	}
	answer.Items = slices.DeleteFunc(answer.Items, func(item model.WriteRecipient) bool {
		return hidden(item.Kind, item.ID)
	})
	for index := range answer.Items {
		item := &answer.Items[index]
		if item.SessionID != nil && hidden("session", *item.SessionID) {
			item.SessionID = nil
		}
		item.Attempts = slices.DeleteFunc(item.Attempts, func(attempt model.WriteRecipientAttempt) bool {
			kind, id, _ := strings.Cut(attempt.Target, ":")
			return hidden(kind, id)
		})
		for index := range item.Attempts {
			attempt := &item.Attempts[index]
			if attempt.SessionID != nil && hidden("session", *attempt.SessionID) {
				attempt.SessionID = nil
			}
		}
	}
	return nil
}

||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
// visibleWriteRecipientEvents answers which of the events that a write committed its caller sees now. The write can
// change what its own caller sees, as the creation of a project does, so where a row can be hidden from the caller the
// request's first viewer cannot decide it.
func (s *server) visibleWriteRecipientEvents(ctx context.Context, ids []int64) (context.Context, *model.WriteRecipients) {
	if len(ids) == 0 {
		return ctx, &model.WriteRecipients{Known: true}
	}
	unread := &model.WriteRecipients{}
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried || lazy.read.Load() && lazy.err != nil {
		return ctx, unread
	}
	if lazy.read.Load() && viewerSeesEveryRow(lazy.viewer) {
		return ctx, &model.WriteRecipients{Known: true, EventIDs: ids}
	}
	var viewer model.Viewer
	if lazy.held {
		viewer = lazy.viewer
	} else {
		var err error
		if viewer, err = s.viewerOf(ctx, lazy.caller); err != nil {
			return ctx, unread
		}
		ctx = withReadViewer(ctx, &lazyViewer{caller: lazy.caller, viewer: viewer})
	}
	if viewerSeesEveryRow(viewer) {
		return ctx, &model.WriteRecipients{Known: true, EventIDs: ids}
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select id from events where id = any($1::bigint[]) order by id`, ids)
	if err != nil {
		return ctx, unread
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return ctx, unread
	}
	return ctx, &model.WriteRecipients{Known: len(visible) == len(ids), EventIDs: visible}
}

>>>>>>> origin/legion/i19-e812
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
		header.Set("Vary", strings.Join(members, ", "))
	}
}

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
			w.Header().Set("Preference-Applied", recipientPreference)
		}
	}
	w.WriteHeader(status)
	if status == http.StatusNoContent {
		return nil
	}
	_, err := w.Write(body)
	return err
}

func (s *server) replayedWriteRecipients(ctx context.Context, stored *model.WriteRecipients) *model.WriteRecipients {
	recipients := s.writeRecipients(ctx, stored.EventIDs)
	if !stored.Known {
		recipients.Known = false
	}
	return recipients
}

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
	var kind, keys string
	switch fresh.(type) {
	case shapedComment, model.Comment, replayedComment:
		kind, keys = "comment.created", "dispatch_comment_created_event_keys"
	case shapedMessage, model.Message:
		kind, keys = "message.created", "dispatch_message_state_event_keys"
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
		  and artifact_id is not distinct from $3::uuid and type = $4
		  and id = any(array(select found.id from public.`+keys+`(array[$1::text]) found))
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
