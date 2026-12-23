package api

// v2_me.go is the caller's own things under /api/v2/me
// (R1 of dispatch://INFRA-4071/spec; the route map's rule 10).
// A route runs the work its /api/v1 route runs,
// each path object checked
// first and answered with its own 404 (R7): the {id} of an agent mark is a session and keeps the
// answer /api/v1 gives it (R7), and an absent mark is its target's default state.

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

// The refusals of the objects a /api/v2/me route's path names (dispatch://INFRA-4071/spec R7).
var (
	agentTokenMissingRefusal = apicode.Refusal{Condition: apicode.AgentTokenMissing, Code: apicode.AgentTokenNotFound}
	askMissingRefusal        = apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound}
	threadMissingRefusal     = apicode.Refusal{Condition: apicode.ThreadMissing, Code: apicode.ThreadNotFound}
)

// markTargetRefusals are the refusals of a mark's {kind}/{id}, beside a query key the route does
// not declare: a kind that is none of the kinds, the 404s of its target, by kind, which must
// exist, but for an agent mark's session, which keeps the answer /api/v1 gives it, and the 410 of
// a document its delete marked (requireArtifactV2).
func markTargetRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, documentMissingRefusal, documentDeletedRefusal, threadMissingRefusal,
		messageMissingRefusal, askMissingRefusal,
		{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind},
	}
}

// markWriteRefusals are the refusals of a write of marks (writeMarks): its targets' (markTargetRefusals),
// a state or a read_version it refuses, an ask mark's snooze it refuses, and a mark that moved from
// the state the write was read under.
func markWriteRefusals() []apicode.Refusal {
	return append(markTargetRefusals(),
		apicode.Refusal{Condition: apicode.MarkStateInvalid, Code: apicode.InvalidState},
		apicode.Refusal{Condition: apicode.SnoozeInvalid, Code: apicode.SnoozeInput},
		apicode.Refusal{Condition: apicode.MarkStateMoved, Code: apicode.StateStale},
	)
}

// tokenScopesInvalidRefusal is the refusal of a personal token's scopes, at its create and at a
// change of them (tokenScopes).
var tokenScopesInvalidRefusal = apicode.Refusal{Condition: apicode.TokenScopesInvalid, Code: apicode.TokenScopesInput}

// markKinds are the kinds of mark (the route map's section (e)), in the order a list of every kind
// answers them.
var markKinds = []string{"issue", "agent", "document", "thread", "message", "ask"}

// markArms are the body of a mark's write by its kind: what PATCH /api/v2/me/marks/{kind}/{id}
// decodes by the path's {kind}, and each item of PATCH /api/v2/me/marks by its own kind.
var markArms = map[string]any{
	"issue":    issueMarkV2Input{},
	"agent":    agentMarkV2Input{},
	"document": documentMarkV2Input{},
	"thread":   threadMarkV2Input{},
	"message":  messageMarkV2Input{},
	"ask":      askMarkV2Input{},
}

// markText is what a mark route says of a mark and of its fields by kind.
const markText = "A mark is the caller's own state on one object, a field that is null left " +
	"out: issue (id an issue key), pinned_items the markers of the issue's " +
	"pinned items; agent (id a session) {cleared_before, read_through, unread_replies, pinned, pinned_at}, " +
	"unread_replies the session's replies to the caller's direct messages newer than both marks and not read by id; " +
	"document (id a document); thread (id an ask, or the root of a comment or an issue " +
	"message thread), a row only for a thread the caller wrote in; " +
	"message (id the root of a direct conversation); ask snoozed_until"

// markWriteText is what mark writes say of the fields a kind takes and their rules.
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

