package api

// status_change_response.go is what a status change (status_change.go) answers: its 200 and its
// refusals.

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// writeStatusChangeAnswer writes answer, a 200 of the route, with each issue it carries held to the
// viewer r's caller holds its rows to (holdStatusChangeIssues).
func (s *server) writeStatusChangeAnswer(w http.ResponseWriter, r *http.Request, answer statusChangeAnswer) {
	if err := s.holdStatusChangeIssues(r, &answer.Issue, answer.Changed); err != nil {
		s.writeStatusChangeRefusal(w, r, err, answer.Changed)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// holdStatusChangeIssues holds the issues a status change's answer to r carries, named (nil for
// none) and each entry's of changed, to the viewer r's caller holds its rows to
// (holdAnsweredIssues).
func (s *server) holdStatusChangeIssues(r *http.Request, named *model.Issue, changed []statusChangeEntry) error {
	issues := []*model.Issue{named}
	for index := range changed {
		issues = append(issues, changed[index].Issue)
	}
	return s.holdAnsweredIssues(r, issues...)
}

// writeStatusChangeRefusal answers err as every other route answers it (writeAuthenticationError,
// which answers every error that is not an identity's as writeHandlerError does), with changed
// beside the refusal: the entries of the steps that committed before it, [] when changed is nil,
// each one's issue held to the viewer r's caller holds its rows to (holdStatusChangeIssues). It
// shapes the handler's refusals and the keyed layer's (refuseStatusChangeKey); every other layer's
// gets changed [] (addChangedToRefusals).
func (s *server) writeStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []statusChangeEntry) {
	if changed == nil {
		changed = []statusChangeEntry{}
	}
	if holdErr := s.holdStatusChangeIssues(r, nil, changed); holdErr != nil {
		s.writeStatusChangeRefusal(w, r, holdErr, nil)
		return
	}
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		code, status := refusalPair(r, apicode.ParentStatusConflict)
		body := conflict.body(code)
		WriteJSON(w, status, statusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed})
		return
	}
	refused := &errorAnswer{outer: w, header: http.Header{}, status: http.StatusOK}
	s.writeAuthenticationError(refused, r, err)
	var body errorBody
	if decodeErr := json.Unmarshal(refused.body.Bytes(), &body); decodeErr != nil {
		// A server fault: writeHandlerError answers it 500 {code, error}, so it recurses once.
		s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	maps.Copy(w.Header(), refused.header)
	WriteJSON(w, refused.status, statusChangeRefusal{Code: body.Code, Error: body.Error, Changed: changed})
}

// refuseStatusChangeKey is the route's keyedRoute.refuse: a refusal the request-key layer decides
// itself, err, answered as writeStatusChangeRefusal answers one, with changed the entries recovery
// holds, and [] where recovery is nil. A KEY_IN_FLIGHT answered before the repeat's body is judged
// (answerDrainedRepeat's Expect: 100-continue and drain-error answers) names the running request's
// point whatever the repeat's body; elsewhere a point is passed only once the digest matched.
// recovery is nil where the layer read none, where the row is another request's (KEY_REUSED), and
// where it is past its window.
func (s *server) refuseStatusChangeKey(w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage) {
	var point statusChangeRecovery
	if recovery != nil {
		if decodeErr := json.Unmarshal(recovery, &point); decodeErr != nil {
			s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the recovery point of a status change: %w", decodeErr), nil)
			return
		}
	}
	s.writeStatusChangeRefusal(w, r, err, point.Changed)
}
