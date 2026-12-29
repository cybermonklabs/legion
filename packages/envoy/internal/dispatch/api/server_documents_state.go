package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type serverDocumentsState struct {
	unguardedReplacements     *metrics.Counter
	documentRepairs           *metrics.Counter
	unguardedFileReplacements *metrics.Counter
	adviceQueryHook           func(context.Context, pgx.Tx, string) error
}

func registerDocumentsState(s *server, deps Deps) {
	s.unguardedReplacements = registerUnguardedReplacements(deps.Metrics)
	s.documentRepairs = registerDocumentRepairs(deps.Metrics)
	s.unguardedFileReplacements = registerUnguardedFileReplacements(deps.Metrics)
}