// meV2 is GET /api/v2/me's answer: one shape for every credential, where GET /api/v1/whoami answers
// a person's browser whoamiUser and every other credential whoamiAgent.
type meV2 struct {
	// Kind is user for a person at a browser and agent for every other credential.
	Kind    string  `json:"kind" enum:"user,agent"`
	Person  *string `json:"person"`
	Session *string `json:"session"`
	Service *string `json:"service"`
	Project *string `json:"project"`
	// ProjectScope is a broker-issued token's project scope as the broker answered it, read as its
	// base word (model.Credential.ProjectScope), as GET /api/v1/whoami answers it; null for every
	// other credential, a person at a browser included.
	ProjectScope *string  `json:"project_scope"`
	Scopes       []string `json:"scopes"`
	Cut          *string  `json:"cut"`
	// MemberKind is the member kind of the person the credential acts for (memberKindOf), as GET
	// /api/v1/whoami answers it; null for a credential that acts for none.
	MemberKind *string `json:"member_kind" enum:"full,restricted"`
	// SignInRequired is whether Dispatch refuses every write this credential makes until a person
	// signs in on its machine (403 SIGN_IN_REQUIRED), the decision writeNeedsASignedInPerson acts
	// on (signInRequired), as GET /api/v1/whoami answers it; false for a person at a browser.
	SignInRequired bool `json:"sign_in_required"`
}

// getMeV2 answers GET /api/v2/me: who GET /api/v1/whoami tells the caller it is, in one shape. The
// server's origins, which whoami names beside it (Deps.WhoamiOrigins), are no member of meV2.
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

// agentTokensV2Query is GET /api/v2/me/agent-tokens's query: one page.
type agentTokensV2Query struct {
	pageQuery
}

// listAgentTokensV2 answers GET /api/v2/me/agent-tokens: one page of the tokens GET
// /api/v1/me/agent-tokens lists whole (agentTokensOf).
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

// createAgentTokenV2 answers POST /api/v2/me/agent-tokens: the mint POST /api/v1/me/agent-tokens
// makes (createAgentTokenFrom).
func (s *server) createAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.createAgentTokenFrom(w, r, actor, v2Body[createAgentTokenInput](r))
}

// requireAgentTokenV2 answers whether the token id names is one owner holds, revoked or not, and
// where it is not writes 404 AGENT_TOKEN_NOT_FOUND (requireHeldV2): another person's token is no
// token of the caller's.
func (s *server) requireAgentTokenV2(w http.ResponseWriter, r *http.Request, owner, id string) bool {
	return s.requireHeldV2(w, r, id, "agent token", `select exists (
		select 1 from agent_tokens where id = $1 and owner = $2
		union all
		select 1 from agent_read_tokens where id = $1 and owner = $2
	)`,
		errorf(apicode.AgentTokenNotFound, "you hold no agent token %s", id), owner)
}

// revokeAgentTokenV2 answers DELETE /api/v2/me/agent-tokens/{id}: the revoke DELETE
// /api/v1/me/agent-tokens/{id} makes (revokeAgentTokenOf), the token held to be the caller's first.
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

// updateAgentTokenV2 answers PATCH /api/v2/me/agent-tokens/{id}: the scopes PATCH
// /api/v1/me/agent-tokens/{id} sets (updateAgentTokenScopesFrom), the token held to be the
// caller's first.
func (s *server) updateAgentTokenV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok || !s.requireAgentTokenV2(w, r, actor.ID, r.PathValue("id")) {
		return
	}
	s.updateAgentTokenScopesFrom(w, r, actor, v2Body[updateAgentTokenScopesInput](r))
}

// myAnswersV2Query is GET /api/v2/me/answers's query: one page.
type myAnswersV2Query struct {
	pageQuery
}

// listMyAnswersV2 answers GET /api/v2/me/answers: the page GET /api/v1/me/answers answers
// (readMyAnswers), in the envelope, each row the item both versions carry (displaymodel.MyAnswerItem):
// /api/v2 stands at its freeze, so the properties /api/v1 alone carries stay off it. A page past
// the end holds no row to carry the list's total, so the total is read from the list's first row,
// which every list but an empty one has.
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

