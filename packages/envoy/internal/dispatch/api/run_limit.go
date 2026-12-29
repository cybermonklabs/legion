package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/runlimit"
)

const limitedRunEnding = 5 * time.Second

func withinRunLimitOf(request, work context.Context) (context.Context, context.CancelFunc) {
	return runlimit.Within(request, work)
}

func outliving(ctx context.Context) (context.Context, context.CancelFunc) {
	return runlimit.Outliving(ctx)
}

func (s *server) outlivingFor(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return runlimit.OutlivingFor(ctx, s.clock(), bound)
}

func detachedFrom(ctx context.Context) (context.Context, context.CancelFunc) {
	return outliving(accesslog.Detached(ctx))
}

func (route apiRoute) streamsEvents() bool {
	return slices.Contains(route.Shape.OpaqueContentTypes, "text/event-stream")
}

func (s *server) limitRun(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.streamsEvents() {
		return handler
	}
	return s.limitRequest(handler)
}

func (s *server) limitRequest(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, limited := runlimit.Of(r.Context()); limited {
			handler(w, r)
			return
		}
		limits := cmp.Or[clock.Clock](s.deps.RunLimitClock, clock.Real())
		limit := runlimit.Limit{Clock: limits, Until: limits.Now().Add(s.keyedRunLimit())}
		connection := http.NewResponseController(w)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.limitConnection(connection.SetWriteDeadline, limit.Until)
		} else {
			s.limitConnection(connection.SetWriteDeadline, limit.Until.Add(keyedBookkeeping))
			if r.Body != nil && r.Body != http.NoBody {
				s.limitConnection(connection.SetReadDeadline, limit.Until)
			}
		}
		ctx, end := limit.End(r.Context())
		defer end()
		handler(w, r.WithContext(ctx))
	}
}

func (s *server) limitConnection(set func(time.Time) error, until time.Time) {
	if err := set(until); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.log().Warn("dispatch: a request could not set its connection's deadline", "error", err)
	}
}
