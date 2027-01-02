package usecases

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) TrackWriteCredential(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		held := &core.WriteCredential{Header: w.Header()}
		ctx := context.WithValue(r.Context(), core.WriteCredentialKey{}, held)
		defer func() {
			held.Mu.Lock()
			held.Ended = true
			held.Mu.Unlock()
		}()
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) WithWriteCredentialCheck(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		held := core.WriteCredentialOf(r.Context())
		if held == nil || core.GoingMutation(r.Context()) != nil {
			next(w, r.WithContext(store.WithoutBeforeWrite(r.Context())))
			return
		}
		check := func(ctx context.Context) (func(), error) {
			held.Check.Lock()
			defer held.Check.Unlock()
			held.Mu.Lock()
			admitted := held.Ended || held.Stored
			fresh := s.Clock().Now().Sub(held.Asked) <= s.Deps.CredentialCheck
			held.Mu.Unlock()
			if admitted {
				return nil, nil
			}
			committed := held.Committed
			if ctx.Value(core.KeyRecordKey{}) != nil {
				committed = nil
			}
			if fresh {
				return committed, nil
			}
			check := r.WithContext(store.AsideFromRequest(ctx))
			if err := s.callerResolvesAgain(check); err != nil {
				return nil, core.RefuseWrite(ctx, held, err)
			}
			return committed, nil
		}
		next(w, r.WithContext(store.WithBeforeWrite(r.Context(), check, s.askAtCommit(held, r))))
	}
}

func (s *Server) askAtCommit(held *core.WriteCredential, r *http.Request) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		held.Mu.Lock()
		admitted := held.Ended || held.Stored || s.Clock().Now().Sub(held.Asked) <= s.commitCredentialAge(r)
		held.Mu.Unlock()
		if admitted {
			return nil
		}
		if err := s.AskCredential(r, func() error { return s.credentialStandsOn(ctx, tx, r) }); err != nil {
			return core.RefuseWrite(r.Context(), held, err)
		}
		return nil
	}
}

// callerResolvesAgain is CallerResolvesAgain, or for a request the process made on a resolved
// caller's behalf, which presents no credential, the check of that caller it carries
// (core.CallerStandsOf), asked as the credential is.
func (s *Server) callerResolvesAgain(r *http.Request) error {
	stands := core.CallerStandsOf(r.Context())
	if stands == nil {
		return s.CallerResolvesAgain(r)
	}
	return s.AskCredential(r, func() error { return stands(r.Context(), s.Deps.Store.Pool) })
}

// credentialStandsOn is going.Server.CredentialStandsOn, or the check of an in-process request's
// caller it carries (core.CallerStandsOf), inside tx.
func (s *Server) credentialStandsOn(ctx context.Context, tx pgx.Tx, r *http.Request) error {
	if stands := core.CallerStandsOf(r.Context()); stands != nil {
		return stands(ctx, tx)
	}
	return going.Of(s.Server).CredentialStandsOn(ctx, tx, r)
}

func (s *Server) AskAtLinkCommit(ctx context.Context, w http.ResponseWriter, r *http.Request) context.Context {
	held := &core.WriteCredential{Header: w.Header(), Asked: s.Clock().Now()}
	return store.WithBeforeWrite(ctx, func(context.Context) (func(), error) { return held.Committed, nil }, s.askAtCommit(held, r))
}

const signInCommitAge = 4 * time.Second

func (s *Server) commitCredentialAge(r *http.Request) time.Duration {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.Deps.CredentialCheck
	}
	return signInCommitAge
}
