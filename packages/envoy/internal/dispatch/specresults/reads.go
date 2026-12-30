package specresults

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ReadsAt(ctx context.Context, q store.Queryer, project, commit string) ([]model.SpecCheckRunRead, error) {
	rows, err := q.Query(ctx, `
		select repository, run_id::text, attempt, workflow_path, event, outcome,
			coalesce(reason_code, ''), coalesce(reason, ''), results, read_at
		from spec_check_run_reads where project_key = $1 and head_sha = $2
		order by read_at desc, spec_check_run_reads.run_id desc, attempt desc, repository`,
		project, commit)
	if err != nil {
		return nil, fmt.Errorf("read the reads of CI-results runs of %s at %s: %w", project, commit, err)
	}
	reads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SpecCheckRunRead, error) {
		var read model.SpecCheckRunRead
		err := row.Scan(
			&read.Repository, &read.RunID, &read.Attempt, &read.WorkflowPath, &read.Event, &read.Outcome,
			&read.ReasonCode, &read.Reason, &read.Results, &read.ReadAt,
		)
		read.ReadAt = read.ReadAt.UTC()
		return read, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the reads of CI-results runs of %s at %s: %w", project, commit, err)
	}
	if reads == nil {
		return []model.SpecCheckRunRead{}, nil
	}
	return reads, nil
}
