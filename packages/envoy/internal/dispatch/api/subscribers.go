package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
)

// subscriber is a session whose persisted Envoy interests include an issue's
// or unlinked document's topic family, enriched with its live registry state
// when the session is currently registered. Removable is false when the only
// matching topic is broader than this owner (e.g. "notifications.dispatch.>"):
// removing that topic would silently unsubscribe the session from every
// other issue and document too, so Unsubscribe refuses it; Via then names
// one such topic for the header to explain why. LastSeen is the session's
// last heartbeat: the registered session's own, else the one the listener still
// knows for the interest row, else the row's updated_at, which can lag that
// heartbeat by up to the listener's interest refresh age.
//
// State is the registry's own state for the session, and Live is that state being `live`
// alone. The listener's list carries the unresponsive sessions too, so a row's presence in it
// is no longer what makes a subscriber live: a stalled session is listed, named unresponsive,
// and still receives - its events wait for it - which is what a reader of this list needs to
// tell from an ended one. State is empty for a session the registry holds no record of.
type subscriber struct {
	SessionID string   `json:"session_id"`
	Title     string   `json:"title"`
	Live      bool     `json:"live"`
	State     string   `json:"state,omitempty"`
	LastSeen  int64    `json:"last_seen"`
	Topics    []string `json:"topics"`
	Removable bool     `json:"removable"`
	Via       string   `json:"via,omitempty"`
}

// issueSubscriberBase is the bare NATS subject family root a session must be
// interested in (with or without a trailing ".>") to receive an issue's events.
func issueSubscriberBase(key string) string {
	return strings.TrimSuffix(contracts.LegacyDispatchIssueSubject(key, ""), ".")
}

func issueSubscriberBases(project, key string) []string {
	bases := []string{issueSubscriberBase(key)}
	if project != "" {
		bases = append(bases, strings.TrimSuffix(contracts.DispatchIssueSubject(project, key, ""), "."))
	}
	return bases
}

// documentSubscriberBase is the bare NATS subject family root for an unlinked
// project document's own topic (see model.Artifact: an issue-attached
// artifact has no topic of its own — its events route through the issue).
func documentSubscriberBase(project, slug string) string {
	return "notifications.dispatch.document." + project + "." + slug
}

// subscriberSubjectSuffix makes a representative event subject from the base for both list filters.
const subscriberSubjectSuffix = ".marker"

func topicMatchesSubject(topic, subject string) bool {
	return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, subject) })
}

// matchingTopics returns the subset of topics that would actually deliver an
// event published under any base, using the listener's own wildcard semantics
// (routing.Match): a bare subject alone (no ".>") never matches, since NATS
// only delivers a typed event like "<base>.issue.created" to a subscriber of
// "<base>.>" or a broader wildcard, never to a subscriber of "<base>" alone.
// A topic is read in every form a reader takes it in (contracts.TopicForms):
// the listener filters a session's consumer on both forms of each topic, so a
// session following an issue in the form naming its project receives that
// issue's events and is its subscriber, as one following the old form is.
func matchingTopics(topics []string, bases ...string) []string {
	candidates := make([]string, len(bases))
	for index, base := range bases {
		candidates[index] = base + subscriberSubjectSuffix
	}
	matched := make([]string, 0, len(topics))
	for _, topic := range topics {
		if slices.ContainsFunc(candidates, func(candidate string) bool { return topicMatchesSubject(topic, candidate) }) {
			matched = append(matched, topic)
		}
	}
	return matched
}

// exactTopics returns the subset of topics scoped exactly to any base (base
// itself, or base+".>"), in either form of the name (contracts.TopicForms) —
// the only forms safe to remove without silently unsubscribing the session
// from every other issue or document a broader wildcard among its topics also
// happens to cover. Each is returned as the session wrote it, which is how the
// listener's unsubscribe finds it.
func exactTopics(topics []string, bases ...string) []string {
	exact := make([]string, 0, len(topics))
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return slices.Contains(bases, strings.TrimSuffix(form, ".>")) }) {
			exact = append(exact, topic)
		}
	}
	return exact
}

