package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const unguardedReplacementsMetric = "envoy_dispatch_document_replacements_unguarded_total"

const unguardedReplacementMessage = "dispatch: an upload replaced a document naming no token for the version it replaces; taken unchecked until every client sends one (INFRA-4980)"

const documentRepairsMetric = "envoy_dispatch_document_repairs_total"

const documentRepairMessage = "dispatch: an upload repaired a document outside the Proof schema; a repair names no token (INFRA-4980)"

func registerUnguardedReplacements(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter(unguardedReplacementsMetric,
		"Whole-document uploads that replaced an existing document Dispatch can read naming no token for the version they replace, taken unchecked; a repair of a document outside the Proof schema counts in "+documentRepairsMetric+" instead")
	counter.Declare()
	return counter
}

func registerDocumentRepairs(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter(documentRepairsMetric,
		"Whole-document uploads that repaired an existing document outside the Proof schema, which has no token to name")
	counter.Declare()
	return counter
}

func (s *server) noteUnguardedReplacement(artifact model.Artifact) {
	s.unguardedReplacements.Inc()
	s.log().Info(unguardedReplacementMessage, "kind", "replacement", "artifact", artifact.ID, "document", artifact.RefKey)
}

func (s *server) noteDocumentRepair(artifact model.Artifact) {
	s.documentRepairs.Inc()
	s.log().Info(documentRepairMessage, "kind", "repair", "artifact", artifact.ID, "document", artifact.RefKey)
}

// replaces in the same way, and Dispatch checks it under the owner's lock (refuseFileBase). One

const unguardedFileReplacementsMetric = "envoy_dispatch_file_replacements_unguarded_total"

const unguardedFileReplacementMessage = "dispatch: an upload replaced a file naming no token for the version it replaces; taken unchecked until every client sends one"

func registerUnguardedFileReplacements(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(unguardedFileReplacementsMetric,
		"File and picture uploads that replaced an existing file or picture naming no token for the version they replace, taken unchecked")
}

func (s *server) noteUnguardedFileReplacement(artifact model.Artifact) {
	s.unguardedFileReplacements.Inc()
	s.log().Info(unguardedFileReplacementMessage, "artifact", artifact.ID, "file", artifact.RefKey)
}
