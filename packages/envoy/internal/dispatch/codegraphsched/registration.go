package codegraphsched

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EngineRegistration holds the live release, resolved settings and state of an engine.
type EngineRegistration struct {
	Release  string
	Settings map[string]string
	State    string
}

// ReadEngineRegistration reads the engine identified by both hash and test scope.
func ReadEngineRegistration(ctx context.Context, pool *store.Pool, hash string, test bool) (EngineRegistration, error) {
	var registration EngineRegistration
	err := pool.QueryRow(ctx, `select release, settings, state from codegraph_engines where hash = $1 and test = $2`, hash, test).
		Scan(&registration.Release, &registration.Settings, &registration.State)
	return registration, notFound(err)
}
