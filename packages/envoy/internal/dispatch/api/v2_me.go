package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	agentTokenMissingRefusal = apicode.Refusal{Condition: apicode.AgentTokenMissing, Code: apicode.AgentTokenNotFound}
	askMissingRefusal        = apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound}
	threadMissingRefusal     = apicode.Refusal{Condition: apicode.ThreadMissing, Code: apicode.ThreadNotFound}
)

func markTargetRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, documentMissingRefusal, documentDeletedRefusal, threadMissingRefusal,
		messageMissingRefusal, askMissingRefusal,
		{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind},
	}
}

func markWriteRefusals() []apicode.Refusal {
	return append(markTargetRefusals(),
		apicode.Refusal{Condition: apicode.MarkStateInvalid, Code: apicode.InvalidState},
		apicode.Refusal{Condition: apicode.SnoozeInvalid, Code: apicode.SnoozeInput},
		apicode.Refusal{Condition: apicode.MarkStateMoved, Code: apicode.StateStale},
	)
}

var tokenScopesInvalidRefusal = apicode.Refusal{Condition: apicode.TokenScopesInvalid, Code: apicode.TokenScopesInput}

var markKinds = []string{"issue", "agent", "document", "thread", "message", "ask"}

var markArms = map[string]any{
	"issue":    issueMarkV2Input{},
	"agent":    agentMarkV2Input{},
	"document": documentMarkV2Input{},
	"thread":   threadMarkV2Input{},
	"message":  messageMarkV2Input{},
	"ask":      askMarkV2Input{},
}

const markText = "A mark is the caller's own state on one object, a field that is null left " +
	"out: issue (id an issue key), pinned_items the markers of the issue's " +
	"pinned items; agent (id a session) {cleared_before, read_through, unread_replies, pinned, pinned_at}, " +
	"unread_replies the session's replies to the caller's direct messages newer than both marks and not read by id; " +
	"document (id a document); thread (id an ask, or the root of a comment or an issue " +
	"message thread), a row only for a thread the caller wrote in; " +
	"message (id the root of a direct conversation); ask snoozed_until"

const markWriteText = "issue: each field replaces the stored " +
	"one (last_read_seq from 0 to 2147483647, the largest event position the store holds), and a seq not above the " +
	"stored one is 409 STATE_STALE with the stored mark as " +
	"state; every write appends user_state.updated. agent, " +
	"at least one: cleared_before replaces, read_through moves forward only, each RFC3339 and no more than a minute " +
	"ahead of the server, read_replies marks the session's own replies read by id, and pinned pins the session to the " +
	"caller's sidebar or unpins it. document read_version: replaces, from 0 to 2147483647 (the largest version " +
	"number the store holds). thread, at least one of " +
	"read_through and dismissed: read_through moves forward only, and dismissed true, which takes the version " +
	"GET /api/v2/me/threads answered for the thread, takes it out of the Inbox and marks it read only while that " +
	"version is still the thread's, so a dismissal buries no write nobody has read; dismissed false puts it back. " +
	"message: dismissed true, which takes the newest session reply and the " +
	"unread replies the page drew in the thread, takes it out of the Inbox only while those are still the thread's; " +
	"dismissed false puts it back. ask snoozed_until: an RFC3339 time in the future replaces the snooze, and null " +
	"un-snoozes. A field of the wrong JSON type is 400 INVALID_JSON, a value its field refuses 400 INVALID_STATE, but " +
	"an issue mark's actor naming a session other than the one the credential proved 403 " +
	"ACTOR_SESSION_MISMATCH, and a snooze that is missing, malformed or not in the future 400 SNOOZE_INPUT."

func v2TokenIDs() *idRoute { return &idRoute{Reason: "a personal agent token id"} }

func v2MarkIDs() *idRoute {
	return &idRoute{Reason: "a mark's target by its kind: an issue key, a session, or the id of a document, a thread, a message or an ask"}
}

type meV2 struct {
	Kind           string   `json:"kind" enum:"user,agent"`
	Person         *string  `json:"person"`
	Session        *string  `json:"session"`
	Service        *string  `json:"service"`
	Project        *string  `json:"project"`
	ProjectScope   *string  `json:"project_scope"`
	Scopes         []string `json:"scopes"`
	Cut            *string  `json:"cut"`
	MemberKind     *string  `json:"member_kind" enum:"full,restricted"`
	SignInRequired bool     `json:"sign_in_required"`
}

func (s *server) getMeV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	me := meOf(r, actor, human)
	me.MemberKind = memberKindOf(viewer, resolved)
	WriteJSON(w, http.StatusOK, me)
}

// meOf is the identity and the cut GET /api/v2/me answers for actor, the caller r's credential
// resolved as (human for a person at a browser): the one builder of them, which getMeV2 answers
// and the Dispatch-Caller header of every answer names (caller_header.go), so the two cannot
// drift. It reads the caller and r's Authorization scheme alone, which says whether the caller is
// a broker-issued token (signInRequiredOf), so it resolves nothing again and reads no database.
// member_kind, the membership of the person the credential acts for rather than the credential's
// identity or cut, is no part of it: getMeV2 reads it from the request's viewer and adds it.
func meOf(r *http.Request, actor model.Actor, human bool) meV2 {
	me := meV2{Kind: "agent", Project: actor.Project, Service: actor.Service, Scopes: whoamiScopes(actor.Credential)}
	switch {
	case human:
		me.Kind, me.Person, me.Project, me.Service = "user", new(actor.ID), nil, nil
	case actor.Owner != nil:
		me.Person = new(model.CanonicalLogin(*actor.Owner))
	}
	if !human && actor.Kind == "session" && actor.ID != "" {
		me.Session = new(actor.ID)
	}
	if actor.Credential != nil && !actor.Credential.Cut.IsZero() {
		me.Cut = new(cutText(actor.Credential.Cut))
	}
	if !human && actor.Credential != nil && actor.Credential.ProjectScope != "" {
		me.ProjectScope = new(actor.Credential.ProjectScope)
	}
	if _, broker := ciphertoken.Presented(r); broker {
		_, me.SignInRequired = signInRequiredOf(actor)
	}
	return me
}

type agentTokensV2Query struct {
	pageQuery
}

func (s *server) listAgentTokensV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	tokens, err := s.agentTokensOf(r.Context(), actor.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(tokens, v2Query[agentTokensV2Query](r).pageQuery))
}

func (s *server) createAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.createAgentTokenFrom(w, r, actor, v2Body[createAgentTokenInput](r))
}

func (s *server) requireAgentTokenV2(w http.ResponseWriter, r *http.Request, owner, id string) bool {
	return s.requireHeldV2(w, r, id, "agent token", `select exists (
		select 1 from agent_tokens where id = $1 and owner = $2
		union all
		select 1 from agent_read_tokens where id = $1 and owner = $2
	)`,
		errorf(apicode.AgentTokenNotFound, "you hold no agent token %s", id), owner)
}

