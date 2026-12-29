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
	if contextAPIVersion(ctx) == apiV1 {
		if issue != nil {
			issue.IssueEligibility = model.IssueEligibility{}
		}
		for _, entry := range changed {
			if entry.Issue != nil {
				entry.Issue.IssueEligibility = model.IssueEligibility{}
			}
		}
	}
	if (issue == nil && len(changed) == 0) || !viewerHidesRows(ctx) {
		return
	}
	fields := make([]**string, 0, 2+3*len(changed))
	lists := make([]*[]string, 0, 1+len(changed))
	if issue != nil {
		fields = append(fields, &issue.Parent, &issue.PriorityFrom)
		lists = append(lists, &issue.UnmetBlockers)
	}
	for i := range changed {
		entry := &changed[i]
		fields = append(fields, &entry.Parent)
		if entry.Issue != nil {
			fields = append(fields, &entry.Issue.Parent, &entry.Issue.PriorityFrom)
			lists = append(lists, &entry.Issue.UnmetBlockers)
		}
	}
	projectIssueKeys(ctx, s.deps.Store.Pool, lists, fields...)
}

// It shapes the handler's refusals and the keyed layer's (refuseStatusChangeKey); every other
func (s *server) writeStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []statusChangeEntry) {
	s.projectStatusChangeKeys(r.Context(), nil, changed)
	if changed == nil {
		changed = []statusChangeEntry{}
	}
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		writeBody(w, r, apicode.ParentStatusConflict, 0, func(name string) any {
			body := conflict.body(name)
			return statusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed}
		})
		return
	}
	refused := &errorAnswer{outer: w, header: http.Header{}, status: http.StatusOK}
	s.writeHandlerError(refused, r, err)
	var body errorBody
	if decodeErr := json.Unmarshal(refused.body.Bytes(), &body); decodeErr != nil {
		s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	maps.Copy(w.Header(), refused.header)
	writeBody(w, r, refused.code, refused.callStatus, func(name string) any {
		return statusChangeRefusal{Code: name, Error: body.Error, Changed: changed}
	})
}

// refuseStatusChangeKey is the route's keyedRoute.refuse: a refusal the request-key layer decides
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