// listIssueSubscribers answers GET /api/v1/issues/{key}/subscribers: any credential that reads the
// issue's project, an agent's that holds no person scope among them; an issue of a project the
// caller does not read answers 404 ISSUE_NOT_FOUND, as one that does not exist (requireSeenIssue).
func (s *server) listIssueSubscribers(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	project, ok := s.requireSeenIssue(w, r, key)
	if !ok {
		return
	}
	s.writeSubscribers(w, r, issueSubscriberBases(project, key)...)
}

func (s *server) listArtifactSubscribers(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.pathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	s.writeSubscribers(w, r, documentSubscriberBase(artifact.Project, artifact.Slug))
}

// requireSeenIssue holds a subscriber route of the issue key to the projects its caller may read
// (requireSeenProject), and returns its stored project and whether the route may go on.
// An issue no row holds and an issue of a project the caller does not see are one answer, 404
// ISSUE_NOT_FOUND, written here. Both versions of the issue's list call it first for every caller,
// and both versions of its removal for a caller that removes without the person scope
// (removesAsPerson), before any other refusal and before the listener is asked.
func (s *server) requireSeenIssue(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return "", false
	}
	project, ok := s.subscriberIssueProject(w, r, key)
	if !ok {
		return "", false
	}
	return project, s.requireSeenProject(w, r, caller, project, errorf(apicode.IssueNotFound, "no issue %s", key))
}

func (s *server) subscriberIssueProject(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	project, _, err := issueProject(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the issue's project: %w", err))
		return "", false
	}
	return project, true
}

// pathDocument is the artifact the path's {id} names for a document's subscriber list or removal,
// on either version, and ok is false once it has written the refusal: the caller's authentication
// refusal, 404 ARTIFACT_NOT_FOUND for an artifact that does not exist and 410 ARTIFACT_DELETED for a
// document its delete marked. A document hidden from the caller answers as one that does not exist
// (withinSeenDocument), so neither the deleted mark nor a later refusal names such a document's
// issue to its caller. Each route refuses an artifact that is no project document only after it
// (requireProjectDocument), before the listener is asked.
func (s *server) pathDocument(w http.ResponseWriter, r *http.Request) (model.Artifact, bool) {
	if _, _, err := s.optionalActor(r); err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Artifact{}, false
	}
	artifact, err := s.loadArtifact(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if refusal := artifactDeletedError(artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return model.Artifact{}, false
	}
	return artifact, true
}

// requireProjectDocument answers whether artifact is a project document, and where it is not writes
// its refusal (refuseNoProjectDocument).
func (s *server) requireProjectDocument(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	if err := refuseNoProjectDocument(r, artifact); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

// requireSeenProject answers whether caller, the request's caller as optionalActor resolved it,
// sees project, and where it does not writes missing, the answer of an object that does not
// exist, so a caller cannot tell a project it does not see from nothing. An empty project is
// an object no row holds. What the caller sees is access.Resolve's viewer, tested as every reader
// of a viewer tests it (viewerReads): a browser sees what its person sees, and an agent credential
// what its person sees and its list covers, so the shared token, which names nobody and lists
// nothing, sees the public projects. An issue's subscriber list belongs to the issue's project,
// and reads the listener's answer without reading the row, so it holds the caller here before
// the listener is asked; so does a removal by a caller that removes without the person scope. A
// person's removal of an issue's subscriber is held to no project (removesAsPerson).
func (s *server) requireSeenProject(w http.ResponseWriter, r *http.Request, caller model.Actor, project string, missing error) bool {
	if project != "" {
		viewer, err := access.Resolve(r.Context(), s.deps.Store.Pool, caller)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if viewerReads(viewer, project) {
			return true
		}
	}
	s.writeHandlerError(w, r, missing)
	return false
}

func (s *server) writeSubscribers(w http.ResponseWriter, r *http.Request, bases ...string) {
	subscribers, ok := s.subscribersOf(w, r, bases...)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, subscribers)
}

