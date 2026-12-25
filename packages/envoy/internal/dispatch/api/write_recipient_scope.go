package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) writeRecipientViewerContext(r *http.Request) context.Context {
	ctx := r.Context()
	if _, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried {
		return ctx
	}
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(ctx)))
	if err != nil {
		return ctx
	}
	return withRequestViewer(ctx, caller)
}

func (s *server) projectWriteRecipientSessions(ctx context.Context, answer *model.WriteRecipients) {
	var ids []string
	for _, item := range answer.Items {
		if item.Kind == "session" {
			ids = append(ids, item.ID)
		}
		if item.SessionID != nil {
			ids = append(ids, *item.SessionID)
		}
		for _, attempt := range item.Attempts {
			if attempt.SessionID != nil {
				ids = append(ids, *attempt.SessionID)
			}
			if id, named := strings.CutPrefix(attempt.Target, "session:"); named {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	hidden, err := s.hiddenSessionsOf(ctx, ids, s.requestViewer)
	if err != nil {
		answer.Known = false
		hidden = make(map[string]bool, len(ids))
		for _, id := range ids {
			hidden[id] = true
		}
	}
	visible := answer.Items[:0]
	for _, item := range answer.Items {
		if item.Kind == "session" && hidden[item.ID] {
			continue
		}
		holderHidden := item.SessionID != nil && hidden[*item.SessionID]
		if holderHidden {
			item.SessionID = nil
		}
		item.Attempts = slices.DeleteFunc(item.Attempts, func(attempt model.WriteRecipientAttempt) bool {
			id, named := strings.CutPrefix(attempt.Target, "session:")
			return (named && hidden[id]) || (attempt.SessionID != nil && hidden[*attempt.SessionID])
		})
		if holderHidden && len(item.Attempts) == 0 {
			continue
		}
		visible = append(visible, item)
	}
	answer.Items = visible
}
