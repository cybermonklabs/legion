package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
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

	requestedAt int64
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

func mergedTopics(topics, more []string) []string {
	for _, topic := range more {
		if !slices.Contains(topics, topic) {
			topics = append(topics, topic)
		}
	}
	return topics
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

func topicUnder(topic string, bases []string) bool {
	return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool {
		return slices.ContainsFunc(bases, func(base string) bool { return contracts.FilterCovers(base+".>", form) })
	})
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
	project, _, err := issueProject(r.Context(), s.deps.Store.Pool, key)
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
	listed, ok := s.subscribersOf(w, r, bases...)
	if !ok {
		return nil, false
	}
	subscribers, err := s.withUnsubscribeRequests(r.Context(), own, listed)
	if err == nil {
		err = s.bareUnseenSubscribers(r.Context(), subscribers)
	}
	if err != nil {
		s.writeEnvoyError(w, r, err)
		return nil, false
	}
	sortSubscribers(subscribers)
	return subscribers, true
}

func (s *server) bareUnseenSubscribers(ctx context.Context, subscribers []subscriber) error {
	ids := make([]string, len(subscribers))
	for index, row := range subscribers {
		ids[index] = row.SessionID
	}
	visibility, err := s.agentRosterVisibility(ctx, ids, false)
	if err != nil {
		return err
	}
	for index, row := range subscribers {
		if !visibility.seen[row.SessionID] {
			subscribers[index] = subscriber{
				SessionID: row.SessionID, Topics: row.Topics, Removable: row.Removable, Via: row.Via,
				UnsubscribeRequested: row.UnsubscribeRequested, LastSeen: row.requestedAt,
			}
		}
	}
	return nil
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
				previous.Topics = mergedTopics(previous.Topics, interest.Topics)
				previous.LastSeen = max(previous.LastSeen, interest.LastSeen)
				previous.UpdatedAt = max(previous.UpdatedAt, interest.UpdatedAt)
				interests[interest.SessionID] = previous
			} else {
				interests[interest.SessionID] = interest
			}
		}
	}
	ids := make([]string, 0, len(interests))
	for id, interest := range interests {
		if len(interest.Topics) > 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	sessions, err := s.deps.Envoy.SessionsByID(r.Context(), ids)
	if err != nil {
		s.writeEnvoyError(w, r, err)
		return nil, false
	}
	registered := make(map[string]envoy.Session, len(sessions))
	for _, session := range sessions {
		registered[session.SessionID] = session
	}

	result := make([]subscriber, 0, len(ids))
	for _, id := range ids {
		interest := interests[id]
		entry := subscriber{SessionID: id, Topics: interest.Topics, LastSeen: interest.UpdatedAt}
		if interest.LastSeen > 0 {
			entry.LastSeen = interest.LastSeen
		}
		entry.Removable = len(exactTopics(interest.Topics, bases...)) > 0
		wider := slices.IndexFunc(interest.Topics, func(topic string) bool { return !topicUnder(topic, bases) })
		switch {
		case wider >= 0:
			entry.Via = interest.Topics[wider]
		case !entry.Removable:
			entry.Via = interest.Topics[0]
		}
		if session, ok := registered[id]; ok {
			entry.describe(session)
		}
		result = append(result, entry)
	}
	return result, true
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

var unsubscribeUnprovenRefusal = apicode.Refusal{
	Condition: apicode.UnsubscribeUnproven, Code: apicode.OAuthScopeRequired,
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
	case credentialProvesSession(caller) && sessionErr == nil && asTheSession.ID == r.PathValue("session_id"):
		return asTheSession, true
	case caller.Credential.Holds(model.ScopePerson):
		acting, ok := s.actingPersonOf(w, r, caller)
		if !ok || !s.pathSessionOfThePerson(w, r, acting, r.PathValue("session_id")) {
			return model.Actor{}, false
		}
		return s.actSessionFromBody(w, r, acting, named)
	default:
		s.writeHandlerError(w, r, errRemoverNotAdmitted)
		return model.Actor{}, false
	}
}

var errRemoverNotAdmitted = errors.New("api: a subscriber removal reached its handler with neither a person nor a credential that proves the path's session, which its caller rule refuses")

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

