package docs

import (
	"context"
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// SocketCaller is who a document socket is, and whether that caller may only read: a read-only
// caller's socket joins its room read-only and the answer to its token keeps it so (authorize), so
// the room applies none of its updates.
type SocketCaller struct {
	Actor    model.Actor
	ReadOnly bool
}

type SocketWriteCheck func(context.Context, store.Queryer, string) (bool, error)

type decidedSocketCallerKey struct{}

type decidedSocketCaller struct {
	caller   SocketCaller
	canWrite SocketWriteCheck
}

// WithDecidedSocketCaller records the credential the Dispatch API selected and the check that
// reads that credential's current project access in the append transaction. The document service,
// not the API, decides whether to let the socket send updates at all.
func WithDecidedSocketCaller(ctx context.Context, caller SocketCaller, check SocketWriteCheck) context.Context {
	return context.WithValue(ctx, decidedSocketCallerKey{}, decidedSocketCaller{caller: caller, canWrite: check})
}

// PersonCaller is a document socket caller whose sign-in proved the person's login.
func PersonCaller(login string) SocketCaller {
	return SocketCaller{Actor: model.Actor{Kind: "user", ID: login, Proven: true}}
}

func (s *Service) resolveSocketCaller(r *http.Request) (SocketCaller, SocketWriteCheck, error) {
	if decided, ok := r.Context().Value(decidedSocketCallerKey{}).(decidedSocketCaller); ok {
		return decided.caller, decided.canWrite, nil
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