// markV2 is one mark of the caller's (the route map's section (e)): its kind, its target's id, and
// the fields of its kind, each left out where its kind has none or it is null. It is one type for
// every kind, so a list of every kind answers one item type.
type markV2 struct {
	Kind string `json:"kind" enum:"issue,agent,document,thread,message,ask"`
	ID   string `json:"id"`
	// Pinned is an issue's pin or a session's place in the caller's sidebar.
	Pinned *bool `json:"pinned,omitempty"`
	// LastReadSeq, PinnedItems and Seq are an issue mark's read mark, the markers of its pinned
	// items (PUT /api/v1/me/issues/{key}/state's dismissed) and its write guard.
	LastReadSeq *int      `json:"last_read_seq,omitempty"`
	PinnedItems *[]string `json:"pinned_items,omitempty"`
	Seq         *int64    `json:"seq,omitempty"`
	// ClearedBefore, UnreadReplies and PinnedAt are an agent mark's Clear, its unread replies and
	// when the session was pinned.
	ClearedBefore *string `json:"cleared_before,omitempty"`
	UnreadReplies *int    `json:"unread_replies,omitempty"`
	PinnedAt      *string `json:"pinned_at,omitempty"`
	// ReadThrough is an agent mark's or a thread mark's read mark.
	ReadThrough *string `json:"read_through,omitempty"`
	// ReadVersion and ReadAt are a document mark's read version and when it was read.
	ReadVersion *int    `json:"read_version,omitempty"`
	ReadAt      *string `json:"read_at,omitempty"`
	// Dismissed and DismissedAt are a thread mark's or a message mark's dismissal from the Inbox,
	// and Version the thread's version, which a thread's dismissal names.
	Dismissed   *bool   `json:"dismissed,omitempty"`
	DismissedAt *string `json:"dismissed_at,omitempty"`
	Version     *int64  `json:"version,omitempty"`
	// SnoozedUntil is an ask mark's snooze.
	SnoozedUntil *string `json:"snoozed_until,omitempty"`
}

// markStaleV2 is the 409 STATE_STALE body of an issue mark whose seq is not above the stored one:
// the stored mark as state, as PUT /api/v1/me/issues/{key}/state answers the stored state.
type markStaleV2 struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	State markV2 `json:"state"`
}

// markUpdatesV2 is PATCH /api/v2/me/marks's answer: how many marks it changed.
type markUpdatesV2 struct {
	Updated int `json:"updated"`
}

// The arms of a mark's write (markArms). The issue arm takes PUT
// /api/v1/me/issues/{key}/state's body with dismissed named pinned_items, which is what it holds;
// the agent arm is PUT /api/v1/me/agents/{session_id}/state's; the document arm PUT
// /api/v1/me/documents/{id}/read's with version named read_version; the thread and message arms
// PUT /api/v1/me/threads/{id}/read's and POST /api/v1/me/inbox/dismiss's for one row; and the ask
// arm PUT and DELETE /api/v1/me/asks/{id}/snooze's.
type (
	issueMarkV2Input struct {
		Pinned      *bool     `json:"pinned"`
		LastReadSeq *int      `json:"last_read_seq"`
		PinnedItems *[]string `json:"pinned_items"`
		Seq         *int64    `json:"seq"`
		// Actor names the acting session on the event the write appends (actSessionFromBody).
		Actor *model.Actor `json:"actor"`
	}
	agentMarkV2Input    userAgentStateInput
	documentMarkV2Input struct {
		ReadVersion *int `json:"read_version"`
	}
	threadMarkV2Input struct {
		ReadThrough *string `json:"read_through"`
		Dismissed   *bool   `json:"dismissed"`
		// Version is the thread's version as GET /api/v2/me/threads answered it, which a
		// dismissal is written under.
		Version *int64 `json:"version"`
	}
	messageMarkV2Input struct {
		Dismissed *bool `json:"dismissed"`
		// NewestReply and UnreadReplies are what the page drew in the thread: its newest session
		// reply and the ids it drew as unread, which a dismissal is held to.
		NewestReply   *string   `json:"newest_reply"`
		UnreadReplies *[]string `json:"unread_replies"`
	}
	askMarkV2Input struct {
		// SnoozedUntil is an RFC3339 time, or null to un-snooze; it stays raw so the two can be
		// told from a body that leaves it out, which planAskMark refuses.
		SnoozedUntil json.RawMessage `json:"snoozed_until" required:"true"`
	}
)

// sessionsAddressed is the session an agent mark's write goes into: the path's {id}, which is a
// session for this kind (sessionAddressing).
func (agentMarkV2Input) sessionsAddressed(r *http.Request) []string {
	return []string{r.PathValue("id")}
}

