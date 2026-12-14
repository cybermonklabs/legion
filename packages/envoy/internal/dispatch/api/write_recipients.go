package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const recipientPreference = `return=representation; include="dispatch-recipients"`
const canonicalWriteValueHeader = "Dispatch-Canonical-Write-Value"

// The space-bearing prefix is stripped by deployed readers before they copy stored headers.
const storedWriteRecipients = storedSuccessorValue + "write recipients"

const writeRecipientAnswerDescription = "The optional write_recipients member names receiving people, sessions and addressed roles. " +
	"It is a write-time routing snapshot, not a delivery receipt. A known empty audience means nobody. " +
	"Unknown and absent audiences never mean nobody. Claims and routes can change before publication, whose record remains authoritative. " +
	"Recipients the requesting viewer cannot see are omitted from every field; an omission that makes the audience incomplete sets known to false. " +
	"event_ids keeps only the events the requesting viewer may read, and a recipient reached only through events that viewer may not read is left out with known false. " +
	"For an array or bodiless success, Prefer: " + recipientPreference + " requests an object with value holding the original answer and optional write_recipients beside it. " +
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

// markPartial marks the audience the capture names as unknown (partialWriteRecipients). It takes
// the capture's lock in a method of the capture's own type, so the mention sender's lock-site guard
// (TestTheLockSiteListNamesTheSendersLocks), which reads the package with each import a stub, can
// read the type of the value whose mu it selects.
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
			w.server.maskWriteRecipients(w.request.Context(), hydrated.Recipients)
			WriteJSON(w.ResponseWriter, status, recipientJSON{body: encoded, source: body, recipients: hydrated.Recipients, replacing: true})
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
	// The key keeps the write's own record, and its reader is answered that record masked
	// (writeKept), so a replay reads the audience again from every event the write made.
	record, origins := w.server.writeRecipients(w.request.Context(), ids)
	if !w.capture.complete {
		record.Known = false
	}
	shown, masked := w.server.shownWriteRecipients(w.request.Context(), record, origins)
	if object {
		w.writeKept(status, recipientJSON{body: encoded, source: body, recipients: record},
			recipientJSON{body: encoded, source: body, recipients: shown}, masked)
		return
	}
	mergeWriteVary(w.Header(), []string{"Prefer"})
	if keepsAnswer {
		keyed.recipients, keyed.shownRecipients = record, shown
		if status == http.StatusNoContent {
			w.ResponseWriter.WriteHeader(status)
		} else {
			WriteJSON(w.ResponseWriter, status, body)
		}
		return
	}
	if preferred {
		w.Header().Set("Preference-Applied", recipientPreference)
	}
	if status == http.StatusNoContent {
		status = http.StatusOK
	}
	w.writeKept(status, writeValueResponse{Value: body, writeRecipientFields: writeRecipientFields{Recipients: record}},
		writeValueResponse{Value: body, writeRecipientFields: writeRecipientFields{Recipients: shown}}, masked)
}

// writeKept writes shown, the answer its reader may read. Where masked says the mask changed the
// audience and the key keeps the answer (keyedAnswer), the key keeps kept, the same answer with the
// write's own record (writeRecipients), and its reader is sent shown (keyedAnswer.writeReduced), so
// a replay reads that audience again from every event the write made and masks it for its own
// reader (replayedWriteRecipients). Any other answer is written, and kept, as WriteJSON writes it.
func (w *writeRecipientWriter) writeKept(status int, kept, shown any, masked bool) {
	keyed := keyedAnswerOf(w.ResponseWriter)
	if !masked || keyed == nil {
		WriteJSON(w.ResponseWriter, status, shown)
		return
	}
	delivered := shown
	if sight := keyed.keyedSight(); sight != nil {
		reduced, _, err := sight.mask(shown)
		if err != nil {
			w.server.writeHandlerError(w.ResponseWriter, w.request, fmt.Errorf("read which sessions the answer's reader sees: %w", err))
			return
		}
		delivered = reduced
	}
	w.ResponseWriter.Header().Set("Content-Type", "application/json")
	w.ResponseWriter.WriteHeader(status)
	if err := keyed.writeReduced(kept, delivered); err != nil {
		slog.Warn("dispatch: write reduced json failed", "error", err)
	}
}

