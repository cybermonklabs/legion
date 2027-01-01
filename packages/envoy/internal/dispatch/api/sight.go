package api

import (
	"errors"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
)

func (s *server) readsWithItsListedProject(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := usecases.Of(s.Server).HoldOwnListedProject(r); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) holdToSight(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if route.Method == http.MethodGet {
		next = s.readsWithItsListedProject(next)
	}
	held := (&apiaccess.Server{Server: s.Server}).RefuseOwnerlessComment(route, (&apiaccess.Server{Server: s.Server}).HoldToSightClass(route, next))
	if route.Method+" "+route.Pattern == "DELETE /api/v2/artifacts/{id}" {
		held = s.ownRemovalFirst(held, next)
	}
	if apiaccess.HoldsEveryCaller(route) {
		return held
	}
	return func(w http.ResponseWriter, r *http.Request) {
		listed, err := s.CallerProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if listed.Tied() {
			r, viewer, resolved, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			if resolved {
				caller, _, _ := core.AdmittedCallerOf(r)
				apiaccess.HoldListedProject(r.Context(), caller.Credential, viewer, listed.Key())
			}
			next(w, r)
			return
		}
		held(w, r)
	}
}

// The repeat of a removed document finds no row that the gate could hold it to. It gets its kept answer if its caller
// removed the document under this key, and everybody else goes on to the gate. Since the key is read before the row, a
// removed document, a hidden one and one that nobody made take the same statements.
func (s *server) ownRemovalFirst(held, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		if resolved && !access.SeesEveryRow(viewer) {
			own, err := s.removedBefore(r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if own {
				next(w, r)
				return
			}
		}
		held(w, r)
	}
}

// removedBefore reports whether the document that the path names was removed under the key that the caller sends, and the
// answer is theirs. A person at their own sign-in has the answers of all their tokens, and an agent or a token has its own
// alone. They all share the person's keys, so the login doesn't tell. A document that was only marked deleted answers 204
// too, but that removed nothing: its row stands, and the gate judges the repeat by it.
func (s *server) removedBefore(r *http.Request) (bool, error) {
	key, present, err := core.RequestKeyHeader(r)
	caller, human, admitted := core.AdmittedCallerOf(r)
	if !present || err != nil || !admitted {
		return false, nil
	}
	login := core.RequestKeyLogin(caller, human)
	invocation, err := requestkit.ParseInvocation(r)
	if err != nil {
		return false, nil
	}
	storageKey, found, err := requestkit.Of(s.Server).ResolveInvocationKey(r.Context(), login, invocation, key.Logical)
	if err != nil || !found {
		return false, err
	}
	held, found, err := usecases.Of(s.Server).ReadHeldRequestKey(r.Context(), login, storageKey)
	if err != nil || !found || held.Expired || held.Method != r.Method || held.Path != r.URL.Path || !held.Committed {
		return false, err
	}
	err = usecases.Of(s.Server).RefuseOtherWriter(r, held)
	if errors.Is(err, usecases.ErrKeptForAnother) {
		return false, nil
	}
	return err == nil, err
}
