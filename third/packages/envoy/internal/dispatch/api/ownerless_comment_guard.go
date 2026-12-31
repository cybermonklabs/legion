package api

import (
	"context"
	"crypto/rand"

	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) refuseOwnerlessCommentAfterDecoder(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !writesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.OwnerlessRefusalAfterBody(r, r.PathValue("id")); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		handler(w, r)
	}
}

func (s *server) checkOwnerlessCommentAtBodyRead(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !writesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		check := &core.CommentBodyCheck{Server: s.Server, Id: r.PathValue("id")}
		handler(w, r.WithContext(context.WithValue(r.Context(), core.CommentBodyCheckKey{}, check)))
	}
}

func writesAComment(route core.ApiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "comment" && route.Method != http.MethodGet
}

func (s *server) answerMessageIDAsMissing(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		requested := r.PathValue("id")
		id, ok := access.CanonicalID(requested)
		if !ok {
			handler(w, r)
			return
		}
		ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
		defer cancel()
		var ownerless *bool
		var message bool
		if err := s.Deps.Store.Pool.QueryRow(ctx, `
			select (select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1),
			       exists (select 1 from public.messages m where m.id = $1)
		`, id).Scan(&ownerless, &message); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read comment %s and the message of its id: %w", id, err))
			return
		}
		switch {
		case ownerless != nil && *ownerless:
			core.DropKeyedAnswer(r.Context())
			s.WriteHandlerError(w, r, core.OwnerlessCommentRefusal(id))
		case ownerless == nil && message:
			answerAsUnheldID(w, r, requested, handler)
		default:
			handler(w, r)
		}
	}
}

func answerAsUnheldID(w http.ResponseWriter, r *http.Request, requested string, handler http.HandlerFunc) {
	unheld := unheldIDLike(requested)
	missing := r.Clone(r.Context())
	missing.SetPathValue("id", unheld)
	answer := core.HoldAnswer(w)
	handler(answer, missing)
	answer.Rename(unheld, requested)
	answer.Send()
}

func unheldIDLike(requested string) string {
	var random [32]byte
	_, _ = rand.Read(random[:])
	const digits = "0123456789abcdef"
	unheld := []byte(requested)
	next := 0
	for index, c := range unheld {
		switch {
		case '0' <= c && c <= '9' || 'a' <= c && c <= 'f':
			unheld[index] = digits[random[next]%16]
			next++
		case 'A' <= c && c <= 'F':
			unheld[index] = strings.ToUpper(string(digits[random[next]%16]))[0]
			next++
		}
	}
	return string(unheld)
}