func (s *server) revokeAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok || !s.requireAgentTokenV2(w, r, actor.ID, r.PathValue("id")) {
		return
	}
	revoked, err := s.revokeAgentTokenOf(r.Context(), r.PathValue("id"), actor.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !revoked {
		writeError(w, r, apicode.AgentTokenNotFound, "you hold no agent token "+r.PathValue("id"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) updateAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok || !s.requireAgentTokenV2(w, r, actor.ID, r.PathValue("id")) {
		return
	}
	s.updateAgentTokenScopesFrom(w, r, actor, v2Body[updateAgentTokenScopesInput](r))
}

type myAnswersV2Query struct {
	pageQuery
}

func (s *server) listMyAnswersV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[myAnswersV2Query](r).pageQuery
	answers, err := s.readMyAnswers(r, caller, query.Limit, query.Offset, historyFilters{})
	if err == nil && len(answers.Rows) == 0 && query.Offset > 0 {
		var first displaymodel.MyAnswersResponse
		first, err = s.readMyAnswers(r, caller, 1, 0, historyFilters{})
		answers.Total = first.Total
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items := make([]displaymodel.MyAnswerItem, len(answers.Rows))
	for index := range answers.Rows {
		items[index] = answers.Rows[index].MyAnswerItem
	}
	WriteJSON(w, http.StatusOK, newPage(items, answers.Total, query))
}

type markV2 struct {
	Kind          string    `json:"kind" enum:"issue,agent,document,thread,message,ask"`
	ID            string    `json:"id"`
	Pinned        *bool     `json:"pinned,omitempty"`
	LastReadSeq   *int      `json:"last_read_seq,omitempty"`
	PinnedItems   *[]string `json:"pinned_items,omitempty"`
	Seq           *int64    `json:"seq,omitempty"`
	ClearedBefore *string   `json:"cleared_before,omitempty"`
	UnreadReplies *int      `json:"unread_replies,omitempty"`
	PinnedAt      *string   `json:"pinned_at,omitempty"`
	ReadThrough   *string   `json:"read_through,omitempty"`
	ReadVersion   *int      `json:"read_version,omitempty"`
	ReadAt        *string   `json:"read_at,omitempty"`
	Dismissed     *bool     `json:"dismissed,omitempty"`
	DismissedAt   *string   `json:"dismissed_at,omitempty"`
	Version       *int64    `json:"version,omitempty"`
	SnoozedUntil  *string   `json:"snoozed_until,omitempty"`
}

type markStaleV2 struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	State markV2 `json:"state"`
}

type markUpdatesV2 struct {
	Updated int `json:"updated"`
}

type (
	issueMarkV2Input struct {
		Pinned      *bool        `json:"pinned"`
		LastReadSeq *int         `json:"last_read_seq"`
		PinnedItems *[]string    `json:"pinned_items"`
		Seq         *int64       `json:"seq"`
		Actor       *model.Actor `json:"actor"`
	}
	agentMarkV2Input    userAgentStateInput
	documentMarkV2Input struct {
		ReadVersion *int `json:"read_version"`
	}
	threadMarkV2Input struct {
		ReadThrough *string `json:"read_through"`
		Dismissed   *bool   `json:"dismissed"`
		Version     *int64  `json:"version"`
	}
	messageMarkV2Input struct {
		Dismissed     *bool     `json:"dismissed"`
		NewestReply   *string   `json:"newest_reply"`
		UnreadReplies *[]string `json:"unread_replies"`
	}
	askMarkV2Input struct {
		SnoozedUntil json.RawMessage `json:"snoozed_until" required:"true"`
	}
)

func (agentMarkV2Input) sessionsAddressed(r *http.Request) []string {
	return []string{r.PathValue("id")}
}

type marksPatchV2Input struct {
	Items  []markItemV2        `json:"items"`
	Filter *inboxThreadFilters `json:"filter"`
	Set    *markSetV2          `json:"set"`
}

func (body marksPatchV2Input) sessionsAddressed(*http.Request) []string {
	var sessions []string
	for _, item := range body.Items {
		if item.Kind == "agent" {
			sessions = append(sessions, item.ID)
		}
	}
	return sessions
}

type markItemV2 struct {
	Kind    string `json:"kind" required:"true" enum:"issue,agent,document,thread,message,ask"`
	ID      string `json:"id" required:"true"`
	members json.RawMessage
}

func (item *markItemV2) UnmarshalJSON(data []byte) error {
	var head struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	item.Kind, item.ID, item.members = head.Kind, head.ID, slices.Clone(data)
	return nil
}

type markSetV2 struct {
	ReadThrough      *string `json:"read_through"`
	DismissedThrough *string `json:"dismissed_through"`
	Dismissed        *bool   `json:"dismissed"`
}

type markListV2Query struct {
	pageQuery
	Kind *string  `query:"kind" enum:"issue,agent,document,thread,message,ask"`
	ID   []string `query:"id"`
}

func markTargetID(kind, id string) string {
	if textMarkKind(kind) {
		return id
	}
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

// textMarkKind is that kind's target ids are text, an issue key or a session id, where every other
// kind's are uuids.
func textMarkKind(kind string) bool {
	return kind == "issue" || kind == "agent"
}

func (s *server) requireThreadV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "thread", `
		select exists (select 1 from asks where id = $1)
		    or exists (select 1 from comments where id = $1 and ask_id is null and reply_to is null)
		    or exists (select 1 from messages where id = $1 and in_reply_to is null)
	`, errorf(apicode.ThreadNotFound, "no ask, root comment or root message has the id %s", id))
}

func (s *server) requireMarkTarget(w http.ResponseWriter, r *http.Request, kind, id string) bool {
	switch kind {
	case "issue":
		return s.requireIssueV2(w, r, id)
	case "agent":
		return true
	case "document":
		return s.requireArtifactV2(w, r, id)
	case "thread":
		return s.requireThreadV2(w, r, id)
	case "message":
		return s.requireMessageV2(w, r, id)
	case "ask":
		return s.requireAskV2(w, r, id)
	}
	writeError(w, r, apicode.InvalidKind, "kind must be one of "+strings.Join(slices.Sorted(maps.Keys(markArms)), ", "))
	return false
}

func issueMark(key string, state userIssueState) markV2 {
	items := state.Dismissed
	if items == nil {
		items = []string{}
	}
	return markV2{
		Kind: "issue", ID: key, Pinned: new(state.Pinned), LastReadSeq: new(state.LastReadSeq), PinnedItems: &items,
		Seq: new(state.Seq),
	}
}

func agentMark(session string, state userAgentState) markV2 {
	return markV2{
		Kind: "agent", ID: session, ClearedBefore: state.ClearedBefore, ReadThrough: state.ReadThrough,
		UnreadReplies: new(state.UnreadReplies), Pinned: new(state.PinnedAt != nil), PinnedAt: state.PinnedAt,
	}
}

// storedDocumentMark is the document mark of a read of version at readAt. The four stored kinds'
// constructors are named for the row they are built from, which a mark list and a mark's own read
// both scan.
func storedDocumentMark(id string, version int, readAt time.Time) markV2 {
	return markV2{Kind: "document", ID: id, ReadVersion: &version, ReadAt: new(timestampValue(readAt))}
}

// storedThreadMark is the thread mark of a read through readThrough at version, dismissed where
// dismissedAt is not nil.
func storedThreadMark(id string, readThrough time.Time, dismissedAt *time.Time, version int64) markV2 {
	return markV2{
		Kind: "thread", ID: id, ReadThrough: new(timestampValue(readThrough)),
		Dismissed: new(dismissedAt != nil), DismissedAt: timestampPtr(dismissedAt), Version: &version,
	}
}

