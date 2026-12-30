package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) writeStatusChangeAnswer(w http.ResponseWriter, r *http.Request, answer core.StatusChangeAnswer) {
	answer.Changed = s.projectStatusChangeKeys(r.Context(), &answer.Issue, answer.Changed)
	s.writeProjectedStatusChange(w, r, http.StatusOK, answer)
}

func (s *server) projectStatusChangeKeys(ctx context.Context, issue *model.Issue, changed []core.StatusChangeEntry) []core.StatusChangeEntry {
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
		return changed
	}
	changed = slices.Clone(changed)
	var projection core.IssueKeyProjection
	if issue != nil {
		projection.Issue(issue)
	}
	keys := make([]string, 0, len(changed))
	for i := range changed {
		entry := &changed[i]
		keys = append(keys, entry.Key)
		projection.Fields = append(projection.Fields, &entry.Parent)
		if entry.Issue != nil {
			projection.Issue(entry.Issue)
		}
	}
	withheld := core.WithheldIssueKeys(ctx, s.Deps.Store.Pool, append(keys, projection.Keys()...))
	projection.Withhold(withheld)
	return slices.DeleteFunc(changed, func(entry core.StatusChangeEntry) bool {
		return (issue == nil || entry.Key != issue.Key) && withheld(entry.Key)
	})
}

func (s *server) writeProjectedStatusChange(w http.ResponseWriter, r *http.Request, status int, answer any) {
	projected, err := s.ProjectIssueAnswer(r.Context(), status, answer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, status, projected)
}

func (s *server) writeStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []core.StatusChangeEntry) {
	changed = s.projectStatusChangeKeys(r.Context(), nil, changed)
	if changed == nil {
		changed = []core.StatusChangeEntry{}
	}
	var conflict *core.ParentStatusConflict
	if errors.As(err, &conflict) {
		code, status := core.RefusalPair(r, apicode.ParentStatusConflict)
		body := conflict.Body(code)
		s.writeProjectedStatusChange(w, r, status, core.StatusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed})
		return
	}
	refused := &core.ErrorAnswer{Outer: w, HeaderForAPI: http.Header{}, Status: http.StatusOK}
	s.WriteHandlerError(refused, r, err)
	var body core.ErrorBody
	if decodeErr := json.Unmarshal(refused.Body.Bytes(), &body); decodeErr != nil {
		s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	maps.Copy(w.Header(), refused.HeaderForAPI)
	s.writeProjectedStatusChange(w, r, refused.Status, core.StatusChangeRefusal{Code: body.Code, Error: body.Error, Changed: changed})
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
