package usecases

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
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

var errGoingWriteUnchecked = errors.New("the command bar sent a write that hands over no check of its credential at commit")

func (s *Server) WithWriteCredentialCheck(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		held := core.WriteCredentialOf(r.Context())
		atCommit, sent := goingkit.GoingWriteCheck(r.Context())
		switch {
		case core.GoingMutation(r.Context()) != nil || held == nil && !sent:
			next(w, r.WithContext(store.WithoutBeforeWrite(r.Context())))
			return
		case sent && atCommit == nil:
			s.WriteHandlerError(w, r, errGoingWriteUnchecked)
			return
		case sent:
			if held == nil {
				held = &core.WriteCredential{Header: w.Header()}
			}
			next(w, r.WithContext(store.WithBeforeWrite(r.Context(), nil, goingWriteAtCommit(r, held, atCommit))))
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
			if err := s.CallerResolvesAgain(check); err != nil {
				return nil, core.RefuseWrite(ctx, held, err)
			}
			return committed, nil
		}
		next(w, r.WithContext(store.WithBeforeWrite(r.Context(), check, s.askAtCommit(held, r))))
	}
}

func goingWriteAtCommit(r *http.Request, held *core.WriteCredential, atCommit store.BeforeCommit) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := atCommit(ctx, tx); err != nil {
			return core.RefuseWrite(r.Context(), held, err)
		}
		return nil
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
		if err := s.AskCredential(r, func() error { return going.Of(s.Server).CredentialStandsOn(ctx, tx, r) }); err != nil {
			return core.RefuseWrite(r.Context(), held, err)
		}
		return nil
	}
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
