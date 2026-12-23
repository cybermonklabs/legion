//envoyboundary:allow import github.com/sjawhar/envoy/internal/routing dispatch://INFRA-7347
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
)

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

func documentSubscriberBase(project, slug string) string {
	return "notifications.dispatch.document." + project + "." + slug
}

const subscriberSubjectSuffix = ".marker"

func topicMatchesSubject(topic, subject string) bool {
	return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, subject) })
}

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

func exactTopics(topics []string, bases ...string) []string {
	exact := make([]string, 0, len(topics))
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return slices.Contains(bases, strings.TrimSuffix(form, ".>")) }) {
			exact = append(exact, topic)
		}
	}
	return exact
}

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

// its refusal (refuseNoProjectDocument).
func (s *server) requireProjectDocument(w http.ResponseWriter, r *http.Request, artifact model.Artifact) bool {
	if err := refuseNoProjectDocument(r, artifact); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) requireSeenProject(w http.ResponseWriter, r *http.Request, caller model.Actor, project string, missing error) bool {
	if project != "" {
		viewer, err := s.viewerAt(r.Context(), caller)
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

func (s *server) removesAsPerson(w http.ResponseWriter, r *http.Request) (person, ok bool) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false, false
	}
	return human || caller.Credential.Holds(model.ScopePerson), true
}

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
	actor, step, ok := s.subscriptionRemoverV1(w, r, issueOwner(key))
	if !ok {
		return
	}
	if person {
		project, ok = s.subscriberIssueProject(w, r, key)
		if !ok {
			return
		}
	}
	s.unsubscribeSession(w, r, actor, step, issueOwner(key), issueSubscriberBases(project, key)...)
}

func (s *server) unsubscribeArtifactSession(w http.ResponseWriter, r *http.Request) {
	r = s.withResolvedCaller(r)
	artifact, ok := s.pathDocument(w, r)
	if !ok {
		return
	}
	actor, step, ok := s.subscriptionRemoverV1(w, r, documentOwner(artifact.ID))
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	s.unsubscribeSession(w, r, actor, step, documentOwner(artifact.ID), documentSubscriberBase(artifact.Project, artifact.Slug))
}

var unsubscribeOfAnotherSessionRefusal = apicode.Refusal{
	Condition: apicode.UnsubscribeOfAnotherSession, Code: apicode.OAuthScopeRequired,
}