type recipientJSON struct {
	body       json.RawMessage
	source     any
	recipients *model.WriteRecipients
	replacing  bool
}

func (answer recipientJSON) MarshalJSON() ([]byte, error) {
	if answer.body == nil {
		var err error
		answer.body, err = json.Marshal(answer.source)
		if err != nil {
			return nil, err
		}
	}
	encoded, err := json.Marshal(answer.recipients)
	if err != nil {
		return nil, err
	}
	if answer.replacing {
		if start, end, found := topLevelMember(answer.body, "write_recipients"); found {
			return slices.Concat(answer.body[:start], encoded, answer.body[end:]), nil
		}
	}
	key := `"write_recipients":`
	if len(answer.body) > 2 {
		key = "," + key
	}
	return slices.Concat(answer.body[:len(answer.body)-1], []byte(key), encoded, []byte("}")), nil
}

// writeOrigin is an item of a write's audience as one event of the write supplied it, before it is
// merged with what the write's other events supplied (foldWriteRecipients).
type writeOrigin struct {
	event int64
	item  model.WriteRecipient
}

// writeOrigins is every item each event of a write supplied, in the order writeRecipients added
// them. Folded whole they are the write's own record; the mask folds again only those of the events
// its reader may read (maskWriteAudience), so an item it keeps holds nothing an event its reader
// may not read supplied. They are read for each request and never kept, since every replay reads
// the audience again from the kept event ids (replayedWriteRecipients).
type writeOrigins []writeOrigin

// writeRecipientKey is the key that names item once in an audience: its kind and its id.
func writeRecipientKey(item model.WriteRecipient) string { return item.Kind + ":" + item.ID }

