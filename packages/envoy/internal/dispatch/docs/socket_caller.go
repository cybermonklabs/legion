package docs

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SocketCaller is who a document socket is, and whether that caller may only read: a read-only
// caller's socket joins its room read-only and the answer to its token keeps it so (authorize), so
// the room applies none of its updates.
type SocketCaller struct {
	Actor    model.Actor
	ReadOnly bool
	// CanWrite reads this credential's current project access in the append transaction.
	// Only sockets served outside the Dispatch API have no project check.
	CanWrite SocketWriteCheck
}

type SocketWriteCheck func(context.Context, store.Queryer, string) (bool, error)

type socketCallerKey struct{}

// WithSocketCaller is ctx naming caller as the document socket's caller, which ServeHTTP takes in
// place of the request's sign-in cookie (resolveSocketCaller). The API puts it there once it has
// resolved the request's credential, and has recorded that credential on the request's access-log
// line.
func WithSocketCaller(ctx context.Context, caller SocketCaller) context.Context {
	return context.WithValue(ctx, socketCallerKey{}, caller)
}

// PersonCaller is a document socket caller whose sign-in proved the person's login.
func PersonCaller(login string) SocketCaller {
	return SocketCaller{Actor: model.Actor{Kind: "user", ID: login, Proven: true}}
}

// resolveSocketCaller is the caller of the document socket r asks for: the one r's context names
// (WithSocketCaller), else the person the identity service reads off r's sign-in cookie, and
// nothing else. That person is Proven, as the API's cookie caller is, and may write as far as the
// socket's admission lets them.
func (s *Service) resolveSocketCaller(r *http.Request) (SocketCaller, error) {
	if caller, ok := r.Context().Value(socketCallerKey{}).(SocketCaller); ok {
		return caller, nil
	}
	if s.identity == nil {
		return SocketCaller{}, errors.New("document identity required")
	}
	login, err := s.identity.Login(r)
	if err != nil {
		return SocketCaller{}, err
	}
	accesslog.Note(r.Context(), accesslog.KindUser, login)
	return PersonCaller(login), nil
}
