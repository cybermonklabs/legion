package usecases

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func documentRowOf(route core.ApiRoute) routing.ProjectPath {
	if route.IDs != nil && route.IDs.Kind == "artifact" || apiaccess.HoldsSegments(route.RowAddress().Pattern, "/artifacts/{id}") {
		return routing.ProjectPathArtifact
	}
	return routing.ProjectPathNone
}

// WithinSeenDocument holds a route the sight gate admits every full member to while no statement
func (s *Server) WithinSeenDocument(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := documentRowOf(route)
	if route.Sight != routing.SightUntilPrivate && route.Sight != routing.SightOpenOnly || of == routing.ProjectPathNone {
		return handler
	}
	resolve, _ := s.ResolverOf(of)
	hidden := s.HiddenDocumentAnswer(route, of, handler)
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := requestkit.Of(s.Server).ReadsDocumentProjectOf(w, r, resolve, hidden); ok {
			handler(w, r)
		}
	}
}

// HiddenDocumentAnswer is what route answers a request WithinSeenDocument finds naming a document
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
		if apiform.CanonicalUUID(r.PathValue("room")) && !requestkit.Of(s.Server).RoomReadBy(w, r, reader.Actor) {
			if !(&apiaccess.Server{Server: s.Server}).RefusedBySocketCheck(w, r) {
				socket.RefuseHiddenDocument(w)
			}
			return
		}
		ctx := r.Context()
		actor := reader.Actor
		if read, ok := ctx.Value(apiaccess.LiveSocketReadKey{}).(core.LiveSocketRead); ok {
			actor.Viewer = read.Viewer
			if read.Epoch != s.SocketAccess.Epoch() {
				viewer, err := s.ViewerOf(ctx, actor)
				if err != nil {
					if (&apiaccess.Server{Server: s.Server}).RefusedBySocketCheck(w, r) {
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
