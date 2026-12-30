package cievents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// HeadRecords holds the typed CI facts of the pairs requested by HeadRecordsSQL.
// It keeps no database, query or callback; Head assembles a fresh value from those facts.
type HeadRecords struct {
	heads map[recordHeadKey]capturedHead
}

type recordHeadKey struct{ repo, sha string }

type capturedHead struct {
	lane          laneState
	runs          []headRunRow
	suites        []heldSuite
	attempts      []attemptRow
	jobStarted    map[int64]*time.Time
	stubSuites    map[int64]int64
	otherAttempts []recordAttempt
	statuses      []statusRow
	gapRule       laneGapRule
	gaveUp        []gaveUpRow
}

type recordJob struct {
	id      int64
	placed  *int32
	present bool
	started *time.Time
	suite   *int64
}

type recordAttempt struct {
	run, suite int64
	attempt    int32
}

const capturedRunSelect = `check_run_id, check_suite_id, status, stub, listed_attempt, jsonb_build_array(` + runSelect + `) as facts`

const capturedRuns = `select ` + capturedRunSelect + ` from ci_check_runs where lower(repo) = asked.repo and head_sha = asked.sha
	union all
	select ` + capturedRunSelect + ` from ci_check_runs where head_sha = asked.sha and lower(repo) <> asked.repo
		and repository_id = (select public.ci_evidence_repository_id(asked.repo))`

const capturedSuites = `select check_suite_id, jsonb_build_array(` + suiteSelect + `,
		coalesce(status = 'completed' and not stub and ci_suite_current(check_suite_id, updated_at, completed_attempt), false),
		coalesce(status = 'completed' and not stub and ci_suite_current(check_suite_id, updated_at, completed_attempt)
			and ci_suite_short(check_suite_id, latest_check_runs_count), false)) as facts
	from ci_check_suites
	where check_suite_id in (select check_suite_id from named_suites)
		or (lower(repo) = asked.repo and head_sha = asked.sha)`

const capturedAttempts = `select check_suite_id, run_attempt, run_id, jsonb_build_array(` + attemptSelect + `) as facts
	from ci_workflow_runs
	where check_suite_id in (select check_suite_id from named_suites union select check_suite_id from held_suites)
		and not stub`

const capturedLane = `with latest as (
		select generation, recorded_at from ci_lane_controls where op = 'activate' order by generation desc limit 1)
	select jsonb_build_array(coalesce((select op from ci_lane_controls order by generation desc limit 1), ''),
		coalesce((select generation from latest), 0), (select recorded_at from latest),
		exists (select 1 from ci_lane_covers c, latest l where c.generation = l.generation and c.repo = asked.repo and c.head_sha = asked.sha),
		exists (select 1 from ci_lane_head_holds h, latest l where h.generation = l.generation and h.repo = asked.repo and h.head_sha = asked.sha),
		exists (select 1 from ci_lane_head_holds h, latest l where h.generation = l.generation and h.repo = asked.repo and h.head_sha = asked.sha
			and h.cause_kind <> '` + contracts.GithubStatusKind + `'))`

const capturedGapRule = `select jsonb_build_array((select max(gap_to) from ci_event_gaps),
	exists (select 1 from pull_request_heads where lower(repo) = asked.repo and head_sha = asked.sha and state = 'open'),
	exists (select 1 from ci_workflow_runs where lower(repo) = asked.repo and head_sha = asked.sha and event = 'merge_group'
		and first_stored_at > now() - interval '30 days'))`

const capturedGaveUp = `select distinct kind, object_id, object_name, suite_id from ci_repair_needs
	where lower(repo) = asked.repo and head_sha = asked.sha and gave_up_at <= now()`