// storedMessageMark is the message mark of a dismissal at dismissedAt.
func storedMessageMark(id string, dismissedAt time.Time) markV2 {
	return markV2{Kind: "message", ID: id, Dismissed: new(true), DismissedAt: new(timestampValue(dismissedAt))}
}

// storedAskMark is the ask mark of a snooze until snoozedUntil.
func storedAskMark(id string, snoozedUntil time.Time) markV2 {
	return markV2{Kind: "ask", ID: id, SnoozedUntil: new(timestampValue(snoozedUntil))}
}

func defaultMark(kind, id string) markV2 {
	switch kind {
	case "issue":
		return issueMark(id, userIssueState{})
	case "agent":
		return agentMark(id, userAgentState{})
	case "thread", "message":
		return markV2{Kind: kind, ID: id, Dismissed: new(false)}
	}
	return markV2{Kind: kind, ID: id}
}

// The caller's stored mark of a kind but agent's on one target, read from the kind's own table:
// $1 the caller's login, and $2 the target's id. A document's mark is left out while an earlier
// build's delete marks the document, as every list of documents leaves it out; that delete kept
// the mark. A read or a write of one such mark by its id is refused 410 ARTIFACT_DELETED before
// this is read (requireMarkTarget).
const (
	issueMarksQuery = `select issue_key, pinned, last_read_seq, dismissed, seq from user_issue_state
		where login = $1 and issue_key = $2`
	documentMarksQuery = `select r.artifact_id::text, r.version, r.read_at from user_document_reads r
		where r.login = $1 and r.artifact_id::text = $2
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)`
	threadMarksQuery = `select thread_id::text, read_through, dismissed_at, version from user_threads
		where login = $1 and thread_id::text = $2`
	messageMarksQuery = `select message_id::text, dismissed_at from user_agent_thread_dismissed
		where login = $1 and message_id::text = $2`
	askMarksQuery = `select ask_id::text, snoozed_until from user_ask_snooze
		where login = $1 and ask_id::text = $2`
)

