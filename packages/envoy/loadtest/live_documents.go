package main

import "github.com/sjawhar/envoy/internal/dispatch/refs"

// liveDocumentSQL is the server's rule for a live document of the artifacts row named alias: a
// document whose artifact_deletions row is absent or holds a null mark, as a restored one does
// (docs.ArtifactDeletionJoin), and that refs.DocumentRetired does not name.
func liveDocumentSQL(alias string) string {
	return alias + `.kind = 'doc'
		and not exists (select 1 from public.artifact_deletions d where d.artifact_id = ` + alias + `.id and d.deleted_at is not null)
		and not ` + refs.DocumentRetired(alias+".id")
}
