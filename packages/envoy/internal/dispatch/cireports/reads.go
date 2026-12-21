package cireports

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

const reportsAt = `
select 'report',h.header || jsonb_build_object('id',h.id::text,'records',r.records,'summaries',r.summaries),h.recorded_at
from ci_target_reports h join ci_target_rows r on r.report_id=h.id and r.target=$3
where h.commit_sha=$2 and lower(h.repository)=$1
`

const selectionsAt = `
select 'selection',h.header || jsonb_build_object('targets',jsonb_build_array(jsonb_build_object('label',r.target,'selected',r.selected,'tags',r.tags))),h.recorded_at
from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id and r.target=$3
where h.commit_sha=$2 and lower(h.repository)=$1
`

const overflowAt = `
select m.kind||'_overflow',null,m.recorded_at from ci_report_overflow m
where m.commit_sha=$2 and lower(m.repository)=$1 and (m.kind='selection' or m.target=$3)`

// Each result stays within the per-commit report and selection bounds.
const targetEvidenceRead = reportsAt + " union all " + selectionsAt + " union all " + overflowAt

const groupMemberAt = ` and h.header->'members' @> jsonb_build_array(jsonb_build_object('number',$6::integer,'head',$7::text))`
const groupPush = ` and h.header->>'event_name'='push' and (h.header->>'ref') like 'refs/heads/automation/merge-bot/%'`

const groupTargetEvidenceRead = reportsAt + ` and h.run_id=$4 and h.run_attempt=$5` + groupPush + groupMemberAt +
	" union all " + selectionsAt + ` and (h.header->>'run_id')::bigint=$4 and (h.header->>'run_attempt')::bigint=$5` + groupPush + groupMemberAt +
	" union all " + overflowAt

// GroupRun identifies the exact staging push attempt whose evidence the merge bot reads.
type GroupRun struct {
	Repository, Commit string
	ID, Attempt        int64
}

// GroupEvidenceAt reads a reached target's evidence only from the staged member's run and
// attempt. Overflow at the staging commit still means evidence is incomplete.
func GroupEvidenceAt(ctx context.Context, q Querier, run GroupRun, member citarget.GroupMember, label string) (citarget.Evidence, map[string]time.Time, error) {
	return readEvidence(ctx, q, run.Commit, groupTargetEvidenceRead, strings.ToLower(run.Repository), run.Commit,
		citarget.NormalizeLabel(label), run.ID, run.Attempt, member.Number, member.Head)
}

const groupReachedRead = `
select count(h.id)>0, coalesce(array_agg(distinct r.target) filter (where r.target is not null), array[]::text[]),
	exists (select 1 from ci_report_overflow m where lower(m.repository)=$1 and m.commit_sha=$2 and m.kind='selection')
from ci_selection_reports h left join ci_selection_rows r on r.report_id=h.id and r.selected
where lower(h.repository)=$1 and h.commit_sha=$2` + groupPush + `
	and (h.header->>'run_id')::bigint=$3 and (h.header->>'run_attempt')::bigint=$4
	and h.header->'members' @> jsonb_build_array(jsonb_build_object('number',$5::integer,'head',$6::text))`

// GroupReachedTargets reads the reached targets for this member from this staging attempt's
// selection. It distinguishes an empty reached set from missing or incomplete selection.
func GroupReachedTargets(ctx context.Context, q Querier, run GroupRun, member citarget.GroupMember) ([]string, bool, error) {
	rows, err := q.Query(ctx, groupReachedRead, strings.ToLower(run.Repository), run.Commit, run.ID, run.Attempt, member.Number, member.Head)
	if err != nil {
		return nil, false, fmt.Errorf("read reached targets at %s: %w", run.Commit, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, false, fmt.Errorf("read reached targets at %s: %w", run.Commit, err)
		}
		return nil, false, fmt.Errorf("reached target query at %s returned no row", run.Commit)
	}
	var labels []string
	var found, overflow bool
	if err := rows.Scan(&found, &labels, &overflow); err != nil {
		return nil, false, fmt.Errorf("read reached targets at %s: %w", run.Commit, err)
	}
	return labels, found && !overflow, nil
}

