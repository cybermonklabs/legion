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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	agentTokenMissingRefusal = apicode.Refusal{Condition: apicode.AgentTokenMissing, Code: apicode.AgentTokenNotFound}

	threadMissingRefusal = apicode.Refusal{Condition: apicode.ThreadMissing, Code: apicode.ThreadNotFound}
)

func markTargetRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal, threadMissingRefusal,
		core.MessageMissingRefusal, core.AskMissingRefusal,
		{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind},
	}
}

func markWriteRefusals() []apicode.Refusal {
	return append(markTargetRefusals(),
		apicode.Refusal{Condition: apicode.MarkStateInvalid, Code: apicode.InvalidState},
		apicode.Refusal{Condition: apicode.SnoozeInvalid, Code: apicode.SnoozeInput},
		apicode.Refusal{Condition: apicode.MarkStateMoved, Code: apicode.StateStale},
		apicode.Refusal{Condition: apicode.MarkSessionUnread, Code: apicode.SessionScope},
	)
}

var tokenScopesInvalidRefusal = apicode.Refusal{Condition: apicode.TokenScopesInvalid, Code: apicode.TokenScopesInput}

var markKinds = []string{"issue", "agent", "document", "thread", "message", "ask"}

var markArms = map[string]reflect.Type{
	"issue":    reflect.TypeFor[issueMarkV2Input](),
	"agent":    reflect.TypeFor[agentMarkV2Input](),
	"document": reflect.TypeFor[documentMarkV2Input](),
	"thread":   reflect.TypeFor[threadMarkV2Input](),
	"message":  reflect.TypeFor[messageMarkV2Input](),
	"ask":      reflect.TypeFor[askMarkV2Input](),
}

const markText = "A mark is the caller's own state on one object, a field that is null left " +
	"out: issue (id an issue key), pinned_items the markers of the issue's " +
	"pinned items; agent (id a session) {cleared_before, read_through, unread_replies, pinned, pinned_at}, " +
	"unread_replies the session's replies to the caller's direct messages newer than both marks and not read by id; " +
	"document (id a document); thread (id an ask, or the root of a comment or an issue " +
	"message thread), a row for a thread the caller can still read and joined by writing or being mentioned; " +
	"message (id the root of a direct conversation); ask snoozed_until"

const hiddenAgentMarkText = "While a project is private, only the person's own sign-in writes the mark of an agent " +
	"session that the credential does not read: any other credential gets 403 SESSION_SCOPE, whether or not the " +
	"session exists."

const markWriteText = "issue: each field replaces the stored " +
	"one (last_read_seq from 0 to 2147483647, the largest event position the store holds), and a seq not above the " +
	"stored one is 409 STATE_STALE with the stored mark as " +
	"state; every write appends user_state.updated. agent, " +
	"at least one: cleared_before replaces, read_through moves forward only, each RFC3339 and no more than a minute " +
	"ahead of the server, read_replies marks the session's own replies read by id, and pinned pins the session to the " +
	"caller's sidebar or unpins it. " + hiddenAgentMarkText + " document read_version: replaces, from 0 to 2147483647 (the largest version " +
	"number the store holds). thread, at least one of " +
	"read_through and dismissed: read_through moves forward only, and dismissed true, which takes the version " +
	"GET /api/v2/me/threads answered for the thread, takes it out of the Inbox and marks it read only while that " +
	"version is still the thread's, so a dismissal buries no write nobody has read; dismissed false puts it back. " +
	"A thread the caller cannot read answers 404 THREAD_NOT_FOUND. " +
	"message: dismissed true, which takes the newest session reply and the " +
	"unread replies the page drew in the thread, takes it out of the Inbox only while those are still the thread's; " +
	"dismissed false puts it back. A message the caller cannot read answers 404 MESSAGE_NOT_FOUND. " +
	"For thread and message marks, dismissed false also ends a mute. " +
	"The muted response field describes a mute set through POST /api/v2/me/inbox/mute. " +
	"ask snoozed_until: an RFC3339 time in the future replaces the snooze, and null " +
	"un-snoozes. A field of the wrong JSON type is 400 INVALID_JSON, a value its field refuses 400 INVALID_STATE, but " +
	"an issue mark's actor naming a session other than the one the credential proved, or one a " +
	"secrets-broker token proved last for another person, 403 " +
	"ACTOR_SESSION_MISMATCH, and a snooze that is missing, malformed or not in the future 400 SNOOZE_INPUT."

func v2TokenIDs() *core.IdRoute { return &core.IdRoute{Reason: "a personal agent token id"} }

func v2MarkIDs() *core.IdRoute {
	return &core.IdRoute{Reason: "a mark's target by its kind: an issue key, a session, or the id of a document, a thread, a message or an ask"}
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
	Admin          bool     `json:"admin"`
}

func (s *server) getMeV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	me := meOf(r, actor, human)
	me.MemberKind = core.MemberKindOf(viewer, resolved)
	me.Admin = s.AdminReaches(r, viewer, "")
	core.WriteJSON(w, http.StatusOK, me)
}

