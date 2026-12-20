package cireports

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

// targetEvidenceRead is one commit's evidence of one target: its report rows, its selection rows
// and the commit's overflow marks for it, each matched by the repository's name, which $1 holds in
// lower case. The writers hold each name to MaxTargetRows report rows of a target and
// MaxSelectionReports selection reports at a commit, so the read is bounded whole and drops
// nothing.
const targetEvidenceRead = `
select 'report',h.header || jsonb_build_object('id',h.id::text,'records',r.records,'summaries',r.summaries),h.recorded_at
from ci_target_reports h join ci_target_rows r on r.report_id=h.id and r.target=$3
where h.commit_sha=$2 and lower(h.repository)=$1
union all
select 'selection',jsonb_build_object('repository',h.repository,'commit',h.commit_sha,'configuration',h.bazel_configuration,'check_run_id',coalesce((h.header->>'check_run_id')::bigint,0),'targets',jsonb_build_array(jsonb_build_object('label',r.target,'selected',r.selected,'tags',r.tags))),h.recorded_at
from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id and r.target=$3
where h.commit_sha=$2 and lower(h.repository)=$1
union all
select m.kind||'_overflow',null,m.recorded_at from ci_report_overflow m
where m.commit_sha=$2 and lower(m.repository)=$1 and (m.kind='selection' or m.target=$3)`

// EvidenceAt is the stored evidence of the target label at commit of repository, compared without
// case, and the time the store took each report it read, by report id. Stored rows hold a label in
// Bazel's main-repository spelling (citarget.NormalizeLabel), and EvidenceAt reads label as given.
func EvidenceAt(ctx context.Context, q Querier, repository, commit, label string) (citarget.Evidence, map[string]time.Time, error) {
	rows, err := q.Query(ctx, targetEvidenceRead, strings.ToLower(repository), commit, label)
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
