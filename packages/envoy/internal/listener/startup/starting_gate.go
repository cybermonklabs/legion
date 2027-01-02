package startup

import (
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/programcalls"
)

// Gate refuses each request with the answer of a starting listener until it is open.
type Gate struct {
	name   string
	logger *logging.Logger
	mux    atomic.Pointer[http.ServeMux]
}

// NewGate returns a closed gate. The line of each refusal carries name.
func NewGate(name string, logger *logging.Logger) *Gate {
	return &Gate{name: name, logger: logger}
}

// Open lets mux serve from now on.
func (g *Gate) Open(mux *http.ServeMux) { g.mux.Store(mux) }

// Opened is whether Open was called.
func (g *Gate) Opened() bool { return g.mux.Load() != nil }

// Route returns the pattern that serves r, for a metric's label. A closed gate knows none, and gives the
// pattern that r came to the gate by.
func (g *Gate) Route(r *http.Request) string {
	if mux := g.mux.Load(); mux != nil {
		if _, pattern := mux.Handler(r); pattern != "" {
			return pattern
		}
	}
	return r.Pattern
}

func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := g.mux.Load()
	if mux == nil {
		g.refuse(w, r)
		return
	}
	mux.ServeHTTP(w, r)
}

func (g *Gate) refuse(w http.ResponseWriter, r *http.Request) {
	g.logger.Warn("request refused while starting",
		slog.String("gate", g.name),
		slog.String("method", callers.Text(r.Method)),
		callers.RequestPath(r),
	)
	programcalls.RefuseWhileStarting(w, r)
}

// Ahead refuses, while the gate is closed, what next would otherwise judge first, such as a credential
// that a starting listener cannot check yet.
func (g *Gate) Ahead(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.Opened() {
			g.refuse(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
