//envoyboundary:allow import github.com/sjawhar/envoy/internal/routing dispatch://INFRA-7347
package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
	candidates := make([]string, 0, len(interests))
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
		candidates = append(candidates, entry.SessionID)
	}
	hidden, err := s.hiddenSessionsOf(r.Context(), candidates, func(ctx context.Context) (model.Viewer, error) {
		return s.callerViewer(r.WithContext(ctx))
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	result = slices.DeleteFunc(result, func(entry subscriber) bool { return hidden[entry.SessionID] })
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

var unsubscribeOfAnotherSessionRefusal = apicode.Refusal{
	Condition: apicode.UnsubscribeOfAnotherSession, Code: apicode.OAuthScopeRequired,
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
	asTheSession, sessionErr := bearerSessionActor(r, caller, named)
	switch {
	case sessionErr == nil && asTheSession.ID == sessionID:
		return asTheSession, true
	case caller.Credential.Holds(model.ScopePerson):
		acting, ok := s.actingPerson(w, r)
		if !ok {
			return model.Actor{}, false
		}
		return actSessionFromBody(w, r, acting, named)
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

type subscriptionRemoval struct {
	id               int64
	actor            model.Actor
	payload          subscriptionRemovedPayload
	completed        bool
	interestRevision uint64
}

var errSubscriberNotFound = errorf(apicode.SubscriberNotFound, "session is not subscribed")

type subscriptionRemovalRecovery struct {
	EventID int64 `json:"subscription_removal_event_id"`
}

func keyedSubscriptionRemoval(ctx context.Context, tx pgx.Tx) (requestID int64, keyed bool, err error) {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed {
		return 0, false, nil
	}
	var eventID string
	var hasRecovery, committed bool
	err = tx.QueryRow(ctx, `select coalesce(recovery->>'subscription_removal_event_id', ''),
		recovery is not null, committed_at is not null
		from request_keys where login = $1 and idempotency_key = $2 and attempt = $3 and status is null`,
		claim.login, claim.key, claim.attempt).Scan(&eventID, &hasRecovery, &committed)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, true, errRequestKeyTakenOver
	}
	if err != nil {
		return 0, true, err
	}
	if !hasRecovery && !committed {
		return 0, true, nil
	}
	id, err := strconv.ParseInt(eventID, 10, 64)
	if err != nil || id <= 0 {
		return 0, true, errSubscriberNotFound
	}
	return id, true, nil
}

func pendingSubscriptionRemoval(
	ctx context.Context, q queryer, own owner, sessionID string, topics []string, requestID int64,
) (*subscriptionRemoval, error) {
	column, value, err := subscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	var encoded []byte
	if len(topics) > 0 {
		encoded, err = encodeJSON(topics)
		if err != nil {
			return nil, err
		}
	}
	var pending subscriptionRemoval
	err = q.QueryRow(ctx, `
		select e.id, e.actor, e.payload, completed.present
		from events e
		cross join lateral (
			select exists (
				select 1 from events c
				where c.`+column+` = $1
				  and c.type = 'subscription.removed'
				  and c.payload ->> 'session_id' = $2
				  and c.payload ->> 'request_event_id' = e.id::text
			) as present
		) completed
		where e.`+column+` = $1
		  and e.type = 'subscription.remove_requested'
		  and e.payload ->> 'session_id' = $2
		  and e.payload ->> 'pending' = 'true'
		  and ($3::jsonb is null or (e.payload -> 'topics' @> $3::jsonb and e.payload -> 'topics' <@ $3::jsonb))
		  and (e.id = $4::bigint or ($4 = 0 and not completed.present))
		  and not exists (
			select 1 from subscriber_removal_refusals refused where refused.event_id = e.id
		  )
		order by e.id desc
		limit 1
	`, value, sessionID, encoded, requestID).Scan(&pending.id, &pending.actor, &pending.payload, &pending.completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &pending, nil
}

func subscriptionRemovalProject(ctx context.Context, q queryer, own owner, bases []string) (string, error) {
	if own.IssueKey != nil {
		project, _, err := issueProject(ctx, q, *own.IssueKey)
		if err != nil {
			return "", err
		}
		if project == "" || !slices.Equal(bases, issueSubscriberBases(project, *own.IssueKey)) {
			return "", errSubscriberNotFound
		}
		return project, nil
	}
	if own.ArtifactID == nil {
		return "", ownerInvalid()
	}
	artifact, err := loadArtifactRowByID(ctx, q, *own.ArtifactID)
	if err != nil {
		return "", err
	}
	if err := artifactDeletedError(artifact); err != nil {
		return "", err
	}
	if artifact.IssueKey != nil || artifact.SessionID != nil || artifact.Project == "" ||
		!slices.Equal(bases, []string{documentSubscriberBase(artifact.Project, artifact.Slug)}) {
		return "", errSubscriberNotFound
	}
	return artifact.Project, nil
}

func (s *server) authorizeSubscriptionRemoval(
	ctx context.Context, q queryer, project string, recipient recipientReach, source storedReachSource,
) error {
	if source.revision == "" || source.revision != recipient.registration.Revision || len(source.credential) == 0 {
		return errSubscriberNotFound
	}
	viewer, err := source.viewer(ctx, q)
	if err != nil {
		return err
	}
	if !viewerReads(viewer, project) {
		return errSubscriberNotFound
	}
	reached, err := s.checkRecipientReach(ctx, q, viewer, recipient, "")
	if err != nil {
		return err
	}
	if !reached {
		return errSubscriberNotFound
	}
	return nil
}

func (s *server) prepareSubscriptionRemoval(
	ctx context.Context, own owner, actor model.Actor, bases []string, recipient recipientReach, caller storedReachSource,
) (*subscriptionRemoval, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", actor, nil)); err != nil {
		return nil, err
	}
	project, err := subscriptionRemovalProject(ctx, tx, own, bases)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeSubscriptionRemoval(ctx, tx, project, recipient, caller); err != nil {
		return nil, err
	}
	requestID, keyed, err := keyedSubscriptionRemoval(ctx, tx)
	if err != nil {
		return nil, err
	}
	if requestID == 0 && recipient.registration.InterestRevision == 0 {
		return nil, errSubscriberNotFound
	}

	sessionID := recipient.registration.SessionID
	matched := matchingTopics(recipient.registration.Topics, bases...)
	exact := exactTopics(matched, bases...)
	pendingTopics := exact
	if requestID != 0 {
		pendingTopics = nil
	}
	pending, err := pendingSubscriptionRemoval(ctx, tx, own, sessionID, pendingTopics, requestID)
	if err != nil {
		return nil, err
	}
	if requestID != 0 && pending == nil {
		return nil, errSubscriberNotFound
	}
	if pending != nil {
		source, err := readReachSource(ctx, tx, "event", strconv.FormatInt(pending.id, 10))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if errors.Is(err, pgx.ErrNoRows) || source.revision != caller.revision || source.interestRevision == 0 || len(source.credential) == 0 {
			if pending.completed {
				return nil, errSubscriberNotFound
			}
			if err := retireSubscriptionRemoval(ctx, tx, pending.id); err != nil {
				return nil, err
			}
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return nil, errSubscriberNotFound
		}
		if len(pending.payload.Topics) == 0 || len(exactTopics(pending.payload.Topics, bases...)) != len(pending.payload.Topics) {
			return nil, errSubscriberNotFound
		}
		if err := s.authorizeSubscriptionRemoval(ctx, tx, project, recipient, source); err == nil {
			if !pending.completed && recipient.registration.InterestRevision == 0 {
				return nil, errSubscriberNotFound
			}
			if requestID == 0 {
				if err := bindRequestKeyRecovery(ctx, tx, subscriptionRemovalRecovery{EventID: pending.id}); err != nil {
					return nil, err
				}
			}
			pending.interestRevision = source.interestRevision
			return pending, tx.Commit(ctx)
		} else if !errors.Is(err, errSubscriberNotFound) || pending.completed || len(exact) == 0 {
			return nil, err
		}
		if err := retireSubscriptionRemoval(ctx, tx, pending.id); err != nil {
			return nil, err
		}
		if !keyed || requestID != 0 {
			if err := tx.Commit(ctx); err != nil {
				return nil, err
			}
			return nil, errSubscriberNotFound
		}
	}

	if len(exact) == 0 {
		if len(matched) > 0 {
			return nil, errorf(apicode.NotRemovable,
				"session is subscribed only via a broader topic (%s); removing it would affect every other issue and document", matched[0])
		}
		return nil, errSubscriberNotFound
	}
	payload := subscriptionRemovedPayload{SessionID: sessionID, By: actor.Recorded(), Topics: exact, Pending: true}
	event, err := s.appendEvent(ctx, tx, own.event("subscription.remove_requested", actor.Recorded(), payload))
	if err != nil {
		return nil, err
	}
	if err := saveReachSource(ctx, tx, "event", strconv.FormatInt(event.ID, 10), caller); err != nil {
		return nil, err
	}
	if err := bindRequestKeyRecovery(ctx, tx, subscriptionRemovalRecovery{EventID: event.ID}); err != nil {
		return nil, err
	}
	return &subscriptionRemoval{id: event.ID, actor: event.Actor, payload: payload, interestRevision: caller.interestRevision}, tx.Commit(ctx)
}

func (s *server) finishPendingRemoval(
	ctx context.Context, own owner, bases []string, recipient recipientReach, caller storedReachSource,
	request listenerwire.GuardedUnsubscribeRequest, receipt listenerwire.GuardedUnsubscribeResponse,
) (*model.Event, error) {
	if !receipt.Applied || receipt.OperationID != request.OperationID || receipt.ScopeRevision != request.ScopeRevision {
		return nil, errSubscriberNotFound
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", model.Actor{}, nil)); err != nil {
		return nil, err
	}
	project, err := subscriptionRemovalProject(ctx, tx, own, bases)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeSubscriptionRemoval(ctx, tx, project, recipient, caller); err != nil {
		return nil, err
	}
	source, err := readReachSource(ctx, tx, "event", strconv.FormatInt(request.OperationID, 10))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errSubscriberNotFound
	}
	if err != nil {
		return nil, err
	}
	if source.interestRevision != request.InterestRevision {
		return nil, errSubscriberNotFound
	}
	if err := s.authorizeSubscriptionRemoval(ctx, tx, project, recipient, source); err != nil {
		return nil, err
	}
	pending, err := pendingSubscriptionRemoval(ctx, tx, own, request.SessionID, request.Topics, request.OperationID)
	if err != nil {
		return nil, err
	}
	if pending == nil {
		return nil, errSubscriberNotFound
	}
	if pending.completed {
		return nil, nil
	}
	payload := pending.payload
	payload.Pending = false
	payload.RequestEventID = pending.id
	event, err := s.appendEvent(ctx, tx, own.event("subscription.removed", pending.actor, payload))
	if err != nil {
		return nil, err
	}
	if err := saveReachSource(ctx, tx, "event", strconv.FormatInt(event.ID, 10), source); err != nil {
		return nil, err
	}
	return &event, tx.Commit(ctx)
}

func (s *server) subscriptionRecipient(ctx context.Context, sessionID string) (recipientReach, error) {
	recipient, err := s.readReachFacts(ctx, sessionID)
	if followerReachUnproved(err) {
		return recipientReach{}, errSubscriberNotFound
	}
	if err != nil {
		return recipientReach{}, err
	}
	if recipient.registration.SessionID != sessionID || recipient.registration.Revision == "" {
		return recipientReach{}, errSubscriberNotFound
	}
	return recipient, nil
}

func (s *server) unsubscribeSession(
	w http.ResponseWriter, r *http.Request, actor model.Actor, own owner, bases ...string,
) {
	ctx := asof.WithoutCut(r.Context())
	sessionID := r.PathValue("session_id")
	recipient, err := s.subscriptionRecipient(ctx, sessionID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	credential, err := s.requestCredentialArgument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	caller := storedReachSource{
		credential: credential, revision: recipient.registration.Revision, interestRevision: recipient.registration.InterestRevision,
	}
	pending, err := s.prepareSubscriptionRemoval(ctx, own, actor, bases, recipient, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if pending.completed {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	request := listenerwire.GuardedUnsubscribeRequest{
		OperationID:      pending.id,
		SessionID:        sessionID,
		Topics:           pending.payload.Topics,
		ScopeRevision:    caller.revision,
		InterestRevision: pending.interestRevision,
	}
	receipt, err := s.deps.Envoy.SessionUnsubscribe(ctx, request)
	if err != nil {
		if errors.Is(err, envoy.ErrNotFound) {
			if err := s.retireSubscriptionRemoval(ctx, own, request); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			s.writeHandlerError(w, r, errSubscriberNotFound)
		} else if errors.Is(err, envoy.ErrUnprovedReach) {
			s.writeHandlerError(w, r, errSubscriberNotFound)
		} else {
			writeError(w, r, apicode.EnvoyUnsubscribeFailed, "the listener could not confirm the subscription removal")
		}
		return
	}
	recipient, err = s.subscriptionRecipient(ctx, sessionID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.finishPendingRemoval(ctx, own, bases, recipient, caller, request, receipt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event != nil {
		s.publish(ctx, *event)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) retireSubscriptionRemoval(ctx context.Context, own owner, request listenerwire.GuardedUnsubscribeRequest) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", model.Actor{}, nil)); err != nil {
		return err
	}
	pending, err := pendingSubscriptionRemoval(ctx, tx, own, request.SessionID, request.Topics, request.OperationID)
	if err != nil || pending == nil || pending.completed {
		return err
	}
	if err := retireSubscriptionRemoval(ctx, tx, pending.id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func retireSubscriptionRemoval(ctx context.Context, tx pgx.Tx, eventID int64) error {
	_, err := tx.Exec(ctx, `insert into subscriber_removal_refusals(event_id) values ($1) on conflict do nothing`, eventID)
	return err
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
