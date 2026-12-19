package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// writingRulesOperation selects only the actor-dependent arm of an ask write: the state a v1 state
// route takes (rulesTargetCheck.operation), else the one the body names. Other write validation
// remains with the target handler. A v2 request uses the target's own decoded body.
func writingRulesOperation(r *http.Request, route apiRoute, body json.RawMessage) (string, error) {
	if route.Writing.Reader == readerAsk {
		if route.Version == apiV2 && v2Body[editAskV2Input](r).AskedOf != nil {
			return "asked_of", nil
		}
		return "reword", nil
	}
	if route.Writing.Reader != readerAskReply {
		return "", nil
	}
	if route.Version == apiV2 {
		switch input := v2BodyArm(r).(type) {
		case answerAskStateInput:
			return "answered", nil
		case declineAskStateInput:
			return "declined", nil
		case resolveAskStateInput:
			return input.State, nil
		}
		return "", fmt.Errorf("the ask target decoded no supported state")
	}
	if operation := route.Writing.Access.operation; operation != "" {
		return operation, nil
	}
	var input resolveAskInput
	if err := json.Unmarshal(body, &input); err != nil {
		return "", err
	}
	return strings.TrimSpace(input.Kind), nil
}

// writingRulesActor finds the writer of the target write with the target's own actor resolvers,
// so the reader rule reads the writer the write would name. A correction may be the person's own
// act without a body actor; an answer and a hand-on require the person scope. At /api/v2 the
// record the path names must exist, read as the target reads it: a document the hidden-document
// layer marked (withinSeenDocument) reads as one that does not exist.
func (s *server) writingRulesActor(w http.ResponseWriter, r *http.Request, route apiRoute, supplied *model.Actor, operation string) (model.Actor, bool) {
	if route.Auth == authBearer && !requireBearerCaller(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token") {
		return model.Actor{}, false
	}
	if route.Version == apiV2 {
		id := r.PathValue("id")
		exists := true
		switch route.ProjectOf {
		case projectPathIssue:
			exists = s.requireIssueV2(w, r, r.PathValue("key"))
		case projectPathArtifact:
			exists = s.requireArtifactV2(w, r, id)
		case projectPathAsk:
			exists = s.requireAskV2(w, r, id)
		case projectPathComment:
			exists = s.requireCommentV2(w, r, id)
		case projectPathMessage:
			exists = s.requireMessageV2(w, r, id)
		case projectPathResult:
			exists = s.requireResultV2(w, r, id)
		default:
			if route.Writing.Reader == readerMessageReply {
				exists = s.requireMessageV2(w, r, id)
			}
		}
		if !exists {
			return model.Actor{}, false
		}
	}
	if route.Writing.Reader == readerCommentEdit || route.Writing.Reader == readerMessageEdit {
		return s.correctionActor(w, r, supplied)
	}
	person := slices.Contains(route.OAuthScopes, model.ScopePerson) ||
		operation == "answered" || operation == "declined" || operation == "asked_of" ||
		(operation == "reword" && s.callerHoldsScope(r, model.ScopePerson))
	if !person {
		return s.requireActor(w, r, supplied)
	}
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if operation == "answered" || operation == "declined" || operation == "reword" || route.Writing.Access.actSessionFromBody {
		return actSessionFromBody(w, r, actor, supplied)
	}
	return actor, true
}

type rulesTargetKind string

const (
	// rulesGatesOnly is a target with no record of its own to read: the shared gates decide it,
	// and rulesTargetCheck.reason says why no read applies.
	rulesGatesOnly rulesTargetKind = "gates"
	// rulesDocumentWrite is a target whose path names a document: the computation reads that
	// document as the target reads it (loadArtifactForRequest), so a document that does not
	// exist, and one the hidden-document layer hides, answer as the target answers them.
	rulesDocumentWrite rulesTargetKind = "document_write"
)

// rulesTargetCheck is the rules computation's read decision for a route that names a reader
// (writingRoute.Access), and the facts of the target the computation would otherwise read from
// its path. The zero kind is the default: the caller may read the record the route's reader rule
// reads (writingRulesReaderVisible), or gets no reader and no reader's words. The computation
// makes no check of the target write's own: a write its target refuses is still refused by that
// write.
type rulesTargetCheck struct {
	kind   rulesTargetKind
	reason string
	// operation is the ask state a v1 state route takes ("answered", "declined"), where its path
	// alone names it; "" where the body names it.
	operation string
	// actSessionFromBody marks a person's act that names its session in the body, as a review
	// does (actSessionFromBody).
	actSessionFromBody bool
}

// The gates-only decisions the route rows name, each with its reason, one for both versions of a
// write.
var (
	accessSessionUpload = rulesTargetCheck{kind: rulesGatesOnly, reason: "the session gate decides who may upload; reader visibility is checked separately"}
	accessPersonSend    = rulesTargetCheck{kind: rulesGatesOnly, reason: "the person scope authorizes a send to another session"}
	accessBroadcast     = rulesTargetCheck{kind: rulesGatesOnly, reason: "the person and deployment gates authorize a broadcast"}
	accessIssueUpload   = rulesTargetCheck{kind: rulesGatesOnly, reason: "the closed-owner gate decides an upload to an issue; no other writer check applies"}
	accessProjectUpload = rulesTargetCheck{kind: rulesGatesOnly, reason: "project documents have no closed-owner check"}
)

// writingRulesDocument reads the document a rulesDocumentWrite target's path names, as the target
// reads it, and answers the target's refusal of a document that does not exist or that the
// hidden-document layer marked. Every other target reads nothing here.
func (s *server) writingRulesDocument(r *http.Request, route apiRoute) error {
	if route.Writing.Access.kind != rulesDocumentWrite {
		return nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	_, err = s.loadArtifactForRequest(r.Context(), pool, r)
	return err
}
