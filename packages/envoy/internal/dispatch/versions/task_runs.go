package versions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const PlanTaskBlockType = "plan_task"

func taskIDs(markdown string) ([]string, error) {
	if !strings.Contains(markdown, PlanTaskBlockType) {
		return nil, nil
	}
	return parseTaskIDs(markdown)
}

func parseTaskIDs(markdown string) ([]string, error) {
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

func storedTaskIDs(version Stored) ([]string, error) {
	if err := version.Admit(); err != nil {
		return nil, err
	}
	return taskIDs(version.Text)
}

func HasStoredPlanTask(markdown string) (bool, error) {
	if !strings.Contains(markdown, ":::"+PlanTaskBlockType) {
		return false, nil
	}
	return pmdoc.StoredVersionHasTypedBlock(markdown, PlanTaskBlockType)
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

func TaskRunStarts(number int, markdown string, previous map[string]int) (map[string]int, error) {
	ids, err := taskIDs(markdown)
	if err != nil {
		return nil, err
	}
	return continueTaskRuns(number, ids, previous), nil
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
		if err := extendTaskRuns(ctx, q, artifactID, number, starts); err != nil {
			return nil, err
		}
	}
	return starts, nil
}

func extendTaskRuns(ctx context.Context, q Querier, artifactID string, selected int, starts map[string]int) error {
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
		select v.number, f.task_run_starts, coalesce(f.schema_version, 0),
		       case when f.task_run_starts is null then `+TextOf("v")+` end
		from artifact_versions v left join public.artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number between $2 and $3
		order by v.number desc
	`, artifactID, lowest, highest)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	reached := highest + 1
	for rows.Next() {
		var number, schemaVersion int
		var text *string
		var stored map[string]int
		if err := rows.Scan(&number, &stored, &schemaVersion, &text); err != nil {
			return 0, err
		}
		if number != reached-1 {
			return reached, nil
		}
		if stored != nil {
			for id, start := range starts {
				if start == number+1 && stored[id] != 0 {
					starts[id] = stored[id]
				}
			}
			return reached, nil
		}
		if text == nil {
			return reached, nil
		}
		ids, err := storedTaskIDs(Stored{Number: number, Text: *text, SchemaVersion: schemaVersion})
		if err != nil {
			return reached, nil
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

type TaskRunStartsCursor struct {
	ArtifactID         string
	Number             int
	recalculatedStarts map[string]int
}

// Recalculated is the run starts the cursor carries past an unreadable version of its document, or
// nil where it carries none: a caller that stores the cursor stores this beside its position.
func (c TaskRunStartsCursor) Recalculated() map[string]int { return c.recalculatedStarts }

// ResumeTaskRunStarts is the cursor at version number of artifactID that carries recalculated, as
// Recalculated returned it from the cursor a caller stored.
func ResumeTaskRunStarts(artifactID string, number int, recalculated map[string]int) TaskRunStartsCursor {
	return TaskRunStartsCursor{ArtifactID: artifactID, Number: number, recalculatedStarts: recalculated}
}

type taskRunStartsRow struct {
	cursor              TaskRunStartsCursor
	id                  string
	schemaVersion       int
	markdown            *string
	stored, predecessor map[string]int
	needsReconstruction bool
	readErr             error
}

const taskRunPlanHistoriesPage = 512

func FindTaskRunPlanHistories(ctx context.Context, tx pgx.Tx, artifactID string, tolerateUnreadable bool) ([]string, error) {
	plans := []string{}
	after := TaskRunStartsCursor{ArtifactID: artifactID}
	for {
		var lastPlan string
		if len(plans) != 0 {
			lastPlan = plans[len(plans)-1]
		}
		found, last, err := findTaskRunPlans(ctx, tx, after, artifactID, taskRunPlanHistoriesPage, tolerateUnreadable, lastPlan)
		if err != nil {
			return nil, err
		}
		plans = append(plans, found...)
		if last.ArtifactID == "" || artifactID != "" && len(plans) != 0 {
			return plans, nil
		}
		after = last
	}
}

// FindTaskRunPlanPage reads the next limit stored versions after the position after, over every
// document in the order the fill walks them, and returns the documents among them that hold a plan
// task, or whose text could not be checked, with the position of the last version it read: the
// zero position once no version follows after. A version whose text cannot be read is passed over.
func FindTaskRunPlanPage(ctx context.Context, tx pgx.Tx, after TaskRunStartsCursor, limit int) ([]string, TaskRunStartsCursor, error) {
	return findTaskRunPlans(ctx, tx, after, "", limit, true, "")
}

func findTaskRunPlans(ctx context.Context, tx pgx.Tx, after TaskRunStartsCursor, artifactID string, limit int, tolerateUnreadable bool, lastPlan string) ([]string, TaskRunStartsCursor, error) {
	if after.ArtifactID == "" {
		after.ArtifactID = "00000000-0000-0000-0000-000000000000"
	}
	rows, err := readTaskRunStartsBatch(ctx, tx, tolerateUnreadable, func(q pgx.Tx, textSQL string) ([]taskRunStartsRow, error) {
		return selectTaskRunPlanPage(ctx, q, after, artifactID, limit, textSQL)
	})
	if err != nil {
		return nil, TaskRunStartsCursor{}, fmt.Errorf("find plan task histories after version %d of document %s: %w", after.Number, after.ArtifactID, err)
	}
	var plans []string
	var last TaskRunStartsCursor
	for _, row := range rows {
		last = row.cursor
		if row.markdown == nil || last.ArtifactID == lastPlan {
			continue
		}
		if found, err := HasStoredPlanTask(*row.markdown); found || err != nil {
			plans = append(plans, last.ArtifactID)
			lastPlan = last.ArtifactID
		}
	}
	return plans, last, nil
}

func selectTaskRunPlanPage(ctx context.Context, tx pgx.Tx, after TaskRunStartsCursor, artifactID string, limit int, textSQL string) ([]taskRunStartsRow, error) {
	args := []any{after.ArtifactID, after.Number, ":::" + PlanTaskBlockType, limit}
	page := `
		with page as materialized (
			select id, artifact_id, number, markdown
			from artifact_versions where (artifact_id, number) > ($1::uuid, $2)`
	if artifactID != "" {
		page += ` and artifact_id = $5::uuid`
		args = append(args, artifactID)
	}
	rows, err := tx.Query(ctx, page+`
			order by artifact_id, number limit $4
		), bodies as materialized (
			select v.artifact_id, v.number,
			       case when a.kind = 'doc' and (v.markdown is not null or f.text_form is not null)
			            then `+textSQL+` end as markdown,
			       coalesce(a.kind = 'doc' and v.markdown is null and f.text_form is not null, false) as compressed
			from page v left join artifacts a on a.id = v.artifact_id
			left join public.artifact_version_forms f on f.version_id = v.id
		)
		select artifact_id::text, number, case when strpos(markdown, $3) > 0 then markdown end, compressed
		from bodies order by bodies.artifact_id, number`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskRunStartsRow, error) {
		var entry taskRunStartsRow
		err := row.Scan(&entry.cursor.ArtifactID, &entry.cursor.Number, &entry.markdown, &entry.needsReconstruction)
		return entry, err
	})
}

const taskRunStartsBatchSize = 128

func FillTaskRunStartsBatch(ctx context.Context, tx pgx.Tx, after TaskRunStartsCursor, artifactID string, plans []string, deferUnreadable func(TaskRunStartsCursor, error)) (TaskRunStartsCursor, int64, error) {
	return FillTaskRunStartsRows(ctx, tx, after, artifactID, plans, taskRunStartsBatchSize, deferUnreadable)
}

// FillTaskRunStartsRows is FillTaskRunStartsBatch over at most limit versions, so that a caller
// bounded by time can read one batch in parts and stop between them.
func FillTaskRunStartsRows(ctx context.Context, tx pgx.Tx, after TaskRunStartsCursor, artifactID string, plans []string, limit int, deferUnreadable func(TaskRunStartsCursor, error)) (TaskRunStartsCursor, int64, error) {
	first, _ := slices.BinarySearch(plans, after.ArtifactID)
	pagePlans := plans[first:min(first+limit+1, len(plans))]
	rows, err := readTaskRunStartsBatch(ctx, tx, deferUnreadable != nil, func(q pgx.Tx, textSQL string) ([]taskRunStartsRow, error) {
		return selectTaskRunStartsPage(ctx, q, after, artifactID, limit, pagePlans, textSQL)
	})
	if err != nil {
		return TaskRunStartsCursor{}, 0, err
	}
	var versionIDs []string
	var values []json.RawMessage
	var last TaskRunStartsCursor
	var lastStarts map[string]int
	for i, row := range rows {
		if i == 0 {
			last = after
		}
		next := row.cursor
		sameDocument := next.ArtifactID == last.ArtifactID
		recalculate := sameDocument && last.recalculatedStarts != nil
		var ids []string
		_, plan := slices.BinarySearch(pagePlans, next.ArtifactID)
		if row.readErr == nil && row.markdown != nil && (plan || *row.markdown != "") {
			source := Stored{Number: next.Number, Text: *row.markdown, SchemaVersion: row.schemaVersion}
			ids, row.readErr = fillTaskIDs(source, plan)
		}
		if row.readErr != nil {
			if deferUnreadable == nil {
				return TaskRunStartsCursor{}, 0, fmt.Errorf("read plan tasks from version %d of %s: %w", next.Number, next.ArtifactID, row.readErr)
			}
			deferUnreadable(next, row.readErr)
			next.recalculatedStarts = map[string]int{}
			last, lastStarts = next, nil
			continue
		}
		hasText := row.markdown != nil && *row.markdown != ""
		starts := row.stored
		if recalculate || row.stored == nil && hasText {
			previous := row.predecessor
			if sameDocument && next.Number == last.Number+1 {
				switch {
				case recalculate:
					previous = last.recalculatedStarts
				case i > 0:
					previous = lastStarts
				}
			}
			starts = continueTaskRuns(next.Number, ids, previous)
		}
		if recalculate {
			next.recalculatedStarts = starts
		}
		last, lastStarts = next, starts
		if row.stored != nil || !hasText {
			continue
		}
		encoded, err := json.Marshal(starts)
		if err != nil {
			return TaskRunStartsCursor{}, 0, err
		}
		versionIDs = append(versionIDs, row.id)
		values = append(values, encoded)
	}
	if len(versionIDs) == 0 {
		return last, 0, nil
	}
	tag, err := tx.Exec(ctx, `
		insert into public.artifact_version_forms (version_id, task_run_starts)
		select id, starts from unnest($1::uuid[], $2::jsonb[]) as v(id, starts)
		on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
		where artifact_version_forms.task_run_starts is null`, versionIDs, values)
	return last, tag.RowsAffected(), err
}

func fillTaskIDs(version Stored, plan bool) ([]string, error) {
	if err := version.Admit(); err != nil {
		return nil, err
	}
	if !plan {
		hasTask, err := HasStoredPlanTask(version.Text)
		if err != nil || !hasTask {
			return nil, err
		}
	}
	return parseTaskIDs(version.Text)
}

func readTaskRunStartsBatch(ctx context.Context, tx pgx.Tx, tolerateUnreadable bool, selectPage func(pgx.Tx, string) ([]taskRunStartsRow, error)) ([]taskRunStartsRow, error) {
	if !tolerateUnreadable {
		return selectPage(tx, TextOf("v"))
	}
	var rows []taskRunStartsRow
	err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		var err error
		rows, err = selectPage(savepoint, TextOf("v"))
		return err
	})
	if !unreadableVersionText(err) {
		return rows, err
	}
	rows, err = selectPage(tx, "v.markdown")
	if err != nil {
		return nil, err
	}
	for i := range rows {
		row := &rows[i]
		if !row.needsReconstruction {
			continue
		}
		err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
			return savepoint.QueryRow(ctx, `select artifact_version_text($1::uuid, $2::integer)`,
				row.cursor.ArtifactID, row.cursor.Number).Scan(&row.markdown)
		})
		if err != nil && !unreadableVersionText(err) {
			return nil, err
		}
		row.readErr = err
	}
	return rows, nil
}

func unreadableVersionText(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "XX001" || pgErr.Code == "22021")
}

func selectTaskRunStartsPage(ctx context.Context, tx pgx.Tx, after TaskRunStartsCursor, artifactID string, limit int, readBodiesFor []string, textSQL string) ([]taskRunStartsRow, error) {
	if after.ArtifactID == "" {
		after.ArtifactID = artifactID
		if after.ArtifactID == "" {
			after.ArtifactID = "00000000-0000-0000-0000-000000000000"
		}
	}
	if artifactID != "" {
		readBodiesFor = []string{artifactID}
	}
	page := `
		with page as materialized (
			select v.id, v.artifact_id, v.number, v.markdown
			from artifact_versions v where (v.artifact_id, v.number) > ($1::uuid, $2)`
	args := []any{after.ArtifactID, after.Number, limit, readBodiesFor}
	if artifactID != "" {
		page += ` and v.artifact_id = $5`
		args = append(args, artifactID)
	}
	statement := page + `
			order by v.artifact_id, v.number limit $3
		)
		select v.artifact_id::text, v.number, v.id::text, coalesce(f.schema_version, 0),
		       case when read_body and (v.markdown is not null or f.text_form is not null)
		            then ` + textSQL + ` end,
		       read_body and v.markdown is null and f.text_form is not null,
		       case when v.markdown is not null or f.text_form is not null then f.task_run_starts end,
		       case when v.artifact_id = $1 and v.number = $2 + 1 then (
		           select pf.task_run_starts from artifact_versions p
		           join public.artifact_version_forms pf on pf.version_id = p.id
		           where p.artifact_id = $1 and p.number = $2
		       ) end
		from page v left join lateral (
			select schema_version, text_form, task_run_starts from public.artifact_version_forms
			where version_id = v.id limit 1
		) f on true
		cross join lateral (
			select f.task_run_starts is null or coalesce(v.artifact_id = any($4::uuid[]), false) as read_body
		) text_selection
		order by v.artifact_id, v.number`
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskRunStartsRow, error) {
		var entry taskRunStartsRow
		err := row.Scan(&entry.cursor.ArtifactID, &entry.cursor.Number, &entry.id, &entry.schemaVersion,
			&entry.markdown, &entry.needsReconstruction, &entry.stored, &entry.predecessor)
		return entry, err
	})
}