// marksPatchV2Input is PATCH /api/v2/me/marks's body: the named items, or the Inbox's narrowing
// and what to set on the threads it narrows to, never both.
//
// An agent mark names a session, in the path's {id} or in an item's, and gateV2Authorities holds
// each to the session the caller's credential proved (sessionAddressing). Marks writes need
// the person scope, so a broker token that lacks it is refused by the route's own gate
// (gateRouteScopes) before any session rule; one that holds it marks, through the path or the
// items, its own session's agent conversation and is refused 403 SESSION_SCOPE for any other's,
// though the row declares OAuth scopes (refusesSessionOtherThanProved, which exempts no such row
// as refusesAnotherSession does). A credential that proves no session
// marks the person's agent conversation with any session. The filter form names
// no session, and sessionsAddressed names only the items, so a filter of kind agent
// (`{"filter": {"kind": ["agent"]}, "set": {...}}`, patchMarksByFilter) marks the agent replies of
// every session, even where a broker token of one session sends it, as /api/v1's POST
// /me/inbox/read and POST /me/inbox/dismiss do.
type marksPatchV2Input struct {
	Items  []markItemV2        `json:"items"`
	Filter *inboxThreadFilters `json:"filter"`
	Set    *markSetV2          `json:"set"`
}

// sessionsAddressed is the session of each agent item: the item's id, which a broker token's
// session is held to as an agent mark's path is (sessionAddressing).
func (body marksPatchV2Input) sessionsAddressed(*http.Request) []string {
	var sessions []string
	for _, item := range body.Items {
		if item.Kind == "agent" {
			sessions = append(sessions, item.ID)
		}
	}
	return sessions
}

// markItemV2 is one item of PATCH /api/v2/me/marks: a mark's kind and id, and the members of its
// write, which are its kind's arm (markArms) and are read in it by the handler (markItemWrite),
// as the decoder reads a mark's body by the path's {kind}. The document declares it as the union
// of those arms (itemUnions).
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

// markSetV2 is what PATCH /api/v2/me/marks sets on the threads its filter narrows to: a read mark,
// a dismissal through a time, or a restore.
type markSetV2 struct {
	ReadThrough      *string `json:"read_through"`
	DismissedThrough *string `json:"dismissed_through"`
	Dismissed        *bool   `json:"dismissed"`
}

// markListV2Query is GET /api/v2/me/marks's query.
type markListV2Query struct {
	pageQuery
	// Kind keeps the marks of one kind; none is every kind.
	Kind *string `query:"kind" enum:"issue,agent,document,thread,message,ask"`
	// ID keeps the marks on these targets.
	ID []string `query:"id"`
}

// markTargetID is the spelling a mark's target id is matched in: the canonical one of a uuid, so
// a document, thread, message or ask named in another of uuid.Parse's spellings is the one it
// names, and the id as written otherwise (an issue key, a session).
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

// requireThreadV2 answers whether the id names a thread - an ask, or the root of a comment thread
// or a message thread, each a thread by its root's id (user_threads) - and where it does not
// writes 404 THREAD_NOT_FOUND (requireHeldV2).
func (s *server) requireThreadV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "thread", `
		select exists (select 1 from asks where id = $1)
		    or exists (select 1 from comments where id = $1 and ask_id is null and reply_to is null)
		    or exists (select 1 from messages where id = $1 and in_reply_to is null)
	`, errorf(apicode.ThreadNotFound, "no ask, root comment or root message has the id %s", id))
}

// requireMarkTarget answers whether a mark's target exists, and where it does not writes its
// kind's 404 (dispatch://INFRA-4071/spec R7), or 400 INVALID_KIND for a kind that is none of the
// kinds. An agent mark's target is a session, which keeps the answer /api/v1 gives it (R7): it is
// not held to exist.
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

// issueMark is the issue mark of state.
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

// agentMark is the agent mark of state, a session's zero state where the caller holds none.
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

// defaultMark is a mark of kind on id the caller has not written: its target's default state.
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