// subscribersOf is every session whose Envoy interests deliver events published under any base,
// newest heartbeat first: what the /api/v1 subscriber lists answer (writeSubscribers), and what
// GET /api/v2/issues/{key}/subscribers and GET /api/v2/artifacts/{id}/subscribers page. It writes
// the listener's refusal itself and answers false.
func (s *server) subscribersOf(w http.ResponseWriter, r *http.Request, bases ...string) ([]subscriber, bool) {
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return nil, false
	}
	interests := make(map[string]listenerwire.InterestRow)
	for _, base := range bases {
		rows, err := s.deps.Envoy.ListInterests(r.Context(), base+subscriberSubjectSuffix)
		if err != nil {
			s.writeEnvoyError(w, r, err)
			return nil, false
		}
		for _, interest := range rows {
			if previous, found := interests[interest.SessionID]; found {
				for _, topic := range interest.Topics {
					if !slices.Contains(previous.Topics, topic) {
						previous.Topics = append(previous.Topics, topic)
					}
				}
				previous.LastSeen = max(previous.LastSeen, interest.LastSeen)
				previous.UpdatedAt = max(previous.UpdatedAt, interest.UpdatedAt)
				interests[interest.SessionID] = previous
			} else {
				interests[interest.SessionID] = interest
			}
		}
	}
	sessions, err := s.deps.Envoy.Sessions(r.Context())
	if err != nil {
		s.writeEnvoyError(w, r, err)
		return nil, false
	}
	// Every session the registry holds a record of, whatever its state; the row decides what
	// the subscriber reads as, so this is no longer the list of the live ones.
	registered := make(map[string]envoy.Session, len(sessions))
	for _, session := range sessions {
		registered[session.SessionID] = session
	}

	result := make([]subscriber, 0, len(interests))
	for _, interest := range interests {
		matched := matchingTopics(interest.Topics, bases...)
		if len(matched) == 0 {
			continue
		}
		entry := subscriber{SessionID: interest.SessionID, Topics: matched, LastSeen: interest.UpdatedAt}
		// A listener that restarted since the session died, or one that predates the field,
		// sends no last_seen; the row's own updated_at is then the closest it has.
		if interest.LastSeen > 0 {
			entry.LastSeen = interest.LastSeen
		}
		if exact := exactTopics(matched, bases...); len(exact) > 0 {
			entry.Removable = true
		} else {
			entry.Via = matched[0]
		}
		if session, ok := registered[interest.SessionID]; ok {
			entry.Title = session.Title
			entry.State = session.State
			entry.Live = session.State == envoy.StateLive
			entry.LastSeen = session.LastSeen
		}
		result = append(result, entry)
	}
	sort.SliceStable(result, func(left, right int) bool {
		if result[left].LastSeen != result[right].LastSeen {
			return result[left].LastSeen > result[right].LastSeen
		}
		return result[left].SessionID < result[right].SessionID
	})
	return result, true
}

// removesAsPerson answers whether a subscriber DELETE's caller removes as a person: a person at a
// browser, or a credential holding the person scope, which subscriptionRemover admits to the
// removal of any session's subscription. Such a caller's removal of an issue's subscriber is held
// to no project, whatever projects its credential lists; every other caller's issue is held first to
// the projects it sees (requireSeenIssue). A document's subscriber removal answers a document
// hidden from its caller as one that does not exist (withinSeenDocument). ok is false once it
// has written the caller's authentication refusal.
func (s *server) removesAsPerson(w http.ResponseWriter, r *http.Request) (person, ok bool) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false, false
	}
	return human || caller.Credential.Holds(model.ScopePerson), true
}