func (s *server) listedTopics(ctx context.Context, sessionID string, bases ...string) (exact []string, err error) {
	if s.deps.Envoy == nil {
		return nil, errorf(apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
	}
	var matched []string
	for _, base := range bases {
		interest, err := s.deps.Envoy.Interest(ctx, sessionID, base+subscriberSubjectSuffix)
		if errors.Is(err, envoy.ErrNotFound) {
			continue
		}
		if err != nil {
			return exactTopics(matched, bases...), err
		}
		matched = mergedTopics(matched, interest.Topics)
	}
	if len(matched) == 0 {
		return nil, errorf(apicode.SubscriberNotFound, "session is not subscribed")
	}
	slices.Sort(matched)
	exact = exactTopics(matched, bases...)
	if len(exact) == 0 {
		return nil, errorf(apicode.NotRemovable,
			"session is subscribed only via a broader topic (%s); removing it would affect every other issue and document", matched[0])
	}
	return exact, nil
}

func namesNoTopicToRemove(err error) bool {
	refused, ok := errors.AsType[*apiError](err)
	return ok && (refused.code == apicode.SubscriberNotFound || refused.code == apicode.NotRemovable)
}

func (s *server) recordUnsubscribeRequest(
	ctx context.Context, actor model.Actor, own owner, sessionID string, listed []string, refusal error,
) (model.Event, error) {
	column, value, err := subscriptionOwnerColumn(own)
	if err != nil {
		return model.Event{}, err
	}
	if own.IssueKey != nil {
		if err := s.refuseMissingIssueOnPool(ctx, *own.IssueKey); err != nil {
			if refusal != nil && errors.Is(err, pgx.ErrNoRows) {
				return model.Event{}, refusal
			}
			return model.Event{}, err
		}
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
			topics, refusal = mergedTopics(topics, request.Topics), nil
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
	if refusal != nil && !namesNoTopicToRemove(refusal) {
		s.log().WarnContext(ctx, "dispatch: the Envoy listener's record of an unsubscribed session could not be read; the request stands",
			append([]any{"operation", routeName(r.Context()), "session_id", sessionID, "event_id", request.ID},
				apirefusal.LogFields(refusal)...)...)
	}
	if len(listed) > 0 {
		if err := s.unlistUnlessReported(ctx, own, request.ID, sessionID, listed); err != nil {
			s.log().WarnContext(ctx, "dispatch: the topics of an unsubscribe request stay in the Envoy listener's record; the request stands",
				append([]any{"operation", routeName(r.Context()), "session_id", sessionID, "event_id", request.ID, "topics", listed},
					apirefusal.LogFields(err)...)...)
		}
	}
	WriteJSON(w, http.StatusAccepted, unsubscribeAnswer{})
}

func (s *server) unlistUnlessReported(ctx context.Context, own owner, requestID int64, sessionID string, topics []string) error {
	open, err := s.unsubscribeRequestOpen(ctx, own, requestID)
	if err != nil || !open {
		return err
	}
	_, err = s.deps.Envoy.Unsubscribe(ctx, sessionID, topics)
	return err
}

func (s *server) unsubscribeRequestOpen(ctx context.Context, own owner, requestID int64) (bool, error) {
	column, value, err := subscriptionOwnerColumn(own)
	if err != nil {
		return false, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	requests, err := unsubscribeRequests(ctx, tx, column, value)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(requests, func(request recordedUnsubscribeRequest) bool {
		return request.ID == requestID && request.Open
	}), nil
}

const listenerUnansweredMessage = "the Envoy listener did not answer"

func (s *server) writeEnvoyError(w http.ResponseWriter, r *http.Request, err error) {
	var refilling *envoy.RefillingError
	if errors.As(err, &refilling) {
		writeEnvoyRefilling(w, r, refilling.RetryAfter)
		return
	}
	if errors.Is(err, envoy.ErrUnavailable) {
		s.log().Warn("dispatch: the Envoy listener did not answer",
			append([]any{"operation", routeName(r.Context()), "code", apicode.EnvoyUnavailable.Name()}, apirefusal.LogFields(err)...)...)
		writeError(w, r, apicode.EnvoyUnavailable, listenerUnansweredMessage)
		return
	}
	s.writeHandlerError(w, r, err)
}

const envoyRefillingRetryAfter = "5"

func writeEnvoyRefilling(w http.ResponseWriter, r *http.Request, retryAfter string) {
	w.Header().Set("Retry-After", cmp.Or(retryAfter, envoyRefillingRetryAfter))
	writeError(w, r, apicode.EnvoyRefilling, "The agent list is refilling. Try again in a moment.")
}
