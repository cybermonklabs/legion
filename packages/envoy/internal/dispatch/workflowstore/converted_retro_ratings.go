package workflowstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func convertedRetroCandidate(a *TaskAttempt) bool {
	return a.Definition.Role == generatedRetro && strings.HasPrefix(a.Task, "converted-")
}

func ratedConvertedRetro(a *TaskAttempt, accepted map[string]time.Time) bool {
	if a == nil || a.Decision != report.TaskPass || !convertedRetroCandidate(a) {
		return false
	}
	r := a.Report
	if r == nil || r.Rating == nil || r.RatingReason == nil {
		return false
	}
	_, found := accepted[r.ID]
	return found
}

// The page's selected receipts bound the proof read; a longer plan or more issues do not add round trips.
func readConvertedRetroRatings(ctx context.Context, q store.Queryer, workflows map[string]*TaskWorkflow, accepted map[string]time.Time) error {
	if len(accepted) == 0 {
		return nil
	}
	var candidates map[string][]string
	var issues []string
	for issue, w := range workflows {
		for i := range w.Attempts {
			a := &w.Attempts[i]
			if !ratedConvertedRetro(a, accepted) {
				continue
			}
			if candidates == nil {
				candidates = make(map[string][]string)
			}
			if len(candidates[issue]) == 0 {
				issues = append(issues, issue)
			}
			candidates[issue] = append(candidates[issue], a.ID)
		}
	}
	if len(issues) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		select i.issue_key, i.contents, p.made_by->>'id', coalesce(e.records, '{}'::jsonb)
		from workflow_task_imports i
		join workflow_nodes p on p.kind = 'plan' and p.id = i.plan_id::text
		cross join lateral (
			select jsonb_object_agg(s.id, jsonb_build_object(
				'attributes', s.attributes, 'made_by', s.made_by, 'made_at', s.made_at)) as records
			from (
				select distinct a->>'id' as id from jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) a
				where a->>'legacy_task' in (
					select r->>'legacy_task' from jsonb_array_elements(nullif(i.contents->'attempts', 'null'::jsonb)) r
					where ($2::jsonb->i.issue_key) ? (r->>'id')
				)
			) sealed
			join workflow_nodes s on s.kind = 'step' and s.id = sealed.id
			where s.attributes->>'issue' = i.issue_key and s.made_by->>'kind' = 'session'
		) e
		where i.issue_key = any($1::text[]) and p.made_by->>'id' <> ''`, issues, candidates)
	if err != nil {
		return fmt.Errorf("read the original retrospective ratings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue, writer string
		var input TaskWorkflowImport
		var steps map[string]struct {
			Attributes json.RawMessage `json:"attributes"`
			MadeBy     json.RawMessage `json:"made_by"`
			MadeAt     time.Time       `json:"made_at"`
		}
		if err := rows.Scan(&issue, &input, &writer, &steps); err != nil {
			return fmt.Errorf("read the original retrospective ratings: %w", err)
		}
		readRun := func(id string) (ReportRun, error) {
			stored, found := steps[id]
			if !found {
				return ReportRun{}, pgx.ErrNoRows
			}
			step, err := stepFrom(id, stored.Attributes, stored.MadeBy, stored.MadeAt)
			return ReportRun{Step: step, Writer: step.MadeBy.ID, Ended: step.EndedAt != nil}, err
		}
		w := workflows[issue]
		plan := ImportedPlan(issue, input.Plan)
		plan.Generation = input.Plan.Generation
		for _, retro := range input.Attempts {
			a := w.Attempt(retro.ID)
			if !ratedConvertedRetro(a, accepted) || a.PlanID != input.Plan.ID || a.Task != retro.Task || !convertedRetroImport(input.ID, retro) {
				continue
			}
			duty, source, err := importedRetroSourceFrom(readRun, writer, &plan, input.Attempts, retro, a.Report, true, false)
			if err != nil {
				return fmt.Errorf("prove the original retrospective rating of %s: %w", a.ID, err)
			}
			if source != nil {
				state := w.byAttempt[a.ID]
				state.retainedRetro = &retainedRetroDuty{generatedTask: duty, source: source.ID}
				w.byAttempt[a.ID] = state
			}
		}
	}
	return rows.Err()
}
