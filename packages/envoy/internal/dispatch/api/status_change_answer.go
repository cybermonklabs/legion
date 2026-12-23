package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) writeStatusChangeAnswer(w http.ResponseWriter, r *http.Request, answer statusChangeAnswer) {
	s.projectStatusChangeKeys(r.Context(), &answer.Issue, answer.Changed)
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) projectStatusChangeKeys(ctx context.Context, issue *model.Issue, changed []statusChangeEntry) {
	if (issue == nil && len(changed) == 0) || !viewerHidesRows(ctx) {
		return
	}
	fields := make([]**string, 0, 2+3*len(changed))
	if issue != nil {
		fields = append(fields, &issue.Parent, &issue.PriorityFrom)
	}
	for i := range changed {
		entry := &changed[i]
		fields = append(fields, &entry.Parent)
		if entry.Issue != nil {
			fields = append(fields, &entry.Issue.Parent, &entry.Issue.PriorityFrom)
		}
	}
	projectIssueKeyFields(ctx, s.deps.Store.Pool, fields...)
}

// writeStatusChangeRefusal answers err as every other route answers it (writeAuthenticationError,
// which answers every error that is not an identity's as writeHandlerError does), with changed
// beside the refusal: the entries of the steps that committed before it, [] when changed is nil.
// It shapes the handler's refusals and the keyed layer's (refuseStatusChangeKey); every other
// layer's gets changed [] (addChangedToRefusals).
func (s *server) writeStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []statusChangeEntry) {
	s.projectStatusChangeKeys(r.Context(), nil, changed)
	if changed == nil {
		changed = []statusChangeEntry{}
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
