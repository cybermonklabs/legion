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
	core.WriteJSON(w, http.StatusOK, answer)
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
		core.WithholdPriorities(ctx, &issue.Advances, &issue.AdvancesRevision)
		projection.Issue(issue)
	}
	keys := make([]string, 0, len(changed))
	for i := range changed {
		entry := &changed[i]
		keys = append(keys, entry.Key)
		projection.Fields = append(projection.Fields, &entry.Parent)
		if entry.Issue != nil {
			core.WithholdPriorities(ctx, &entry.Issue.Advances, &entry.Issue.AdvancesRevision)
			projection.Issue(entry.Issue)
		}
	}
	withheld := core.WithheldIssueKeys(ctx, s.Deps.Store.Pool, append(keys, projection.Keys()...))
	projection.Withhold(withheld)
	return slices.DeleteFunc(changed, func(entry core.StatusChangeEntry) bool {
		return (issue == nil || entry.Key != issue.Key) && withheld(entry.Key)
	})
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
		core.WriteJSON(w, status, core.StatusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed})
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
	core.WriteJSON(w, refused.Status, core.StatusChangeRefusal{Code: body.Code, Error: body.Error, Changed: changed})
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
