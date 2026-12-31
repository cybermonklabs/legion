package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func registerDocumentsState(s *server, deps core.Deps) {
	s.UnguardedReplacements = registerUnguardedReplacements(deps.Metrics)
	s.DocumentRepairs = registerDocumentRepairs(deps.Metrics)
	s.UnguardedFileReplacements = registerUnguardedFileReplacements(deps.Metrics)
}