func meOf(r *http.Request, actor model.Actor, human bool) meV2 {
	me := meV2{Kind: "agent", Project: actor.Project, Service: actor.Service, Scopes: core.WhoamiScopes(actor.Credential)}
	switch {
	case human:
		me.Kind, me.Person, me.Project, me.Service = "user", new(actor.ID), nil, nil
	case actor.Owner != nil && (actor.Credential == nil || !actor.Credential.ResultsOnly):
		me.Person = new(model.CanonicalLogin(*actor.Owner))
	}
	if !human && actor.Kind == "session" && actor.ID != "" {
		me.Session = new(actor.ID)
	}
	if actor.Credential != nil && !actor.Credential.Cut.IsZero() {
		me.Cut = new(core.CutText(actor.Credential.Cut))
	}
	if !human && actor.Credential != nil && actor.Credential.ProjectScope != "" {
		me.ProjectScope = new(actor.Credential.ProjectScope)
	}
	_, broker := ciphertoken.Presented(r)
	me.SignInRequired = core.SignInRefusal(actor, broker) != nil
	return me
}

type agentTokensV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *server) listAgentTokensV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	tokens, err := s.agentTokensOf(r, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(tokens, core.V2Query[agentTokensV2Query](r).PageQuery))
}

func (s *server) createAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.createAgentTokenFrom(w, r, actor, core.V2Body[createAgentTokenInput](r))
}

func missingAgentTokenV2(id string) error {
	return core.Errorf(apicode.AgentTokenNotFound, "you hold no agent token %s", id)
}

func (s *server) authorizeStoredAgentTokenV2(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	return s.authorizeStoredAgentToken(w, r, missingAgentTokenV2(r.PathValue("id")))
}

func (s *server) revokeAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	reach, held := s.requireAgentToken(w, r, actor.ID, missingAgentTokenV2(r.PathValue("id")))
	if !held {
		return
	}
	revoked, err := s.revokeAgentTokenOf(r.Context(), r.PathValue("id"), actor.ID, reach)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !revoked {
		s.WriteHandlerError(w, r, missingAgentTokenV2(r.PathValue("id")))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) updateAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	reach, held := s.requireAgentToken(w, r, actor.ID, missingAgentTokenV2(r.PathValue("id")))
	if !held {
		return
	}
	s.updateAgentTokenScopesFrom(w, r, actor, reach, core.V2Body[updateAgentTokenScopesInput](r))
}

