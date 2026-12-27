package main

import "github.com/sjawhar/envoy/internal/dispatch/refs"

func liveDocumentSQL(alias string) string {
	return alias + `.kind = 'doc'
		and not exists (select 1 from public.artifact_deletions d where d.artifact_id = ` + alias + `.id and d.deleted_at is not null)
		and not ` + refs.DocumentRetired(alias+".id")
}
