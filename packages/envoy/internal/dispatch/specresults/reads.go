package specresults

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ReadRecorded = "recorded"
	ReadRefused  = "refused"
)

var ReadOutcomes = []string{ReadRecorded, ReadRefused}

const ReadSession = "dispatch:ci-results-read"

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

func ReadOf(ctx context.Context, q store.Queryer, key RunKey) (StoredRead, bool, error) {
	read, err := scanStoredRead(q.QueryRow(ctx,
		`select `+storedReadColumns+` from spec_check_run_reads where repository = $1 and run_id = $2 and attempt = $3`,
		strings.ToLower(key.Repository), key.RunID, key.Attempt,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredRead{}, false, nil
	}
	if err != nil {
		return StoredRead{}, false, fmt.Errorf("read the record of the read of run %d attempt %d of %s: %w", key.RunID, key.Attempt, key.Repository, err)
	}
	return read, true, nil
}

const readsAtFrom = `from spec_check_run_reads where project_key = $1 and head_sha = $2`

func ReadsAt(ctx context.Context, q store.Queryer, project, commit string) ([]model.SpecCheckRunRead, error) {
	return readsAt(ctx, q, project, commit, 0, 0)
}

// ReadPageAt counts and reads one page in the caller's read-only transaction.
func ReadPageAt(ctx context.Context, q store.Queryer, project, commit string, limit, offset int) ([]model.SpecCheckRunRead, int, error) {
	var total int
	if err := q.QueryRow(ctx, `select count(*) `+readsAtFrom, project, commit).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count the reads of CI-results runs of %s at %s: %w", project, commit, err)
	}
	if offset >= total {
		return []model.SpecCheckRunRead{}, total, nil
	}
	reads, err := readsAt(ctx, q, project, commit, limit, offset)
	return reads, total, err
}

func readsAt(ctx context.Context, q store.Queryer, project, commit string, limit, offset int) ([]model.SpecCheckRunRead, error) {
	rows, err := q.Query(ctx,
		`select `+storedReadColumns+` `+readsAtFrom+`
		order by read_at desc, run_id desc, attempt desc, repository
		limit nullif($3::int, 0) offset $4`,
		project, commit, limit, offset)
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

func RecordRead(ctx context.Context, q store.Queryer, read RunRead, rows []Row) (results []model.SpecCheckResult, alreadyRead bool, err error) {
	for _, row := range rows {
		run := row.Run
		if run.ID != read.RunID || run.Attempt != read.Attempt || !strings.EqualFold(run.Repository, read.Repository) ||
			row.Project != read.Project || run.SHA != read.HeadSHA {
			return nil, false, fmt.Errorf("a result of run %d attempt %d of %s at %s, project %s, is no result of the read of run %d attempt %d of %s at %s, project %s",
				run.ID, run.Attempt, run.Repository, run.SHA, row.Project, read.RunID, read.Attempt, read.Repository, read.HeadSHA, read.Project)
		}
	}
	claimed, err := claimRead(ctx, q, read, ReadRecorded, "", "", len(rows))
	if err != nil {
		return nil, false, err
	}
	if !claimed {
		return nil, true, nil
	}
	results = make([]model.SpecCheckResult, 0, len(rows))
	for _, row := range rows {
		row.Recorder = readRecorder(read.RunKey, row.Run)
		result, err := Insert(ctx, q, row)
		if err != nil {
			return nil, false, err
		}
		results = append(results, result)
	}
	return results, false, nil
}

func RefuseRead(ctx context.Context, q store.Queryer, read RunRead, code, words string) (alreadyRead bool, err error) {
	claimed, err := claimRead(ctx, q, read, ReadRefused, code, words, 0)
	if err != nil {
		return false, err
	}
	return !claimed, nil
}

func claimRead(ctx context.Context, q store.Queryer, read RunRead, outcome, code, words string, results int) (bool, error) {
	var claimed bool
	err := q.QueryRow(ctx, `
		insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha,
			outcome, reason_code, reason, results)
		values ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, ''), nullif($10, ''), $11)
		on conflict (repository, run_id, attempt) do nothing
		returning true`,
		strings.ToLower(read.Repository), read.RunID, read.Attempt, read.Project, read.WorkflowPath, read.Event, read.HeadSHA,
		outcome, code, words, results,
	).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("record the read of run %d attempt %d of %s: %w", read.RunID, read.Attempt, read.Repository, err)
	}
	return claimed, nil
}

func readRecorder(key RunKey, run oauthwire.Run) model.SpecCheckRecorder {
	return model.SpecCheckRecorder{
		Session:   ReadSession,
		Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow),
		Read:      key.SpecCheckRead(),
	}
}
