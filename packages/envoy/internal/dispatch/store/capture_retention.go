package store

import (
	"context"
	"fmt"
)

// RetireCaptureRetention removes the retention copies of the document artifactID names, its rows
// of capture_retention_doc_updates, capture_retention_doc_snapshots and
// capture_retention_request_keys (migration 20261214085220), once none of its versions still needs
// history: none holds Markdown without a source row or a classification row. A document whose rows
// are physically gone has no version left, so its copies go too; a document a delete has only
// marked keeps its versions, and with them its copies. It answers how many copies it removed.
//
// It is one statement, which judges the need and deletes in one snapshot and takes no lock beyond
// its deletes'. So a second call removes nothing more, and a copy that a concurrent transaction
// commits after that snapshot is left for the next call.
func RetireCaptureRetention(ctx context.Context, q Queryer, artifactID string) (int64, error) {
	var removed int64
	if err := q.QueryRow(ctx, retireCaptureRetention, artifactID).Scan(&removed); err != nil {
		return 0, fmt.Errorf("retire the capture retention of document %s: %w", artifactID, err)
	}
	return removed, nil
}

const retireCaptureRetention = `
	with needed as (
		select exists (
			select 1 from artifact_versions v
			where v.artifact_id = $1
			  and v.markdown is not null
			  and not exists (
			    select 1 from artifact_version_sources s where s.artifact_id = v.artifact_id and s.version_number = v.number)
			  and not exists (
			    select 1 from version_source_classifications c where c.artifact_id = v.artifact_id and c.version_number = v.number)
		) as yes
	), updates as (
		delete from capture_retention_doc_updates where artifact_id = $1 and not (select yes from needed) returning 1
	), snapshots as (
		delete from capture_retention_doc_snapshots where artifact_id = $1 and not (select yes from needed) returning 1
	), keys as (
		delete from capture_retention_request_keys where artifact_id = $1 and not (select yes from needed) returning 1
	)
	select (select count(*) from updates) + (select count(*) from snapshots) + (select count(*) from keys)`