// HeadRecordsSQL returns one scalar jsonb expression for parallel SQL text[]
// expressions of repositories and SHAs. The expressions are trusted SQL, not values;
// no placeholder is introduced. Repository names compare case-insensitively and
// duplicate pairs are captured once. Embed the expression in the deciding statement
// so these facts and the statement's other facts share one PostgreSQL snapshot, which
// ReadHeads, with its several statements, has only in a transaction that keeps one.
func HeadRecordsSQL(repos, shas string) string {
	return `(select coalesce(jsonb_agg(ci_record.facts order by asked.repo, asked.sha), '[]'::jsonb)
		from (select distinct lower(repo) as repo, sha from unnest((` + repos + `)::text[], (` + shas + `)::text[]) as requested(repo, sha)) asked
		cross join lateral (
			with held_runs as materialized (` + capturedRuns + `),
			named_suites as (
				select distinct check_suite_id from held_runs
				where not stub and status <> '' and check_suite_id <> 0),
			held_suites as materialized (` + capturedSuites + `),
			held_attempts as materialized (` + capturedAttempts + `)
			select jsonb_build_array(asked.repo, asked.sha,
				(` + capturedLane + `),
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
				coalesce((select jsonb_agg(jsonb_build_array(` + statusColumns + `) order by context)
					from (` + statusesOfHead + `) statuses), '[]'::jsonb),
				(` + capturedGapRule + `),
				coalesce((select jsonb_agg(jsonb_build_array(kind, object_id, object_name, suite_id) order by kind, object_id, object_name)
					from (` + capturedGaveUp + `) gave_up), '[]'::jsonb),
				coalesce((select jsonb_agg(jsonb_build_array(context, from_status) order by context)
					from (select context, bool_and(kind = 'status') as from_status from ` + uncoveredReceipts + ` group by context) receipts), '[]'::jsonb)) as facts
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

func (h capturedHead) assemble() Head {
	record := headRecord{lane: h.lane, held: h.runs}
	record.cutoff, record.ruled = record.lane.cutoff()
	record.addRuns()
	record.addGone(h.stubSuites)
	bySuite := attemptsBySuite(h.attempts)
	record.addSuites(h.suites, bySuite)
	record.addSuiteGaps(bySuite, h.heldBelow(record.Suites))
	if record.ruled {
		record.addRunSources(h.jobStarted)
	}
	record.addStatuses(h.statuses, h.gapRule)
	record.addGaveUp(h.gaveUp)
	record.addReceiptGaps()
	return record.finish()
}

func (h capturedHead) heldBelow(suites []Suite) map[int64]bool {
	whole := map[int64]bool{}
	for _, suite := range suites {
		_, below := suite.attemptsGap()
		if below == 0 {
			continue
		}
		held := 0
		for _, other := range h.otherAttempts {
			if other.run == suite.Workflow.RunID && other.suite != suite.ID && other.attempt < int32(below) {
				held++
			}
		}
		whole[suite.ID] = held == below-1
	}
	return whole
}

func decodeCapturedHead(lane, runs, suites, attempts, jobs, otherAttempts, statuses, gapRule, gaveUp, receipts json.RawMessage) (capturedHead, error) {
	var h capturedHead
	l := &h.lane
	if err := recordFields(lane, &l.op, &l.activation, &l.activatedAt, &l.covered, &l.heldRow, &l.heldByCheck); err != nil {
		return h, fmt.Errorf("lane state: %w", err)
	}
	var err error
	if h.runs, err = recordRows(runs, func(r *headRunRow) []any { return r.runRow.scanTargets() }); err != nil {
		return h, fmt.Errorf("runs: %w", err)
	}
	if h.suites, err = recordRows(suites, (*heldSuite).scanTargets); err != nil {
		return h, fmt.Errorf("suites: %w", err)
	}
	if h.attempts, err = recordRows(attempts, (*attemptRow).scanTargets); err != nil {
		return h, fmt.Errorf("attempts: %w", err)
	}
	placements, err := recordRows(jobs, func(r *recordJob) []any {
		return []any{&r.id, &r.placed, &r.present, &r.started, &r.suite}
	})
	if err != nil {
		return h, fmt.Errorf("placements and job sources: %w", err)
	}
	h.placeRuns(placements)
	if h.otherAttempts, err = recordRows(otherAttempts, func(r *recordAttempt) []any {
		return []any{&r.run, &r.suite, &r.attempt}
	}); err != nil {
		return h, fmt.Errorf("cross-suite attempts: %w", err)
	}
	if h.statuses, err = recordRows(statuses, (*statusRow).scanTargets); err != nil {
		return h, fmt.Errorf("statuses: %w", err)
	}
	if err := recordFields(gapRule, h.gapRule.scanTargets()...); err != nil {
		return h, fmt.Errorf("status gap rule: %w", err)
	}
	if h.gaveUp, err = recordRows(gaveUp, (*gaveUpRow).scanTargets); err != nil {
		return h, fmt.Errorf("given-up repairs: %w", err)
	}
	gaps, err := recordRows(receipts, func(r *Gap) []any { return []any{&r.Name, &r.FromStatus} })
	if err != nil {
		return h, fmt.Errorf("receipt gaps: %w", err)
	}
	for _, gap := range gaps {
		l.receiptContexts = append(l.receiptContexts, gap.Name)
		l.receiptFromStatus = append(l.receiptFromStatus, gap.FromStatus)
	}
	return h, nil
}

func (h *capturedHead) placeRuns(jobs []recordJob) {
	h.jobStarted, h.stubSuites = map[int64]*time.Time{}, map[int64]int64{}
	placed := make(map[int64]*int32, len(jobs))
	for _, job := range jobs {
		placed[job.id] = job.placed
		if job.present {
			h.jobStarted[job.id] = job.started
		}
		if job.suite != nil {
			h.stubSuites[job.id] = *job.suite
		}
	}
	for i := range h.runs {
		h.runs[i].placed = placed[h.runs[i].ID]
	}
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
