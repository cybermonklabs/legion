package specresults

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

const (
	ReadRecorded = "recorded"
	ReadRefused  = "refused"
)

var ReadOutcomes = []string{ReadRecorded, ReadRefused}

type RunKey struct {
	Repository     string
	RunID, Attempt int64
}

func (k RunKey) SpecCheckRead() model.SpecCheckRead {
	return model.SpecCheckRead{
		Repository: strings.ToLower(k.Repository),
		RunID:      strconv.FormatInt(k.RunID, 10),
		Attempt:    int(k.Attempt),
	}
}

type RunRead struct {
	RunKey
	Project, WorkflowPath, Event, HeadSHA string
}

type StoredRead struct {
	RunRead
	Outcome, Code, Words string
	Results              int
	ReadAt               time.Time
}

const storedReadColumns = `repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, coalesce(reason_code, ''), coalesce(reason, ''), results, read_at`

func scanStoredRead(row pgx.Row) (StoredRead, error) {
	var read StoredRead
	err := row.Scan(
		&read.Repository, &read.RunID, &read.Attempt,
		&read.Project, &read.WorkflowPath, &read.Event, &read.HeadSHA,
		&read.Outcome, &read.Code, &read.Words, &read.Results, &read.ReadAt,
	)
	return read, err
}

func ReadsAt(ctx context.Context, q store.Queryer, project, commit string) ([]model.SpecCheckRunRead, error) {
	rows, err := q.Query(ctx,
		`select `+storedReadColumns+`
		from spec_check_run_reads where project_key = $1 and head_sha = $2
		order by read_at desc, run_id desc, attempt desc, repository`,
		project, commit)
	if err != nil {
		return nil, fmt.Errorf("read the reads of CI-results runs of %s at %s: %w", project, commit, err)
	}
	reads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SpecCheckRunRead, error) {
		read, err := scanStoredRead(row)
		if err != nil {
			return model.SpecCheckRunRead{}, err
		}
		return model.SpecCheckRunRead{
			SpecCheckRead: read.SpecCheckRead(),
			WorkflowPath:  read.WorkflowPath,
			Event:         read.Event,
			Outcome:       read.Outcome,
			ReasonCode:    read.Code,
			Reason:        read.Words,
			Results:       read.Results,
			ReadAt:        read.ReadAt.UTC(),
		}, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the reads of CI-results runs of %s at %s: %w", project, commit, err)
	}
	if reads == nil {
		return []model.SpecCheckRunRead{}, nil
	}
	return reads, nil
}