func (s *server) subscriptionRemover(w http.ResponseWriter, r *http.Request, own owner, named *model.Actor) (model.Actor, TurnOnState, bool) {
	step, err := s.deps.Latch.ReadStep(r.Context(), s.deps.Store.Pool)
	if err != nil {
		s.log().Warn("dispatch: a subscriber DELETE could not read the native removal step's turn-on record", "error", err)
		writeRemovalNotRecorded(w, r, "the native removal step's turn-on record could not be read")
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
	// Asked before the path's session is taken as the caller's own, so a person's removal is the
	// person's even where named names that session.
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
			if err := s.endUnprovenRemovals(r.Context(), own, r.PathValue("session_id")); err != nil {
				s.writeHandlerError(w, r, err)
				return model.Actor{}, TurnOnState{}, false
			}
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

func (s *server) removingPerson(w http.ResponseWriter, r *http.Request, named *model.Actor, step TurnOnState) (model.Actor, TurnOnState, bool) {
	acting, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, TurnOnState{}, false
	}
	actor, ok := actSessionFromBody(w, r, acting, named)
	return actor, step, ok
}

func (s *server) subscriptionRemoverV1(w http.ResponseWriter, r *http.Request, own owner) (model.Actor, TurnOnState, bool) {
	var input actorInput
	if _, human, err := s.optionalActor(r); err == nil && !human && !s.decodeOptionalJSON(w, r, &input) {
		return model.Actor{}, TurnOnState{}, false
	}
	return s.subscriptionRemover(w, r, own, input.Actor)
}

type subscriptionRemovedPayload struct {
	SessionID             string        `json:"session_id"`
	By                    model.Actor   `json:"by"`
	Topics                []string      `json:"topics"`
	Pending               bool          `json:"pending"`
	RequestEventID        int64         `json:"request_event_id,omitempty"`
	NoLegacyFollow        bool          `json:"no_legacy_follow,omitempty"`
	Asker                 *removalAsker `json:"asker,omitempty"`
	Change                string        `json:"change,omitempty"`
	Seq                   *uint64       `json:"seq,omitempty"`
	NativeRemovalProtocol int           `json:"native_removal_protocol,omitempty"`
	NoneRemoved           bool          `json:"none_removed,omitempty"`
}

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

// pendingSubscriptionRemovals are sessionID's pending removal records of own, newest first: each
// subscription.remove_requested that neither subscription.removed nor subscription.remove_refused
// names by request_event_id. Where topics is not nil, a record's topics must hold the same topics,
// matched as a set by JSON containment both ways, so a retry that lists them in another order, and a
// record an older build wrote, still match.
func (s *server) pendingSubscriptionRemovals(
	ctx context.Context,
	q queryer,
	own owner,
	sessionID string,
	topics []string,
) ([]pendingRemoval, error) {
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
		predicate += " and e.payload -> 'topics' @> $3::jsonb and e.payload -> 'topics' <@ $3::jsonb"
		arguments = append(arguments, string(encoded))
	}
	rows, err := q.Query(ctx, `
		select `+pendingRemovalColumns+`
		from events e
		where `+predicate+`
		  and e.type = 'subscription.remove_requested'
		  and e.payload ->> 'session_id' = $2
		  and coalesce(e.payload ->> 'pending', 'false') = 'true'
		  and not exists (
			select 1
			from events ending
			where ending.type in ('subscription.removed', 'subscription.remove_refused')
			  and (ending.payload ->> 'request_event_id')::bigint = e.id
		  )
		order by e.id desc
	`, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []pendingRemoval
	for rows.Next() {
		record, err := scanPendingRemoval(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// completeSubscriptionRemoval ends record with subscription.removed, as completer, in one
// transaction under the owner's lock: it reads the turn-on record there, and where step, the
// attempt's own read, found the native removal step off and this read finds the record, it writes
// no subscription.removed and leaves the record pending, so the next attempt runs with the step on;
// where legacyUnrecorded says this attempt's own listener call succeeded and nothing recorded it,
// that transaction appends subscription.remove_legacy_done, so the next attempt does not remove a
// follow made since. A read of the turn-on record that fails leaves the record pending too, cause
// unavailable, and never stands for the setting. It writes nothing either where subscription.removed
// or subscription.remove_refused already answers the request, and answers that end. The event
// carries the step's mark, and, from native where catch-up's part ran, the asker, the change id,
// catch-up's seq, and none_removed where the record has no legacy follow and catch-up's part
// removed nothing; the transaction deletes the record's attempt row. A test's hook runs before the
// transaction (removalHooks.beforeCompletion).
func (s *server) completeSubscriptionRemoval(
	ctx context.Context,
	record pendingRemoval,
	completer model.Actor,
	step TurnOnState,
	native *nativeCompletion,
	legacyUnrecorded bool,
) (removalOutcome, error) {
	if hook := s.removalHooks.beforeCompletion; hook != nil {
		hook(ctx, record)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return removalOutcome{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, record.Owner.event("", completer, nil)); err != nil {
		return removalOutcome{}, err
	}
	now, err := ReadTurnOnRecord(ctx, tx)
	if err != nil {
		s.log().Warn("dispatch: a follow removal's completion could not read the native removal step's turn-on record; the removal stays pending",
			"request_event_id", record.RequestID, "session", record.SessionID, "error", err)
		return pendingOutcome(removalCauseUnavailable), nil
	}
	if !step.On() && now.On() {
		if !legacyUnrecorded {
			return pendingOutcome(removalCauseStepTurnedOn), nil
		}
		if _, err := s.appendEvent(ctx, tx, record.Owner.event("subscription.remove_legacy_done", completer,
			subscriptionRemoveLegacyDonePayload{RequestEventID: record.RequestID})); err != nil {
			return removalOutcome{}, err
		}
		return pendingOutcome(removalCauseStepTurnedOn), tx.Commit(ctx)
	}
	ending, err := readRemovalEnding(ctx, tx, record.RequestID)
	if err != nil {
		return removalOutcome{}, err
	}
	if ending.ended {
		return endedOutcome(ending), tx.Commit(ctx)
	}
	var payloadJSON []byte
	if err := tx.QueryRow(ctx, `select payload from events where id = $1`, record.RequestID).Scan(&payloadJSON); err != nil {
		return removalOutcome{}, fmt.Errorf("read removal %d: %w", record.RequestID, err)
	}
	var payload subscriptionRemovedPayload
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		return removalOutcome{}, err
	}
	payload.Pending = false
	payload.RequestEventID = record.RequestID
	payload.NativeRemovalProtocol = nativeRemovalProtocolMark
	if native != nil {
		payload.Asker = &removalAsker{Kind: native.asker.Kind.Wire(), ID: native.asker.ID}
		payload.Change = native.change
		payload.Seq = native.seq
		payload.NoneRemoved = record.NoLegacyFollow && native.noneRemoved
	}
	event, err := s.appendEvent(ctx, tx, record.Owner.event("subscription.removed", completer, payload))
	if err != nil {
		return removalOutcome{}, err
	}
	if err := deleteRemovalAttempt(ctx, tx, record.RequestID); err != nil {
		return removalOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return removalOutcome{}, err
	}
	return removalOutcome{end: removalCompleted, noneRemoved: payload.NoneRemoved, event: &event}, nil
}

// endUnprovenRemovals ends each of sessionID's pending removal records of own whose stored actor
// maps to no asker with subscription.remove_refused under OAUTH_SCOPE_REQUIRED, written as that
// stored actor, as the sweep ends such a record where the native removal step is on: a retry of the
// DELETE by a credential that proves no session, which the route refuses 403 where the step is on,
// ends them before that answer.
func (s *server) endUnprovenRemovals(ctx context.Context, own owner, sessionID string) error {
	records, err := s.pendingSubscriptionRemovals(ctx, s.deps.Store.Pool, own, sessionID, nil)
	if err != nil {
		return err
	}
	for _, record := range records {
		if _, asks := askerOf(record.By, record.SessionID); asks {
			continue
		}
		if _, err := s.refuseRemoval(ctx, record, record.By, apicode.OAuthScopeRequired.Name(),
			"a retry of the removal by a credential that proves no session, where the native removal step is on"); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) finishPendingRemoval(
	w http.ResponseWriter, r *http.Request, own owner, sessionID string, actor model.Actor, step TurnOnState, bases ...string,
) {
	if step.On() {
		topics := make([]string, 0, 2*len(bases))
		for _, base := range bases {
			topics = append(topics, base, base+".>")
		}
		record, recordStep, ok := s.commitRemovalRequest(w, r, own, sessionID, actor, step, nil, topics)
		if !ok {
			return
		}
		s.advanceRequestRemoval(w, r, recordStep, record, actor)
		return
	}
	records, err := s.pendingSubscriptionRemovals(r.Context(), s.deps.Store.Pool, own, sessionID, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(records) == 0 {
		writeError(w, r, apicode.SubscriberNotFound, "session is not subscribed")
		return
	}
	if err := s.markRemovalAttempt(r.Context(), records[0].RequestID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	outcome, err := s.completeSubscriptionRemoval(r.Context(), records[0], actor, step, nil, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRemovalOutcome(w, r, records[0], outcome)
}

// commitRemovalRequest commits the removal record of sessionID's follow of own in one transaction
// under the owner's lock, which reads the turn-on record again: the pending record whose topics are
// matched's, or, where matched is nil, any pending record of the session, else a new
// subscription.remove_requested of matched, or, where matched is nil, of noLegacy, every form of
// own's topic, with no_legacy_follow and its subscription.remove_legacy_done appended at once. Where
// that read finds the native removal step on, a pending record whose stored actor maps to no asker
// is not taken, and once the transaction has committed it is ended with subscription.remove_refused
// (refuseRemoval); and the request binds its record as its key's recovery point (removalRecovery).
// The same transaction upserts the record's attempt row. It answers the record and the step that
// read found; ok is false once it has written the refusal, 503 ENVOY_UNAVAILABLE saying nothing was
// recorded where that read failed.
func (s *server) commitRemovalRequest(
	w http.ResponseWriter, r *http.Request, own owner, sessionID string, actor model.Actor, step TurnOnState,
	matched, noLegacy []string,
) (pendingRemoval, TurnOnState, bool) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return pendingRemoval{}, TurnOnState{}, false
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", actor, nil)); err != nil {
		s.writeHandlerError(w, r, err)
		return pendingRemoval{}, TurnOnState{}, false
	}
	recordStep, err := ReadTurnOnRecord(ctx, tx)
	if err != nil {
		s.log().Warn("dispatch: a subscriber DELETE could not read the native removal step's turn-on record before its removal record", "error", err)
		writeRemovalNotRecorded(w, r, "the native removal step's turn-on record could not be read")
		return pendingRemoval{}, TurnOnState{}, false
	}
	records, err := s.pendingSubscriptionRemovals(ctx, tx, own, sessionID, matched)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return pendingRemoval{}, TurnOnState{}, false
	}
	var unproven []pendingRemoval
	var record *pendingRemoval
	for _, candidate := range records {
		if _, asks := askerOf(candidate.By, candidate.SessionID); !asks && recordStep.On() {
			unproven = append(unproven, candidate)
			continue
		}
		record = &candidate
		break
	}
	if record == nil {
		topics := matched
		if topics == nil {
			topics = noLegacy
		}
		request, err := s.appendEvent(ctx, tx, own.event("subscription.remove_requested", actor, subscriptionRemovedPayload{
			SessionID: sessionID, By: actor, Topics: topics, Pending: true, NoLegacyFollow: matched == nil,
		}))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return pendingRemoval{}, TurnOnState{}, false
		}
		record = &pendingRemoval{
			RequestID: request.ID, CreatedAt: request.CreatedAt, Owner: own, SessionID: sessionID, Topics: topics, By: actor,
			NoLegacyFollow: matched == nil,
		}
		if record.NoLegacyFollow {
			if _, err := s.appendEvent(ctx, tx, own.event("subscription.remove_legacy_done", actor,
				subscriptionRemoveLegacyDonePayload{RequestEventID: request.ID})); err != nil {
				s.writeHandlerError(w, r, err)
				return pendingRemoval{}, TurnOnState{}, false
			}
		}
	}
	if err := upsertRemovalAttempt(ctx, tx, record.RequestID); err != nil {
		s.writeHandlerError(w, r, err)
		return pendingRemoval{}, TurnOnState{}, false
	}
	if recordStep.On() {
		if err := bindRequestKeyRecovery(ctx, tx, removalRecovery{Request: record.RequestID}); err != nil {
			s.writeHandlerError(w, r, err)
			return pendingRemoval{}, TurnOnState{}, false
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return pendingRemoval{}, TurnOnState{}, false
	}
	for _, ended := range unproven {
		if _, err := s.refuseRemoval(ctx, ended, actor, apicode.OAuthScopeRequired.Name(),
			"a later removal of the same follow, where the native removal step is on"); err != nil {
			s.log().Warn("dispatch: a removal whose stored actor proves no session stays pending for the sweep to end",
				"request_event_id", ended.RequestID, "error", err)
		}
	}
	if !step.On() && recordStep.On() {
		s.writeRemovalOutcome(w, r, *record, pendingOutcome(removalCauseStepTurnedOn))
		return pendingRemoval{}, TurnOnState{}, false
	}
	return *record, recordStep, true
}

// advanceRequestRemoval runs a subscriber DELETE's attempt of record where the native removal step
// is on (advanceRemoval, with the request's bounds), and answers by its outcome.
func (s *server) advanceRequestRemoval(w http.ResponseWriter, r *http.Request, step TurnOnState, record pendingRemoval, actor model.Actor) {
	outcome, err := s.advanceRemoval(r.Context(), step, record, actor, removalRequestBounds)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRemovalOutcome(w, r, record, outcome)
}

// unsubscribeSession removes the follow of own by the session the path names, as actor, where step
// is the request's one read of the turn-on record. A session whose follow matches only a broader
// topic keeps main's 409 NOT_REMOVABLE, at either value, before any record. With the step off it
// answers as main does: it commits the record, calls the listener itself with no legacy lock, and
// completes the record, answering 502 with the record pending where the listener refuses, and 503
// pending where the completion's read finds the turn-on record, which records the listener call's
// success (subscription.remove_legacy_done). With the step on the record takes its attempt
// (advanceRemoval), and a failed read of the listener's follow answers 503 saying nothing was
// recorded.
func (s *server) unsubscribeSession(
	w http.ResponseWriter,
	r *http.Request,
	actor model.Actor,
	step TurnOnState,
	own owner,
	bases ...string,
) {
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return
	}
	sessionID := r.PathValue("session_id")
	interest, err := s.deps.Envoy.Interest(r.Context(), sessionID)
	if err != nil && !errors.Is(err, envoy.ErrNotFound) {
		if !step.On() {
			s.writeEnvoyError(w, r, err)
			return
		}
		s.log().Warn("dispatch: a subscriber DELETE could not read the session's follow at the listener", "error", err)
		writeRemovalNotRecorded(w, r, "the session's follow could not be read at the listener")
		return
	}
	var matched []string
	if err == nil {
		matched = matchingTopics(interest.Topics, bases...)
	}
	if len(matched) == 0 {
		s.finishPendingRemoval(w, r, own, sessionID, actor, step, bases...)
		return
	}
	exact := exactTopics(matched, bases...)
	if len(exact) == 0 {
		writeError(
			w, r, apicode.NotRemovable,
			"session is subscribed only via a broader topic ("+matched[0]+"); removing it would affect every other issue and document",
		)
		return
	}
	record, recordStep, ok := s.commitRemovalRequest(w, r, own, sessionID, actor, step, exact, nil)
	if !ok {
		return
	}
	if step.On() {
		s.advanceRequestRemoval(w, r, recordStep, record, actor)
		return
	}
	if _, err := s.deps.Envoy.Unsubscribe(r.Context(), sessionID, exact); err != nil {
		writeError(w, r, apicode.EnvoyUnsubscribeFailed, err.Error())
		return
	}
	outcome, err := s.completeSubscriptionRemoval(r.Context(), record, actor, step, nil, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRemovalOutcome(w, r, record, outcome)
}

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

const envoyRefillingRetryAfter = "5"

func writeEnvoyRefilling(w http.ResponseWriter, r *http.Request, retryAfter string) {
	w.Header().Set("Retry-After", cmp.Or(retryAfter, envoyRefillingRetryAfter))
	writeError(w, r, apicode.EnvoyRefilling, "The agent list is refilling. Try again in a moment.")
}