// writeRecipients is the record of the write that made the events ids: every recipient each event
// reaches by routing as it stands now, unmasked, known false only where that routing could not be
// read whole, and ids whole, with what each event supplied (writeOrigins). The key keeps it
// (writeKept), and every exit masks it for its own reader (maskedWriteRecipients,
// shownWriteRecipients).
func (s *server) writeRecipients(ctx context.Context, ids []int64) (*model.WriteRecipients, writeOrigins) {
	answer := &model.WriteRecipients{Known: true, Items: []model.WriteRecipient{}, EventIDs: ids}
	if answer.EventIDs == nil {
		answer.EventIDs = []int64{}
	}
	if len(ids) == 0 {
		return answer, nil
	}
	if s.deps.ResolveWriteDestinations == nil {
		answer.Known = false
		return answer, nil
	}
	selected, err := s.deps.ResolveWriteDestinations(ctx, s.deps.System, ids)
	answer.Known = err == nil
	var origins writeOrigins
	addFrom := func(event int64, item model.WriteRecipient) {
		for _, attempt := range item.Attempts {
			if item.Kind == "role" && attempt.SessionID == nil && !attempt.Kept {
				answer.Known = false
			}
		}
		origins = append(origins, writeOrigin{event: event, item: item})
	}
	for _, event := range selected {
		add := func(item model.WriteRecipient) { addFrom(event.Event.ID, item) }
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
	answer.Items = foldWriteRecipients(origins, nil)
	return answer, origins
}

// foldWriteRecipients is the audience that the origins whose event keep keeps name (every origin,
// where keep is nil), merged as a write's record merges it: one item for each key
// (writeRecipientKey), in the order the first of its origins was added, with that origin's fields
// and the attempts of all of them (mergeWriteRecipientAttempts); then each session an addressed role
// holds is named once, by that role, which takes its attempts and a routed or subscribed state over
// an attempted one. It writes into no array an origin holds, so the origins fold again for another
// reader (maskWriteAudience).
func foldWriteRecipients(origins writeOrigins, keep func(event int64) bool) []model.WriteRecipient {
	items := []model.WriteRecipient{}
	seen := map[string]int{}
	for _, origin := range origins {
		if keep != nil && !keep(origin.event) {
			continue
		}
		key := writeRecipientKey(origin.item)
		if index, exists := seen[key]; exists {
			items[index].Attempts = mergeWriteRecipientAttempts(items[index].Attempts, origin.item.Attempts)
			continue
		}
		seen[key] = len(items)
		item := origin.item
		item.Attempts = slices.Clone(item.Attempts)
		items = append(items, item)
	}
	// A session reached both through a role and its own subscription is named once. The
	// addressed role keeps its holder information, so it does not need a second session row.
	holders := map[string]int{}
	for index, item := range items {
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
	for _, item := range items {
		if item.Kind != "session" {
			continue
		}
		if index, found := holders[item.ID]; found {
			role := &items[index]
			role.Attempts = mergeWriteRecipientAttempts(role.Attempts, item.Attempts)
			if role.State == "attempted" && (item.State == "routed" || item.State == "subscribed") {
				role.State = item.State
			}
		}
	}
	return slices.DeleteFunc(items, func(item model.WriteRecipient) bool {
		_, held := holders[item.ID]
		return item.Kind == "session" && held
	})
}

// maskedWriteRecipients is the record of the write that made the events ids (writeRecipients),
// masked for the viewer ctx carries: the audience a replay answers (replayedWriteRecipients,
// recoveredPostRecipients).
func (s *server) maskedWriteRecipients(ctx context.Context, ids []int64) *model.WriteRecipients {
	answer, origins := s.writeRecipients(ctx, ids)
	s.maskWriteAudience(ctx, answer, origins, false)
	return answer
}

// shownWriteRecipients is record, a fresh write's own record (writeRecipients), as the viewer ctx
// carries may read it (maskWriteAudience), on arrays of its own, and whether the mask changed it.
// record stays whole for the key to keep (writeKept).
func (s *server) shownWriteRecipients(ctx context.Context, record *model.WriteRecipients, origins writeOrigins) (*model.WriteRecipients, bool) {
	if viewer, viewed := store.ViewerFrom(ctx); !viewed || viewer.SeesEveryProject() {
		return record, false
	}
	shown := *record
	s.maskWriteAudience(ctx, &shown, origins, true)
	return &shown, !reflect.DeepEqual(*record, shown)
}

// maskWriteRecipients is maskWriteAudience for an audience whose origins (writeOrigins) this request
// did not read: a replay's hydrated answer, which the exit that read it again has masked already
// (writeRefreshed), so its items are judged by the recipient rule alone.
func (s *server) maskWriteRecipients(ctx context.Context, answer *model.WriteRecipients) {
	s.maskWriteAudience(ctx, answer, nil, false)
}

// maskWriteAudience masks answer for the viewer ctx carries. EventIDs keeps only the events the
// viewer may read (readableWriteEvents). Where origins (writeOrigins) hold an item that an event
// the viewer may not read supplied, Items is folded again from the origins of the events the viewer
// may read alone (foldWriteRecipients), since an event's audience is part of the event: each item
// holds only the attempts, state and holder those events supplied, and an item none of them
// supplied is left out. Where shared says Items holds the arrays of a record the key keeps
// (shownWriteRecipients) and no fold replaced them, the mask copies them first. Every
// session-bearing field uses the same reader as delivered posts: unlike a post's echo of a mention
// target, an audience must never name a hidden session. Removing a recipient or holder makes the
// audience incomplete, not a known smaller audience; removing an event id, or what an event the
// viewer may not read supplied to a recipient that stays named, does not.
func (s *server) maskWriteAudience(ctx context.Context, answer *model.WriteRecipients, origins writeOrigins, shared bool) {
	viewer, viewed := store.ViewerFrom(ctx)
	if !viewed || viewer.SeesEveryProject() {
		return
	}
	readable := s.readableWriteEvents(ctx, answer)
	mayRead := func(event int64) bool {
		_, found := slices.BinarySearch(readable, event)
		return found
	}
	if slices.ContainsFunc(origins, func(origin writeOrigin) bool { return !mayRead(origin.event) }) {
		items := foldWriteRecipients(origins, mayRead)
		folded := make(map[string]bool, len(items))
		for _, item := range items {
			folded[writeRecipientKey(item)] = true
		}
		for _, item := range answer.Items {
			if !folded[writeRecipientKey(item)] {
				answer.Known = false
				break
			}
		}
		answer.Items = items
	} else if shared {
		answer.Items = slices.Clone(answer.Items)
		for index := range answer.Items {
			answer.Items[index].Attempts = slices.Clone(answer.Items[index].Attempts)
		}
	}
	if len(answer.Items) == 0 {
		return
	}
	var sessions, people, roles []string
	for _, item := range answer.Items {
		if item.Kind == "session" {
			sessions = append(sessions, item.ID)
		} else if item.Kind == "person" {
			people = append(people, item.ID)
		} else if item.Kind == "role" {
			roles = append(roles, item.ID)
		}
		if item.SessionID != nil {
			sessions = append(sessions, *item.SessionID)
		}
		for _, attempt := range item.Attempts {
			if attempt.SessionID != nil {
				sessions = append(sessions, *attempt.SessionID)
			}
			if session, ok := strings.CutPrefix(attempt.Target, "session:"); ok {
				sessions = append(sessions, session)
			}
			if role, ok := strings.CutPrefix(attempt.Target, "role:"); ok {
				roles = append(roles, role)
			}
		}
	}
	hidden := hiddenDeliverySessionsOfAnswer(ctx, s.maskPool(), sessions)
	if viewer.Open {
		people = nil // PersonClause passes every person to an open viewer.
	}
	var seenParties map[string]bool
	if len(people) > 0 || len(roles) > 0 {
		rows, err := s.deps.Store.Pool.Query(ctx, writeRecipientPartiesQuery, people, roles)
		if err == nil {
			var keys []string
			keys, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
				var kind, id string
				err := row.Scan(&kind, &id)
				return kind + ":" + id, err
			})
			if err == nil && len(keys) > 0 {
				seenParties = make(map[string]bool, len(keys))
				for _, key := range keys {
					seenParties[key] = true
				}
			}
		}
		if err != nil {
			slog.Warn("dispatch: a write answer could not read which recipient people and roles its writer sees", "error", err)
		}
	}
	var hiddenRoles map[string]bool
	if len(roles) > 0 {
		hiddenRoles = make(map[string]bool, len(roles))
	}
	for _, role := range roles {
		hiddenRoles[role] = !seenParties["role:"+role]
	}
	for _, item := range answer.Items {
		if item.Kind == "role" && item.SessionID != nil && hidden[*item.SessionID] {
			hiddenRoles[item.ID] = true
		}
	}
	items := answer.Items[:0]
	for _, item := range answer.Items {
		if (item.Kind == "session" && hidden[item.ID]) ||
			(item.Kind == "person" && !viewer.Open && !seenParties["person:"+item.ID]) ||
			(item.Kind == "role" && hiddenRoles[item.ID]) {
			answer.Known = false
			continue
		}
		if item.SessionID != nil && hidden[*item.SessionID] {
			item.SessionID = nil
			answer.Known = false
		}
		attempts := item.Attempts[:0]
		for _, attempt := range item.Attempts {
			if session, ok := strings.CutPrefix(attempt.Target, "session:"); ok && hidden[session] {
				answer.Known = false
				continue
			}
			if role, ok := strings.CutPrefix(attempt.Target, "role:"); ok && hiddenRoles[role] {
				answer.Known = false
				continue
			}
			if attempt.SessionID != nil && hidden[*attempt.SessionID] {
				attempt.SessionID = nil
				answer.Known = false
			}
			attempts = append(attempts, attempt)
		}
		item.Attempts = attempts
		items = append(items, item)
	}
	answer.Items = items
}

