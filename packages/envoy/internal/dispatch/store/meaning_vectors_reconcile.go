package store

import (
	"context"
	"fmt"
)

// ReconcileRecentMeaningVectorMetadata repairs at most 200 recent vector copies whose owner
// metadata changed concurrently with the copy. Locked rows are left for another pass.
func (s *Store) ReconcileRecentMeaningVectorMetadata(ctx context.Context) (int64, error) {
	var updated int64
	err := s.Pool.QueryRow(ctx, `with candidates as materialized (
		select v.tableoid as source_table, v.ctid as source_tid, v.project_key as source_project,
		       o.owner_id, o.project_key, o.author_kind, o.written_at
		  from public.meaning_vectors v
		  left join lateral public.meaning_vectors_owner(v.kind, v.id) o on true
		 where v.copied_at >= statement_timestamp() - interval '5 minutes'
		   and (o.owner_id is null or (v.owner_id, v.project_key, v.author_kind, v.written_at)
		        is distinct from (o.owner_id, o.project_key, o.author_kind, o.written_at))
		 order by v.copied_at, v.project_key, v.kind, v.id
		 limit 200 for update of v skip locked
	), removed as (
		delete from public.meaning_vectors v using candidates c
		 where c.owner_id is null and v.project_key = c.source_project
		   and v.tableoid = c.source_table and v.ctid = c.source_tid
		 returning 1
	), changed as (
		update public.meaning_vectors v
		   set owner_id = c.owner_id, project_key = c.project_key, author_kind = c.author_kind, written_at = c.written_at
		  from candidates c
		 where c.owner_id is not null and v.project_key = c.source_project
		   and v.tableoid = c.source_table and v.ctid = c.source_tid
		 returning 1
	)
	select (select count(*) from removed) + (select count(*) from changed)`).Scan(&updated)
	if err != nil {
		return 0, fmt.Errorf("reconcile recent meaning vector metadata: %w", err)
	}
	return updated, nil
}
