package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
)

type serverDocumentsState struct {
	// unguardedReplacements counts the document replacements stored naming no token
	// (noteUnguardedReplacement), and unguardedFileReplacements the file and picture ones
	// (noteUnguardedFileReplacement); nil, which counts nothing, where Deps.Metrics is nil.
	unguardedReplacements     *metrics.Counter
	unguardedFileReplacements *metrics.Counter
	// adviceQueryHook runs before each query a write's advice makes (runAdviceQueryHook), given the
	// transaction the query reads in and the query's name, and its error stands in for that query
	// failing; nil runs nothing. Only a test sets it.
	adviceQueryHook func(context.Context, pgx.Tx, string) error
}

func registerDocumentsState(s *server, deps Deps) {
	s.unguardedReplacements = registerUnguardedReplacements(deps.Metrics)
	s.unguardedFileReplacements = registerUnguardedFileReplacements(deps.Metrics)
}
