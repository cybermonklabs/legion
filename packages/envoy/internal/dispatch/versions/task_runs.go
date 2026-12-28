package versions

import (
	"cmp"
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

func TaskRunStartsForWrite(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string, pending map[string]int) (map[string]int, error) {
	ids, err := taskIDs(markdown)
	if err != nil {
		return nil, err
	}
	if pending != nil || number == 1 || len(ids) == 0 {
		return continueTaskRuns(number, ids, pending), nil
	}
	prior, legacy, err := ReadTaskRunStarts(ctx, tx, artifactID, number-1)
	if err != nil {
		return nil, err
	}
	starts := continueTaskRuns(number, ids, prior)
	if legacy {
		if err := extendTaskRuns(ctx, tx, artifactID, number, starts); err != nil {
			return nil, err
		}
	}
	return starts, nil
}

const extendTaskRunsMaxPage = 128

func extendTaskRuns(ctx context.Context, tx pgx.Tx, artifactID string, selected int, starts map[string]int) error {
	for highest, page := selected-1, 8; highest >= 1; highest, page = highest-page, min(page*2, extendTaskRunsMaxPage) {
		lowest := max(highest-page+1, 1)
		reached, err := extendTaskRunsPage(ctx, tx, artifactID, lowest, highest, starts)
		if err != nil || reached != lowest {
			return err
		}
	}
	return nil
}

func extendTaskRunsPage(ctx context.Context, tx pgx.Tx, artifactID string, lowest, highest int, starts map[string]int) (int, error) {
	rows, err := readTaskRunStartsBatch(ctx, tx, func(q pgx.Tx, textSQL string) ([]taskRunStartsRow, error) {
		return selectExtendTaskRunsPage(ctx, q, artifactID, lowest, highest, textSQL)
	})
	if err != nil {
		return 0, err
	}
	reached := highest + 1
	for _, row := range rows {
		number := row.cursor.Number
		if number != reached-1 {
			return reached, nil
		}
		if row.stored != nil {
			for id, start := range starts {
				if start == number+1 && row.stored[id] != 0 {
					starts[id] = row.stored[id]
				}
			}
			return reached, nil
		}
		if row.readErr != nil || row.markdown == nil {
			return reached, nil
		}
		ids, err := storedTaskIDs(Stored{Number: number, Text: *row.markdown, SchemaVersion: row.schemaVersion})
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
	return reached, nil
}

func selectExtendTaskRunsPage(ctx context.Context, q pgx.Tx, artifactID string, lowest, highest int, textSQL string) ([]taskRunStartsRow, error) {
	rows, err := q.Query(ctx, `
		select v.artifact_id::text, v.number, f.task_run_starts, coalesce(f.schema_version, 0),
		       case when f.task_run_starts is null then `+textSQL+` end,
		       f.task_run_starts is null and v.markdown is null and f.text_form is not null
		from artifact_versions v left join public.artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number between $2 and $3
		order by v.number desc`, artifactID, lowest, highest)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskRunStartsRow, error) {
		var entry taskRunStartsRow
		err := row.Scan(&entry.cursor.ArtifactID, &entry.cursor.Number, &entry.stored, &entry.schemaVersion,
			&entry.markdown, &entry.needsReconstruction)
		return entry, err
	})
}

