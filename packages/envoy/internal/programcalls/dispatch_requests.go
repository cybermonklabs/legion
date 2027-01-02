package programcalls

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// DispatchRefusal is why a request of Dispatch got no answer. Reason is one of the reasons of an unavailable in
// listenerwire, and empty where the request itself is at fault, so that the same request never gets an answer.
type DispatchRefusal struct {
	Reason string
	Err    error
}

func (e *DispatchRefusal) Error() string { return e.Err.Error() }

func (e *DispatchRefusal) Unwrap() error { return e.Err }

// AnswerDispatch answers a request that Dispatch sent to endpoint, one of native.DispatchEndpoints. It answers
// for each session and each project, so no request but Dispatch's may reach it. outcome is the one that the
// answer names. An error is always a *DispatchRefusal.
func (f *Front) AnswerDispatch(ctx context.Context, endpoint string, request []byte) (outcome string, answer any, err error) {
	ctx, cancel := clock.WithShownTimeout(f.clock, ctx, requestBudget)
	defer cancel()
	c := &call{Front: f, lists: map[string]*listEntry{}}
	switch endpoint {
	case native.DispatchEndpointInterestsList:
		outcome, answer, err = answerTo(ctx, request, listenerwire.DecodeInterestsListRequest, c.listInterests)
	case native.DispatchEndpointInterestsUnfollow:
		outcome, answer, err = answerTo(ctx, request, listenerwire.DecodeInterestsUnfollowRequest, c.unfollow)
	case native.DispatchEndpointSendsResolve:
		outcome, answer, err = answerTo(ctx, request, listenerwire.DecodeSendsResolveForm, c.resolveForm)
	case native.DispatchEndpointSessionsSuccessors:
		outcome, answer, err = answerTo(ctx, request, listenerwire.DecodeSessionsSuccessorsRequest, c.successors)
	case native.DispatchEndpointSessionsRoles:
		outcome, answer, err = answerTo(ctx, request, listenerwire.DecodeSessionsRolesRequest, c.rolesOfSessions)
	default:
		err = fmt.Errorf("this listener has no duty for the endpoint %s", endpoint)
	}
	if err != nil {
		return "", nil, f.dispatchRefusal(err, listenerwire.ReadDispatchRequestNames(request).Acts)
	}
	return outcome, answer, nil
}

func answerTo[R any](ctx context.Context, body []byte, decode func([]byte) (R, error), duty func(context.Context, R) (string, any, error)) (string, any, error) {
	request, err := decode(body)
	if err != nil {
		return "", nil, invalid(err.Error())
	}
	return duty(ctx, request)
}

// dispatchRefusal says maybe_stored before all else: an earlier try of the same message can be in the log, so
// Dispatch may take no other refusal as the last word on it.
func (f *Front) dispatchRefusal(err error, acts bool) *DispatchRefusal {
	said, _ := errors.AsType[*refused](err)
	_, away := errors.AsType[*roleAway](err)
	switch {
	case acts && (mayHaveStored(err) || errors.Is(err, errEarlierAttemptInProcess)):
		return &DispatchRefusal{Reason: listenerwire.DispatchUnavailableMaybeStored, Err: err}
	case said != nil && said.status < http.StatusInternalServerError, acts && (errors.Is(err, bus.ErrRefused) || errors.Is(err, bus.ErrTooLarge)):
		if _, finished := errors.AsType[*finishedBodyError](err); finished {
			f.counters.finishedBodyRefused.Inc()
		}
		return &DispatchRefusal{Err: err}
	case said != nil, away, errors.Is(err, store.ErrListsBehind):
		return &DispatchRefusal{Reason: listenerwire.DispatchUnavailableRefilling, Err: err}
	}
	return &DispatchRefusal{Reason: listenerwire.DispatchUnavailableFailed, Err: err}
}

func (c *call) listInterests(ctx context.Context, request listenerwire.InterestsListRequest) (string, any, error) {
	following, err := c.followers.Following(ctx, request.Subject)
	if err != nil {
		return "", nil, err
	}
	held, err := c.hearSessions(ctx, nil)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errSessionsUnread, err)
	}
	seen := make(map[string]presence.SessionPresence, len(held.sessions))
	for _, session := range held.sessions {
		seen[session.SessionID] = session
	}
	rows := make([]listenerwire.InterestRow, 0, len(following))
	for _, follower := range following {
		topics := store.MatchingTopics(follower.Topics, request.Subject)
		if len(topics) == 0 {
			continue
		}
		newest, record := newestOf(seen[follower.SessionID])
		rows = append(rows, listenerwire.InterestRow{
			Interest: listenerwire.Interest{
				SessionID: follower.SessionID, MachineID: record.MachineID, Dir: record.Dir, Topics: topics, UpdatedAt: follower.UpdatedAt,
			},
			LastSeen: max(follower.UpdatedAt, millis(newest.StoredAt)),
		})
	}
	const outcome = listenerwire.DispatchOutcomeInterests
	return outcome, listenerwire.InterestsListAnswer{RequestID: request.RequestID, Outcome: outcome, Interests: rows}, nil
}