// readableWriteEvents keeps in answer.EventIDs, in their order, the ids of the events the viewer
// ctx carries may read, by row security on events on the request store, and returns those ids in
// id order. A read that fails keeps no id, returns none and makes the audience unknown, as a failed
// sight read hides every session. It never writes into the array answer.EventIDs holds, which a
// fresh answer shares with the record the key keeps (shownWriteRecipients).
func (s *server) readableWriteEvents(ctx context.Context, answer *model.WriteRecipients) []int64 {
	if len(answer.EventIDs) == 0 {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, writeRecipientEventsQuery, answer.EventIDs)
	var readable []int64
	if err == nil {
		readable, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	}
	if s.writeRecipientEventsFailure != nil {
		err = s.writeRecipientEventsFailure
	}
	if err != nil {
		slog.Warn("dispatch: a write answer could not read which of its events its writer may read", "error", err)
		answer.EventIDs, answer.Known = []int64{}, false
		return nil
	}
	// The capture lists each id once (writeEventCapture.observe), so as many rows as ids is every id.
	if len(readable) < len(answer.EventIDs) {
		kept := make([]int64, 0, len(readable))
		for _, id := range answer.EventIDs {
			if _, found := slices.BinarySearch(readable, id); found {
				kept = append(kept, id)
			}
		}
		answer.EventIDs = kept
	}
	return readable
}