func (s *server) marksOf(ctx context.Context, actor model.Actor, kind, id string) ([]markV2, error) {
	if kind == "agent" {
		states, err := s.loadUserAgentStates(ctx, actor.ID, &id)
		if err != nil {
			return nil, err
		}
		marks := make([]markV2, 0, len(states))
		for session, state := range states {
			marks = append(marks, agentMark(session, state))
		}
		return marks, nil
	}
	login := model.CanonicalLogin(actor.ID)
	var rows pgx.Rows
	var err error
	switch kind {
	case "issue":
		rows, err = s.deps.Store.Pool.Query(ctx, issueMarksQuery, actor.ID, id)
	case "document":
		rows, err = s.deps.Store.Pool.Query(ctx, documentMarksQuery, login, id)
	case "thread":
		rows, err = s.deps.Store.Pool.Query(ctx, threadMarksQuery, login, id)
	case "message":
		rows, err = s.deps.Store.Pool.Query(ctx, messageMarksQuery, login, id)
	case "ask":
		rows, err = s.deps.Store.Pool.Query(ctx, askMarksQuery, login, id)
	default:
		return nil, fmt.Errorf("no mark has the kind %q", kind)
	}
	if err != nil {
		return nil, fmt.Errorf("read the %s marks: %w", kind, err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (markV2, error) { return scanMark(kind, row) })
	if err != nil {
		return nil, fmt.Errorf("read the %s marks: %w", kind, err)
	}
	return marks, nil
}

func scanMark(kind string, row pgx.CollectableRow) (markV2, error) {
	var id string
	switch kind {
	case "issue":
		var state userIssueState
		var pinnedItems []byte
		if err := row.Scan(&id, &state.Pinned, &state.LastReadSeq, &pinnedItems, &state.Seq); err != nil {
			return markV2{}, err
		}
		if err := json.Unmarshal(pinnedItems, &state.Dismissed); err != nil {
			return markV2{}, err
		}
		return issueMark(id, state), nil
	case "document":
		var version int
		var at time.Time
		if err := row.Scan(&id, &version, &at); err != nil {
			return markV2{}, err
		}
		return storedDocumentMark(id, version, at), nil
	case "thread":
		var readThrough time.Time
		var dismissedAt *time.Time
		var version int64
		if err := row.Scan(&id, &readThrough, &dismissedAt, &version); err != nil {
			return markV2{}, err
		}
		return storedThreadMark(id, readThrough, dismissedAt, version), nil
	case "message":
		var dismissedAt time.Time
		if err := row.Scan(&id, &dismissedAt); err != nil {
			return markV2{}, err
		}
		return storedMessageMark(id, dismissedAt), nil
	case "ask":
		var snoozedUntil time.Time
		if err := row.Scan(&id, &snoozedUntil); err != nil {
			return markV2{}, err
		}
		return storedAskMark(id, snoozedUntil), nil
	}
	return markV2{Kind: kind}, nil
}

func (s *server) markOf(ctx context.Context, actor model.Actor, kind, id string) (markV2, error) {
	marks, err := s.marksOf(ctx, actor, kind, id)
	switch {
	case err != nil:
		return markV2{}, err
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}

// marksPageSpec describes one of the six mark kinds for buildMarksPageQueries.
type marksPageSpec struct {
	kind string
	// kindOrd is the kind's place in markKinds, counted from 1, which a statement across kinds
	// orders its rows by.
	kindOrd int
	// isUUID is that the kind's ids are uuids, the opposite of textMarkKind.
	isUUID bool
	// table and idColumn are where the kind's marks are stored and which column holds their
	// target's id, and rawLogin is that the table is keyed on the raw actor id rather than the
	// canonical login. The agent kind has none of the three: it reads four tables (agentIDsCTE).
	table, idColumn string
	rawLogin        bool
}

// marksPageSpecs are the specs of markKinds by kind.
var marksPageSpecs = func() map[string]marksPageSpec {
	stored := map[string]marksPageSpec{
		"issue":    {table: "user_issue_state", idColumn: "issue_key", rawLogin: true},
		"document": {table: "user_document_reads", idColumn: "artifact_id"},
		"thread":   {table: "user_threads", idColumn: "thread_id"},
		"message":  {table: "user_agent_thread_dismissed", idColumn: "message_id"},
		"ask":      {table: "user_ask_snooze", idColumn: "ask_id"},
	}
	specs := make(map[string]marksPageSpec, len(markKinds))
	for index, kind := range markKinds {
		spec := stored[kind]
		spec.kind, spec.kindOrd, spec.isUUID = kind, index+1, !textMarkKind(kind)
		specs[kind] = spec
	}
	return specs
}()

// login is the parameter that keys the kind's table: rawParam where the table is keyed on the raw
// actor id, canonicalParam otherwise.
func (spec marksPageSpec) login(canonicalParam, rawParam string) string {
	if spec.rawLogin {
		return rawParam
	}
	return canonicalParam
}

// idFilter is the predicate that keeps the ids the request names, on the kind's id column:
// textParam's array for a kind whose ids are text and uuidParam's for the others, and nothing
// where that parameter is empty because the request names no ids.
func (spec marksPageSpec) idFilter(textParam, uuidParam string) string {
	param, element := textParam, "text"
	if spec.isUUID {
		param, element = uuidParam, "uuid"
	}
	if param == "" {
		return ""
	}
	return " and " + spec.idColumn + " = any(" + param + "::" + element + "[])"
}

// kept is the predicate that leaves out the marks the kind's list does not answer: a document's
// mark while an earlier build's delete marks the document, as documentMarksQuery leaves it out.
// It names the kind's table whole, since the subquery's own artifact_id would take an unqualified
// one.
func (spec marksPageSpec) kept() string {
	if spec.kind != "document" {
		return ""
	}
	return ` and not exists (select 1 from artifact_deletions d where d.artifact_id = ` + spec.table + `.` + spec.idColumn +
		` and d.deleted_at is not null)`
}

// marksPageKey identifies one static statement text of listMarksV2: the kind narrowed to (empty
// for every kind) and which id arrays are bound. Each optional filter shape has its own statement
// text with no `($n is null or ...)` arm so generic plans keep their primary-key index scans.
type marksPageKey struct {
	kind       string
	filterText bool
	filterUUID bool
}

var marksPageQueries = buildMarksPageQueries()

// buildMarksPageQueries builds every static statement text listMarksV2 sends: one per single kind
// with and without id=, all six kinds with and without id=, and the text-only kinds (issue and
// agent) for an id= list containing no uuid.
func buildMarksPageQueries() map[marksPageKey]string {
	queries := make(map[marksPageKey]string, 15)
	textKinds := slices.DeleteFunc(slices.Clone(markKinds), func(kind string) bool { return marksPageSpecs[kind].isUUID })
	for _, kind := range markKinds {
		spec := marksPageSpecs[kind]
		queries[marksPageKey{kind: kind}] = buildSingleKindMarksQuery(spec, false)
		queries[marksPageKey{kind: kind, filterText: !spec.isUUID, filterUUID: spec.isUUID}] = buildSingleKindMarksQuery(spec, true)
	}
	queries[marksPageKey{}] = buildMultiKindMarksQuery(markKinds, false, false)
	queries[marksPageKey{filterText: true}] = buildMultiKindMarksQuery(textKinds, true, false)
	queries[marksPageKey{filterText: true, filterUUID: true}] = buildMultiKindMarksQuery(markKinds, true, true)
	return queries
}

// agentIDsCTE is the distinct session ids a caller holds any agent mark for: read mark, Clear,
// kept unread counter or pin. Each branch is ordered by session_id so PostgreSQL reads every
// branch through an index-only scan of `(login, session_id)` even when one caller owns most rows
// of a narrow table, and materialized so `page` and `total` scan the four indexes once.
func agentIDsCTE(canonicalParam, rawParam, textParam string) string {
	filter := ""
	if textParam != "" {
		filter = " and session_id = any(" + textParam + "::text[])"
	}
	return `agent_ids as materialized (
		select session_id from (select session_id from user_agent_read where login = ` + canonicalParam + filter + ` order by session_id) r
		union
		select session_id from (select session_id from user_agent_state where login = ` + rawParam + filter + ` order by session_id) s
		union
		select session_id from (select session_id from user_agent_unread where login = ` + canonicalParam + filter + ` order by session_id) u
		union
		select session_id from (select session_id from user_agent_pin where login = ` + canonicalParam + filter + ` order by session_id) p
	)`
}

// markKindTotalExpr is the count expression for one kind, from the kind's index alone but for a
// document mark's probe of artifact_deletions (kept). Ordering the subquery by the index's second
// key keeps PostgreSQL on an index-only scan even when one caller owns almost every row of a
// narrow table, where a plain `count(*)` chooses a sequential scan on a custom plan.
func markKindTotalExpr(spec marksPageSpec, canonicalParam, rawParam, textParam, uuidParam string) string {
	if spec.kind == "agent" {
		return `(select count(*) from agent_ids)`
	}
	return `(select count(*) from (select ` + spec.idColumn + ` from ` + spec.table + ` where login = ` +
		spec.login(canonicalParam, rawParam) + spec.idFilter(textParam, uuidParam) + spec.kept() + ` order by ` + spec.idColumn + `) c)`
}

// markKindHydrateArm selects the hydrated columns of one kind for the ids in `page`. Every kind
// probes its tables through `lateral`, once per page row (at most one row each), so it reads the
// page's rows and no other. A stored kind's probe asks for the first row at or after (login, id)
// in (login, id) order, which only the table's index on those two columns in that order serves
// without a sort, and keeps it where it is that row. With `login = ... and id = p.id`, a plan
// could take an index on the id column alone, user_document_reads_artifact_id or
// user_threads_thread, and read every person's mark of the page's ids.
func markKindHydrateArm(spec marksPageSpec, canonicalParam, rawParam string, multiKind bool) string {
	pageFilter := ""
	idExpr := "id"
	if multiKind {
		pageFilter = fmt.Sprintf(" where kind_ord = %d", spec.kindOrd)
		if spec.isUUID {
			idExpr = "id::uuid"
		}
	}
	ord := fmt.Sprintf("%d", spec.kindOrd)

	if spec.kind == "agent" {
		return `select ` + ord + ` as kind_ord, 'agent'::text as kind, p.id,
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			s.cleared_before, r.read_through, coalesce(un.unread, 0) as unread_replies, pin.pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			null::timestamptz as dismissed_at, null::bigint as version,
			null::timestamptz as snoozed_until
		from (select id from page` + pageFilter + `) p
		left join lateral (
			select read_through from user_agent_read
			where login = ` + canonicalParam + ` and session_id = p.id offset 0
		) r on true
		left join lateral (
			select cleared_before from user_agent_state
			where login = ` + rawParam + ` and session_id = p.id offset 0
		) s on true
		left join lateral (
			select unread from user_agent_unread
			where login = ` + canonicalParam + ` and session_id = p.id offset 0
		) un on true
		left join lateral (
			select pinned_at from user_agent_pin
			where login = ` + canonicalParam + ` and session_id = p.id offset 0
		) pin on true`
	}
	id := "u." + spec.idColumn
	if spec.isUUID {
		id += "::text"
	}
	// The columns the kind's table gives, and a null of each other kind's, in the one order every
	// arm of the statement answers them in.
	var columns string
	switch spec.kind {
	case "issue":
		columns = `
			u.pinned, u.last_read_seq, u.dismissed, u.seq,
			null::timestamptz as cleared_before, null::timestamptz as read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			null::timestamptz as dismissed_at, null::bigint as version,
			null::timestamptz as snoozed_until`
	case "document":
		columns = `
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			null::timestamptz as cleared_before, null::timestamptz as read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			u.version as read_version, u.read_at,
			null::timestamptz as dismissed_at, null::bigint as version,
			null::timestamptz as snoozed_until`
	case "thread":
		columns = `
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			null::timestamptz as cleared_before, u.read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			u.dismissed_at, u.version,
			null::timestamptz as snoozed_until`
	case "message":
		columns = `
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			null::timestamptz as cleared_before, null::timestamptz as read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			u.dismissed_at, null::bigint as version,
			null::timestamptz as snoozed_until`
	case "ask":
		columns = `
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			null::timestamptz as cleared_before, null::timestamptz as read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			null::timestamptz as dismissed_at, null::bigint as version,
			u.snoozed_until`
	default:
		panic("unknown mark kind: " + spec.kind)
	}
	return `select ` + ord + ` as kind_ord, '` + spec.kind + `'::text as kind, ` + id + ` as id,` + columns + `
		from (select ` + idExpr + ` as id from page` + pageFilter + `) p
		join lateral (
			select * from ` + spec.table + `
			where (login, ` + spec.idColumn + `) >= (` + spec.login(canonicalParam, rawParam) + `, p.id)
			order by login, ` + spec.idColumn + ` limit 1
		) u on u.login = ` + spec.login(canonicalParam, rawParam) + ` and u.` + spec.idColumn + ` = p.id`
}

const marksPageOuterSelectHead = `
	select (select n from total),
	       hydrated.kind, hydrated.id, hydrated.pinned, hydrated.last_read_seq, hydrated.dismissed, hydrated.seq,
	       hydrated.cleared_before, hydrated.read_through, hydrated.unread_replies, hydrated.pinned_at,
	       hydrated.read_version, hydrated.read_at, hydrated.dismissed_at, hydrated.version, hydrated.snoozed_until
	from (values (true)) as one (present)
	left join hydrated on true`

// buildSingleKindMarksQuery builds one statement for a single mark kind. Non-agent kinds take
// $1 login, $2 limit, $3 offset, and optional $4 id array; the agent kind takes $1 canonical
// login, $2 raw actor id, $3 limit, $4 offset, and optional $5 id array so every bound parameter
// is referenced and typed.
func buildSingleKindMarksQuery(spec marksPageSpec, filterIDs bool) string {
	var canonicalParam, rawParam, limitParam, offsetParam, textParam, uuidParam string
	if spec.kind == "agent" {
		canonicalParam, rawParam, limitParam, offsetParam = "$1", "$2", "$3", "$4"
		if filterIDs {
			textParam = "$5"
		}
	} else {
		canonicalParam, rawParam, limitParam, offsetParam = "$1", "$1", "$2", "$3"
		if filterIDs {
			if spec.isUUID {
				uuidParam = "$4"
			} else {
				textParam = "$4"
			}
		}
	}
	var ctes []string
	var pageSQL, orderBy string
	if spec.kind == "agent" {
		ctes = append(ctes, agentIDsCTE(canonicalParam, rawParam, textParam))
		pageSQL = `select session_id as id from agent_ids order by session_id collate "C" limit ` + limitParam + ` offset ` + offsetParam
		orderBy = ` order by hydrated.id collate "C"`
	} else {
		pageSQL = `select ` + spec.idColumn + ` as id from ` + spec.table + ` where login = ` + spec.login(canonicalParam, rawParam) +
			spec.idFilter(textParam, uuidParam) + spec.kept() + ` order by ` + spec.idColumn + ` limit ` + limitParam + ` offset ` + offsetParam
		orderBy = ` order by hydrated.id`
		if spec.isUUID {
			orderBy += `::uuid`
		}
	}
	ctes = append(ctes,
		`page as materialized (`+pageSQL+`)`,
		`total as (select `+markKindTotalExpr(spec, canonicalParam, rawParam, textParam, uuidParam)+` as n)`,
		`hydrated as (`+markKindHydrateArm(spec, canonicalParam, rawParam, false)+`)`,
	)
	return "with " + strings.Join(ctes, ",\n") + marksPageOuterSelectHead + orderBy
}

// buildMultiKindMarksQuery builds one statement across multiple mark kinds in markKinds order,
// with $1 canonical login, $2 raw actor id, $3 limit, $4 offset, optional $5 text id array and
// optional $6 uuid id array.
func buildMultiKindMarksQuery(kinds []string, filterText, filterUUID bool) string {
	var textParam, uuidParam string
	nextParam := 5
	if filterText {
		textParam = fmt.Sprintf("$%d", nextParam)
		nextParam++
	}
	if filterUUID {
		uuidParam = fmt.Sprintf("$%d", nextParam)
	}
	var ctes []string
	if slices.Contains(kinds, "agent") {
		ctes = append(ctes, agentIDsCTE("$1", "$2", textParam))
	}
	// Each arm reads at most limit + offset ids of its kind, all a page at that offset can take
	// from one kind. The decoder accepts any offset up to 2^63 - 1, where the sum would overflow
	// bigint and fail the read, so the cap stops at 2^63 - 1: the comparison runs first, and the
	// sum only where it fits.
	capLimit := fmt.Sprintf("(case when $4::bigint > %[1]d - $3::bigint then %[1]d else $3::bigint + $4::bigint end)", int64(math.MaxInt64))
	var pageArms, totalTerms, hydrateArms []string
	for _, kind := range kinds {
		spec := marksPageSpecs[kind]
		ord := fmt.Sprintf("%d", spec.kindOrd)
		if kind == "agent" {
			pageArms = append(pageArms, `(select `+ord+` as kind_ord, row_number() over (order by t.id collate "C") as pos, t.id from (select session_id as id from agent_ids order by session_id collate "C" limit `+capLimit+`) t)`)
		} else {
			id := "t.id"
			if spec.isUUID {
				id = "t.id::text as id"
			}
			pageArms = append(pageArms, `(select `+ord+` as kind_ord, row_number() over (order by t.id) as pos, `+id+` from (select `+spec.idColumn+` as id from `+spec.table+` where login = `+spec.login("$1", "$2")+spec.idFilter(textParam, uuidParam)+spec.kept()+` order by `+spec.idColumn+` limit `+capLimit+`) t)`)
		}
		totalTerms = append(totalTerms, markKindTotalExpr(spec, "$1", "$2", textParam, uuidParam))
		hydrateArms = append(hydrateArms, markKindHydrateArm(spec, "$1", "$2", true))
	}
	ctes = append(ctes,
		`page as materialized (select kind_ord, id from (`+strings.Join(pageArms, "\nunion all\n")+`) all_ids order by kind_ord, pos limit $3 offset $4)`,
		`total as (select `+strings.Join(totalTerms, " + ")+` as n)`,
		`hydrated as (`+strings.Join(hydrateArms, "\nunion all\n")+`)`,
	)
	orderBy := ` order by hydrated.kind_ord,
		case when hydrated.kind_ord = 1 then hydrated.id end,
		case when hydrated.kind_ord = 2 then hydrated.id end collate "C",
		case when hydrated.kind_ord >= 3 then hydrated.id::uuid end`
	return "with " + strings.Join(ctes, ",\n") + marksPageOuterSelectHead + orderBy
}

// uniqueMarkIDs deduplicates ids into text targets (preserving written spelling for issue and
// agent) and canonical uuid targets (for document, thread, message and ask, skipping non-uuids).
func uniqueMarkIDs(ids []string) (textIDs, uuidIDs []string) {
	seenText := make(map[string]struct{}, len(ids))
	seenUUID := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seenText[id]; !ok {
			seenText[id] = struct{}{}
			textIDs = append(textIDs, id)
		}
		if parsed, err := uuid.Parse(id); err == nil {
			canonical := parsed.String()
			if _, ok := seenUUID[canonical]; !ok {
				seenUUID[canonical] = struct{}{}
				uuidIDs = append(uuidIDs, canonical)
			}
		}
	}
	return textIDs, uuidIDs
}

// scanMarksPageRow reads one row of a marksPageQueries statement, answering the total and the
// mark (ok false on the one sentinel row an empty page answers).
func scanMarksPageRow(rows pgx.Rows) (total int, mark markV2, ok bool, err error) {
	var kind, id *string
	var pinned *bool
	var lastReadSeq, unreadReplies, readVersion *int
	var dismissed []byte
	var seq, version *int64
	var clearedBefore, readThrough, pinnedAt, readAt, dismissedAt, snoozedUntil *time.Time
	if err := rows.Scan(
		&total, &kind, &id, &pinned, &lastReadSeq, &dismissed, &seq,
		&clearedBefore, &readThrough, &unreadReplies, &pinnedAt,
		&readVersion, &readAt, &dismissedAt, &version, &snoozedUntil,
	); err != nil {
		return 0, markV2{}, false, err
	}
	if kind == nil {
		return total, markV2{}, false, nil
	}
	switch *kind {
	case "issue":
		state := userIssueState{Pinned: *pinned, LastReadSeq: *lastReadSeq, Seq: *seq}
		if err := json.Unmarshal(dismissed, &state.Dismissed); err != nil {
			return 0, markV2{}, false, err
		}
		return total, issueMark(*id, state), true, nil
	case "agent":
		state := userAgentState{
			ClearedBefore: timestampPtr(clearedBefore),
			ReadThrough:   timestampPtr(readThrough),
			UnreadReplies: *unreadReplies,
			PinnedAt:      timestampPtr(pinnedAt),
		}
		return total, agentMark(*id, state), true, nil
	case "document":
		return total, storedDocumentMark(*id, *readVersion, *readAt), true, nil
	case "thread":
		return total, storedThreadMark(*id, *readThrough, dismissedAt, *version), true, nil
	case "message":
		return total, storedMessageMark(*id, *dismissedAt), true, nil
	case "ask":
		return total, storedAskMark(*id, *snoozedUntil), true, nil
	default:
		return 0, markV2{}, false, fmt.Errorf("no mark has the kind %q", *kind)
	}
}

func (s *server) listMarksV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[markListV2Query](r)
	canonical := model.CanonicalLogin(actor.ID)
	// Every kind and the agent kind take both logins; the other kinds take the one that keys them.
	args := []any{canonical, actor.ID, query.Limit, query.Offset}
	key := marksPageKey{}
	if query.Kind != nil {
		key.kind = *query.Kind
		switch key.kind {
		case "agent":
		case "issue":
			args = []any{actor.ID, query.Limit, query.Offset}
		default:
			args = []any{canonical, query.Limit, query.Offset}
		}
	}
	if len(query.ID) > 0 {
		textIDs, uuidIDs := uniqueMarkIDs(query.ID)
		switch spec := marksPageSpecs[key.kind]; {
		case key.kind == "":
			key.filterText = true
			args = append(args, textIDs)
			if len(uuidIDs) > 0 {
				key.filterUUID = true
				args = append(args, uuidIDs)
			}
		case !spec.isUUID:
			key.filterText = true
			args = append(args, textIDs)
		case len(uuidIDs) == 0:
			WriteJSON(w, http.StatusOK, newPage([]markV2{}, 0, query.pageQuery))
			return
		default:
			key.filterUUID = true
			args = append(args, uuidIDs)
		}
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), marksPageQueries[key], args...)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read a page of marks: %w", err))
		return
	}
	defer rows.Close()
	var total int
	items := make([]markV2, 0, query.Limit)
	for rows.Next() {
		rowTotal, mark, hasMark, err := scanMarksPageRow(rows)
		if err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("scan a page of marks: %w", err))
			return
		}
		total = rowTotal
		if hasMark {
			items = append(items, mark)
		}
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read a page of marks: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query.pageQuery))
}

