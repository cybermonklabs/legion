package indexupkeep

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// GiveWays records each give-way a lock watch makes. A stub: the tests beside it fail against it.
type GiveWays struct {
	logger *slog.Logger
}

// Bind gives the GiveWays the store it records in.
func (g *GiveWays) Bind(s *store.Store) {}

// Gave records one give-way.
func (g *GiveWays) Gave(w pgmigrate.GaveWay) {}
