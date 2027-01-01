package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) trackWriteCredential(next http.HandlerFunc) http.HandlerFunc {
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

func (s *server) withWriteCredentialCheck(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		held := core.WriteCredentialOf(r.Context())
		atCommit, sent := core.GoingWriteCheck(r.Context())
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
			fresh := s.Clock().Now().Sub(held.Resolved) <= s.Deps.CredentialCheck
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

func goingWriteAtCommit(r *http.Request, held *core.WriteCredential, atCommit store.BeforeCommit) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := atCommit(ctx, tx); err != nil {
			return core.RefuseWrite(r.Context(), held, err)
		}
		return nil
	}
}

func (s *server) askAtCommit(held *core.WriteCredential, r *http.Request) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		held.Mu.Lock()
		admitted := held.Ended || held.Stored || s.Clock().Now().Sub(held.Resolved) <= s.commitCredentialAge(r)
		held.Mu.Unlock()
		if admitted {
			return nil
		}
		if err := s.AskCredential(r, func() error { return s.CredentialStandsOn(ctx, tx, r) }); err != nil {
			return core.RefuseWrite(r.Context(), held, err)
		}
		return nil
	}
}

func (s *server) askAtLinkCommit(ctx context.Context, w http.ResponseWriter, r *http.Request) context.Context {
	held := &core.WriteCredential{Header: w.Header(), Resolved: s.Clock().Now()}
	return store.WithBeforeWrite(ctx, func(context.Context) (func(), error) { return held.Committed, nil }, s.askAtCommit(held, r))
}

const signInCommitAge = 4 * time.Second

func (s *server) commitCredentialAge(r *http.Request) time.Duration {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.Deps.CredentialCheck
	}
	return signInCommitAge
}