func (s *server) getMarkV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if !s.requireMarkTarget(w, r, kind, id) {
		return
	}
	mark, err := s.markOf(r.Context(), actor, kind, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, mark)
}

func (s *server) patchMarkV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if _, ok := s.writeMarks(w, r, actor, []markWrite{{kind: kind, id: id, arm: v2BodyArm(r)}}); !ok {
		return
	}
	mark, err := s.markOf(r.Context(), actor, kind, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, mark)
}

func (s *server) patchMarksV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	body := v2Body[marksPatchV2Input](r)
	var updated int
	switch {
	case len(body.Items) > 0 && (body.Filter != nil || body.Set != nil):
		writeError(w, r, apicode.InvalidQuery, "name items, or a filter with set, not both")
		return
	case len(body.Items) > 0:
		writes := make([]markWrite, 0, len(body.Items))
		named := map[string]bool{}
		for _, item := range body.Items {
			write, err := markItemWrite(item)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if named[write.kind+"/"+write.id] {
				writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("items names the %s mark on %s twice", write.kind, write.id))
				return
			}
			named[write.kind+"/"+write.id] = true
			writes = append(writes, write)
		}
		if updated, ok = s.writeMarks(w, r, actor, writes); !ok {
			return
		}
	case body.Set == nil:
		writeError(w, r, apicode.InvalidQuery, "name items, or a filter with set: set is what the narrowing's threads take")
		return
	default:
		if updated, ok = s.patchMarksByFilter(w, r, actor, body.Filter, *body.Set); !ok {
			return
		}
	}
	WriteJSON(w, http.StatusOK, markUpdatesV2{Updated: updated})
}

