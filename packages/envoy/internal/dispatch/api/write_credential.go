package api

import (
	"context"
	"net/http"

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

func (s *server) withWriteCredentialCheck(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		held := core.WriteCredentialOf(r.Context())
		if held == nil || core.GoingMutation(r.Context()) != nil {
			next(w, r.WithContext(store.WithBeforeWrite(r.Context(), nil)))
			return
		}
		ctx := store.WithBeforeWrite(r.Context(), func(ctx context.Context) (func(), error) {
			held.Check.Lock()
			defer held.Check.Unlock()
			held.Mu.Lock()
			admitted := held.Ended || held.Stored
			fresh := s.Clock().Now().Sub(held.Resolved) <= s.Deps.CredentialCheck
			held.Mu.Unlock()
			if admitted {
				return nil, nil
			}
			if fresh {
				return held.Committed, nil
			}
			check := r.WithContext(store.WithoutBeforeCommit(ctx))
			if err := s.callerResolvesAgain(check); err != nil {
				core.ForgetEndedCaller(ctx, held.Header, err)
				dropKeyedAnswer(ctx)
				return nil, &core.WriteCredentialRefusal{Err: err}
			}
			return held.Committed, nil
		})
		next(w, r.WithContext(ctx))
	}
}