// marksOf is the caller's stored mark of kind on the target id, none where the caller holds none.
// Each kind's marks are keyed on the login its /api/v1 routes key them on: the issue state and the
// agent state on the actor's id, which actingPerson has already made the canonical login, and the
// rest on the canonical login.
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

// scanMark reads one row of the statement of kind's marks.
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

// markOf is the caller's mark of kind on id: the stored one, or its target's default state.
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

// listMarksV2 answers GET /api/v2/me/marks: one page of the caller's stored marks of the kind kind=
// names, or of every kind, on the targets id= names, or on every target, in markKinds order and
// within each kind in that kind's base order (issue by issue_key, agent in byte order through
// collate "C", uuid kinds by id). Each page is one SQL statement whose ids and total come from the
// kinds' indexes, a document mark's leaving out a deleted document (kept), and whose rows are each
// read through their table's (login, id) order (markKindHydrateArm), so a page reads at most its
// own rows of each mark table on both custom and generic plans.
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

// getMarkV2 answers GET /api/v2/me/marks/{kind}/{id}: the caller's mark of one kind on one object,
// the target held to exist first, as GET /api/v1/me/documents/{id}/read answered a document's.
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

// patchMarkV2 answers PATCH /api/v2/me/marks/{kind}/{id}: the write of the /api/v1 route of the
// path's kind (writeMarks), answered with the mark as it then stands.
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

// patchMarksV2 answers PATCH /api/v2/me/marks: the named items, each written as its kind's PATCH
// /api/v2/me/marks/{kind}/{id} writes it (writeMarks), or the Inbox's narrowing with what to set,
// written as POST /api/v1/me/inbox/read and POST /api/v1/me/inbox/dismiss write their narrowing
// (patchMarksByFilter).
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

// markWrite is one mark a request writes: its kind, its target's id and its kind's arm, decoded.
type markWrite struct {
	kind, id string
	arm      any
}

// markItemWrite reads one item of PATCH /api/v2/me/marks in its kind's arm, as the decoder reads a
// mark's body by the path's {kind}: a kind that is none of the kinds is 400 INVALID_KIND naming them,
// and a member the arm does not declare is ignored.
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

// markStep is one write of a mark that is no dismissal, run in the transaction of every write of its
// request once each has been read, with the threads that transaction took before its item writes
// (markHeld): it answers how many marks it changed and the events, not yet appended, that announce
// them.
type markStep func(ctx context.Context, tx pgx.Tx, held markHeld) (int, []model.Event, error)

// markHeld is the threads step 2 of writeMarksIn took (lockMarkThreads): those of the threads the
// request names that the caller has a user_threads row for as that step reads them, whose owner
// and row the transaction holds from there on. A thread mark of any other thread writes nothing, as
// one of a thread the caller has no row for does (planThreadMark, writeMarksIn).
type markHeld map[string]struct{}

// markEvents is the one event of a step that announces one, or none.
func markEvents(event *model.Event) (int, []model.Event) {
	if event == nil {
		return 0, nil
	}
	return 1, []model.Event{*event}
}

// markDismissals are the thread and message dismissals and restores one request writes, each
// named row with what the page drew in it: one dismissal and one restore, each written as POST
// /api/v1/me/inbox/dismiss writes the rows it names (dismissInboxThreadsIn); the threads whose
// read mark it moves (moveThreadReadIn), whose owners and rows are taken with the dismissals'
// (lockMarkThreads); and the issues and asks whose marks it writes, whose projects are taken with
// the threads' (lockMarkProjects).
type markDismissals struct {
	dismiss, restore inboxDismissRows
	read             []string
	issues, asks     []string
}

// namedRowsScope is the narrowing a dismissal that names its rows carries, which it never reads
// (readInboxDismissThreads), as dismissInbox passes it.
var namedRowsScope = inboxReadScope{reply: true, agent: true, priorityNone: true, projectNone: true, urgencyNone: true}

// markStale is an issue mark's write refused for its seq (userStateStale), with the stored mark.
type markStale struct {
	mark markV2
}

func (stale *markStale) Error() string { return (&userStateStale{}).Error() }

