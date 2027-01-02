package usecases

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func documentRowOf(route core.ApiRoute) routing.ProjectPath {
	if route.IDs != nil && route.IDs.Kind == "artifact" || apiaccess.HoldsSegments(route.RowAddress().Pattern, "/artifacts/{id}") {
		return routing.ProjectPathArtifact
	}
	return routing.ProjectPathNone
}

func HoldsHiddenDocuments(route core.ApiRoute) bool {
	return (route.Sight == routing.SightUntilPrivate || route.Sight == routing.SightOpenOnly) && documentRowOf(route) != routing.ProjectPathNone
}

func (s *Server) WithinSeenDocument(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !HoldsHiddenDocuments(route) {
		return handler
	}
	of := documentRowOf(route)
	resolve, _ := s.ResolverOf(of)
	if hook := route.Hooks.DocumentOwner; hook != nil {
		resolve = hookResolver(hook)
	}
	hidden := s.HiddenDocumentAnswer(route, of, handler)
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := requestkit.Of(s.Server).ReadsDocumentProjectOf(w, r, resolve, hidden); ok {
			handler(w, r)
		}
	}
}

func (s *Server) HiddenDocumentAnswer(route core.ApiRoute, of routing.ProjectPath, handler http.HandlerFunc) http.HandlerFunc {
	missing := requestkit.Of(s.Server).MissingDocumentAnswer(route)
	if !requestkit.ReadsDocumentByID(route, of) {
		return missing
	}
	return apiaccess.MarkedByID(handler, missing)
}

func (s *Server) seenDocumentSocket(socket documents.DocumentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reader, judged := r.Context().Value(documents.DocumentSocketReaderKey{}).(documents.DocumentSocketReader)
		if !judged {
			core.WriteError(w, r, apicode.DocSocketCredentialRefused, core.DocSocketCredentialRefusal)
			return
		}
		if apiform.CanonicalUUID(r.PathValue("room")) {
			if reads, err := requestkit.Of(s.Server).RoomReadBy(w, r, reader.Actor); !reads {
				if !(&apiaccess.Server{Server: s.Server}).RefusedBySocketCheck(w, r) &&
					!apirefusal.WriteWaitRefusal(w, r, core.RequestRefusalForm(r), err) {
					socket.RefuseHiddenDocument(w)
				}
				return
			}
		}
		ctx := r.Context()
		actor := reader.Actor
		if read, ok := ctx.Value(apiaccess.LiveSocketReadKey{}).(core.LiveSocketRead); ok {
			actor.Viewer = read.Viewer
			if read.Epoch != s.SocketAccess.Epoch() {
				viewer, err := s.ViewerOf(ctx, actor)
				if err != nil {
					if (&apiaccess.Server{Server: s.Server}).RefusedBySocketCheck(w, r) ||
						apirefusal.WriteWaitRefusal(w, r, core.RequestRefusalForm(r), err) {
						return
					}
					if !accesslog.ClosedByClient(w, err) {
						s.Log().Error("dispatch: renew the document socket's reader before admission", "error", err)
					}
					socket.RefuseHiddenDocument(w)
					return
				}
				actor.Viewer = &viewer
			}
			ctx = model.WithSocketReader(ctx, actor)
		} else {
			ctx = apiaccess.WithSocketRequestReader(ctx, actor)
		}
		if (&apiaccess.Server{Server: s.Server}).RefusedBySocketCheck(w, r) {
			return
		}
		r = core.ObserveAndClearAuthTime(r.WithContext(ctx))
		reader.HandOff <- s.Clock().Now()
		socket.ServeHTTP(w, r)
	}
}
