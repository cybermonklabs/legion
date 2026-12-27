//envoyboundary:allow import github.com/sjawhar/envoy/internal/routing dispatch://INFRA-7347
package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
)

type subscriber struct {
	SessionID            string   `json:"session_id"`
	Title                string   `json:"title"`
	Live                 bool     `json:"live"`
	State                string   `json:"state,omitempty"`
	LastSeen             int64    `json:"last_seen"`
	Topics               []string `json:"topics"`
	Removable            bool     `json:"removable"`
	Via                  string   `json:"via,omitempty"`
	UnsubscribeRequested bool     `json:"unsubscribe_requested,omitempty"`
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
	subscribers, ok := s.ownerSubscribers(w, r, issueOwner(key), issueSubscriberBases(project, key)...)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, subscribers)
}

func (s *server) listArtifactSubscribers(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.pathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	subscribers, ok := s.ownerSubscribers(w, r, documentOwner(artifact.ID), documentSubscriberBase(artifact.Project, artifact.Slug))
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, subscribers)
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

func (s *server) ownerSubscribers(w http.ResponseWriter, r *http.Request, own owner, bases ...string) ([]subscriber, bool) {
	listed, registered, ok := s.subscribersOf(w, r, bases...)
	if !ok {
		return nil, false
	}
	subscribers, err := s.withUnsubscribeRequests(r.Context(), own, listed, registered)
	if err != nil {
		s.writeEnvoyError(w, r, err)
		return nil, false
	}
	sortSubscribers(subscribers)
	return subscribers, true
}

func sortSubscribers(subscribers []subscriber) {
	slices.SortFunc(subscribers, func(left, right subscriber) int {
		return cmp.Or(cmp.Compare(right.LastSeen, left.LastSeen), cmp.Compare(left.SessionID, right.SessionID))
	})
}

func (row *subscriber) describe(session envoy.Session) {
	row.Title = session.Title
	row.State = session.State
	row.Live = session.State == envoy.StateLive
	row.LastSeen = session.LastSeen
}

func mergeTopics(topics, more []string) []string {
	for _, topic := range more {
		if !slices.Contains(topics, topic) {
			topics = append(topics, topic)
		}
	}
	return topics
}

func (s *server) subscribersOf(w http.ResponseWriter, r *http.Request, bases ...string) ([]subscriber, map[string]envoy.Session, bool) {
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return nil, nil, false
	}
	interests := make(map[string]listenerwire.InterestRow)
	for _, base := range bases {
		rows, err := s.deps.Envoy.ListInterests(r.Context(), base+subscriberSubjectSuffix)
		if err != nil {
			s.writeEnvoyError(w, r, err)
			return nil, nil, false
		}
		for _, interest := range rows {
			if previous, found := interests[interest.SessionID]; found {
				previous.Topics = mergeTopics(previous.Topics, interest.Topics)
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
		return nil, nil, false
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
			entry.describe(session)
		}
		result = append(result, entry)
	}
	return result, registered, true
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
	r = s.withResolvedCaller(r)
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

var unsubscribeUnprovenRefusal = apicode.Refusal{
	Condition: apicode.UnsubscribeUnproven, Code: apicode.OAuthScopeRequired,
}

func (s *server) subscriptionRemover(w http.ResponseWriter, r *http.Request, named *model.Actor) (model.Actor, bool) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	if human {
		return s.actingPerson(w, r)
	}
	sessionID := r.PathValue("session_id")
	proven := credentialProvesSession(caller)
	asTheSession, sessionErr := bearerSessionActor(r, caller, named)
	switch {
	case proven && sessionErr == nil && asTheSession.ID == sessionID:
		return asTheSession, true
	case caller.Credential.Holds(model.ScopePerson):
		acting, ok := s.actingPerson(w, r)
		if !ok {
			return model.Actor{}, false
		}
		return actSessionFromBody(w, r, acting, named)
	case !proven:
		why := "This credential proves no session"
		if sessionErr == nil {
			why = fmt.Sprintf("Session %s is only named by this credential and not proven by it", asTheSession.ID)
		}
		refuseMissingScope(w, r, model.ScopePerson, why+", so this removal is refused. "+
			"End the subscription in the agent's own program, or ask a person to unsubscribe the agent on the page.")
		return model.Actor{}, false
	case sessionErr != nil:
		s.writeHandlerError(w, r, sessionErr)
		return model.Actor{}, false
	default:
		refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
			"a session may remove only its own subscription; removing session %s's needs the %s scope",
			sessionID, model.ScopePerson))
		return model.Actor{}, false
	}
}

