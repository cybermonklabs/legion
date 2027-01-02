package usecases

import (
	"context"
	"errors"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) ResolveIDPrefixes(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil {
		return handler
	}
	entry := *route.IDs
	return func(w http.ResponseWriter, r *http.Request) {
		requestkit.CanonicalizeUUIDPath(entry, r, r.SetPathValue)
		id, blockID := requestkit.ShortIDs(entry, r)
		if id == "" && blockID == "" {
			handler(w, r)
			return
		}
		actor, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		r, seen, resolved, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		session := core.RequestSession(r)
		if entry.Kind == "comment" {
			if session, ok = (&conversations.Server{Server: s.Server}).DirectReader(w, r, actor); !ok {
				return
			}
		}
		person, _ := refs.DirectPostReader(actor)
		viewer := refs.Viewer{Human: person, Session: session, Origins: s.Deps.Origins, Projects: seen, Documents: true}
		if !resolved || access.SeesEveryRow(seen) {
			viewer.Projects = *model.ServerViewer
		}
		missing, err := requestkit.ResolveShortIDs(r.Context(), s.Database(), entry, route.Hooks.ID, r, r.SetPathValue, id, blockID, viewer.Projects,
			func(kind string, scope refs.Scope, prefix string) (string, error) {
				whole, err := s.RequestWholeID(r, kind, scope, prefix, actor, viewer)
				return whole, s.ambiguousDirectPostRefusal(r.Context(), actor, viewer, err)
			})
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case missing != nil:
			s.WriteHandlerError(w, r, missing)
		default:
			handler(w, r)
		}
	}
}

func (s *Server) ambiguousDirectPostRefusal(ctx context.Context, caller model.Actor, viewer refs.Viewer, err error) error {
	var ambiguous *refs.ErrPrefixAmbiguous
	if !errors.As(err, &ambiguous) || viewer.Human || viewer.Session == "" {
		return err
	}
	for _, candidate := range ambiguous.Candidates {
		if candidate.Kind != "comment" || candidate.IssueKey != "" {
			continue
		}
		direct, _, _, _, readErr := core.DirectPostOwner(ctx, s.Database(), candidate.ID)
		if readErr != nil {
			return readErr
		}
		if direct {
			if refusal := s.RefuseNamedConversationSession(ctx, s.Database(), caller, viewer.Session); refusal != nil {
				return refusal
			}
			return err
		}
	}
	return err
}
