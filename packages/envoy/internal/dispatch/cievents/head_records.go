package cievents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// HeadRecords holds the typed CI facts of the pairs requested by HeadRecordsSQL.
// It keeps no database, query or callback; Head assembles a fresh value from those facts.
type HeadRecords struct {
	heads map[recordHeadKey]capturedHead
}

type recordHeadKey struct{ repo, sha string }

type capturedHead struct {
	lane          laneState
	runs          []runRow
	suites        []heldSuite
	attempts      []attemptRow
	jobs          []recordJob
	otherAttempts []recordAttempt
	statuses      []statusRow
	gapTo         *time.Time
	open          bool
	mergeGroup    bool
	gaveUp        []recordGiveUp
	receipts      []Gap
}

type recordJob struct {
	id      int64
	placed  *int
	present bool
	started *time.Time
	suite   *int64
}

type recordAttempt struct {
	run, suite int64
	attempt    int32
}

type recordGiveUp struct {
	kind, name string
	id, suite  int64
}

// HeadRecordsSQL returns one scalar jsonb expression for parallel SQL text[]
// expressions of repositories and SHAs. The expressions are trusted SQL, not values;
// no placeholder is introduced. Repository names compare case-insensitively and
// duplicate pairs are captured once. Embed the expression in the deciding statement
// so these facts and the statement's other facts share one PostgreSQL snapshot.
func HeadRecordsSQL(repos, shas string) string {
	return `(select coalesce(jsonb_agg(ci_record.facts order by ci_head.repo, ci_head.sha), '[]'::jsonb)
		from (select distinct lower(repo) as repo, sha from unnest((` + repos + `)::text[], (` + shas + `)::text[]) as requested(repo, sha)) ci_head
		cross join lateral (
			with held_runs as materialized (` + headRows + `),
			named_suites as (
				select distinct check_suite_id from held_runs
				where not stub and status <> '' and check_suite_id <> 0),
			held_suites as materialized (` + headSuites + `),
			held_attempts as materialized (` + suiteAttempts + `)
			select jsonb_build_array(ci_head.repo, ci_head.sha,
				(` + readLaneState + `),
				coalesce((select jsonb_agg(facts order by check_run_id) from held_runs), '[]'::jsonb),
				coalesce((select jsonb_agg(facts order by check_suite_id) from held_suites), '[]'::jsonb),
				coalesce((select jsonb_agg(facts order by check_suite_id, run_attempt, run_id) from held_attempts), '[]'::jsonb),
				coalesce((select jsonb_agg(jsonb_build_array(r.check_run_id,
					case when not r.stub then coalesce(j.run_attempt, r.listed_attempt)::integer end,
					j.job_id is not null, w.run_started_at, w.check_suite_id) order by r.check_run_id)
					from held_runs r left join ci_workflow_jobs j on j.job_id = r.check_run_id
					left join ci_workflow_runs w on w.run_id = j.run_id and w.run_attempt = j.run_attempt and not w.stub), '[]'::jsonb),
				coalesce((select jsonb_agg(jsonb_build_array(run_id, check_suite_id, run_attempt) order by run_id, run_attempt)
					from ci_workflow_runs where run_id in (select run_id from held_attempts) and check_suite_id is not null), '[]'::jsonb),
				coalesce((select jsonb_agg(facts order by context) from (` + headStatuses + `) statuses), '[]'::jsonb),
				(` + laneGapRule + `),
				coalesce((select jsonb_agg(jsonb_build_array(kind, object_id, object_name, suite_id) order by kind, object_id, object_name)
					from (` + headGaveUp + `) gave_up), '[]'::jsonb),
				coalesce((select jsonb_agg(jsonb_build_array(context, from_status) order by context)
					from (` + headReceiptGaps + `) receipts), '[]'::jsonb)) as facts
		) ci_record)`
}

// DecodeHeadRecords decodes and validates the value produced by HeadRecordsSQL.
// No head is assembled through a database read, including an unknown requested head.
func DecodeHeadRecords(raw []byte) (HeadRecords, error) {
	var records HeadRecords
	if err := records.UnmarshalJSON(raw); err != nil {
		return HeadRecords{}, err
	}
	return records, nil
}

// UnmarshalJSON lets HeadRecords be scanned from jsonb or nested in a larger capture.
func (r *HeadRecords) UnmarshalJSON(raw []byte) error {
	var rows []json.RawMessage
	if err := recordArray(raw, &rows); err != nil {
		return fmt.Errorf("cievents: decode head records: %w", err)
	}
	heads := make(map[recordHeadKey]capturedHead, len(rows))
	for i, row := range rows {
		var repo, sha string
		var lane, runs, suites, attempts, jobs, otherAttempts, statuses, gapRule, gaveUp, receipts json.RawMessage
		if err := recordFields(row, &repo, &sha, &lane, &runs, &suites, &attempts, &jobs, &otherAttempts,
			&statuses, &gapRule, &gaveUp, &receipts); err != nil {
			return fmt.Errorf("cievents: decode head record %d: %w", i, err)
		}
		head, err := decodeCapturedHead(lane, runs, suites, attempts, jobs, otherAttempts, statuses, gapRule, gaveUp, receipts)
		if err != nil {
			return fmt.Errorf("cievents: decode the record of %s@%s: %w", repo, sha, err)
		}
		heads[recordHeadKey{strings.ToLower(repo), sha}] = head
	}
	r.heads = heads
	return nil
}