type markStaleV2 struct {
	Code  string      `json:"code"`
	Error string      `json:"error"`
	State core.MarkV2 `json:"state"`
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

var _ routing.SessionAddressing = agentMarkV2Input{}

func (agentMarkV2Input) SessionsAddressed(r *http.Request) []string {
	return []string{r.PathValue("id")}
}

type marksPatchV2Input struct {
	Items  []markItemV2        `json:"items"`
	Filter *inboxThreadFilters `json:"filter"`
	Set    *markSetV2          `json:"set"`
}

var _ routing.SessionAddressing = marksPatchV2Input{}

func (body marksPatchV2Input) SessionsAddressed(*http.Request) []string {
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
	core.PageQuery `dispatch:"private"`
	Kind           *string  `query:"kind" enum:"issue,agent,document,thread,message,ask"`
	ID             []string `query:"id"`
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

func textMarkKind(kind string) bool {
	return kind == "issue" || kind == "agent"
}

var threadTargetExists = `select exists (` + core.VisibleThreadTarget + `)`

var messageTargetExists = `
	with reader as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select exists (select 1 from messages m cross join reader where m.id = $1 and ` + access.MessageClause("m", "reader.arg") + `)`

func heldToSight(kind string) bool { return kind == "thread" || kind == "message" }

func (s *server) requireReadableMarkTarget(w http.ResponseWriter, r *http.Request, kind, id string) bool {
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if kind == "message" {
		return s.RequireHeldV2(w, r, id, "message", messageTargetExists, core.MissingMessageV2(id), credential)
	}
	return s.RequireHeldV2(w, r, id, "thread", threadTargetExists, core.MissingThreadMark(id), credential)
}

func (s *server) authorizeStoredMark(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	kind := r.PathValue("kind")
	return !heldToSight(kind) && !core.ViewerHidesRows(r.Context()) || s.requireMarkTarget(w, r, kind, r.PathValue("id"))
}

func (s *server) requireMarkedDocument(w http.ResponseWriter, r *http.Request, id string) bool {
	if viewer, _ := core.ViewerFrom(r.Context()); core.ViewerHidesRows(r.Context()) {
		found, sees, err := core.ReadSightRow(r.Context(), s.Database(), core.ProjectPathArtifactForAPI, core.StepPath{"id": id}, viewer)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
		if canonical, valid := access.CanonicalID(id); valid && found && !sees {
			r = core.MarkHidden(r, []string{canonical}, nil)
		}
	}
	return s.RequireArtifactV2(w, r, id)
}

func (s *server) requireMarkedDocument(w http.ResponseWriter, r *http.Request, id string) bool {
	if viewer, _ := core.ViewerFrom(r.Context()); core.ViewerHidesRows(r.Context()) {
		found, sees, err := core.ReadSightRow(r.Context(), s.Database(), core.ProjectPathArtifactForAPI, core.StepPath{"id": id}, viewer)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
		if canonical, valid := access.CanonicalID(id); valid && found && !sees {
			r = core.MarkHidden(r, []string{canonical}, nil)
		}
	}
	return s.RequireArtifactV2(w, r, id)
}

func (s *server) requireMarkTarget(w http.ResponseWriter, r *http.Request, kind, id string) bool {
	switch kind {
	case "issue":
		return s.RequireIssueV2(w, r, id)
	case "agent":
		return true
	case "document":
		return s.requireMarkedDocument(w, r, id)
	case "thread", "message":
		return r.PathValue("kind") == "" || s.requireReadableMarkTarget(w, r, kind, id)
	case "ask":
		held, err := s.AskReads().Held(r.Context(), id)
		if err == nil && !held {
			err = askroutes.NoAsk(id)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
		}
		return err == nil
	}
	core.WriteError(w, r, apicode.InvalidKind, "kind must be one of "+strings.Join(slices.Sorted(maps.Keys(markArms)), ", "))
	return false
}

type marksPageSpec struct {
	kind            string
	kindOrd         int
	isUUID          bool
	table, idColumn string
	rawLogin        bool
}

var marksPageSpecs = func() map[string]marksPageSpec {
	stored := map[string]marksPageSpec{
		"issue":    {table: "user_issue_state", idColumn: "issue_key", rawLogin: true},
		"document": {table: "user_document_reads", idColumn: "artifact_id"},
		"thread":   {table: "user_threads", idColumn: "thread_id"},
		"message":  {table: "user_agent_thread_dismissed", idColumn: "message_id"},
		"ask":      {table: askrows.SnoozedUnchecked + " snoozed", idColumn: "ask_id"},
	}
	specs := make(map[string]marksPageSpec, len(markKinds))
	for index, kind := range markKinds {
		spec := stored[kind]
		spec.kind, spec.kindOrd, spec.isUUID = kind, index+1, !textMarkKind(kind)
		specs[kind] = spec
	}
	return specs
}()

func (spec marksPageSpec) login(canonicalParam, rawParam string) string {
	if spec.rawLogin {
		return rawParam
	}
	return canonicalParam
}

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

const marksViewer = "(select arg from viewer)"

func (spec marksPageSpec) kept(held bool) string {
	kept := ""
	switch spec.kind {
	case "document":
		kept = ` and not exists (select 1 from artifact_deletions d where d.artifact_id = ` + spec.table + `.` + spec.idColumn +
			` and d.deleted_at is not null)`
	case "thread":
		kept = ` and ` + inboxsql.ThreadVisible(spec.table+".project_key", marksViewer)
	}
	if !held {
		return kept
	}
	switch spec.kind {
	case "issue":
		kept += ` and ` + access.ProjectClause(access.KeyProjectSQL(spec.idColumn), marksViewer)
	case "document":
		kept += ` and exists (select 1 from artifacts marked where marked.id = ` + spec.table + `.` + spec.idColumn +
			` and ` + access.DocumentClause("marked", marksViewer) + ` offset 0)`
	case "message":
		kept += ` and exists (select 1 from messages marked where marked.id = ` + spec.table + `.` + spec.idColumn +
			` and ` + access.MessageClause("marked", marksViewer) + ` offset 0)`
	case "ask":
		kept += ` and exists (select 1 from ` + askrows.Seen(marksViewer, askrows.ID) + ` marked where marked.id = snoozed.` + spec.idColumn + ` offset 0)`
	}
	return kept
}

func marksViewerCTE(credentialParam string) string {
	return `viewer as materialized (select ` + access.ResolveArgumentSQL(credentialParam) + ` as arg)`
}

type marksPageKey struct {
	kind       string
	filterText bool
	filterUUID bool
	held       bool
}

func (key marksPageKey) bindsViewer() bool {
	return key.held || key.kind == "thread" || (key.kind == "" && key.filterText == key.filterUUID)
}

var marksPageQueries = buildMarksPageQueries()

func buildMarksPageQueries() map[marksPageKey]string {
	queries := make(map[marksPageKey]string, 30)
	textKinds := slices.DeleteFunc(slices.Clone(markKinds), func(kind string) bool { return marksPageSpecs[kind].isUUID })
	for _, held := range []bool{false, true} {
		for _, kind := range markKinds {
			spec := marksPageSpecs[kind]
			queries[marksPageKey{kind: kind, held: held}] = buildSingleKindMarksQuery(spec, false, held)
			queries[marksPageKey{kind: kind, filterText: !spec.isUUID, filterUUID: spec.isUUID, held: held}] = buildSingleKindMarksQuery(spec, true, held)
		}
		queries[marksPageKey{held: held}] = buildMultiKindMarksQuery(markKinds, false, false, held)
		queries[marksPageKey{filterText: true, held: held}] = buildMultiKindMarksQuery(textKinds, true, false, held)
		queries[marksPageKey{filterText: true, filterUUID: true, held: held}] = buildMultiKindMarksQuery(markKinds, true, true, held)
	}
	return queries
}

func agentSeen(session string) string {
	return access.PartyClause(`array['session:' || `+session+`]`, marksViewer)
}

func agentIDsCTE(canonicalParam, rawParam, textParam, credentialParam string) string {
	filter := ""
	if textParam != "" {
		filter = " and session_id = any(" + textParam + "::text[])"
	}
	name, held := "agent_ids", ""
	if credentialParam != "" {
		name, held = "marked_agents", `,
	agent_ids as materialized (
		select session_id from marked_agents marked
		where `+agentSeen("marked.session_id")+`
		   or not (`+credentialParam+`::jsonb->>'agent')::boolean and (
			exists (select 1 from user_agent_read where login = `+canonicalParam+` and session_id = marked.session_id)
			or exists (select 1 from user_agent_state where login = `+rawParam+` and session_id = marked.session_id)
			or exists (select 1 from user_agent_pin where login = `+canonicalParam+` and session_id = marked.session_id))
	)`
	}
	return name + ` as materialized (
		select session_id from (select session_id from user_agent_read where login = ` + canonicalParam + filter + ` order by session_id) r
		union
		select session_id from (select session_id from user_agent_state where login = ` + rawParam + filter + ` order by session_id) s
		union
		select session_id from (select session_id from user_agent_unread where login = ` + canonicalParam + filter + ` order by session_id) u
		union
		select session_id from (select session_id from user_agent_pin where login = ` + canonicalParam + filter + ` order by session_id) p
	)` + held
}

func markKindTotalExpr(spec marksPageSpec, held bool, canonicalParam, rawParam, textParam, uuidParam string) string {
	if spec.kind == "agent" {
		return `(select count(*) from agent_ids)`
	}
	return `(select count(*) from (select ` + spec.idColumn + ` from ` + spec.table + ` where login = ` +
		spec.login(canonicalParam, rawParam) + spec.idFilter(textParam, uuidParam) + spec.kept(held) + ` order by ` + spec.idColumn + `) c)`
}

func markKindHydrateArm(spec marksPageSpec, held bool, canonicalParam, rawParam string, multiKind bool) string {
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
		counted := ""
		if held {
			counted = ` and ` + agentSeen("p.id")
		}
		return `select ` + ord + ` as kind_ord, 'agent'::text as kind, p.id,
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			s.cleared_before, r.read_through, coalesce(un.unread, 0) as unread_replies, pin.pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			null::timestamptz as dismissed_at, null::bool as muted, null::bigint as version,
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
			where login = ` + canonicalParam + ` and session_id = p.id` + counted + ` offset 0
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
	var columns string
	switch spec.kind {
	case "issue":
		columns = `
			u.pinned, u.last_read_seq, u.dismissed, u.seq,
			null::timestamptz as cleared_before, null::timestamptz as read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			null::timestamptz as dismissed_at, null::bool as muted, null::bigint as version,
			null::timestamptz as snoozed_until`
	case "document":
		columns = `
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			null::timestamptz as cleared_before, null::timestamptz as read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			u.version as read_version, u.read_at,
			null::timestamptz as dismissed_at, null::bool as muted, null::bigint as version,
			null::timestamptz as snoozed_until`
	case "thread":
		columns = `
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			null::timestamptz as cleared_before, u.read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			u.dismissed_at, u.muted, u.version,
			null::timestamptz as snoozed_until`
	case "message":
		columns = `
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			null::timestamptz as cleared_before, null::timestamptz as read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			u.dismissed_at, u.muted, null::bigint as version,
			null::timestamptz as snoozed_until`
	case "ask":
		columns = `
			null::bool as pinned, null::int as last_read_seq, null::jsonb as dismissed, null::bigint as seq,
			null::timestamptz as cleared_before, null::timestamptz as read_through,
			null::int as unread_replies, null::timestamptz as pinned_at,
			null::int as read_version, null::timestamptz as read_at,
			null::timestamptz as dismissed_at, null::bool as muted, null::bigint as version,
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
	       hydrated.read_version, hydrated.read_at, hydrated.dismissed_at, hydrated.muted, hydrated.version, hydrated.snoozed_until
	from (values (true)) as one (present)
	left join hydrated on true`

func buildSingleKindMarksQuery(spec marksPageSpec, filterIDs, held bool) string {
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
	credentialParam := ""
	if held || spec.kind == "thread" {
		last := 3
		if spec.kind == "agent" {
			last++
		}
		if filterIDs {
			last++
		}
		credentialParam = fmt.Sprintf("$%d", last+1)
		ctes = append(ctes, marksViewerCTE(credentialParam))
	}
	var pageSQL, orderBy string
	if spec.kind == "agent" {
		ctes = append(ctes, agentIDsCTE(canonicalParam, rawParam, textParam, credentialParam))
		pageSQL = `select session_id as id from agent_ids order by session_id collate "C" limit ` + limitParam + ` offset ` + offsetParam
		orderBy = ` order by hydrated.id collate "C"`
	} else {
		pageSQL = `select ` + spec.idColumn + ` as id from ` + spec.table + ` where login = ` + spec.login(canonicalParam, rawParam) +
			spec.idFilter(textParam, uuidParam) + spec.kept(held) + ` order by ` + spec.idColumn + ` limit ` + limitParam + ` offset ` + offsetParam
		orderBy = ` order by hydrated.id`
		if spec.isUUID {
			orderBy += `::uuid`
		}
	}
	ctes = append(ctes,
		`page as materialized (`+pageSQL+`)`,
		`total as (select `+markKindTotalExpr(spec, held, canonicalParam, rawParam, textParam, uuidParam)+` as n)`,
		`hydrated as (`+markKindHydrateArm(spec, held, canonicalParam, rawParam, false)+`)`,
	)
	return "with " + strings.Join(ctes, ",\n") + marksPageOuterSelectHead + orderBy
}

func buildMultiKindMarksQuery(kinds []string, filterText, filterUUID, held bool) string {
	var textParam, uuidParam string
	nextParam := 5
	if filterText {
		textParam = fmt.Sprintf("$%d", nextParam)
		nextParam++
	}
	if filterUUID {
		uuidParam = fmt.Sprintf("$%d", nextParam)
		nextParam++
	}
	credentialParam := fmt.Sprintf("$%d", nextParam)
	var ctes []string
	if held || slices.Contains(kinds, "thread") {
		ctes = append(ctes, marksViewerCTE(credentialParam))
	}
	if !held {
		credentialParam = ""
	}
	if slices.Contains(kinds, "agent") {
		ctes = append(ctes, agentIDsCTE("$1", "$2", textParam, credentialParam))
	}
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
			pageArms = append(pageArms, `(select `+ord+` as kind_ord, row_number() over (order by t.id) as pos, `+id+` from (select `+spec.idColumn+` as id from `+spec.table+` where login = `+spec.login("$1", "$2")+spec.idFilter(textParam, uuidParam)+spec.kept(held)+` order by `+spec.idColumn+` limit `+capLimit+`) t)`)
		}
		totalTerms = append(totalTerms, markKindTotalExpr(spec, held, "$1", "$2", textParam, uuidParam))
		hydrateArms = append(hydrateArms, markKindHydrateArm(spec, held, "$1", "$2", true))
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

func scanMarksPageRow(rows pgx.Rows) (total int, mark core.MarkV2, ok bool, err error) {
	var kind, id *string
	var pinned, muted *bool
	var lastReadSeq, unreadReplies, readVersion *int
	var dismissed []byte
	var seq, version *int64
	var clearedBefore, readThrough, pinnedAt, readAt, dismissedAt, snoozedUntil *time.Time
	if err := rows.Scan(
		&total, &kind, &id, &pinned, &lastReadSeq, &dismissed, &seq,
		&clearedBefore, &readThrough, &unreadReplies, &pinnedAt,
		&readVersion, &readAt, &dismissedAt, &muted, &version, &snoozedUntil,
	); err != nil {
		return 0, core.MarkV2{}, false, err
	}
	if kind == nil {
		return total, core.MarkV2{}, false, nil
	}
	switch *kind {
	case "issue":
		state := model.UserIssueState{Pinned: *pinned, LastReadSeq: *lastReadSeq, Seq: *seq}
		if err := json.Unmarshal(dismissed, &state.Dismissed); err != nil {
			return 0, core.MarkV2{}, false, err
		}
		return total, core.IssueMark(*id, state), true, nil
	case "agent":
		state := core.UserAgentState{
			ClearedBefore: apiform.TimestampPtr(clearedBefore),
			ReadThrough:   apiform.TimestampPtr(readThrough),
			UnreadReplies: *unreadReplies,
			PinnedAt:      apiform.TimestampPtr(pinnedAt),
		}
		return total, core.AgentMark(*id, state), true, nil
	case "document":
		return total, core.StoredDocumentMark(*id, *readVersion, *readAt), true, nil
	case "thread":
		return total, core.StoredThreadMark(*id, readThrough, dismissedAt, version, *muted), true, nil
	case "message":
		return total, core.StoredMessageMark(*id, *dismissedAt, *muted), true, nil
	case "ask":
		return total, core.StoredAskMark(*id, *snoozedUntil), true, nil
	default:
		return 0, core.MarkV2{}, false, fmt.Errorf("no mark has the kind %q", *kind)
	}
}

func (s *server) listMarksV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[markListV2Query](r)
	canonical := model.CanonicalLogin(actor.ID)
	args := []any{canonical, actor.ID, query.Limit, query.Offset}
	key := marksPageKey{held: core.ViewerHidesRows(r.Context())}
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
			core.WriteJSON(w, http.StatusOK, core.NewPage([]core.MarkV2{}, 0, query.PageQuery))
			return
		default:
			key.filterUUID = true
			args = append(args, uuidIDs)
		}
	}
	if key.bindsViewer() {
		credential, err := s.RequestCredentialArgument(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		args = append(args, credential)
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), marksPageQueries[key], args...)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read a page of marks: %w", err))
		return
	}
	defer rows.Close()
	var total int
	items := make([]core.MarkV2, 0, query.Limit)
	for rows.Next() {
		rowTotal, mark, hasMark, err := scanMarksPageRow(rows)
		if err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("scan a page of marks: %w", err))
			return
		}
		total = rowTotal
		if hasMark {
			items = append(items, mark)
		}
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read a page of marks: %w", err))
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

func (s *server) getMarkV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if !s.requireMarkTarget(w, r, kind, id) {
		return
	}
	mark, err := s.MarkOf(r, actor, kind, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, mark)
}

func (s *server) patchMarkV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if _, ok := s.writeMarks(w, r, actor, []markWrite{{kind: kind, id: id, arm: core.V2BodyArm(r)}}); !ok {
		return
	}
	mark, err := s.MarkOf(r, actor, kind, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, mark)
}

func (s *server) patchMarksV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	body := core.V2Body[marksPatchV2Input](r)
	var updated int
	switch {
	case len(body.Items) > 0 && (body.Filter != nil || body.Set != nil):
		core.WriteError(w, r, apicode.InvalidQuery, "name items, or a filter with set, not both")
		return
	case len(body.Items) > 0:
		writes := make([]markWrite, 0, len(body.Items))
		named := map[string]bool{}
		for _, item := range body.Items {
			write, err := markItemWrite(item)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if named[write.kind+"/"+write.id] {
				core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("items names the %s mark on %s twice", write.kind, write.id))
				return
			}
			named[write.kind+"/"+write.id] = true
			writes = append(writes, write)
		}
		if updated, ok = s.writeMarks(w, r, actor, writes); !ok {
			return
		}
	case body.Set == nil:
		core.WriteError(w, r, apicode.InvalidQuery, "name items, or a filter with set: set is what the narrowing's threads take")
		return
	default:
		if updated, ok = s.patchMarksByFilter(w, r, actor, body.Filter, *body.Set); !ok {
			return
		}
	}
	core.WriteJSON(w, http.StatusOK, markUpdatesV2{Updated: updated})
}

type markWrite struct {
	kind, id string
	arm      any
}

func markItemWrite(item markItemV2) (markWrite, error) {
	arm, known := markArms[item.Kind]
	if !known {
		return markWrite{}, core.Errorf(apicode.InvalidKind, "kind must be one of %s", strings.Join(slices.Sorted(maps.Keys(markArms)), ", "))
	}
	value := reflect.New(arm)
	if err := json.Unmarshal(item.members, value.Interface()); err != nil {
		return markWrite{}, core.Errorf(apicode.InvalidJSON, "the %s mark on %s: %s", item.Kind, item.ID, core.JSONFaultText(err))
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
	mark core.MarkV2
}

func (stale *markStale) Error() string { return (&userStateStale{}).Error() }

// (markHiddenMarkTargets, by the rule withinSeenDocument and withinSeenTarget state).
func (s *server) writeMarks(w http.ResponseWriter, r *http.Request, actor model.Actor, writes []markWrite) (int, bool) {
	r, err := s.markHiddenMarkTargets(r, writes)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return 0, false
	}
	for _, write := range writes {
		if !s.requireMarkTarget(w, r, write.kind, write.id) {
			return 0, false
		}
	}
	if !s.refuseUnreadableTargets(w, r, writes) {
		return 0, false
	}
	dismissals := markDismissals{
		dismiss: inboxDismissRows{
			seenVersions: map[string]int64{},
			seenNewest:   map[string]string{},
			seenUnread:   map[string][]string{},
		},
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
	scope := namedRowsScope
	if len(dismissals.read)+len(dismissals.dismiss.threads)+len(dismissals.restore.threads) > 0 {
		scope.replyCredential, err = s.RequestCredentialArgument(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return 0, false
		}
	}
	updated, events, err := s.writeMarksIn(r.Context(), actor, steps, dismissals, scope)
	var stale *markStale
	if errors.As(err, &stale) {
		core.WriteBody(w, r, apicode.StateStale, 0, func(name string) any {
			return markStaleV2{Code: name, Error: stale.Error(), State: stale.mark}
		})
		return 0, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return 0, false
	}
	s.Publish(r.Context(), events...)
	return updated, true
}

func (s *server) refuseUnreadableTargets(w http.ResponseWriter, r *http.Request, writes []markWrite) bool {
	if r.PathValue("kind") != "" {
		return true
	}
	for _, write := range writes {
		if heldToSight(write.kind) && !s.requireReadableMarkTarget(w, r, write.kind, write.id) {
			return false
		}
	}
	return true
}

// checks in front of it (withinSeenDocument, withinSeenTarget), so this reads nothing for it, nor
func (s *server) markHiddenMarkTargets(r *http.Request, writes []markWrite) (*http.Request, error) {
	if r.PathValue("kind") != "" {
		return r, nil
	}
	var documents, asks, issues []string
	for _, write := range writes {
		canonical, ok := access.CanonicalID(write.id)
		switch {
		case write.kind == "issue":
			issues = append(issues, write.id)
		case !ok:
		case write.kind == "document":
			documents = append(documents, canonical)
		case write.kind == "ask", write.kind == "thread":
			asks = append(asks, canonical)
		}
	}
	r, err := s.markHiddenTargets(r, documents, asks)
	if err != nil {
		return r, err
	}
	hidden, err := core.HiddenIssueKeys(r.Context(), s.Deps.Store.Pool, issues)
	if err != nil || len(hidden) == 0 {
		return r, err
	}
	return core.MarkHidden(r, nil, slices.Sorted(maps.Keys(hidden))), nil
}

func (s *server) writeMarksIn(ctx context.Context, actor model.Actor, steps []markStep, dismissals markDismissals, scope inboxReadScope) (int, []model.Event, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return 0, nil, fmt.Errorf("bound the marks' statements: %w", err)
	}
	login := model.CanonicalLogin(actor.ID)
	if err := core.LockPersonMarks(ctx, tx, login, core.MarksAlone); err != nil {
		return 0, nil, err
	}
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.restore} {
		slices.Sort(rows.threads)
		slices.Sort(rows.roots)
	}
	asked := dismissals.dismiss.named() || dismissals.restore.named()
	threads := slices.Concat(dismissals.read, dismissals.dismiss.threads, dismissals.restore.threads)
	slices.Sort(threads)
	threads = slices.Compact(threads)
	owners := store.LockOwnersShared
	if len(dismissals.read) > 0 {
		owners = store.LockOwners
	}
	held, roots, err := lockMarkThreads(ctx, tx, actor, login, threads, dismissals.dismiss.roots, owners, scope.replyCredential)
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
	passes := []struct {
		rows        inboxDismissRows
		plan        inboxDismissPlan
		read        inboxReadThreads
		agentEvents []model.Event
	}{
		{rows: dismissals.dismiss, plan: inboxDismissPlanOf(inboxDismissRequest{})},
		{rows: dismissals.restore, plan: inboxDismissPlanOf(inboxDismissRequest{Restore: true})},
	}
	for i := range passes {
		pass := &passes[i]
		if !pass.rows.named() {
			continue
		}
		pass.read, err = readInboxDismissThreads(ctx, tx, actor, login, pass.plan, pass.rows, scope)
		if err != nil {
			return 0, nil, err
		}
		changed, newlyDismissed, announced, err := s.dismissInboxAgentThreads(ctx, tx, actor, pass.plan, pass.read)
		if err != nil {
			return 0, nil, err
		}
		dismissed += newlyDismissed
		updated += changed
		pass.agentEvents = announced
	}
	heldThreads := slices.Sorted(maps.Keys(held))
	if err := lockMarkProjects(ctx, tx, login, dismissals.issues, dismissals.asks, heldThreads); err != nil {
		return 0, nil, err
	}
	visible, err := visibleInboxMarkThreads(ctx, tx, login, heldThreads, scope.replyCredential)
	if err != nil {
		return 0, nil, err
	}
	clear(held)
	for _, thread := range visible {
		held[thread] = struct{}{}
	}
	for _, pass := range passes {
		pass.read.threads = slices.DeleteFunc(pass.read.threads, func(thread string) bool {
			_, admitted := held[thread]
			return !admitted
		})
		changed, newlyDismissed, announced, err := dismissInboxReplyThreads(ctx, tx, actor, pass.plan, pass.read)
		if err != nil {
			return 0, nil, err
		}
		dismissed += newlyDismissed
		updated += changed
		events = append(events, announced...)
		events = append(events, pass.agentEvents...)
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
		if err := s.Deps.Events.LockOwners(ctx, tx, events...); err != nil {
			return 0, nil, fmt.Errorf("lock the changed marks' projects: %w", err)
		}
		for _, event := range events {
			written, err := s.AppendEvent(ctx, tx, event)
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
	owners func(context.Context, pgx.Tx, ...store.Owner) error, credential []byte,
) (markHeld, []string, error) {
	read := newInboxReadThreads()
	if len(threads) > 0 {
		if err := readInboxReplyRows(ctx, tx, &read, inboxDismissNamedThreads, login, threads, credential); err != nil {
			return nil, nil, err
		}
	}
	if len(roots) > 0 {
		if err := readInboxAgentRows(ctx, tx, &read, inboxDismissAgentByID, append(core.UnreadDirectRepliesArgs(actor.ID, nil), roots)); err != nil {
			return nil, nil, err
		}
	}
	if err := lockInboxReadOwners(ctx, tx, read, owners); err != nil {
		return nil, nil, err
	}
	if len(read.agentRoots) > 0 {
		if err := lockInboxAgentRoots(ctx, tx, read.agentRoots); err != nil {
			return nil, nil, err
		}
	}
	var held markHeld
	if len(read.threads) > 0 {
		if err := lockInboxThreads(ctx, tx, login, read.threads); err != nil {
			return nil, nil, err
		}
		held = make(markHeld, len(read.threads))
		for _, thread := range read.threads {
			held[thread] = struct{}{}
		}
	}
	return held, read.agentRoots, nil
}

var markProjects = `
	select project_key from (
		select project_key from issues where key = any($1::text[])
		union
		select a.project_key from ` + askrows.Unchecked(askrows.ID, askrows.ProjectKey) + ` a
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
		acting, ok := s.ActSessionFromBody(w, r, actor, input.Actor)
		if !ok {
			return nil, false
		}
		if err := lastReadSeqRefusal(input.LastReadSeq); err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		if input.PinnedItems != nil {
			apiform.WarnLoneCR(r.Context(), "pinned_items", (*input.PinnedItems)...)
		}
		state := userIssueStateInput{Pinned: input.Pinned, LastReadSeq: input.LastReadSeq, Dismissed: input.PinnedItems, Seq: input.Seq}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			_, event, err := s.writeUserIssueStateIn(ctx, tx, acting, write.id, state)
			var stale *userStateStale
			if errors.As(err, &stale) {
				return 0, nil, &markStale{mark: core.IssueMark(write.id, stale.state)}
			}
			if err != nil {
				return 0, nil, err
			}
			return 1, []model.Event{event}, nil
		}, true
	case agentMarkV2Input:
		parsed, err := parseUserAgentStateInput(s.Clock().Now(), write.id, userAgentStateInput(input))
		if err != nil {
			s.WriteHandlerError(w, r, err)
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
		if input.ReadVersion == nil || *input.ReadVersion < 0 || !core.FitsIntegerColumn(*input.ReadVersion) {
			core.WriteError(w, r, apicode.InvalidState, fmt.Sprintf("read_version must be a whole number from 0 to %d", core.MaxIntegerColumn))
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
	s.WriteHandlerError(w, r, fmt.Errorf("a %s mark's write was read as %T, which no kind's arm is", write.kind, write.arm))
	return nil, false
}

func (s *server) planThreadMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input threadMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	if input.ReadThrough == nil && input.Dismissed == nil {
		core.WriteError(w, r, apicode.InvalidState, "read_through or dismissed is required")
		return nil, false
	}
	if input.ReadThrough != nil {
		if _, err := parseAgentStateCutoff(s.Clock().Now(), "read_through", input.ReadThrough); err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
	}
	switch {
	case input.Dismissed == nil:
	case !*input.Dismissed:
		dismissals.restore.threads = append(dismissals.restore.threads, id)
	case input.Version == nil || *input.Version < 0:
		core.WriteError(w, r, apicode.InvalidState, "dismissed true takes version, the thread's version as GET "+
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
		core.WriteError(w, r, apicode.InvalidState, "dismissed is required")
		return nil, false
	case !*input.Dismissed:
		dismissals.restore.roots = append(dismissals.restore.roots, id)
		return nil, true
	case input.NewestReply == nil || input.UnreadReplies == nil:
		core.WriteError(w, r, apicode.InvalidState, takes)
		return nil, false
	}
	newest, err := uuid.Parse(*input.NewestReply)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidState, takes)
		return nil, false
	}
	unread := make([]string, 0, len(*input.UnreadReplies))
	for _, reply := range *input.UnreadReplies {
		parsed, err := uuid.Parse(reply)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidState, takes)
			return nil, false
		}
		unread = append(unread, parsed.String())
	}
	dismissals.dismiss.roots = append(dismissals.dismiss.roots, id)
	dismissals.dismiss.seenNewest[id] = newest.String()
	dismissals.dismiss.seenUnread[id] = unread
	return nil, true
}