// unsubscribeIssueSession answers DELETE /api/v1/issues/{key}/subscribers/{session_id}: for a
// caller that removes without the person scope (removesAsPerson), the issue held to the projects
// it may read first (requireSeenIssue), then the writer the removal takes (subscriptionRemoverV1).
// A person's removal reads no issue before the writer. The caller is resolved once, for each step.
func (s *server) unsubscribeIssueSession(w http.ResponseWriter, r *http.Request) {
	r = s.withResolvedCaller(r)
	key := r.PathValue("key")
	person, ok := s.removesAsPerson(w, r)
	if !ok {
		return
	}
	var project string
	if !person {
		project, ok = s.requireSeenIssue(w, r, key)
		if !ok {
			return
		}
	}
	actor, _, ok := s.subscriptionRemoverV1(w, r)
	if !ok {
		return
	}
	if person {
		project, ok = s.subscriberIssueProject(w, r, key)
		if !ok {
			return
		}
	}
	s.unsubscribeSession(w, r, actor, issueOwner(key), issueSubscriberBases(project, key)...)
}

// unsubscribeArtifactSession answers DELETE /api/v1/artifacts/{id}/subscribers/{session_id}: the
// artifact first (pathDocument), then the writer the removal takes (subscriptionRemoverV1), then the
// refusal of an artifact that is no project document. The caller is resolved once, for all three.
func (s *server) unsubscribeArtifactSession(w http.ResponseWriter, r *http.Request) {
	r = s.withResolvedCaller(r)
	artifact, ok := s.pathDocument(w, r)
	if !ok {
		return
	}
	actor, _, ok := s.subscriptionRemoverV1(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	s.unsubscribeSession(w, r, actor, documentOwner(artifact.ID), documentSubscriberBase(artifact.Project, artifact.Slug))
}

// unsubscribeOfAnotherSessionRefusal is subscriptionRemover's refusal of a credential that holds
// no person scope removing a session other than the one it acts as, which the /api/v2 subscriber
// DELETE rows declare.
var unsubscribeOfAnotherSessionRefusal = apicode.Refusal{
	Condition: apicode.UnsubscribeOfAnotherSession, Code: apicode.OAuthScopeRequired,
}

// subscriptionRemover is the native removal step as the request's one read of the turn-on record
// found it, and whom the removal of the subscription of the session the path names is recorded
// as, for the subscriber DELETEs of an issue and of a project document on both versions, and ok is
// false once it has written the refusal. The read comes first, so every branch of the request
// takes the one state it answers; a read that fails answers 503 ENVOY_UNAVAILABLE and writes
// nothing, never falling back to the setting. Each DELETE asks it after the object check it
// makes, where it makes one. For a caller that removes without the person scope, the issue
// DELETEs hold the issue to the projects the caller sees (requireSeenIssue). For a person
// (removesAsPerson), the /api/v1 issue DELETE reads its project after resolving the actor, without
// refusing an absent issue; the /api/v2 issue DELETE holds it to exist through that project read
// (subscriberIssueProject). Both document DELETEs read the document by its id (pathDocument), which
// answers a document hidden from the caller as one that does not exist (withinSeenDocument).
// named is the actor of the request's optional body actorInput, which each
// version reads its own way (subscriptionRemoverV1, v2Body). It is the writer askFollowerActor
// resolves for an ask's follower, with another refusal.
// A person at a browser removes any session's subscription, recorded as themselves (actingPerson),
// whatever named says. Where the step is on, so does a credential that proves no session of its own
// and holds the person scope, the agent beside them the one named names (actSessionFromBody): the
// scope is asked before the path's session is taken as the caller's own, so a person's removal is
// the person's even where named names that session. A credential that proves no session and holds
// no person scope, and whose named names a session, first raises its kind's time of the last such
// DELETE (recordUnprovenRemoval), at either value of the step; where that write fails the request
// answers 503 ENVOY_UNAVAILABLE and does nothing more. Where the step is on, every credential that
// proves no session and holds no person scope is then refused 403 OAUTH_SCOPE_REQUIRED naming the
// person scope, before any removal record or Envoy call: only the session's own broker-issued
// credential or a person removes a follow there. Otherwise, as at main, the session every other
// credential acts as - the one a broker-issued token proved, else the one named names
// (bearerSessionActor) - removes its own subscription, recorded as that session, with no scope:
// the act is its own and no person's. Removing another session's is the person's act: a credential
// holding the person scope makes it as its person (removingPerson), and every other credential is
// refused 403 OAUTH_SCOPE_REQUIRED naming the person scope. A credential that holds no person scope
// and names no session, or names one other than the session it proved, is told that first, as
// bearerSessionActor answers it (400 ACTOR_KIND, 403 ACTOR_SESSION_MISMATCH).
func (s *server) subscriptionRemover(w http.ResponseWriter, r *http.Request, named *model.Actor) (model.Actor, TurnOnState, bool) {
	step, err := s.deps.Latch.ReadStep(r.Context(), s.deps.Store.Pool)
	if err != nil {
		s.log().Warn("dispatch: a subscriber DELETE could not read the native removal step's turn-on record", "error", err)
		writeError(w, r, apicode.EnvoyUnavailable, "the native removal step's turn-on record could not be read, so nothing was removed; ask again")
		return model.Actor{}, TurnOnState{}, false
	}
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, TurnOnState{}, false
	}
	if human {
		acting, ok := s.actingPerson(w, r)
		return acting, step, ok
	}
	provesSession := credentialProvesSession(caller)
	holdsPerson := caller.Credential.Holds(model.ScopePerson)
	if step.On() && !provesSession && holdsPerson {
		return s.removingPerson(w, r, named, step)
	}
	if !provesSession && !holdsPerson {
		if named != nil && named.Kind == "session" && strings.TrimSpace(named.ID) != "" {
			if err := s.recordUnprovenRemoval(r.Context(), s.unprovenRemovalKind(r, named)); err != nil {
				s.log().Warn("dispatch: a subscriber DELETE could not store the time of a removal by a credential that proves no session", "error", err)
				writeUnprovenRemovalUnrecorded(w, r)
				return model.Actor{}, TurnOnState{}, false
			}
		}
		if step.On() {
			refuseUnprovenRemoval(w, r)
			return model.Actor{}, TurnOnState{}, false
		}
	}
	sessionID := r.PathValue("session_id")
	asTheSession, sessionErr := bearerSessionActor(r, caller, named)
	switch {
	case sessionErr == nil && asTheSession.ID == sessionID:
		return asTheSession, step, true
	case holdsPerson:
		return s.removingPerson(w, r, named, step)
	case sessionErr != nil:
		s.writeHandlerError(w, r, sessionErr)
		return model.Actor{}, TurnOnState{}, false
	default:
		refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
			"a session may remove only its own subscription; removing session %s's needs the %s scope",
			sessionID, model.ScopePerson))
		return model.Actor{}, TurnOnState{}, false
	}
}