// Head returns a freshly assembled head and whether that pair was requested.
// A requested pair with no CI rows is present with Known false, not absent.
func (r HeadRecords) Head(repo, sha string) (Head, bool) {
	facts, ok := r.heads[recordHeadKey{strings.ToLower(repo), sha}]
	if !ok {
		return Head{}, false
	}
	return facts.assemble(), true
}

func decodeCapturedHead(lane, runs, suites, attempts, jobs, otherAttempts, statuses, gapRule, gaveUp, receipts json.RawMessage) (capturedHead, error) {
	var h capturedHead
	l := &h.lane
	if err := recordFields(lane, &l.op, &l.activation, &l.activatedAt, &l.covered, &l.heldRow, &l.heldByCheck); err != nil {
		return h, fmt.Errorf("lane state: %w", err)
	}
	var err error
	if h.runs, err = recordRows(runs, func(r *runRow) []any { return r.scanTargets() }); err != nil {
		return h, fmt.Errorf("runs: %w", err)
	}
	if h.suites, err = recordRows(suites, func(r *heldSuite) []any { return r.scanTargets() }); err != nil {
		return h, fmt.Errorf("suites: %w", err)
	}
	if h.attempts, err = recordRows(attempts, func(r *attemptRow) []any { return r.scanTargets() }); err != nil {
		return h, fmt.Errorf("attempts: %w", err)
	}
	if h.jobs, err = recordRows(jobs, func(r *recordJob) []any {
		return []any{&r.id, &r.placed, &r.present, &r.started, &r.suite}
	}); err != nil {
		return h, fmt.Errorf("placements and job sources: %w", err)
	}
	if h.otherAttempts, err = recordRows(otherAttempts, func(r *recordAttempt) []any {
		return []any{&r.run, &r.suite, &r.attempt}
	}); err != nil {
		return h, fmt.Errorf("cross-suite attempts: %w", err)
	}
	if h.statuses, err = recordRows(statuses, func(r *statusRow) []any { return r.scanTargets() }); err != nil {
		return h, fmt.Errorf("statuses: %w", err)
	}
	if err := recordFields(gapRule, &h.gapTo, &h.open, &h.mergeGroup); err != nil {
		return h, fmt.Errorf("status gap rule: %w", err)
	}
	if h.gaveUp, err = recordRows(gaveUp, func(r *recordGiveUp) []any {
		return []any{&r.kind, &r.id, &r.name, &r.suite}
	}); err != nil {
		return h, fmt.Errorf("given-up repairs: %w", err)
	}
	if h.receipts, err = recordRows(receipts, func(r *Gap) []any { return []any{&r.Name, &r.FromStatus} }); err != nil {
		return h, fmt.Errorf("receipt gaps: %w", err)
	}
	return h, nil
}

func recordArray(raw []byte, rows *[]json.RawMessage) error {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '[' {
		return fmt.Errorf("expected an array")
	}
	return json.Unmarshal(raw, rows)
}

func recordFields(raw []byte, targets ...any) error {
	var fields []json.RawMessage
	if err := recordArray(raw, &fields); err != nil {
		return err
	}
	if len(fields) != len(targets) {
		return fmt.Errorf("got %d fields, want %d", len(fields), len(targets))
	}
	for i, target := range targets {
		if bytes.Equal(fields[i], []byte("null")) {
			switch target.(type) {
			case *string, *bool, *int, *int16, *int32, *int64, *time.Time:
				return fmt.Errorf("field %d is null", i)
			}
		}
		if err := json.Unmarshal(fields[i], target); err != nil {
			return fmt.Errorf("field %d: %w", i, err)
		}
	}
	return nil
}

func recordRows[T any](raw []byte, targets func(*T) []any) ([]T, error) {
	var rows []json.RawMessage
	if err := recordArray(raw, &rows); err != nil {
		return nil, err
	}
	held := make([]T, len(rows))
	for i, row := range rows {
		if err := recordFields(row, targets(&held[i])...); err != nil {
			return nil, fmt.Errorf("row %d: %w", i, err)
		}
	}
	return held, nil
}

func stubGoneSuite(id int64, jobs []recordJob) int64 {
	for _, job := range jobs {
		if job.id == id && job.suite != nil {
			return *job.suite
		}
	}
	return 0
}