// writeRecipientEventsQuery is the ids of $1 whose events the viewer may read, in id order.
const writeRecipientEventsQuery = `select id from events where id = any($1::bigint[]) order by id`

// These are the existing person and role rules. The role function reads its holders as owner,
// so row security cannot turn a hidden holder into an apparently unheld, visible role.
// PersonClause uses listed for project access, so keep the person alias distinct.
var writeRecipientPartiesQuery = `select 'person', recipient_person.id from unnest($1::text[]) as recipient_person(id)
	where ` + access.PersonClause("recipient_person.id", "(select dispatch_viewer())") + `
	union all
	select 'role', listed.id from unnest($2::text[]) as listed(id)
	where public.dispatch_role_visible(listed.id)`

// Recorded sources are read whole on the system store, as routing is. maskWriteAudience then
// judges every returned session, role and person on the request store before the answer is sent.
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
		rows, err := s.deps.System.Pool.Query(ctx, `select target, session_id, state, attempt, delivery from comment_deliveries where comment_id = $1`+filter+` order by target, attempt`, args...)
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
		rows, err := s.deps.System.Pool.Query(ctx, `select coalesce(m.target, ''), d.session_id, d.state, d.attempt, d.delivery from messages m join message_deliveries d on d.message_id = m.id where m.id = $1`+filter+` order by d.attempt`, args...)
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
	var person *string
	err := s.deps.System.Pool.QueryRow(ctx, writeRecipientAskedOfQuery, askID, "").Scan(&person)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if person != nil {
		add(model.WriteRecipient{Kind: "person", ID: *person, State: "inbox"})
	}
	return nil
}

var writeRecipientAskedOfQuery = `select ` + askedOfPersonExpression + ` ` + askReadFrom +
	` where a.id = $1 and ` + strings.ReplaceAll(inboxListedAsks, "$1", "$2")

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

// Prefer is applied only after the canonical status and body have been kept, so a rollback
// reader can replay the write without knowing about recipient negotiation.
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

