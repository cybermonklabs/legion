package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
	Admin          bool     `json:"admin"`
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
	me := meV2{Kind: "agent", Project: actor.Project, Service: actor.Service, Scopes: whoamiScopes(actor.Credential),
		MemberKind: memberKindOf(viewer, resolved), Admin: s.adminReaches(r, viewer, "")}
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
	_, me.SignInRequired = s.signInRequired(r)
	WriteJSON(w, http.StatusOK, me)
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

// myAnswerArms is the arm of each kind of item GET /api/v2/me/answers lists. The document keys the
// union by it (itemUnions), and readMyAnswersV2 writes each item as the arm its kind names here, so
// an item's kind is always the one the document gives its shape.
var myAnswerArms = map[string]any{"answer": myAnswerV2{}, "reply": myReplyV2{}}

// myAnswerItemV2 is one item of GET /api/v2/me/answers, written as its arm alone: an answer the
// caller gave (myAnswerV2) or a reply they wrote on an ask (myReplyV2). Kind is the item's kind, the
// union's key, whose values the document enumerates from myAnswerArms.
type myAnswerItemV2 struct {
	Kind string `json:"kind"`
	arm  any
}

func (item myAnswerItemV2) MarshalJSON() ([]byte, error) {
	return json.Marshal(item.arm)
}

// myAnswerV2 is an answer the caller gave: the answer and whether it is still its ask's current
// one; the id of its ask.answered event, which an agree mark names; the personal token it was made
// through, null for an answer given in the browser; the caller's agree mark on it, null where they
// made none; and the person its ask waits on.
type myAnswerV2 struct {
	displaymodel.MyAnswerAsk
	Answer  displaymodel.AskAnswerWithTree `json:"answer"`
	Current bool                           `json:"current"`
	model.NamedDocument
	EventID         int64                `json:"event_id"`
	ThroughToken    *model.MyAnswerToken `json:"through_token"`
	Agreement       *myAgreementV2       `json:"agreement"`
	WaitingOnPerson *string              `json:"waiting_on_person"`
}

// myReplyV2 is a reply the caller wrote on an ask, with the person that ask waits on. Its current
// is false: only an answer is its ask's current one.
type myReplyV2 struct {
	displaymodel.MyAnswerAsk
	Current bool                       `json:"current"`
	Reply   displaymodel.MyAnswerReply `json:"reply"`
	model.NamedDocument
	WaitingOnPerson *string `json:"waiting_on_person"`
}

// waitingOnPerson is the person an ask waits on, as /api/v1 gives it (its asked-of person, else its
// issue's assignee, else its project's default assignee), and null where it has none of them.
func waitingOnPerson(person string) *string {
	if person == "" {
		return nil
	}
	return &person
}

// myAgreementV2 is the caller's agree mark on one answer: when they made it, the first answer the
// ask took after that answer, null while it took none, and the agent's act the mark was made
// through, null on a mark made in the browser. Whether the answer is still current is the
// answer's own current.
type myAgreementV2 struct {
	AgreedAt     time.Time                `json:"agreed_at"`
	Change       *model.MyAgreementChange `json:"change"`
	ThroughToken *model.MyAgreementToken  `json:"through_token"`
}

func (s *server) listMyAnswersV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[myAnswersV2Query](r).pageQuery
	items, total, err := s.readMyAnswersV2(r, caller, query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query))
}

// readMyAnswersV2 reads a page of the caller's answers and replies and the caller's agree marks on
// its answers in one snapshot, so each mark is read beside the answers as they stood then. It
// resolves the page's display trees once the snapshot has ended, and only then writes each item's
// arm, which copies the row's texts and trees.
func (s *server) readMyAnswersV2(r *http.Request, caller model.Actor, query pageQuery) ([]myAnswerItemV2, int, error) {
	ctx := r.Context()
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, fmt.Errorf("read my answers: %w", err)
	}
	defer tx.Rollback(ctx)
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	answers, err := s.readMyAnswers(ctx, tx, caller, query.Limit, query.Offset, historyFilters{}, reader)
	if err != nil {
		return nil, 0, err
	}
	if len(answers.Rows) == 0 && query.Offset > 0 {
		first, err := s.readMyAnswers(ctx, tx, caller, 1, 0, historyFilters{}, nil)
		if err != nil {
			return nil, 0, err
		}
		answers.Total = first.Total
	}
	var events []int64
	for _, row := range answers.Rows {
		if row.EventID != nil {
			events = append(events, *row.EventID)
		}
	}
	marks, err := readAgreementsOn(ctx, tx, model.CanonicalLogin(caller.ID), events)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("read my answers: %w", err)
	}
	reader.resolve()
	items := make([]myAnswerItemV2, len(answers.Rows))
	for index, row := range answers.Rows {
		items[index].Kind = row.Kind
		switch myAnswerArms[row.Kind].(type) {
		case myAnswerV2:
			items[index].arm = myAnswerV2{
				MyAnswerAsk: row.MyAnswerAsk, Answer: *row.Answer, Current: row.Current, NamedDocument: row.NamedDocument,
				EventID: *row.EventID, ThroughToken: row.ThroughToken, Agreement: marks[*row.EventID],
				WaitingOnPerson: waitingOnPerson(row.WaitingOnPerson),
			}
		case myReplyV2:
			items[index].arm = myReplyV2{
				MyAnswerAsk: row.MyAnswerAsk, Current: row.Current, Reply: *row.Reply, NamedDocument: row.NamedDocument,
				WaitingOnPerson: waitingOnPerson(row.WaitingOnPerson),
			}
		default:
			return nil, 0, fmt.Errorf("the answers read gave a row of kind %q, which names no arm of myAnswerArms", row.Kind)
		}
	}
	return items, answers.Total, nil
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
	if kind == "issue" || kind == "agent" {
		return id
	}
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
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