type markWrite struct {
	kind, id string
	arm      any
}

func markItemWrite(item markItemV2) (markWrite, error) {
	arm, known := markArms[item.Kind]
	if !known {
		return markWrite{}, errorf(apicode.InvalidKind, "kind must be one of %s", strings.Join(slices.Sorted(maps.Keys(markArms)), ", "))
	}
	value := reflect.New(reflect.TypeOf(arm))
	if err := json.Unmarshal(item.members, value.Interface()); err != nil {
		return markWrite{}, errorf(apicode.InvalidJSON, "the %s mark on %s: %v", item.Kind, item.ID, err)
	}
	return markWrite{kind: item.Kind, id: markTargetID(item.Kind, item.ID), arm: value.Elem().Interface()}, nil
}

type markStep func(ctx context.Context, tx pgx.Tx, held markHeld) (int, []model.Event, error)

type markHeld map[string]struct{}

func markEvents(event *model.Event) (int, []model.Event) {
	if event == nil {
		return 0, nil
	}
	return 1, []model.Event{*event}
}

type markDismissals struct {
	dismiss, restore inboxDismissRows
	read             []string
	issues, asks     []string
}

var namedRowsScope = inboxReadScope{reply: true, agent: true, priorityNone: true, projectNone: true, urgencyNone: true}

type markStale struct {
	mark markV2
}

func (stale *markStale) Error() string { return (&userStateStale{}).Error() }

// (markHiddenMarkTargets, by the rule withinSeenDocument and withinSeenTarget state).
func (s *server) writeMarks(w http.ResponseWriter, r *http.Request, actor model.Actor, writes []markWrite) (int, bool) {
	r, err := s.markHiddenMarkTargets(r, writes)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return 0, false
	}
	for _, write := range writes {
		if !s.requireMarkTarget(w, r, write.kind, write.id) {
			return 0, false
		}
	}
	dismissals := markDismissals{
		dismiss: inboxDismissRows{seenVersions: map[string]int64{}, seenNewest: map[string]string{}},
	}
	var steps []markStep
	for _, write := range writes {
		step, ok := s.planMarkWrite(w, r, actor, write, &dismissals)
		if !ok {
			return 0, false
		}
		if step != nil {
			steps = append(steps, step)
		}
	}
	updated, events, err := s.writeMarksIn(r.Context(), actor, steps, dismissals)
	var stale *markStale
	if errors.As(err, &stale) {
		code, status := refusalPair(r, apicode.StateStale)
		WriteJSON(w, status, markStaleV2{Code: code, Error: stale.Error(), State: stale.mark})
		return 0, false
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return 0, false
	}
	s.publish(r.Context(), events...)
	return updated, true
}

