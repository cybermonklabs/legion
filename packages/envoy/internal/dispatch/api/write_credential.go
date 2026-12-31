package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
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

type keyRecordKey struct{}

func withKeyRecord(ctx context.Context) context.Context {
	return context.WithValue(ctx, keyRecordKey{}, true)
}

func (s *server) withWriteCredentialCheck(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		held := core.WriteCredentialOf(r.Context())
		if held == nil || core.GoingMutation(r.Context()) != nil {
			next(w, r.WithContext(store.WithBeforeWrite(r.Context(), nil, nil)))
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
			if ctx.Value(keyRecordKey{}) != nil {
				committed = nil
			}
			if fresh {
				return committed, nil
			}
			if err := s.callerResolvesAgain(r.WithContext(store.WithoutBeforeCommit(ctx))); err != nil {
				return nil, refuseWrite(ctx, held, err)
			}
			return committed, nil
		}
		next(w, r.WithContext(store.WithBeforeWrite(r.Context(), check, s.askAtCommit(held, r))))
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
		if err := s.CredentialStandsOn(ctx, tx, r); err != nil {
			return refuseWrite(r.Context(), held, err)
		}
		s.CredentialResolved(r)
		return nil
	}
}

func (s *server) askAtLinkCommit(ctx context.Context, w http.ResponseWriter, r *http.Request) context.Context {
	held := &core.WriteCredential{Header: w.Header(), Resolved: s.Clock().Now()}
	return store.WithBeforeWrite(ctx, func(context.Context) (func(), error) { return held.Committed, nil }, s.askAtCommit(held, r))
}

func refuseWrite(ctx context.Context, held *core.WriteCredential, refusal error) error {
	core.ForgetEndedCaller(ctx, held.Header, refusal)
	dropKeyedAnswer(ctx)
	return &core.WriteCredentialRefusal{Err: refusal}
}

const signInCommitAge = 4 * time.Second

func (s *server) commitCredentialAge(r *http.Request) time.Duration {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.Deps.CredentialCheck
	}
	return signInCommitAge
}
