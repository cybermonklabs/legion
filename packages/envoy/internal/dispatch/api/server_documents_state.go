package api

import "github.com/sjawhar/envoy/internal/metrics"

// serverDocumentsState holds the documents module's part of server.
type serverDocumentsState struct {
	// unguardedReplacements counts the document replacements stored naming no token
	// (noteUnguardedReplacement), and unguardedFileReplacements the file and picture ones
	// (noteUnguardedFileReplacement); nil, which counts nothing, where Deps.Metrics is nil.
	unguardedReplacements     *metrics.Counter
	unguardedFileReplacements *metrics.Counter
}

func registerDocumentsState(s *server, deps Deps) {
	s.unguardedReplacements = registerUnguardedReplacements(deps.Metrics)
	s.unguardedFileReplacements = registerUnguardedFileReplacements(deps.Metrics)
}