// writeMarks writes the marks writes name, under each kind's rules, and answers how many it
// changed, or writes the refusal and answers false: every target is held to exist and every write
// read before anything is written, and then every write runs in one transaction (writeMarksIn), so
// a refusal of any of them - one the database makes among them, a reply id that is no message of
// the session or a snooze already past by the database's clock - leaves every mark as it was. A
// document or an ask hidden from the caller is held as one that does not exist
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

// markHiddenMarkTargets is r with the targets writes mark that its credential does not see marked
// (markHiddenTargets), for PATCH /api/v2/me/marks, whose body names each mark's target: a document
// of a project it does not read (documentProjectsByID), and an ask the access package's rule of an
// ask refuses it, marked as an ask or as its thread (unseenAsks). requireMarkTarget's read of each
// such target then answers it as one that does not exist, before anything is written. A route whose
// path names the mark's target, PATCH /api/v2/me/marks/{kind}/{id}, is held to the rule by the
// checks in front of it (withinSeenDocument, withinSeenTarget), so this reads nothing for it, nor
// for writes that mark no document and no ask whose id is a whole uuid.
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

// writeMarksIn is writeMarks' one transaction, which answers how many marks changed and the events
// appended, to publish; any error rolls back everything before it. It takes its locks in the order
// below:
//
//  1. the caller's marks lock, alone (lockPersonMarks, marksAlone), first, before anything else.
//     A row of a mark is the caller's own,
//     and the kinds other than thread and message take their rows in item order, which no lock
//     taken up front can order: a row of user_issue_state or user_ask_snooze may not exist before
//     its write inserts it. So this write runs before or after another of the same person's
//     that writes more than one mark row
//     and waits holding nothing.
//  2. then, before any item is written, steps 1 to 3 of the Inbox's lock order
//     (markInboxReadThreads) over every thread the request names (lockMarkThreads): the owner of
//     each, documents then issues, each statement in lock-key order; the root of each Agent thread
//     it dismisses, `for update`, in id order; and the caller's user_threads row of each, `for no
//     key update`, in thread-id order - the order a mark-all, a dismissal, a one-thread read mark
//     and a session's reply take them in. The owners are taken exclusively where the request names
//     a read mark, which takes its thread's owner exclusively (moveThreadReadIn), and in shared
//     mode otherwise, as a dismissal takes them. They are all taken here and in one mode: two
//     writes that each held an owner in shared mode and then asked for it exclusively would each
//     wait for the other's shared hold to end, and a write that took some owners exclusively and
//     then others in shared mode would take its owners in two orders. The threads it takes are
//     those the caller has a row for as this step reads them (markHeld), and a thread mark of any
//     other writes nothing, as one of a thread the caller has no row for does, even where the
//     caller's row on it lands before that mark's write: the write would take that thread's
//     owner after locks the transaction holds.
//  3. the dismissals and the restores, which take the order's steps 4 and 5.
//  4. the project of every issue, ask and thread the request names, in one sorted order
//     (lockMarkProjects): the projects an item write takes as it writes and the projects an event
//     of the request is appended to. That is the order's step 6,
//     taken here before the first item write rather than after the last: two
//     people's writes that each took a project as an item reached it, or took one there and the
//     rest with the events, would each hold a project the other waits for. A read mark's project
//     is taken here whether or not the mark moves, so on this path a revisit of a thread that
//     moves nothing waits behind every event write in that thread's project; PUT
//     /api/v1/me/threads/{id}/read keeps the old order, the owner and then the project only once
//     its mark moves (moveThreadReadIn), and waits on no project for a revisit.
//  5. each item write that is no dismissal, in order, over the caller's own rows; then the project
//     of every event, held too (LockOwners), and the appends.
//
// Two people's writes take no row of each other's.
func (s *server) writeMarksIn(ctx context.Context, actor model.Actor, steps []markStep, dismissals markDismissals) (int, []model.Event, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	// The transaction holds the owners of the threads it names (step 2 above) while its writes
	// run, as the dismissal holds its own, so every comment, answer and issue message on those
	// owners waits behind it: it is held to the dismissal's bound (boundInboxStatements).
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
	// Whether the request asked to dismiss or restore, read off the rows it named before step 2
	// drops those it did not take: a request that asked and found nothing to write still names
	// its count, 0.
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
	// A dismissal or a restore of a thread step 2 did not take is written nothing, as a read mark
	// of one is (planThreadMark), and so is a dismissal of an Agent thread whose root it did not
	// take: dismissInboxThreadsIn takes the owner of each row it reads and the root of each Agent
	// thread it reads as still in the caller's Inbox, and a row of the caller's that landed after
	// step 2 read them, or a root back in the Inbox since, is one this transaction does not hold,
	// which it would take after those it holds
	// (TestAV2MessageDismissalOfAThreadBackInTheInboxAfterItsWriteTookItsRootsWritesNothing).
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

// lockMarkThreads takes steps 1 to 3 of the Inbox's lock order (markInboxReadThreads) over the
// threads a request of the caller's marks names, sorted, and over the Agent threads it dismisses,
// sorted: each thread's owner's lock through owners - store.LockOwners or store.LockOwnersShared,
// as writeMarksIn chooses - documents then issues (lockInboxReadOwners); the root of each Agent
// thread still in the caller's Inbox `for update` (inboxDismissLockAgentRoots), read as the
// dismissal reads its roots so that no root of another person's is ever taken; and the caller's
// user_threads row of each thread `for no key update` (inboxReadLockThreads). It answers the
// threads it took (markHeld) and the roots it took, sorted. A thread the caller has no row for
// takes nothing, as it is written nothing.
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

// markProjects is the project of every issue ($1), ask ($2) and thread of the caller's ($3, $4) a
// request of the caller's marks names, each once: the issue's; the ask's issue's or its document's,
// as askProjectRead reads it; and the caller's user_threads row's, which a thread the caller has no
// row for has none of.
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

// lockMarkProjects takes, in one statement sorted by lock key (store.LockOwners), the project of
// every issue and ask whose mark a request of the caller's writes, each named as the request was
// planned (markDismissals), and of every thread it names (markProjects), so that an item write or
// an event's append that takes one of them takes again a lock the transaction holds.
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

// planMarkWrite reads one mark's write against its kind's rules, writing the refusal of one that
// breaks them, and answers the step that makes it, nil where all it makes is a dismissal or a
// restore, which it adds to dismissals. An issue's or an ask's id it adds there too, for its
// project (lockMarkProjects).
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
		// read_version is the column PUT /api/v1/me/documents/{id}/read writes
		// (user_document_reads.version, an integer column: fitsIntegerColumn), so a version past it
		// is refused before the transaction makes a query with it.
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

// planThreadMark reads a thread mark's write: read_through moves the read mark forward
// (moveThreadReadIn), and dismissed adds the thread to the request's dismissal, held to the version
// the page drew, or to its restore.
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
		// A thread step 2 of writeMarksIn did not take is written nothing, as one the caller has no
		// row for: a row of the caller's that landed after that step read them names an owner this
		// transaction does not hold, and taking it here, after the projects (lockMarkProjects),
		// would wait for a writer of that owner that may itself wait for one of those projects.
		if _, taken := held[id]; !taken {
			return 0, nil, nil
		}
		event, err := s.moveThreadReadIn(ctx, tx, actor, id, *input.ReadThrough)
		changed, events := markEvents(event)
		return changed, events, err
	}, true
}

// planMessageMark reads a message mark's write: dismissed adds the direct conversation to the
// request's dismissal, held to what the page drew in it, or to its restore.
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

// planAskMark reads an ask mark's write: a time snoozes the ask until it (snoozeAskIn), and null
// un-snoozes it (unsnoozeAskIn).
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

// restoreThroughAll is the mark a restore under the Inbox's narrowing that names no
// dismissed_through matches its threads by: every dismissal, since each is stored as no later than
// the moment it was written, and the read compares each with this mark no later than now.
const restoreThroughAll = "infinity"

// patchMarksByFilter writes what set names on the threads filter narrows to - the read mark POST
// /api/v1/me/inbox/read writes (markInboxReadThreads), or the dismissal or restore POST
// /api/v1/me/inbox/dismiss writes (dismissInboxThreads) - and answers how many threads it changed,
// or writes the refusal and answers false.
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