func (s *server) planAskMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input askMarkV2Input) (markStep, bool) {
	if len(input.SnoozedUntil) == 0 {
		core.WriteError(w, r, apicode.SnoozeInput, "snoozed_until is required: the time to snooze the ask until, or null to un-snooze it")
		return nil, false
	}
	if string(input.SnoozedUntil) == "null" {
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
			_, event, err := s.AskUses().SnoozeIn(ctx, tx, id, nil, actor)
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
		core.WriteError(w, r, apicode.SnoozeInput, "snoozed_until must be an RFC3339 timestamp, or null to un-snooze the ask")
		return nil, false
	}
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (int, []model.Event, error) {
		_, event, err := s.AskUses().SnoozeIn(ctx, tx, id, &until, actor)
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
		s.WriteHandlerError(w, r, err)
		return 0, false
	}
	checked := func(name string, mark *string) bool {
		if _, err := parseAgentStateCutoff(s.Clock().Now(), name, mark); err != nil {
			s.WriteHandlerError(w, r, err)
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
		core.WriteError(w, r, apicode.InvalidState, "set takes read_through, dismissed_through, or dismissed false "+
			"(with dismissed_through to bound the restore), one of the three")
		return 0, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return 0, false
	}
	s.Publish(r.Context(), events...)
	return changed, true
}