// unfollow takes no topic off: the service that reads for a session writes its list, and Dispatch asks the
// session itself to unfollow.
func (c *call) unfollow(_ context.Context, request listenerwire.InterestsUnfollowRequest) (string, any, error) {
	if asker := request.Asker; asker.Kind == listenerwire.UnfollowAskerSession && asker.SessionID != request.SessionID {
		return "", nil, invalid("a session asks for the removal of its own follows alone")
	}
	if slices.ContainsFunc(request.Topics, store.TopicOfRole) {
		return "", nil, invalid("a role's topic is no follow: its removal hands the role back")
	}
	const outcome = listenerwire.DispatchOutcomeRemoved
	return outcome, listenerwire.InterestsUnfollowAnswer{RequestID: request.RequestID, Outcome: outcome, Removed: []string{}}, nil
}

func (c *call) successors(ctx context.Context, request listenerwire.SessionsSuccessorsRequest) (string, any, error) {
	principal, successors, err := c.replacedBy(ctx, request.SessionID)
	if err != nil {
		return "", nil, fmt.Errorf("read the sessions that replaced session %s: %w", request.SessionID, err)
	}
	const outcome = listenerwire.DispatchOutcomeSuccessors
	return outcome, listenerwire.SessionsSuccessorsAnswer{
		RequestID: request.RequestID, Outcome: outcome,
		Successors: &listenerwire.SessionSuccessors{SessionID: request.SessionID, Principal: principal, Successors: successors},
	}, nil
}

// replacedBy names the sessions that took the place of sessionID one after another, as long as each has the
// principal of sessionID, and no principal where none did.
func (c *call) replacedBy(ctx context.Context, sessionID string) (principal string, successors []string, err error) {
	last, err := c.listOf(ctx, sessionID)
	if err != nil {
		return "", nil, err
	}
	principal, successors = last.principal(), []string{}
	for from := sessionID; principal != "" && last.List.Handover != nil; {
		reader, err := c.readerOf(ctx, from)
		if err != nil {
			return "", nil, err
		}
		next := last.List.Handover.To
		if reader == "" || reader == from || next == sessionID || slices.Contains(successors, next) {
			break
		}
		if last, err = c.listOf(ctx, next); err != nil {
			return "", nil, err
		}
		if last.principal() != principal {
			break
		}
		successors, from = append(successors, next), next
	}
	if len(successors) == 0 {
		return "", successors, nil
	}
	slices.Sort(successors)
	return principal, successors, nil
}

// principal is whom the session acted for when its list was written, and empty where the list does not say so.
func (e *listEntry) principal() string {
	if e == nil || e.Kind() == listentry.MoveEnd {
		return ""
	}
	return oauthwire.Principal(e.scope.OnBehalfOf, e.scope.Scope, e.scope.Projects, e.scope.ReadOnly)
}

func (c *call) rolesOfSessions(ctx context.Context, request listenerwire.SessionsRolesRequest) (string, any, error) {
	held, err := c.hearSessions(ctx, nil)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errSessionsUnread, err)
	}
	now := c.clock.Now()
	if !held.service.AbsenceKnown(now) {
		return "", nil, errAbsenceUnknown
	}
	rolesOf, err := c.heldRoles(ctx)
	if err != nil {
		return "", nil, err
	}
	const outcome = listenerwire.DispatchOutcomeRoles
	return outcome, listenerwire.SessionsRolesAnswer{
		RequestID: request.RequestID, Outcome: outcome,
		Registered: []listenerwire.SessionRoles{}, Unregistered: sessionsWithRoles(held.sessions, rolesOf, now),
	}, nil
}

// sessionsWithRoles names the unresponsive sessions too: Dispatch lists them, and without a row here it would
// show them with no role.
func sessionsWithRoles(sessions []presence.SessionPresence, rolesOf map[string][]string, now time.Time) []listenerwire.UnregisteredSession {
	rows := make([]listenerwire.UnregisteredSession, 0, len(sessions))
	for _, session := range sessions {
		info := sessionInfo(session, now)
		if info.State == listenerwire.SessionGone {
			continue
		}
		rows = append(rows, listenerwire.UnregisteredSession{
			SessionID: info.SessionID, Title: info.Title, Capabilities: info.Capabilities, LastSeen: info.LastSeen,
			Roles: append([]string{}, rolesOf[info.SessionID]...),
		})
	}
	return rows
}
