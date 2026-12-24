package docs

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SocketCaller struct {
	Actor    model.Actor
	ReadOnly bool
}

type SocketWriteCheck func(context.Context, store.Queryer, string) (bool, error)

type socketCallerKey struct{}

type decidedSocketCallerKey struct{}

type decidedSocketCaller struct {
	caller   SocketCaller
	canWrite SocketWriteCheck
}

func WithDecidedSocketCaller(ctx context.Context, caller SocketCaller, check SocketWriteCheck) context.Context {
	return context.WithValue(ctx, decidedSocketCallerKey{}, decidedSocketCaller{caller: caller, canWrite: check})
}

func WithSocketCaller(ctx context.Context, caller SocketCaller) context.Context {
	return context.WithValue(ctx, socketCallerKey{}, caller)
}

func PersonCaller(login string) SocketCaller {
	return SocketCaller{Actor: model.Actor{Kind: "user", ID: login, Proven: true}}
}

func (s *Service) resolveSocketCaller(r *http.Request) (SocketCaller, SocketWriteCheck, error) {
	if decided, ok := r.Context().Value(decidedSocketCallerKey{}).(decidedSocketCaller); ok {
		return decided.caller, decided.canWrite, nil
	}
	if caller, ok := r.Context().Value(socketCallerKey{}).(SocketCaller); ok {
		return caller, nil, nil
	}
	if s.identity == nil {
		return SocketCaller{}, nil, errors.New("document identity required")
	}
	login, err := s.identity.Login(r)
	if err != nil {
		return SocketCaller{}, nil, err
	}
	accesslog.Note(r.Context(), accesslog.KindUser, login)
	return PersonCaller(login), nil, nil
}
