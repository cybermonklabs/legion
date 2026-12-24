package versions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const PlanTaskBlockType = "plan_task"

func taskIDs(markdown string) ([]string, error) {
	if !strings.Contains(markdown, PlanTaskBlockType) {
		return nil, nil
	}
	blocks, err := pmdoc.VersionSource(markdown)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, block := range blocks {
		if block.Type == PlanTaskBlockType && block.SavedID != "" {
			ids = append(ids, block.SavedID)
		}
	}
	return ids, nil
}

func continueTaskRuns(number int, ids []string, previous map[string]int) map[string]int {
	starts := make(map[string]int, len(ids))
	for _, id := range ids {
		start := previous[id]
		if start == 0 {
			start = number
		}
		starts[id] = start
	}
	return starts
}

func ReadTaskRunStarts(ctx context.Context, q Querier, artifactID string, number int) (starts map[string]int, legacy bool, err error) {
	var document bool
	err = q.QueryRow(ctx, `
		select f.task_run_starts, v.markdown is not null or f.text_form is not null
		from artifact_versions v left join public.artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = $2`, artifactID, number).Scan(&starts, &document)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return starts, document && starts == nil, err
}

func TaskRunStartsForWrite(ctx context.Context, q Querier, artifactID string, number int, markdown string, pending map[string]int) (map[string]int, error) {
	ids, err := taskIDs(markdown)
	if err != nil {
		return nil, err
	}
	if pending != nil || number == 1 || len(ids) == 0 {
		return continueTaskRuns(number, ids, pending), nil
	}
	prior, legacy, err := ReadTaskRunStarts(ctx, q, artifactID, number-1)
	if err != nil {
		return nil, err
	}
	starts := continueTaskRuns(number, ids, prior)
	if legacy {
		if err := ExtendTaskRuns(ctx, q, artifactID, number, starts); err != nil {
			return nil, err
		}
	}
	return starts, nil
}

func ExtendTaskRuns(ctx context.Context, q Querier, artifactID string, selected int, starts map[string]int) error {
	for highest, page := selected-1, 8; highest >= 1; highest, page = highest-page, page*2 {
		lowest := max(highest-page+1, 1)
		reached, err := extendTaskRunsPage(ctx, q, artifactID, lowest, highest, starts)
		if err != nil || reached != lowest {
			return err
		}
	}
	return nil
}

func extendTaskRunsPage(ctx context.Context, q Querier, artifactID string, lowest, highest int, starts map[string]int) (int, error) {
	rows, err := q.Query(ctx, `
		select number, `+TextOf("")+`, coalesce(`+SchemaVersionOf("")+`, 0) from artifact_versions
		where artifact_id = $1 and number between $2 and $3
		order by number desc
	`, artifactID, lowest, highest)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	reached := highest + 1
	for rows.Next() {
		var number, schemaVersion int
		var text *string
		if err := rows.Scan(&number, &text, &schemaVersion); err != nil {
			return 0, err
		}
		if number != reached-1 || text == nil {
			return reached, nil
		}
		if err := (Stored{Number: number, Text: *text, SchemaVersion: schemaVersion}).Admit(); err != nil {
			return 0, fmt.Errorf("admit version %d: %w", number, err)
		}
		ids, err := taskIDs(*text)
		if err != nil {
			return 0, fmt.Errorf("parse version %d: %w", number, err)
		}
		extended := false
		for _, id := range ids {
			if starts[id] == number+1 {
				starts[id] = number
				extended = true
			}
		}
		if !extended {
			return reached, nil
		}
		reached = number
	}
	return reached, rows.Err()
}

func FillArtifactTaskRunStarts(ctx context.Context, tx pgx.Tx, artifactID string) (int64, error) {
	rows, err := tx.Query(ctx, `
		select v.id, v.number, f.task_run_starts, coalesce(f.schema_version, 0),
		       case when f.task_run_starts is null then `+TextOf("v")+` end
		from artifact_versions v left join public.artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 order by v.number
		for key share of v`, artifactID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var versionIDs, values []string
	var previous map[string]int
	var before int
	for rows.Next() {
		var id string
		var number, schemaVersion int
		var starts map[string]int
		var markdown *string
		if err := rows.Scan(&id, &number, &starts, &schemaVersion, &markdown); err != nil {
			return 0, err
		}
		if number != before+1 {
			previous = nil
		}
		if markdown != nil {
			if err := (Stored{Number: number, Text: *markdown, SchemaVersion: schemaVersion}).Admit(); err != nil {
				return 0, fmt.Errorf("admit version %d: %w", number, err)
			}
			ids, err := taskIDs(*markdown)
			if err != nil {
				return 0, fmt.Errorf("parse version %d: %w", number, err)
			}
			starts = continueTaskRuns(number, ids, previous)
			encoded, err := json.Marshal(starts)
			if err != nil {
				return 0, err
			}
			versionIDs = append(versionIDs, id)
			values = append(values, string(encoded))
		}
		before, previous = number, starts
	}
	if err := rows.Err(); err != nil || len(versionIDs) == 0 {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `
		insert into public.artifact_version_forms (version_id, task_run_starts)
		select id, starts::jsonb from unnest($1::uuid[], $2::text[]) as v(id, starts)
		on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
		where artifact_version_forms.task_run_starts is null`, versionIDs, values)
	return tag.RowsAffected(), err
}
