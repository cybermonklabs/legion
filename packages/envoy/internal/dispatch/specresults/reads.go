package specresults

// reads.go is the record of Dispatch's own reads of CI-results runs (spec_check_run_reads): one
// row for each attempt of a run that Dispatch read with its GitHub App, recorded with the results
// it wrote or refused with its reason. The row is written first in the transaction that writes the
// read's results, under the key of the run and attempt with `on conflict do nothing`, so a second
// read of the same run and attempt writes nothing, and of two readers at once only one writes.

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
)

// The outcomes of a read of a run, as spec_check_run_reads keeps them: the read wrote the run's
// results, or the run failed a condition of the read and the read wrote none.
const (
	ReadRecorded = "recorded"
	ReadRefused  = "refused"
)

// ReadSession is the session of every result Dispatch writes from its own read of a CI-results
// run (model.SpecCheckRecorder). A results token's session is ci-results:<repository>/<path>
// (exchange.ResultSession), so no result a token wrote carries this one.
const ReadSession = "dispatch:ci-results-read"

// RunKey is one attempt of one run of a repository: the key a read of it is recorded once under.
// Repository is owner/name in any case, as GitHub spells it; the record keeps it lowercased.
type RunKey struct {
	Repository     string
	RunID, Attempt int64
}

// SpecCheckRead is k in the wire shape of model.SpecCheckRead.
func (k RunKey) SpecCheckRead() model.SpecCheckRead {
	return model.SpecCheckRead{
		Repository: strings.ToLower(k.Repository),
		RunID:      strconv.FormatInt(k.RunID, 10),
		Attempt:    int(k.Attempt),
	}
}

// RunRead is what Dispatch read of the run whose read it records: its key, the project whose
// default repository the run is of, the path of the run's own workflow file and its event as
// GitHub names them, and the commit the run ran at.
type RunRead struct {
	RunKey
	Project, WorkflowPath, Event, HeadSHA string
}

// StoredRead is a read as spec_check_run_reads keeps it: the run read, its outcome (ReadRecorded
// or ReadRefused), a refusal's code and words (empty on a recorded read), how many results the
// read wrote, and when its row was written. Its key's Repository is the lowercased one stored.
type StoredRead struct {
	RunRead
	Outcome, Code, Words string
	Results              int
	ReadAt               time.Time
}

// storedReadColumns is the column list of spec_check_run_reads scanned by scanStoredRead.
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

// ReadOf answers the read recorded under key, and false where Dispatch has recorded no read of
// that run and attempt. A reader asks it before it reads GitHub, so a run already read costs no
// request; the write that follows (RecordRead, RefuseRead) is what decides, since another reader
// can record the run in between.
func ReadOf(ctx context.Context, q RowQueryer, key RunKey) (StoredRead, bool, error) {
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

// readsAtFrom is the rows of the reads read: those of project ($1) at commit ($2), the commit the
// run ran at, whatever its repository, run, attempt or outcome.
const readsAtFrom = `from spec_check_run_reads where project_key = $1 and head_sha = $2`

// ReadsAt is the reads read of both versions: the reads recorded of a run of project at commit
// (readsAtFrom), in the wire shape model.SpecCheckRunRead (ReadAt in UTC), and a non-nil empty
// slice where there is none: newest first by the time its row was written, then the higher run
// first, then the higher attempt first, and by repository where two reads share all three; limit
// of them from offset where limit is 1 or more and every one of them where it is 0. GET
// /api/v1/projects/{key}/results answers every one as its run_reads, so a refusal is read with its
// code and words through Dispatch itself, and GET /api/v2/projects/{key}/spec-check-run-reads a
// page of them, so both versions answer one statement's reads in one order. The index
// spec_check_run_reads_project_commit (20261203134531) serves the read.
func ReadsAt(ctx context.Context, q Queryer, project, commit string, limit, offset int) ([]model.SpecCheckRunRead, error) {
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

// ReadsAtCount is how many reads ReadsAt answers of project at commit with no limit and no offset
// (readsAtFrom): the total GET /api/v2/projects/{key}/spec-check-run-reads carries.
func ReadsAtCount(ctx context.Context, q RowQueryer, project, commit string) (int, error) {
	var total int
	if err := q.QueryRow(ctx, `select count(*) `+readsAtFrom, project, commit).Scan(&total); err != nil {
		return 0, fmt.Errorf("count the reads of CI-results runs of %s at %s: %w", project, commit, err)
	}
	return total, nil
}

// RecordRead records read as recorded with rows, every result it wrote: through q, the
// transaction the caller commits, it inserts first the read's row of spec_check_run_reads, which
// counts the rows, and then each row of spec_check_results (Insert), whose recorder it sets to
// Dispatch's read of the run (readRecorder) whatever the row carried, and answers each result it
// wrote as Insert answers it, a model.SpecCheckResult. Each row is a result of the run and attempt
// read: one of another run, attempt, repository, project or commit is refused before anything is
// written.
//
// alreadyRead is true, and nothing is written, where a read of the run and attempt is recorded
// already: the row's insert is `on conflict do nothing` on the key. Of two readers of one run and
// attempt at once, under read committed, the second's insert waits on the first's uncommitted row
// and inserts nothing once the first commits, or inserts its own if the first rolls back, so the
// run's results are written once. An error leaves q's transaction to be rolled back.
func RecordRead(ctx context.Context, q RowQueryer, read RunRead, rows []Row) (results []model.SpecCheckResult, alreadyRead bool, err error) {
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

// RefuseRead records read as refused, with code, the reason's code in upper case as the API's
// codes are, and words, the reason, and no result: one row of spec_check_run_reads, inserted
// through q as RecordRead inserts it, so alreadyRead is true, and nothing is written, where a
// read of the run and attempt is recorded already.
func RefuseRead(ctx context.Context, q RowQueryer, read RunRead, code, words string) (alreadyRead bool, err error) {
	claimed, err := claimRead(ctx, q, read, ReadRefused, code, words, 0)
	if err != nil {
		return false, err
	}
	return !claimed, nil
}

// claimRead inserts read's row of spec_check_run_reads with its outcome, and answers false where
// the key holds a row already. The table's checks refuse a refusal with no code or no words, and a
// recorded read with either.
func claimRead(ctx context.Context, q RowQueryer, read RunRead, outcome, code, words string, results int) (bool, error) {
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

// readRecorder is the recorder of a result Dispatch's read of the run and attempt key wrote:
// ReadSession, the principal of run's workflow in the broker's spelling (oauthwire.ResultPrincipal),
// the one a results token of that workflow proves, and the read itself.
func readRecorder(key RunKey, run oauthwire.Run) model.SpecCheckRecorder {
	return model.SpecCheckRecorder{
		Session:   ReadSession,
		Principal: oauthwire.ResultPrincipal(run.Repository, run.Workflow),
		Read:      key.SpecCheckRead(),
	}
}
