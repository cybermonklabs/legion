package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	unsubscribeRequestMissingRefusal = apicode.Refusal{
		Condition: apicode.UnsubscribeRequestMissing, Code: apicode.UnsubscribeRequestNotFound,
	}
	unsubscribeRequestNotTheSessionRefusal = apicode.Refusal{
		Condition: apicode.UnsubscribeRequestNotTheSession, Code: apicode.SessionScope,
	}
)

type unsubscribeRequest struct {
	EventID     string    `json:"event_id"`
	Topics      []string  `json:"topics" nullable:"false"`
	RequestedAt time.Time `json:"requested_at"`
}

type unsubscribeRequestsV2Query struct {
	pageQuery
}

type recordedUnsubscribeRequest struct {
	ID          int64
	SessionID   string
	Topics      []string
	RequestedAt time.Time
	Open        bool
}

const subscriptionSessionColumn = "payload ->> 'session_id'"

func unsubscribeRequests(ctx context.Context, q queryer, column string, value any) ([]recordedUnsubscribeRequest, error) {
	rows, err := q.Query(ctx, `
		with subscription as (
			select id, type, payload, created_at,
				type = 'subscription.removed'
					and payload -> 'reported' is not distinct from 'true'::jsonb as is_report,
				type = 'subscription.remove_requested'
					and payload -> 'pending' is not distinct from 'true'::jsonb as half_done
			from events
			where `+column+` = $1
			  and type in ('subscription.removed', 'subscription.remove_requested')
		)
		select request.id, request.payload ->> 'session_id', request.payload -> 'topics', request.created_at,
			not exists (
				select 1 from subscription answer
				where answer.type = 'subscription.removed'
				  and answer.payload ->> 'request_event_id' = request.id::text
				  and (answer.is_report or request.half_done)
			)
		from subscription request
		where not request.is_report
		order by request.created_at, request.id
	`, value)
	if err != nil {
		return nil, fmt.Errorf("read the unsubscribe requests: %w", err)
	}
	requests, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordedUnsubscribeRequest, error) {
		var request recordedUnsubscribeRequest
		err := row.Scan(&request.ID, &request.SessionID, &request.Topics, &request.RequestedAt, &request.Open)
		return request, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the unsubscribe requests: %w", err)
	}
	return requests, nil
}

func (s *server) withUnsubscribeRequests(
	ctx context.Context, own owner, subscribers []subscriber, registered map[string]envoy.Session,
) ([]subscriber, error) {
	column, value, err := subscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	requests, err := unsubscribeRequests(ctx, pool, column, value)
	if err != nil {
		return nil, err
	}
	requested := make(map[string][]string)
	for _, request := range requests {
		if request.Open {
			requested[request.SessionID] = mergeTopics(requested[request.SessionID], request.Topics)
		}
	}
	for index := range subscribers {
		row := &subscribers[index]
		if _, open := requested[row.SessionID]; open {
			row.UnsubscribeRequested, row.Removable = true, true
			delete(requested, row.SessionID)
		}
	}
	added := make(map[string]envoy.Session, len(requested))
	var unregistered []string
	for sessionID := range requested {
		if session, found := registered[sessionID]; found {
			added[sessionID] = session
		} else {
			unregistered = append(unregistered, sessionID)
		}
	}
	known, err := s.resolveBroadcastSessions(ctx, unregistered)
	if err != nil {
		return nil, err
	}
	maps.Copy(added, known)
	for sessionID, session := range added {
		row := subscriber{SessionID: sessionID, Topics: requested[sessionID], Removable: true, UnsubscribeRequested: true}
		row.describe(session)
		subscribers = append(subscribers, row)
	}
	return subscribers, nil
}

func (s *server) unsubscribeRequestsSession(w http.ResponseWriter, r *http.Request, named *model.Actor) (model.Actor, bool) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	refuse := func() (model.Actor, bool) {
		writeError(w, r, apicode.SessionScope, "only the session itself reads its unsubscribe requests and reports them")
		return model.Actor{}, false
	}
	if human {
		return refuse()
	}
	addressed, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if credentialProvesSession(caller) && caller.ID != addressed {
		return refuse()
	}
	session, err := bearerSessionActor(r, caller, named)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if session.ID != addressed {
		return refuse()
	}
	return session, true
}

func (s *server) listUnsubscribeRequestsV2(w http.ResponseWriter, r *http.Request) {
	session, ok := s.unsubscribeRequestsSession(w, r, &model.Actor{
		Kind: "session", ID: cmp.Or(requestSession(r), r.PathValue("session_id")),
	})
	if !ok {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	requests, err := unsubscribeRequests(r.Context(), pool, subscriptionSessionColumn, session.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	open := make([]unsubscribeRequest, 0, len(requests))
	for _, request := range requests {
		if request.Open {
			open = append(open, unsubscribeRequest{
				EventID: events.EnvelopeEventID(request.ID), Topics: request.Topics, RequestedAt: request.RequestedAt,
			})
		}
	}
	WriteJSON(w, http.StatusOK, pageOf(open, v2Query[unsubscribeRequestsV2Query](r).pageQuery))
}

func (s *server) putUnsubscribeRequestReportV2(w http.ResponseWriter, r *http.Request) {
	session, ok := s.unsubscribeRequestsSession(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	report, err := s.reportUnsubscribeRequest(r.Context(), session, r.PathValue("event_id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if report != nil {
		s.publish(r.Context(), *report)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) reportUnsubscribeRequest(ctx context.Context, session model.Actor, eventID string) (*model.Event, error) {
	missing := errorf(apicode.UnsubscribeRequestNotFound, "session %s has no unsubscribe request %s", session.ID, eventID)
	requestID, wellFormed := events.ParseEnvelopeEventID(eventID)
	if !wellFormed {
		return nil, missing
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var own owner
	err = tx.QueryRow(ctx, `
		select issue_key, artifact_id::text from events
		where id = $1 and (issue_key is not null or artifact_id is not null)
	`, requestID).Scan(&own.IssueKey, &own.ArtifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missing
	}
	if err != nil {
		return nil, fmt.Errorf("read the owner of event %d: %w", requestID, err)
	}
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", session, nil)); err != nil {
		return nil, err
	}
	column, value, err := subscriptionOwnerColumn(own)
	if err != nil {
		return nil, err
	}
	requests, err := unsubscribeRequests(ctx, tx, column, value)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(requests, func(request recordedUnsubscribeRequest) bool {
		return request.ID == requestID && request.SessionID == session.ID
	})
	if at < 0 {
		return nil, missing
	}
	if !requests[at].Open {
		return nil, nil
	}
	report, err := s.appendEvent(ctx, tx, own.event("subscription.removed", session, subscriptionRemovedPayload{
		SessionID: session.ID, By: session, Topics: requests[at].Topics, RequestEventID: requestID, Reported: true,
	}))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &report, nil
}