// checks in front of it (withinSeenDocument, withinSeenTarget), so this reads nothing for it, nor
func (s *server) markHiddenMarkTargets(r *http.Request, writes []markWrite) (*http.Request, error) {
	if r.PathValue("kind") != "" {
		return r, nil
	}
	var documents, asks []string
	for _, write := range writes {
		canonical, ok := postgresUUID(write.id)
		switch {
		case !ok:
		case write.kind == "document":
			documents = append(documents, canonical)
		case write.kind == "ask", write.kind == "thread":
			asks = append(asks, canonical)
		}
	}
	return s.markHiddenTargets(r, documents, asks)
}

func (s *server) writeMarksIn(ctx context.Context, actor model.Actor, steps []markStep, dismissals markDismissals) (int, []model.Event, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return 0, nil, fmt.Errorf("bound the marks' statements: %w", err)
	}
	login := model.CanonicalLogin(actor.ID)
	if err := lockPersonMarks(ctx, tx, login, marksAlone); err != nil {
		return 0, nil, err
	}
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.restore} {
		slices.Sort(rows.threads)
		slices.Sort(rows.roots)
		slices.Sort(rows.seenUnread)
		rows.seenUnread = slices.Compact(rows.seenUnread)
	}
	asked := dismissals.dismiss.named() || dismissals.restore.named()
	threads := slices.Concat(dismissals.read, dismissals.dismiss.threads, dismissals.restore.threads)
	slices.Sort(threads)
	threads = slices.Compact(threads)
	owners := store.LockOwnersShared
	if len(dismissals.read) > 0 {
		owners = store.LockOwners
	}
	held, roots, err := lockMarkThreads(ctx, tx, actor, login, threads, dismissals.dismiss.roots, owners)
	if err != nil {
		return 0, nil, err
	}
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.restore} {
		rows.threads = slices.DeleteFunc(rows.threads, func(thread string) bool {
			_, taken := held[thread]
			return !taken
		})
	}
	dismissals.dismiss.roots = roots
	updated := 0
	dismissed := 0
	var events []model.Event
	for _, pass := range []struct {
		rows    inboxDismissRows
		restore bool
	}{{dismissals.dismiss, false}, {dismissals.restore, true}} {
		if !pass.rows.named() {
			continue
		}
		changed, newlyDismissed, announced, err := s.dismissInboxThreadsIn(ctx, tx, actor,
			inboxDismissPlanOf(inboxDismissRequest{Restore: pass.restore}), pass.rows, namedRowsScope)
		if err != nil {
			return 0, nil, err
		}
		dismissed += newlyDismissed
		updated += changed
		events = append(events, announced...)
	}
	if err := lockMarkProjects(ctx, tx, login, dismissals.issues, dismissals.asks, threads); err != nil {
		return 0, nil, err
	}
	for _, step := range steps {
		changed, announced, err := step(ctx, tx, held)
		if err != nil {
			return 0, nil, err
		}
		updated += changed
		events = append(events, announced...)
	}
	appended := make([]model.Event, 0, len(events))
	if len(events) > 0 {
		if err := s.deps.Events.LockOwners(ctx, tx, events...); err != nil {
			return 0, nil, fmt.Errorf("lock the changed marks' projects: %w", err)
		}
		for _, event := range events {
			written, err := s.appendEvent(ctx, tx, event)
			if err != nil {
				return 0, nil, err
			}
			appended = append(appended, written)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	if asked {
		accesslog.NoteInboxDismissed(ctx, dismissed)
	}
	return updated, appended, nil
}

func lockMarkThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string, threads, roots []string,
	owners func(context.Context, store.OwnerLocker, ...store.Owner) error,
) (markHeld, []string, error) {
	read := newInboxReadThreads()
	if len(threads) > 0 {
		if err := readInboxReplyRows(ctx, tx, &read, inboxDismissNamedThreads, login, threads); err != nil {
			return nil, nil, err
		}
	}
	if len(roots) > 0 {
		if err := readInboxAgentRows(ctx, tx, &read, inboxDismissAgentByID, append(unreadDirectRepliesArgs(actor.ID, nil), roots)); err != nil {
			return nil, nil, err
		}
	}
	if err := lockInboxReadOwners(ctx, tx, read, owners); err != nil {
		return nil, nil, err
	}
	if len(read.agentRoots) > 0 {
		if _, err := tx.Exec(ctx, inboxDismissLockAgentRoots, read.agentRoots); err != nil {
			return nil, nil, fmt.Errorf("lock the agent threads' roots: %w", err)
		}
	}
	var held markHeld
	if len(read.threads) > 0 {
		if _, err := tx.Exec(ctx, inboxReadLockThreads, login, read.threads); err != nil {
			return nil, nil, fmt.Errorf("lock the caller's threads: %w", err)
		}
		held = make(markHeld, len(read.threads))
		for _, thread := range read.threads {
			held[thread] = struct{}{}
		}
	}
	return held, read.agentRoots, nil
}

const markProjects = `
	select project_key from (
		select project_key from issues where key = any($1::text[])
		union
		select coalesce(i.project_key, ar.project_key)
		from asks a
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where a.id = any($2::uuid[])
		union
		select project_key from user_threads where login = $3 and thread_id = any($4::uuid[])
	) named
	where project_key is not null`

func lockMarkProjects(ctx context.Context, tx pgx.Tx, login string, issues, asks, threads []string) error {
	if len(issues) == 0 && len(asks) == 0 && len(threads) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, markProjects, issues, asks, login, threads)
	if err != nil {
		return fmt.Errorf("read the marks' projects: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the marks' projects: %w", err)
	}
	projects := make([]store.Owner, 0, len(keys))
	for _, key := range keys {
		projects = append(projects, store.ProjectOwner(key))
	}
	if err := store.LockOwners(ctx, tx, projects...); err != nil {
		return fmt.Errorf("lock the marks' projects: %w", err)
	}
	return nil
}