func (s *server) subscriptionRemoverV1(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	var input actorInput
	if _, human, err := s.optionalActor(r); err == nil && !human && !s.decodeOptionalJSON(w, r, &input) {
		return model.Actor{}, false
	}
	return s.subscriptionRemover(w, r, input.Actor)
}

type subscriptionRemovedPayload struct {
	SessionID      string      `json:"session_id"`
	By             model.Actor `json:"by"`
	Topics         []string    `json:"topics"`
	RequestEventID int64       `json:"request_event_id,omitempty"`
	Reported       bool        `json:"reported,omitempty"`
}

type unsubscribeAnswer struct{}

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

func (s *server) listedTopics(ctx context.Context, sessionID string, bases ...string) ([]string, error) {
	if s.deps.Envoy == nil {
		return nil, errorf(apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
	}
	interest, err := s.deps.Envoy.Interest(ctx, sessionID)
	if err != nil && !errors.Is(err, envoy.ErrNotFound) {
		return nil, err
	}
	matched := matchingTopics(interest.Topics, bases...)
	if len(matched) == 0 {
		return nil, errorf(apicode.SubscriberNotFound, "session is not subscribed")
	}
	exact := exactTopics(matched, bases...)
	if len(exact) == 0 {
		return nil, errorf(apicode.NotRemovable,
			"session is subscribed only via a broader topic (%s); removing it would affect every other issue and document", matched[0])
	}
	return mergeTopics(nil, exact), nil
}

func (s *server) recordUnsubscribeRequest(
	ctx context.Context, actor model.Actor, own owner, sessionID string, listed []string, refusal error,
) (model.Event, error) {
	column, value, err := subscriptionOwnerColumn(own)
	if err != nil {
		return model.Event{}, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return model.Event{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", actor, nil)); err != nil {
		return model.Event{}, err
	}
	requests, err := unsubscribeRequests(ctx, tx, column, value)
	if err != nil {
		return model.Event{}, err
	}
	topics := slices.Clone(listed)
	for _, request := range requests {
		if request.Open && request.SessionID == sessionID {
			topics, refusal = mergeTopics(topics, request.Topics), nil
		}
	}
	if refusal != nil {
		return model.Event{}, refusal
	}
	request, err := s.appendEvent(ctx, tx, own.event("subscription.remove_requested", actor,
		subscriptionRemovedPayload{SessionID: sessionID, By: actor, Topics: topics}))
	if err != nil {
		return model.Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Event{}, err
	}
	return request, nil
}

func (s *server) unsubscribeSession(
	w http.ResponseWriter,
	r *http.Request,
	actor model.Actor,
	own owner,
	bases ...string,
) {
	if webcaps.RequestPredatesUnsubscribeRequests(r) {
		writeError(w, r, apicode.EarlierPageRefused,
			"This page is out of date: it would say \"unsubscribed\" for what is only a request to the agent. "+
				"Nothing was written. Reload the page, then unsubscribe the agent again.")
		return
	}
	sessionID := r.PathValue("session_id")
	listed, refusal := s.listedTopics(r.Context(), sessionID, bases...)
	request, err := s.recordUnsubscribeRequest(r.Context(), actor, own, sessionID, listed, refusal)
	if err != nil {
		s.writeEnvoyError(w, r, err)
		return
	}
	ctx := outlivingTheClient(r)
	s.publish(ctx, request)
	if len(listed) > 0 {
		if _, err := s.deps.Envoy.Unsubscribe(ctx, sessionID, listed); err != nil {
			s.log().WarnContext(ctx, "dispatch: the Envoy listener did not take the topics of an unsubscribe request out of its record; the request stands",
				"session_id", sessionID, "event_id", request.ID, "topics", listed, "error", err)
		}
	}
	WriteJSON(w, http.StatusAccepted, unsubscribeAnswer{})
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
