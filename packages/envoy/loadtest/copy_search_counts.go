package main

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func copySearchExpectedCounts(ctx context.Context, pool *store.Pool) (map[string]int64, error) {
	rows, err := pool.Query(ctx, `select 'issue',count(*) from public.issues
	 union all select 'document',count(*) from public.artifacts a join public.projects p on p.key=a.project_key
	 join public.document_search d on d.artifact_id=a.id join public.artifact_versions v on v.artifact_id=a.id and v.number=d.number where a.kind='doc'
	 union all select 'comment',count(*) from public.comments
	 union all select 'ask',count(*) from public.asks
	 union all select 'message',count(*) from public.messages m join public.issues i on i.key=m.issue_key`)
	if err != nil {
		return nil, err
	}
	return collectCopySearchCounts(rows)
}

func collectCopySearchCounts(rows pgx.Rows) (map[string]int64, error) {
	defer rows.Close()
	counts := map[string]int64{"issue": 0, "document": 0, "comment": 0, "ask": 0, "message": 0}
	for rows.Next() {
		var kind string
		var count int64
		if err := rows.Scan(&kind, &count); err != nil {
			return nil, err
		}
		counts[kind] = count
	}
	return counts, rows.Err()
}