// refreshWriteRecipients is body, a kept answer, with the value of its write_recipients member read
// again (replayedWriteRecipients), and every other byte as the key kept it, its members' order and
// its last newline among them: a replay whose audience has not moved since is its first answer
// byte for byte. A body whose top level holds no such member, or holds null there, is answered as
// it is. A member that does not decode, or an audience read again that does not encode, is
// replaced by the unknown empty audience (unknownWriteAudience), every other byte still as kept,
// and the error is logged: the kept member is the write's own record, unmasked (writeKept), so
// it is never answered as the key kept it.
func (s *server) refreshWriteRecipients(ctx context.Context, body []byte) []byte {
	start, end, found := topLevelMember(body, "write_recipients")
	if !found {
		return body
	}
	var stored *model.WriteRecipients
	if err := json.Unmarshal(body[start:end], &stored); err != nil {
		slog.Warn("dispatch: a replayed write answer could not decode the audience its key kept, so it names an unknown one", "error", err)
		return slices.Concat(body[:start], []byte(unknownWriteAudience), body[end:])
	}
	if stored == nil {
		return body
	}
	fresh, err := json.Marshal(s.replayedWriteRecipients(ctx, stored))
	if err != nil {
		slog.Warn("dispatch: a replayed write answer could not encode the audience it read again, so it names an unknown one", "error", err)
		fresh = []byte(unknownWriteAudience)
	}
	return slices.Concat(body[:start], fresh, body[end:])
}

// unknownWriteAudience is the write_recipients member a replay answers where it cannot answer the
// audience it read again (refreshWriteRecipients): model.WriteRecipients encoded unknown, with no
// item and no event id.
const unknownWriteAudience = `{"known":false,"items":[],"event_ids":[]}`

// replayedWriteRecipients is the audience a replay of an answer answers, where that answer stored
// the audience stored: read again from the event ids stored names against the routing as it stands
// now, and masked for the replay's own viewer (maskedWriteRecipients), and unknown where stored
// called it unknown, since those ids need not name every event the write reaches its audience
// through (partialWriteRecipients). A kept answer stores the write's own record, its ids whole and
// its known unmasked (writeKept), so a viewer who has come to see more since reads more. Every
// replay that reads a stored audience again reads it here: a kept answer's
// (refreshWriteRecipients) and a recovered create's (writeRefreshed). A replay that runs the write
// again seeds its capture with the stored audience instead, since it can observe more events
// (nameWriteRecipients).
func (s *server) replayedWriteRecipients(ctx context.Context, stored *model.WriteRecipients) *model.WriteRecipients {
	recipients := s.maskedWriteRecipients(ctx, stored.EventIDs)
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
	err := s.deps.Store.Pool.QueryRow(ctx, recoveredPostEventQuery, id, issue, artifact, kind).Scan(&eventID)
	if err != nil {
		return &model.WriteRecipients{Known: false, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	}
	return s.maskedWriteRecipients(ctx, []int64{eventID})
}

// The lookup applies the existing event rule and returns a key alone; the event is read again
// under the request role. Neither a JSON expression nor a cast of an event column keys this read.
const recoveredPostEventQuery = `
	select e.id from public.dispatch_post_created_event($1::text, $4::text) created
	join events e on e.id = created.id
	where e.issue_key is not distinct from $2 and e.artifact_id is not distinct from $3::uuid
	  and e.type = $4`

// The system store retains the complete Inbox and direct-thread audience; maskWriteAudience
// applies the viewer's person rule on the request store after these people have been collected.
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
		rows, err := s.deps.System.Pool.Query(ctx, prefix+`
			select login from user_threads
			where thread_id = `+threadID+` and replied_at is not null
			  and login <> $2 and dismissed_at is null
			order by login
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
		rootFilter := strings.NewReplacer("$1", "lower(root.author->>'id')", "$3", "null").Replace(myAgentRootFilter("root"))
		rows, err := s.deps.System.Pool.Query(ctx, messageThreadCTE+`
			select lower(root.author->>'id') from messages root join thread on thread.id = root.id
			where `+rootFilter+` and root.target = 'session:' || $2
		`, id, event.Actor.ID)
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
