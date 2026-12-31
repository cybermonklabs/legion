package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

func registerDocumentsState(s *server, deps core.Deps) {
	s.UnguardedReplacements = documents.RegisterUnguardedReplacements(deps.Metrics)
	s.DocumentRepairs = documents.RegisterDocumentRepairs(deps.Metrics)
	s.UnguardedFileReplacements = documents.RegisterUnguardedFileReplacements(deps.Metrics)
}
