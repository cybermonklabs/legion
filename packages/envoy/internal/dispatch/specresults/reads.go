package specresults

// reads.go reads spec_check_run_reads, the record of the CI-results runs Dispatch read with its
// own GitHub App: one row for each attempt of a run it read, recorded with the results it wrote or
// refused with its reason. Nothing writes the table now. GET /api/v1/projects/{key}/results still
// answers its rows as run_reads, which deployed clients read, and a migration that drops the table
// waits a release (cmd/dispatch/README.md, "Database migrations").

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The outcomes of a read of a run, as spec_check_run_reads keeps them: the read wrote the run's
// results, or the run failed a condition of the read and the read wrote none.
const (
	ReadRecorded = "recorded"
	ReadRefused  = "refused"
)

// ReadOutcomes is every outcome spec_check_run_reads keeps. spec_check_run_reads_outcome_check
// admits the same set, which store's TestEveryEnumerationCheckMatchesItsGoSet holds to this list.
var ReadOutcomes = []string{ReadRecorded, ReadRefused}

// ReadsAt answers every read recorded of a run of project at commit, the commit the run ran at,
// whatever its repository, run, attempt or outcome, in the wire shape model.SpecCheckRunRead
// (ReadAt in UTC), and a non-nil empty slice where there is none: newest first by the time its
// row was written, then the higher run first, then the higher attempt first, and by repository
// where two reads share all three. GET /api/v1/projects/{key}/results answers them as its
// run_reads. The index spec_check_run_reads_project_commit (20261203134531) serves the read.
func ReadsAt(ctx context.Context, q store.Queryer, project, commit string) ([]model.SpecCheckRunRead, error) {
	rows, err := q.Query(ctx, `
		select repository, run_id, attempt, workflow_path, event, outcome, coalesce(reason_code, ''),
			coalesce(reason, ''), results, read_at
		from spec_check_run_reads where project_key = $1 and head_sha = $2
		order by read_at desc, run_id desc, attempt desc, repository`,
		project, commit)
	if err != nil {
		return nil, fmt.Errorf("read the reads of CI-results runs of %s at %s: %w", project, commit, err)
	}
	reads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SpecCheckRunRead, error) {
		var (
			read           model.SpecCheckRunRead
			runID, attempt int64
			readAt         time.Time
		)
		if err := row.Scan(&read.Repository, &runID, &attempt, &read.WorkflowPath, &read.Event,
			&read.Outcome, &read.ReasonCode, &read.Reason, &read.Results, &readAt); err != nil {
			return model.SpecCheckRunRead{}, err
		}
		read.Repository = strings.ToLower(read.Repository)
		read.RunID = strconv.FormatInt(runID, 10)
		read.Attempt = int(attempt)
		read.ReadAt = readAt.UTC()
		return read, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the reads of CI-results runs of %s at %s: %w", project, commit, err)
	}
	if reads == nil {
		return []model.SpecCheckRunRead{}, nil
	}
	return reads, nil
}
