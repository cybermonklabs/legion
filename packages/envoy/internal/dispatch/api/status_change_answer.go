package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) writeStatusChangeAnswer(w http.ResponseWriter, r *http.Request, answer core.StatusChangeAnswer) {
	s.projectStatusChangeKeys(r.Context(), &answer.Issue, answer.Changed)
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) projectStatusChangeKeys(ctx context.Context, issue *model.Issue, changed []core.StatusChangeEntry) {
	if core.ContextAPIVersion(ctx) == core.ApiV1 {
		if issue != nil {
			issue.IssueEligibility = model.IssueEligibility{}
		}
		for _, entry := range changed {
			if entry.Issue != nil {
				entry.Issue.IssueEligibility = model.IssueEligibility{}
			}
		}
	}
	if (issue == nil && len(changed) == 0) || !core.ViewerHidesRows(ctx) {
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
	core.ProjectIssueKeys(ctx, s.Deps.Store.Pool, lists, fields...)
}

// It shapes the handler's refusals and the keyed layer's (refuseStatusChangeKey); every other
func (s *server) writeStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []core.StatusChangeEntry) {
	s.projectStatusChangeKeys(r.Context(), nil, changed)
	if changed == nil {
		changed = []core.StatusChangeEntry{}
	}
	var conflict *core.ParentStatusConflict
	if errors.As(err, &conflict) {
		code, status := core.RefusalPair(r, apicode.ParentStatusConflict)
		body := conflict.Body(code)
		routing.WriteJSON(w, status, core.StatusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed})
		return
	}
	refused := &core.ErrorAnswer{Outer: w, HeaderForAPI: http.Header{}, Status: http.StatusOK}
	s.WriteHandlerError(refused, r, err)
	var body routing.ErrorBody
	if decodeErr := json.Unmarshal(refused.Body.Bytes(), &body); decodeErr != nil {
		s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	maps.Copy(w.Header(), refused.HeaderForAPI)
	routing.WriteJSON(w, refused.Status, core.StatusChangeRefusal{Code: body.Code, Error: body.Error, Changed: changed})
}

// refuseStatusChangeKey is the route's keyedRoute.refuse: a refusal the request-key layer decides
func (s *server) refuseStatusChangeKey(w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage) {
	var point core.StatusChangeRecovery
	if recovery != nil {
		if decodeErr := json.Unmarshal(recovery, &point); decodeErr != nil {
			s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the recovery point of a status change: %w", decodeErr), nil)
			return
		}
	}
	s.writeStatusChangeRefusal(w, r, err, point.Changed)
}
