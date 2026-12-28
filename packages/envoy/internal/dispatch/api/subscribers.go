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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return "", false
	}
	project, ok := s.subscriberIssueProject(w, r, key)
	if !ok {
		return "", false
	}
	return project, s.requireSeenProject(w, r, caller, project, errorf(apicode.IssueNotFound, "no issue %s", key))
}

type seenIssueKey struct{}

type seenIssueRow struct{ key, project string }

var errNoSeenIssue = errors.New("api: an issue's subscriber removal reached its handler with no issue its caller rule held the caller to")

func (s *server) seenIssueProject(w http.ResponseWriter, r *http.Request, key string) (project string, ok bool) {
	seen, carried := r.Context().Value(seenIssueKey{}).(seenIssueRow)
	if !carried || seen.key != key {
		s.writeHandlerError(w, r, errNoSeenIssue)
		return "", false
	}
	return seen.project, true
}

func (s *server) subscriberIssueProject(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	project, _, _, err := issueProject(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the issue's project: %w", err))
		return "", false
	}
	return project, true
}

type seenDocumentKey struct{}

func (s *server) pathDocument(w http.ResponseWriter, r *http.Request) (model.Artifact, bool) {
	if artifact, carried := r.Context().Value(seenDocumentKey{}).(model.Artifact); carried && artifact.ID == r.PathValue("id") {
		return artifact, true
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
	result, err = s.visibleSubscribers(r.Context(), result)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	sort.SliceStable(result, func(left, right int) bool {
		if result[left].LastSeen != result[right].LastSeen {
			return result[left].LastSeen > result[right].LastSeen
		}
		return result[left].SessionID < result[right].SessionID
	})
	return result, true
}

func (s *server) visibleSubscribers(ctx context.Context, listed []subscriber) ([]subscriber, error) {
	viewer, err := s.currentViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return listed, err
	}
	ids := make([]string, len(listed))
	for index, entry := range listed {
		ids[index] = entry.SessionID
	}
	seen, err := s.projectVisibleSessions(ctx, ids, viewer)
	if err != nil {
		return nil, err
	}
	visible := slices.DeleteFunc(listed, func(entry subscriber) bool { return !seen[entry.SessionID] })
	var titled []string
	for _, entry := range visible {
		if entry.Title != "" {
			titled = append(titled, entry.SessionID)
		}
	}
	if len(titled) == 0 {
		return visible, nil
	}
	titles, err := s.visibleSessionTitles(ctx, titled)
	if err != nil {
		return nil, err
	}
	for index := range visible {
		if title, held := titles[visible[index].SessionID]; held {
			visible[index].Title = title
		}
	}
	return visible, nil
}

func (s *server) removesAsPerson(w http.ResponseWriter, r *http.Request) (person, ok bool) {
	caller, human, ok := s.admittedCaller(w, r)
	if !ok {
		return false, false
	}
	return human || caller.Credential.Holds(model.ScopePerson), true
}

func (s *server) unsubscribeIssueSession(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	person, ok := s.removesAsPerson(w, r)
	if !ok {
		return
	}
	var project string
	if !person {
		project, ok = s.seenIssueProject(w, r, key)
		if !ok {
			return
		}
	}
	actor, ok := s.subscriptionRemoverV1(w, r)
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

func (s *server) unsubscribeArtifactSession(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.pathDocument(w, r)
	if !ok {
		return
	}
	actor, ok := s.subscriptionRemoverV1(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	s.unsubscribeSession(w, r, actor, documentOwner(artifact.ID), documentSubscriberBase(artifact.Project, artifact.Slug))
}

var unsubscribeOfAnotherSessionRefusal = apicode.Refusal{
	Condition: apicode.UnsubscribeOfAnotherSession, Code: apicode.OAuthScopeRequired,
}

func (s *server) subscriptionRemover(w http.ResponseWriter, r *http.Request, named *model.Actor) (model.Actor, bool) {
	caller, human, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if human {
		return s.actingPerson(w, r)
	}
	asTheSession, sessionErr := s.bearerSessionActor(r, caller, named)
	switch {
	case sessionErr == nil && asTheSession.ID == r.PathValue("session_id"):
		return asTheSession, true
	case caller.Credential.Holds(model.ScopePerson):
		acting, ok := s.actingPersonOf(w, r, caller)
		if !ok {
			return model.Actor{}, false
		}
		return s.actSessionFromBody(w, r, acting, named)
	case sessionErr != nil:
		s.writeHandlerError(w, r, sessionErr)
		return model.Actor{}, false
	default:
		s.writeHandlerError(w, r, errRemoverOfAnotherSession)
		return model.Actor{}, false
	}
}

var errRemoverOfAnotherSession = errors.New("api: a subscriber removal reached its handler acting as a session other than the path's, which its caller rule refuses")

func (s *server) subscriptionRemoverV1(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	_, human, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	var input actorInput
	if !human && !s.decodeOptionalJSON(w, r, &input) {
		return model.Actor{}, false
	}
	return s.subscriptionRemover(w, r, input.Actor)
}

type subscriptionRemovedPayload struct {
	SessionID      string      `json:"session_id"`
	By             model.Actor `json:"by"`
	Topics         []string    `json:"topics"`
	Pending        bool        `json:"pending"`
	RequestEventID int64       `json:"request_event_id,omitempty"`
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

func (s *server) finishPendingRemoval(w http.ResponseWriter, r *http.Request, own owner, sessionID string, actor model.Actor) {
	requestID, recordErr := s.pendingSubscriptionRemoval(r.Context(), s.deps.Store.Pool, own, sessionID, nil)
	if recordErr != nil {
		s.writeHandlerError(w, r, recordErr)
		return
	}
	if requestID == nil {
		writeNotSubscribed(w, r)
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

func writeNotSubscribed(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.SubscriberNotFound, "session is not subscribed")
}

// removesHiddenSubscriber does not judge a session that removes its own subscription. Only a proven session counts:
// any caller can name a hidden session as itself in the body.
func (s *server) removesHiddenSubscriber(ctx context.Context, remover model.Actor, sessionID string) (bool, error) {
	if remover.Kind == "session" && remover.ID == sessionID && remover.Proven {
		return false, nil
	}
	viewer, err := s.currentViewer(ctx)
	if err != nil {
		return false, err
	}
	seen, err := s.projectVisibleSessions(ctx, []string{sessionID}, viewer)
	return !seen[sessionID], err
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
	hidden, err := s.removesHiddenSubscriber(r.Context(), actor, sessionID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A hidden session's topics are read too: a failed read refuses an id that follows nothing, so it refuses a
	// hidden one.
	interest, err := s.deps.Envoy.Interest(r.Context(), sessionID)
	if err != nil && !errors.Is(err, envoy.ErrNotFound) {
		if errors.Is(err, envoy.ErrUnavailable) {
			s.log().WarnContext(r.Context(), "dispatch: read subscriber topics from the Envoy listener", "session", sessionID, "error", err)
			writeError(w, r, apicode.EnvoyUnavailable, "Dispatch could not reach the Envoy listener")
			return
		}
		s.writeEnvoyError(w, r, err)
		return
	}
	if hidden {
		writeNotSubscribed(w, r)
		return
	}
	matched := matchingTopics(interest.Topics, bases...)
	if len(matched) == 0 {
		s.finishPendingRemoval(w, r, own, sessionID, actor)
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