func (s *server) planMarkWrite(w http.ResponseWriter, r *http.Request, actor model.Actor, write markWrite, dismissals *markDismissals) (markStep, bool) {
	switch input := write.arm.(type) {
	case issueMarkV2Input:
		dismissals.issues = append(dismissals.issues, write.id)
		acting, ok := actSessionFromBody(w, r, actor, input.Actor)
		if !ok {
			return nil, false
		}
		if err := lastReadSeqRefusal(input.LastReadSeq); err != nil {
			s.writeHandlerError(w, r, err)
			return nil, false
		}
		if input.PinnedItems != nil {
			warnOfALoneCR(r, "pinned_items", (*input.PinnedItems)...)
		}
		state := userIssueStateInput{Pinned: input.Pinned, LastReadSeq: input.LastReadSeq, Dismissed: input.PinnedItems, Seq: input.Seq}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			_, event, err := s.writeUserIssueStateIn(ctx, tx, acting, write.id, state)
			var stale *userStateStale
			if errors.As(err, &stale) {
				return 0, nil, &markStale{mark: issueMark(write.id, stale.state)}
			}
			if err != nil {
				return 0, nil, err
			}
			return 1, []model.Event{event}, nil
		}, true
	case agentMarkV2Input:
		parsed, err := parseUserAgentStateInput(s.clock().Now(), write.id, userAgentStateInput(input))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return nil, false
		}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			announced, err := s.writeUserAgentStateIn(ctx, tx, actor, write.id, parsed)
			if err != nil || !announced {
				return 0, nil, err
			}
			return 1, []model.Event{userAgentStateEvent(actor, write.id)}, nil
		}, true
	case documentMarkV2Input:
		if input.ReadVersion == nil || *input.ReadVersion < 0 || !fitsIntegerColumn(*input.ReadVersion) {
			writeError(w, r, apicode.InvalidState, fmt.Sprintf("read_version must be a whole number from 0 to %d", maxIntegerColumn))
			return nil, false
		}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			_, err := writeDocumentRead(ctx, tx, model.CanonicalLogin(actor.ID), write.id, *input.ReadVersion)
			return 1, nil, err
		}, true
	case threadMarkV2Input:
		return s.planThreadMark(w, r, actor, write.id, input, dismissals)
	case messageMarkV2Input:
		return planMessageMark(w, r, write.id, input, dismissals)
	case askMarkV2Input:
		dismissals.asks = append(dismissals.asks, write.id)
		return s.planAskMark(w, r, actor, write.id, input)
	}
	s.writeHandlerError(w, r, fmt.Errorf("a %s mark's write was read as %T, which no kind's arm is", write.kind, write.arm))
	return nil, false
}

func (s *server) planThreadMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input threadMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	if input.ReadThrough == nil && input.Dismissed == nil {
		writeError(w, r, apicode.InvalidState, "read_through or dismissed is required")
		return nil, false
	}
	if input.ReadThrough != nil {
		if _, err := parseAgentStateCutoff(s.clock().Now(), "read_through", input.ReadThrough); err != nil {
			s.writeHandlerError(w, r, err)
			return nil, false
		}
	}
	switch {
	case input.Dismissed == nil:
	case !*input.Dismissed:
		dismissals.restore.threads = append(dismissals.restore.threads, id)
	case input.Version == nil || *input.Version < 0:
		writeError(w, r, apicode.InvalidState, "dismissed true takes version, the thread's version as GET "+
			"/api/v2/me/threads answered it, a non-negative integer: a dismissal is written only while the thread still holds it")
		return nil, false
	default:
		dismissals.dismiss.threads = append(dismissals.dismiss.threads, id)
		dismissals.dismiss.seenVersions[id] = *input.Version
	}
	if input.ReadThrough == nil {
		return nil, true
	}
	dismissals.read = append(dismissals.read, id)
	return func(ctx context.Context, tx pgx.Tx, held markHeld) (int, []model.Event, error) {
		if _, taken := held[id]; !taken {
			return 0, nil, nil
		}
		event, err := s.moveThreadReadIn(ctx, tx, actor, id, *input.ReadThrough)
		changed, events := markEvents(event)
		return changed, events, err
	}, true
}

func planMessageMark(w http.ResponseWriter, r *http.Request, id string, input messageMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	const takes = "dismissed true takes newest_reply and unread_replies, each a message id: the newest session reply " +
		"the page drew in the thread and the replies it drew as unread"
	switch {
	case input.Dismissed == nil:
		writeError(w, r, apicode.InvalidState, "dismissed is required")
		return nil, false
	case !*input.Dismissed:
		dismissals.restore.roots = append(dismissals.restore.roots, id)
		return nil, true
	case input.NewestReply == nil || input.UnreadReplies == nil:
		writeError(w, r, apicode.InvalidState, takes)
		return nil, false
	}
	newest, err := uuid.Parse(*input.NewestReply)
	if err != nil {
		writeError(w, r, apicode.InvalidState, takes)
		return nil, false
	}
	unread := make([]string, 0, len(*input.UnreadReplies))
	for _, reply := range *input.UnreadReplies {
		parsed, err := uuid.Parse(reply)
		if err != nil {
			writeError(w, r, apicode.InvalidState, takes)
			return nil, false
		}
		unread = append(unread, parsed.String())
	}
	dismissals.dismiss.roots = append(dismissals.dismiss.roots, id)
	dismissals.dismiss.seenNewest[id] = newest.String()
	dismissals.dismiss.seenUnread = append(dismissals.dismiss.seenUnread, unread...)
	return nil, true
}

func (s *server) planAskMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input askMarkV2Input) (markStep, bool) {
	if len(input.SnoozedUntil) == 0 {
		writeError(w, r, apicode.SnoozeInput, "snoozed_until is required: the time to snooze the ask until, or null to un-snooze it")
		return nil, false
	}
	if string(input.SnoozedUntil) == "null" {
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			event, err := s.unsnoozeAskIn(ctx, tx, actor, id)
			changed, events := markEvents(event)
			return changed, events, err
		}, true
	}
	var text string
	var until time.Time
	err := json.Unmarshal(input.SnoozedUntil, &text)
	if err == nil {
		until, err = time.Parse(time.RFC3339, text)
	}
	if err != nil {
		writeError(w, r, apicode.SnoozeInput, "snoozed_until must be an RFC3339 timestamp, or null to un-snooze the ask")
		return nil, false
	}
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
		_, event, err := s.snoozeAskIn(ctx, tx, actor, id, until)
		changed, events := markEvents(event)
		return changed, events, err
	}, true
}

const restoreThroughAll = "infinity"

func (s *server) patchMarksByFilter(w http.ResponseWriter, r *http.Request, actor model.Actor, filter *inboxThreadFilters, set markSetV2) (int, bool) {
	var filters inboxThreadFilters
	if filter != nil {
		filters = *filter
	}
	scope, err := parseInboxReadScope(filters)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return 0, false
	}
	checked := func(name string, mark *string) bool {
		if _, err := parseAgentStateCutoff(s.clock().Now(), name, mark); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		return true
	}
	var changed int
	var events []model.Event
	switch {
	case set.ReadThrough != nil && set.DismissedThrough == nil && set.Dismissed == nil:
		if !checked("read_through", set.ReadThrough) {
			return 0, false
		}
		changed, events, err = s.markInboxReadThreads(r, actor, *set.ReadThrough, scope)
	case set.ReadThrough == nil && set.DismissedThrough != nil && (set.Dismissed == nil || *set.Dismissed):
		if !checked("dismissed_through", set.DismissedThrough) {
			return 0, false
		}
		changed, events, err = s.dismissInboxThreads(r, actor,
			inboxDismissPlanOf(inboxDismissRequest{DismissThrough: set.DismissedThrough}), inboxDismissRows{}, scope)
	case set.ReadThrough == nil && set.Dismissed != nil && !*set.Dismissed:
		through := restoreThroughAll
		if set.DismissedThrough != nil {
			if !checked("dismissed_through", set.DismissedThrough) {
				return 0, false
			}
			through = *set.DismissedThrough
		}
		changed, events, err = s.dismissInboxThreads(r, actor,
			inboxDismissPlanOf(inboxDismissRequest{DismissThrough: &through, Restore: true}), inboxDismissRows{}, scope)
	default:
		writeError(w, r, apicode.InvalidState, "set takes read_through, dismissed_through, or dismissed false "+
			"(with dismissed_through to bound the restore), one of the three")
		return 0, false
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return 0, false
	}
	s.publish(r.Context(), events...)
	return changed, true
}