// removingPerson is subscriptionRemover's writer for a credential that holds the person scope: its
// person (actingPerson), with the agent beside them the one named names (actSessionFromBody).
// actingPerson cannot refuse the scope here, which the caller has just been read to hold; it still
// refuses a `session` parameter naming a session other than the one a broker-issued token proved.
func (s *server) removingPerson(w http.ResponseWriter, r *http.Request, named *model.Actor, step TurnOnState) (model.Actor, TurnOnState, bool) {
	acting, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, TurnOnState{}, false
	}
	actor, ok := actSessionFromBody(w, r, acting, named)
	return actor, step, ok
}

// subscriptionRemoverV1 is subscriptionRemover for the /api/v1 subscriber DELETEs, which read
// their optional body actorInput here (decodeOptionalJSON) after the caller's resolution and,
// where the route makes one, the object check (subscriptionRemover names each). A person at a
// browser's body is not read: subscriptionRemover records them as themselves whatever it names.
func (s *server) subscriptionRemoverV1(w http.ResponseWriter, r *http.Request) (model.Actor, TurnOnState, bool) {
	var input actorInput
	if _, human, err := s.optionalActor(r); err == nil && !human && !s.decodeOptionalJSON(w, r, &input) {
		return model.Actor{}, TurnOnState{}, false
	}
	return s.subscriptionRemover(w, r, input.Actor)
}