const (
	issueMarksQuery = `select issue_key, pinned, last_read_seq, dismissed, seq from user_issue_state
		where login = $1 and ($2::text is null or issue_key = $2) order by issue_key`
	documentMarksQuery = `select r.artifact_id::text, r.version, r.read_at from user_document_reads r
		where r.login = $1 and ($2::text is null or r.artifact_id::text = $2)
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)
		order by r.artifact_id`
	threadMarksQuery = `select thread_id::text, read_through, dismissed_at, version from user_threads
		where login = $1 and ($2::text is null or thread_id::text = $2) order by thread_id`
	messageMarksQuery = `select message_id::text, dismissed_at from user_agent_thread_dismissed
		where login = $1 and ($2::text is null or message_id::text = $2) order by message_id`
	askMarksQuery = `select ask_id::text, snoozed_until from user_ask_snooze
		where login = $1 and ($2::text is null or ask_id::text = $2) order by ask_id`
)

func (s *server) marksOf(ctx context.Context, actor model.Actor, kind string, only *string) ([]markV2, error) {
	if kind == "agent" {
		states, err := s.loadUserAgentStates(ctx, actor.ID, only)
		if err != nil {
			return nil, err
		}
		marks := make([]markV2, 0, len(states))
		for _, session := range slices.Sorted(maps.Keys(states)) {
			marks = append(marks, agentMark(session, states[session]))
		}
		return marks, nil
	}
	login := model.CanonicalLogin(actor.ID)
	var rows pgx.Rows
	var err error
	switch kind {
	case "issue":
		rows, err = s.deps.Store.Pool.Query(ctx, issueMarksQuery, actor.ID, only)
	case "document":
		rows, err = s.deps.Store.Pool.Query(ctx, documentMarksQuery, login, only)
	case "thread":
		rows, err = s.deps.Store.Pool.Query(ctx, threadMarksQuery, login, only)
	case "message":
		rows, err = s.deps.Store.Pool.Query(ctx, messageMarksQuery, login, only)
	case "ask":
		rows, err = s.deps.Store.Pool.Query(ctx, askMarksQuery, login, only)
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
	mark := markV2{Kind: kind}
	switch kind {
	case "issue":
		var state userIssueState
		var pinnedItems []byte
		if err := row.Scan(&mark.ID, &state.Pinned, &state.LastReadSeq, &pinnedItems, &state.Seq); err != nil {
			return markV2{}, err
		}
		if err := json.Unmarshal(pinnedItems, &state.Dismissed); err != nil {
			return markV2{}, err
		}
		return issueMark(mark.ID, state), nil
	case "document":
		var version int
		var at time.Time
		if err := row.Scan(&mark.ID, &version, &at); err != nil {
			return markV2{}, err
		}
		mark.ReadVersion, mark.ReadAt = &version, new(timestampValue(at))
	case "thread":
		var readThrough time.Time
		var dismissedAt *time.Time
		var version int64
		if err := row.Scan(&mark.ID, &readThrough, &dismissedAt, &version); err != nil {
			return markV2{}, err
		}
		mark.ReadThrough, mark.Dismissed, mark.DismissedAt = new(timestampValue(readThrough)), new(dismissedAt != nil), timestampPtr(dismissedAt)
		mark.Version = &version
	case "message":
		var dismissedAt time.Time
		if err := row.Scan(&mark.ID, &dismissedAt); err != nil {
			return markV2{}, err
		}
		mark.Dismissed, mark.DismissedAt = new(true), new(timestampValue(dismissedAt))
	case "ask":
		var snoozedUntil time.Time
		if err := row.Scan(&mark.ID, &snoozedUntil); err != nil {
			return markV2{}, err
		}
		mark.SnoozedUntil = new(timestampValue(snoozedUntil))
	}
	return mark, nil
}

func (s *server) markOf(ctx context.Context, actor model.Actor, kind, id string) (markV2, error) {
	marks, err := s.marksOf(ctx, actor, kind, &id)
	switch {
	case err != nil:
		return markV2{}, err
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}

func (s *server) listMarksV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[markListV2Query](r)
	kinds := markKinds
	if query.Kind != nil {
		kinds = []string{*query.Kind}
	}
	var marks []markV2
	for _, kind := range kinds {
		wanted := map[string]bool{}
		for _, id := range query.ID {
			wanted[markTargetID(kind, id)] = true
		}
		of, err := s.marksOf(r.Context(), actor, kind, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		for _, mark := range of {
			if len(wanted) == 0 || wanted[mark.ID] {
				marks = append(marks, mark)
			}
		}
	}
	WriteJSON(w, http.StatusOK, pageOf(marks, query.pageQuery))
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