// TaskRunStartsCursor is a fill's position among stored versions in the order of their document
// and number: the last version it covered, with the run starts it carries from there.
type TaskRunStartsCursor struct {
	ArtifactID string
	Number     int
	// RecalculatedStarts is the run starts the fill carries past an unreadable version of the
	// document, or nil where it carries none; a caller that stores the position stores it too.
	RecalculatedStarts map[string]int
	starts             map[string]int
	carried            bool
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

// TaskRunStartsDocument is a document a search for plan documents has read, and whether a version
// of it holds a plan task or could not be checked for one.
type TaskRunStartsDocument struct {
	ArtifactID string
	Plan       bool
	// Searched is the number of the last version of the document the search read.
	Searched int
}

func compareTaskRunStartsDocument(document TaskRunStartsDocument, artifactID string) int {
	return strings.Compare(document.ArtifactID, artifactID)
}

const taskRunPlanHistoriesPage = 512

// FindTaskRunPlanHistories reports whether a stored version of the document artifactID holds a
// plan task or could not be checked for one.
func FindTaskRunPlanHistories(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error) {
	var documents []TaskRunStartsDocument
	after := TaskRunStartsCursor{ArtifactID: artifactID}
	for {
		var err error
		documents, after, err = FindTaskRunPlanPage(ctx, tx, documents, after, artifactID, taskRunPlanHistoriesPage)
		if err != nil || len(documents) != 0 && documents[0].Plan || after.ArtifactID == "" {
			return len(documents) != 0 && documents[0].Plan, err
		}
	}
}

// FindTaskRunPlanPage reads the next limit stored versions after the position after, of the one
// document artifactID where it is set or else of every document in the order the fill walks them,
// and appends each document it read to documents, in that order, merging the first into the last
// of documents where both are the same document. It returns them with the position of the last
// version it read: the zero position once no version follows after. A version whose text cannot
// be read is passed over.
func FindTaskRunPlanPage(ctx context.Context, tx pgx.Tx, documents []TaskRunStartsDocument, after TaskRunStartsCursor, artifactID string, limit int) ([]TaskRunStartsDocument, TaskRunStartsCursor, error) {
	if after.ArtifactID == "" {
		after.ArtifactID = "00000000-0000-0000-0000-000000000000"
	}
	rows, err := readTaskRunStartsBatch(ctx, tx, func(q pgx.Tx, textSQL string) ([]taskRunStartsRow, error) {
		return selectTaskRunPlanPage(ctx, q, after, artifactID, limit, textSQL)
	})
	if err != nil {
		return documents, TaskRunStartsCursor{}, fmt.Errorf("find plan task histories after version %d of document %s: %w", after.Number, after.ArtifactID, err)
	}
	var last TaskRunStartsCursor
	for _, row := range rows {
		last = row.cursor
		if len(documents) == 0 || documents[len(documents)-1].ArtifactID != last.ArtifactID {
			documents = append(documents, TaskRunStartsDocument{ArtifactID: last.ArtifactID})
		}
		document := &documents[len(documents)-1]
		document.Searched = last.Number
		if document.Plan || row.markdown == nil {
			continue
		}
		if found, err := HasStoredPlanTask(*row.markdown); found || err != nil {
			document.Plan = true
		}
	}
	return documents, last, nil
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

// TaskRunStartsValue is the task run starts ComputeTaskRunStarts computed for one version, which
// WriteTaskRunStarts stores.
type TaskRunStartsValue struct {
	VersionID string
	Starts    map[string]int
}

func FillTaskRunStartsBatch(ctx context.Context, tx pgx.Tx, after TaskRunStartsCursor, document TaskRunStartsDocument, passOver func(TaskRunStartsCursor, string)) (TaskRunStartsCursor, int64, error) {
	documents := []TaskRunStartsDocument{document}
	next, values, err := ComputeTaskRunStarts(ctx, tx, after, document.ArtifactID, documents, taskRunStartsBatchSize, passOver)
	if err != nil {
		return TaskRunStartsCursor{}, 0, err
	}
	written, err := WriteTaskRunStarts(ctx, tx, values)
	return next, written, err
}

// ComputeTaskRunStarts reads the next limit versions after the position after, of one document
// where artifactID is set, and computes the task run starts of each that has text and no stored
// value, writing nothing. documents, sorted by artifact ID, holds every document from after's on
// that the search for plan documents has read, at least limit+1 of them where that many follow; a
// version of a document missing from it is passed over and computes nothing. It hands each version
// whose text or tasks cannot be read to passOver with the class of the error, never the text, and
// passes it over. The cursor it returns carries the last starts it computed, so a call that goes on
// from it in the same transaction, before WriteTaskRunStarts stores the values, continues each run;
// it is the zero cursor once no version follows after.
func ComputeTaskRunStarts(ctx context.Context, tx pgx.Tx, after TaskRunStartsCursor, artifactID string, documents []TaskRunStartsDocument, limit int, passOver func(TaskRunStartsCursor, string)) (TaskRunStartsCursor, []TaskRunStartsValue, error) {
	first, _ := slices.BinarySearchFunc(documents, after.ArtifactID, compareTaskRunStartsDocument)
	pageDocuments := documents[first:min(first+limit+1, len(documents))]
	var readBodiesFor []string
	for _, document := range pageDocuments {
		if document.Plan {
			readBodiesFor = append(readBodiesFor, document.ArtifactID)
		}
	}
	rows, err := readTaskRunStartsBatch(ctx, tx, func(q pgx.Tx, textSQL string) ([]taskRunStartsRow, error) {
		return selectTaskRunStartsPage(ctx, q, after, artifactID, limit, readBodiesFor, textSQL)
	})
	if err != nil {
		return TaskRunStartsCursor{}, nil, err
	}
	var values []TaskRunStartsValue
	var last TaskRunStartsCursor
	for i, row := range rows {
		if i == 0 {
			last = after
		}
		next := row.cursor
		index, known := slices.BinarySearchFunc(pageDocuments, next.ArtifactID, compareTaskRunStartsDocument)
		plan := known && pageDocuments[index].Plan
		if !known {
			last = next
			continue
		}
		sameDocument := next.ArtifactID == last.ArtifactID
		recalculate := sameDocument && last.RecalculatedStarts != nil
		var ids []string
		if row.readErr == nil && row.markdown != nil && (plan || *row.markdown != "") {
			source := Stored{Number: next.Number, Text: *row.markdown, SchemaVersion: row.schemaVersion}
			ids, row.readErr = fillTaskIDs(source, plan)
		}
		if row.readErr != nil {
			passOver(next, cmp.Or(pmdoc.RefusalClass(row.readErr), row.readErr.Error()))
			next.RecalculatedStarts, next.carried = map[string]int{}, true
			last = next
			continue
		}
		hasText := row.markdown != nil && *row.markdown != ""
		starts := row.stored
		if recalculate || row.stored == nil && hasText {
			previous := row.predecessor
			if sameDocument && next.Number == last.Number+1 {
				switch {
				case recalculate:
					previous = last.RecalculatedStarts
				case last.carried:
					previous = last.starts
				}
			}
			starts = continueTaskRuns(next.Number, ids, previous)
		}
		if recalculate {
			next.RecalculatedStarts = starts
		}
		next.starts, next.carried = starts, true
		last = next
		if row.stored != nil || !hasText {
			continue
		}
		values = append(values, TaskRunStartsValue{VersionID: row.id, Starts: starts})
	}
	return last, values, nil
}

// WriteTaskRunStarts stores values in one statement, each only where its version still holds no
// value, and returns how many it stored.
func WriteTaskRunStarts(ctx context.Context, tx pgx.Tx, values []TaskRunStartsValue) (int64, error) {
	if len(values) == 0 {
		return 0, nil
	}
	ids := make([]string, len(values))
	encoded := make([]json.RawMessage, len(values))
	for i, value := range values {
		starts, err := json.Marshal(value.Starts)
		if err != nil {
			return 0, err
		}
		ids[i], encoded[i] = value.VersionID, starts
	}
	tag, err := tx.Exec(ctx, `
		insert into public.artifact_version_forms (version_id, task_run_starts)
		select id, starts from unnest($1::uuid[], $2::jsonb[]) as v(id, starts)
		on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
		where artifact_version_forms.task_run_starts is null`, ids, encoded)
	return tag.RowsAffected(), err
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

func readTaskRunStartsBatch(ctx context.Context, tx pgx.Tx, selectPage func(pgx.Tx, string) ([]taskRunStartsRow, error)) ([]taskRunStartsRow, error) {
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