// subscriptionRemovedPayload is the durable unsubscribe command. Pending is true
// until the listener removal succeeds; the outbox skips pending commands so the
// removed session is never notified before its Envoy interest is gone.
type subscriptionRemovedPayload struct {
	SessionID      string      `json:"session_id"`
	By             model.Actor `json:"by"`
	Topics         []string    `json:"topics"`
	Pending        bool        `json:"pending"`
	RequestEventID int64       `json:"request_event_id,omitempty"`
}

// subscriptionOwnerColumn is the events column a subscription removal's owner
// is matched on (issue_key or artifact_id) and the value it is matched against.
func subscriptionOwnerColumn(own owner) (column string, value any, err error) {
	switch {
	case own.IssueKey != nil:
		return "issue_key", *own.IssueKey, nil
	case own.ArtifactID != nil:
		return "artifact_id", *own.ArtifactID, nil
	default:
		return "", nil, errors.New("subscription removal requires an issue or artifact owner")
	}
}

func (s *server) pendingSubscriptionRemoval(
	ctx context.Context,
	q queryer,
	own owner,
	sessionID string,
	topics []string,
) (*int64, error) {
	column, value, err := subscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	predicate := "e." + column + " = $1"
	arguments := []any{value, sessionID}
	if topics != nil {
		encoded, err := encodeJSON(topics)
		if err != nil {
			return nil, err
		}
		predicate += " and e.payload -> 'topics' = $3::jsonb"
		arguments = append(arguments, string(encoded))
	}
	var requestID int64
	err = q.QueryRow(ctx, `
		select e.id
		from events e
		where `+predicate+`
		  and e.type = 'subscription.remove_requested'
		  and e.payload ->> 'session_id' = $2
		  and coalesce(e.payload ->> 'pending', 'false') = 'true'
		  and not exists (
			select 1
			from events completed
			where completed.type = 'subscription.removed'
			  and (completed.payload ->> 'request_event_id')::bigint = e.id
		  )
		order by e.id desc
		limit 1
	`, arguments...).Scan(&requestID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &requestID, nil
}

func (s *server) completeSubscriptionRemoval(
	ctx context.Context,
	own owner,
	sessionID string,
	requestID int64,
	actor model.Actor,
) (*model.Event, error) {
	column, value, err := subscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	arguments := []any{value, sessionID, requestID}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", actor, nil)); err != nil {
		return nil, err
	}

	// The pending request, unless a subscription.removed already answers it: then there is
	// nothing left to complete.
	var payloadJSON []byte
	err = tx.QueryRow(ctx, `
		select payload from events
		where `+column+` = $1
		  and id = $3
		  and type = 'subscription.remove_requested'
		  and payload ->> 'session_id' = $2
		  and coalesce(payload ->> 'pending', 'false') = 'true'
		  and not exists (
			select 1 from events completed
			where completed.`+column+` = $1
			  and completed.type = 'subscription.removed'
			  and completed.payload ->> 'session_id' = $2
			  and (completed.payload ->> 'request_event_id')::bigint = $3
		  )
	`, arguments...).Scan(&payloadJSON)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return nil, nil
		}
		return nil, err
	}
	var payload subscriptionRemovedPayload
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		return nil, err
	}
	payload.Pending = false
	payload.RequestEventID = requestID
	event, err := s.appendEvent(ctx, tx, own.event("subscription.removed", actor, payload))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &event, nil
}

