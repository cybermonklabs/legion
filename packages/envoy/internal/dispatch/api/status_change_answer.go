package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) writeStatusChangeAnswer(w http.ResponseWriter, r *http.Request, answer statusChangeAnswer) {
	answer.Changed = s.projectStatusChangeKeys(r.Context(), &answer.Issue, answer.Changed)
	s.writeProjectedStatusChange(w, r, http.StatusOK, answer)
}

func (s *server) projectStatusChangeKeys(ctx context.Context, issue *model.Issue, changed []statusChangeEntry) []statusChangeEntry {
	if (issue == nil && len(changed) == 0) || !viewerHidesRows(ctx) {
		return changed
	}
	if len(changed) > 0 {
		keys := make([]string, len(changed))
		for i := range changed {
			keys[i] = changed[i].Key
		}
		hidden, err := hiddenIssueKeys(ctx, s.deps.Store.Pool, keys)
		if err != nil {
			slog.WarnContext(ctx, "dispatch: omit unverified changed entries from a status reply", "route", routeName(ctx), "error", err)
		}
		changed = slices.DeleteFunc(slices.Clone(changed), func(entry statusChangeEntry) bool {
			return err != nil || hidden[entry.Key]
		})
	}
	fields := make([]**string, 0, len(changed))
	if issue != nil {
		projectWrittenIssue(ctx, s.deps.Store.Pool, issue)
	}
	for i := range changed {
		entry := &changed[i]
		fields = append(fields, &entry.Parent)
		if entry.Issue != nil {
			projectWrittenIssue(ctx, s.deps.Store.Pool, entry.Issue)
		}
	}
	projectIssueKeyFields(ctx, s.deps.Store.Pool, fields...)
	return changed
}

func (s *server) writeProjectedStatusChange(w http.ResponseWriter, r *http.Request, status int, answer any) {
	if !viewerHidesRows(r.Context()) {
		WriteJSON(w, status, answer)
		return
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	projected, _, err := projectKeptIssueKeys(r.Context(), s.deps.Store.Pool, status, encoded)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, status, json.RawMessage(projected))
}

func (s *server) writeStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []statusChangeEntry) {
	changed = s.projectStatusChangeKeys(r.Context(), nil, changed)
	if changed == nil {
		changed = []statusChangeEntry{}
	}
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		code, status := refusalPair(r, apicode.ParentStatusConflict)
		body := conflict.body(code)
		s.writeProjectedStatusChange(w, r, status, statusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed})
		return
	}
	refused := &errorAnswer{outer: w, header: http.Header{}, status: http.StatusOK}
	s.writeAuthenticationError(refused, r, err)
	var body errorBody
	if decodeErr := json.Unmarshal(refused.body.Bytes(), &body); decodeErr != nil {
		s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	maps.Copy(w.Header(), refused.header)
	s.writeProjectedStatusChange(w, r, refused.status, statusChangeRefusal{Code: body.Code, Error: body.Error, Changed: changed})
}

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