// EvidenceAt is the stored evidence of the target label at commit of repository, compared without
// case, and the time the store took each report it read, by report id. Stored rows hold a label in
// Bazel's main-repository spelling (citarget.NormalizeLabel), and EvidenceAt reads label as given.
func EvidenceAt(ctx context.Context, q Querier, repository, commit, label string) (citarget.Evidence, map[string]time.Time, error) {
	return readEvidence(ctx, q, commit, targetEvidenceRead, strings.ToLower(repository), commit, label)
}

func readEvidence(ctx context.Context, q Querier, commit, query string, args ...any) (citarget.Evidence, map[string]time.Time, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return citarget.Evidence{}, nil, fmt.Errorf("read target evidence at %s: %w", commit, err)
	}
	defer rows.Close()
	var evidence citarget.Evidence
	recorded := map[string]time.Time{}
	for rows.Next() {
		var kind string
		var data []byte
		var at time.Time
		if err := rows.Scan(&kind, &data, &at); err != nil {
			return citarget.Evidence{}, nil, fmt.Errorf("read target evidence at %s: %w", commit, err)
		}
		switch kind {
		case "report":
			var report citarget.Report
			if err := json.Unmarshal(data, &report); err != nil {
				return citarget.Evidence{}, nil, fmt.Errorf("decode a target report at %s: %w", commit, err)
			}
			recorded[report.ID] = at
			evidence.Reports = append(evidence.Reports, report)
		case "selection":
			var selection citarget.Selection
			if err := json.Unmarshal(data, &selection); err != nil {
				return citarget.Evidence{}, nil, fmt.Errorf("decode a selection report at %s: %w", commit, err)
			}
			evidence.Selections = append(evidence.Selections, selection)
		case "target_overflow":
			evidence.TargetOverflow = true
		case "selection_overflow":
			evidence.SelectionOverflow = true
		}
	}
	if err := rows.Err(); err != nil {
		return citarget.Evidence{}, nil, fmt.Errorf("read target evidence at %s: %w", commit, err)
	}
	return evidence, recorded, nil
}

// StateAt is the answer of the target check sel names at commit of repository, derived from that
// commit's stored evidence alone (citarget.DeriveAt), with the time the store took the report that
// decides it, where one does.
func StateAt(ctx context.Context, q Querier, repository, commit string, sel citarget.Selector) (citarget.Answer, error) {
	evidence, recorded, err := EvidenceAt(ctx, q, repository, commit, citarget.NormalizeLabel(sel.Target))
	if err != nil {
		return citarget.Answer{}, err
	}
	answer := citarget.DeriveAt(evidence, commit, sel)
	answer.RecordedAt = recorded[answer.ReportID]
	return answer, nil
}

type TargetReport struct {
	RunID         int64                  `json:"run_id"`
	RunAttempt    int64                  `json:"run_attempt"`
	CheckRunID    int64                  `json:"check_run_id"`
	Job           string                 `json:"job"`
	Unit          string                 `json:"unit"`
	Configuration string                 `json:"bazel_configuration"`
	RecordedAt    time.Time              `json:"recorded_at"`
	Members       []citarget.GroupMember `json:"members,omitempty"`
	Records       []citarget.Record      `json:"records" nullable:"false"`
	Summaries     []citarget.Summary     `json:"summaries" nullable:"false"`
}

// TargetReportsAt reads only target observations; a selection or an overflow mark is not a report.
func TargetReportsAt(ctx context.Context, q Querier, repository, commit, label string) ([]TargetReport, error) {
	rows, err := q.Query(ctx, `
		select h.run_id,h.run_attempt,h.check_run_id,h.job,h.unit,h.bazel_configuration,h.recorded_at,h.header->'members',r.records,r.summaries
		from ci_target_reports h join ci_target_rows r on r.report_id=h.id and r.target=$3
		where lower(h.repository)=$1 and h.commit_sha=$2
		order by h.recorded_at desc,h.id desc limit $4`,
		strings.ToLower(repository), commit, label, citarget.MaxTargetRows)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reports := []TargetReport{}
	for rows.Next() {
		var r TargetReport
		if err := rows.Scan(&r.RunID, &r.RunAttempt, &r.CheckRunID, &r.Job, &r.Unit, &r.Configuration,
			&r.RecordedAt, &r.Members, &r.Records, &r.Summaries); err != nil {
			return nil, err
		}
		reports = append(reports, r)
	}
	return reports, rows.Err()
}