// finishPendingRemoval completes a removal the session's Envoy interest no
// longer holds (the interest is gone, or none of its topics match this owner):
// 404 SUBSCRIBER_NOT_FOUND when no request is pending, otherwise the
// subscription.removed event and 204.
func (s *server) finishPendingRemoval(w http.ResponseWriter, r *http.Request, own owner, sessionID string, actor model.Actor) {
	requestID, recordErr := s.pendingSubscriptionRemoval(r.Context(), s.deps.Store.Pool, own, sessionID, nil)
	if recordErr != nil {
		s.writeHandlerError(w, r, recordErr)
		return
	}
	if requestID == nil {
		writeError(w, r, apicode.SubscriberNotFound, "session is not subscribed")
		return
	}
	event, completeErr := s.completeSubscriptionRemoval(r.Context(), own, sessionID, *requestID, actor)
	if completeErr != nil {
		s.writeHandlerError(w, r, completeErr)
		return
	}
	if event != nil {
		s.publish(r.Context(), *event)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) unsubscribeSession(
	w http.ResponseWriter,
	r *http.Request,
	actor model.Actor,
	own owner,
	bases ...string,
) {
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return
	}
	sessionID := r.PathValue("session_id")
	interest, err := s.deps.Envoy.Interest(r.Context(), sessionID)
	if err != nil {
		if errors.Is(err, envoy.ErrNotFound) {
			s.finishPendingRemoval(w, r, own, sessionID, actor)
			return
		}
		s.writeEnvoyError(w, r, err)
		return
	}
	matched := matchingTopics(interest.Topics, bases...)
	if len(matched) == 0 {
		s.finishPendingRemoval(w, r, own, sessionID, actor)
		return
	}
	// Only a topic scoped exactly to this owner is safe to remove: a broader
	// wildcard among the session's topics (e.g. "notifications.dispatch.>")
	// also covers every other issue and document, so removing it here would
	// silently unsubscribe the session everywhere else too.
	exact := exactTopics(matched, bases...)
	if len(exact) == 0 {
		writeError(
			w, r, apicode.NotRemovable,
			"session is subscribed only via a broader topic ("+matched[0]+"); removing it would affect every other issue and document",
		)
		return
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := s.deps.Events.LockOwners(r.Context(), tx, own.event("", actor, nil)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	requestID, err := s.pendingSubscriptionRemoval(r.Context(), tx, own, sessionID, exact)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if requestID == nil {
		request, err := s.appendEvent(r.Context(), tx, own.event(
			"subscription.remove_requested",
			actor,
			subscriptionRemovedPayload{SessionID: sessionID, By: actor, Topics: exact, Pending: true},
		))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		requestID = &request.ID
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := s.deps.Envoy.Unsubscribe(r.Context(), sessionID, exact); err != nil {
		writeError(w, r, apicode.EnvoyUnsubscribeFailed, err.Error())
		return
	}
	event, err := s.completeSubscriptionRemoval(r.Context(), own, sessionID, *requestID, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event != nil {
		s.publish(r.Context(), *event)
	}
	w.WriteHeader(http.StatusNoContent)
}

// writeEnvoyError answers a listener failure: the listener's refilling answer as 503
// ENVOY_REFILLING (writeEnvoyRefilling), any other ErrUnavailable as 503 ENVOY_UNAVAILABLE.
func (s *server) writeEnvoyError(w http.ResponseWriter, r *http.Request, err error) {
	var refilling *envoy.RefillingError
	if errors.As(err, &refilling) {
		writeEnvoyRefilling(w, r, refilling.RetryAfter)
		return
	}
	if errors.Is(err, envoy.ErrUnavailable) {
		writeError(w, r, apicode.EnvoyUnavailable, err.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// envoyRefillingRetryAfter is the Retry-After a refilling answer gives when the listener sent
// none: the listener's own (cmd/listener listRefillingRetryAfter).
const envoyRefillingRetryAfter = "5"

// writeEnvoyRefilling answers a read that needed the listener's agent list while the listener
// refused it as refilling (envoy.ErrRefilling): 503 ENVOY_REFILLING with the listener's
// Retry-After passed through. Its own code, apart from ENVOY_UNAVAILABLE, because the listener
// did answer and said the list will be back in a moment; either way a client must not read the
// missing list as "no agents".
func writeEnvoyRefilling(w http.ResponseWriter, r *http.Request, retryAfter string) {
	w.Header().Set("Retry-After", cmp.Or(retryAfter, envoyRefillingRetryAfter))
	writeError(w, r, apicode.EnvoyRefilling, "The agent list is refilling. Try again in a moment.")
}
