package programcalls

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (c *call) resolveForm(ctx context.Context, form listenerwire.SendsResolveForm) (string, any, error) {
	var requestID string
	var answer listenerwire.SendsResolveAnswer
	var err error
	switch {
	case form.Read != nil:
		requestID = form.Read.RequestID
		answer, err = c.resolveRead(ctx, *form.Read)
	case form.Move != nil:
		requestID = form.Move.RequestID
		answer, err = c.resolveMove(ctx, *form.Move)
	default:
		requestID = form.Act.RequestID
		answer, err = c.resolveSend(ctx, *form.Act)
	}
	answer.RequestID = requestID
	return answer.Outcome, answer, err
}

// resolveSend says where a message of Dispatch goes that Dispatch stores itself. Its refusals have one order,
// since Dispatch shows the first.
func (c *call) resolveSend(ctx context.Context, request listenerwire.SendsResolveRequest) (listenerwire.SendsResolveAnswer, error) {
	var none listenerwire.SendsResolveAnswer
	id, item := request.SessionID, request.Envelope
	if request.Project != nil {
		if err := projectNameRefusal(item.Source, *request.Project); err != nil {
			return none, err
		}
	}
	switch sender := strings.TrimSpace(item.SourceSession); {
	case contracts.TakeoverTarget(id):
		return none, invalid("session_id is reserved for the listener's takeover copies")
	case isAlias(sender), isAlias(id):
		return none, forbidden("task subagent addresses are only for plain direct agent messages")
	case item.Role != "":
		return none, invalid("envelope.role is refused: no send for a role goes through this endpoint")
	case !native.ValidNativeSessionID(id):
		return listenerwire.SendsResolveAnswer{
			Outcome: listenerwire.DispatchOutcomeUnknown, Error: fmt.Sprintf("%s %.*s", contracts.NoLiveSession, native.LegacySessionIDMaxBytes, id),
		}, nil
	case sender == "" && item.SourceSession != "":
		return none, invalid("source_session must not be blank")
	}
	msgID := bus.KeyedMsgID(item, contracts.LegacyAgentSubject(id))
	if err := c.messageRefusal(item, request.Subject, msgID, nil); err != nil {
		return none, err
	}
	last, err := c.listOf(ctx, id)
	if err != nil {
		return none, err
	}
	if last.lacksProject(request.Project) {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeOutsideProjects}, nil
	}
	repeat, err := c.repeatOf(ctx, item, id, msgID)
	if err != nil {
		return none, err
	}
	if repeat != nil && repeat.unread != nil {
		return none, repeat.unread
	}
	found := c.recipientOf(ctx, id, last)
	if repeat == nil {
		if text, err := saidNo(found.absence(id)); text != "" || err != nil {
			return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeUnknown, Error: text}, err
		}
		if text, err := saidNo(c.recipientRefusal(found, id, request.Subject, item)); text != "" || err != nil {
			return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeRefused, Error: text}, err
		}
		if request.ConnectedOnly && !found.runs() && found.unknown != nil {
			return none, found.unknown
		}
	}
	if found.runs() {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeConnected}, nil
	}
	return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeStopped}, nil
}

// saidNo parts a refusal that Dispatch gets as the answer from a failure to answer.
func saidNo(err error) (text string, failure error) {
	if said, ok := errors.AsType[*refused](err); ok {
		return said.text, nil
	}
	return "", err
}

// lacksProject says whether the session may not read project, which Dispatch names where it is private. Nobody
// can judge a session that has no list.
func (e *listEntry) lacksProject(project *string) bool {
	return e != nil && project != nil && !slices.Contains(e.scope.Projects, *project)
}

func (c *call) resolveRead(ctx context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	id := request.SessionID
	resolved := listenerwire.ResolvedSession{SessionID: id, State: listenerwire.ResolvedUnknown, Capabilities: []string{}}
	answer := listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &resolved}
	if !native.ValidNativeSessionID(id) {
		return answer, nil
	}
	last, err := c.listOf(ctx, id)
	if err != nil {
		return answer, err
	}
	if last.lacksProject(request.Project) {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeOutsideProjects}, nil
	}
	found := c.recipientOf(ctx, id, last)
	resolved.Title, resolved.LastSeen = found.title, found.lastSeen
	resolved.Capabilities = append(resolved.Capabilities, found.capabilities...)
	if text, err := saidNo(found.absence(id)); text != "" || err != nil {
		return answer, err
	}
	resolved.State, resolved.FromRecord = listenerwire.ResolvedStopped, true
	if found.runs() {
		resolved.State, resolved.FromRecord = listenerwire.ResolvedLive, false
	}
	return answer, nil
}

// resolveMove answers the reads that Dispatch makes before it gives the id of a session to another sandbox. No
// store holds the key with which a session registered, so a move that needs one finds nothing.
func (c *call) resolveMove(ctx context.Context, request listenerwire.SendsResolveMoveRequest) (listenerwire.SendsResolveAnswer, error) {
	id := request.SessionID
	notFound := func(text string) (listenerwire.SendsResolveAnswer, error) {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeNotFound, Error: text}, nil
	}
	if !native.ValidNativeSessionID(id) {
		return notFound(contracts.NoLiveSession + " " + id)
	}
	var owner *listenerwire.StoppedMoveOwner
	if request.ReadOnly == listenerwire.ResolveReadStoppedMove {
		last, err := c.listOf(ctx, id)
		if err != nil {
			return listenerwire.SendsResolveAnswer{}, err
		}
		if owner = last.owner(id); owner == nil {
			return notFound("no authenticated stopped move owner is recorded")
		}
	}
	held, err := c.hear(ctx, id)
	if err != nil {
		return listenerwire.SendsResolveAnswer{}, err
	}
	now := c.clock.Now()
	state := held.StateAt(now)
	switch live := request.ReadOnly == listenerwire.ResolveReadLiveMove; {
	case live && state == listenerwire.SessionLive:
		return notFound("no authenticated live move registration is recorded")
	case !live && state != listenerwire.SessionGone:
		return listenerwire.SendsResolveAnswer{
			Outcome: listenerwire.DispatchOutcomeStillRegistered, Error: "the session still has a registration",
		}, nil
	case held.absenceUnknown(now):
		return listenerwire.SendsResolveAnswer{}, errAbsenceUnknown
	case live:
		return notFound(contracts.NoLiveSession + " " + id)
	case owner == nil:
		return notFound("no stopped move registration is recorded")
	}
	return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeOwner, Owner: owner}, nil
}

// owner is who may move the stopped session, and nil where its list names nobody. Only a person with all their
// rights and a service are named: any other token is one that a move does not support.
func (e *listEntry) owner(sessionID string) *listenerwire.StoppedMoveOwner {
	kind, name, tagged := strings.Cut(e.principal(), ":")
	if !tagged || kind == "" || strings.ContainsFunc(kind, unicode.IsSpace) || strings.TrimSpace(name) == "" {
		return nil
	}
	switch kind {
	case "person":
		return &listenerwire.StoppedMoveOwner{SessionID: sessionID, Person: name}
	case "service":
		return &listenerwire.StoppedMoveOwner{SessionID: sessionID, NonPerson: true}
	}
	return &listenerwire.StoppedMoveOwner{SessionID: sessionID, Unsupported: true}
}
