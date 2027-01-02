package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const planTaskBlockType = "plan_task"

// AddVersionTaskIdentities sets BlockID on the plan tasks listed by VersionBlocks for selected.
// The graph address may be reused after removal, so an identity also needs the first version of
// this uninterrupted run.
// q is the read snapshot that supplied the requested version's blocks.
func AddVersionTaskIdentities(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID, refKey string, selected int, blocks []model.ArtifactBlock) error {
	var savedStarts map[string]int
	loaded := selected <= 1
	for i := range blocks {
		block := &blocks[i]
		if block.Type != planTaskBlockType {
			continue
		}
		if !loaded {
			var err error
			savedStarts, err = readVersionTaskRunStarts(ctx, q, codec, artifactID, selected, blocks)
			if err != nil {
				return fmt.Errorf("read task identities for document %s at version %d: %w", artifactID, selected, NoAnswer(artifactID, err))
			}
			loaded = true
		}
		start := savedStarts[block.ID]
		if start == 0 {
			start = selected
		}
		block.BlockID = refs.BlockAddress(refKey, block.ID) + "@" + strconv.Itoa(start)
	}
	return nil
}

func readVersionTaskRunStarts(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string, selected int, blocks []model.ArtifactBlock) (map[string]int, error) {
	saved, _, err := versions.ReadTaskRunStarts(ctx, q, artifactID, selected)
	if err != nil {
		return nil, err
	}
	starts := make(map[string]int)
	for _, block := range blocks {
		if block.Type == planTaskBlockType {
			starts[block.ID] = selected
		}
	}
	indexed := maps.Clone(starts)
	whole, err := extendTaskRunsFromBlockIndex(ctx, q, artifactID, selected, indexed)
	if err != nil {
		return nil, err
	}
	candidate := saved
	switch {
	case !whole:
		indexed = nil
	case saved == nil:
		candidate = indexed
	}
	if candidate != nil {
		valid, err := admitsTaskRuns(ctx, q, codec, artifactID, selected, starts, candidate, indexed, saved != nil)
		if err != nil || valid {
			return candidate, err
		}
	}
	return starts, extendTaskRunsFromStoredVersions(ctx, q, codec, artifactID, selected, starts)
}

func admitsTaskRuns(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string, selected int, requested, candidate, indexed map[string]int, verifyMaps bool) (bool, error) {
	confirmed := verifyMaps && indexed != nil
	oldest := selected
	var ids []string
	var starts []int
	if verifyMaps {
		ids = make([]string, 0, len(requested))
		starts = make([]int, 0, len(requested))
	}
	var disputed []int
	var boundaries map[int][]string
	for id := range requested {
		start := candidate[id]
		if start < 1 || start > selected {
			return false, nil
		}
		oldest = min(oldest, start)
		if indexed != nil && indexed[id] != start {
			confirmed = false
			disputed = append(disputed, max(indexed[id], start)-1)
		}
		if verifyMaps {
			ids = append(ids, id)
			starts = append(starts, start)
		}
		if start > 1 {
			if boundaries == nil {
				boundaries = make(map[int][]string)
			}
			boundaries[start-1] = append(boundaries[start-1], id)
		}
	}
	var covered bool
	var unstamped, unread []int
	if err := q.QueryRow(ctx, `
		with task as materialized (
			select id, run_start from unnest($5::text[], $6::integer[]) as task(id, run_start)
		), held as materialized (
			select since.run_start as since,
				(select jsonb_object_agg(task.id, task.run_start) from task where task.run_start <= since.run_start) as starts
			from (select distinct run_start from task) as since
		)
		select count(*) filter (where v.number >= $2) = ($3::integer - $2::integer + 1) and coalesce(bool_and(
			(v.markdown is not null or f.text_form is not null) and
			coalesce(f.task_run_starts @> expected.starts, expected.starts is null)
		) filter (where v.number >= $2), false),
		array_agg(v.number) filter (
			where v.number >= $2 and v.number < $3 and (
				v.renderer_version is null or v.document_token is null or f.schema_version > $4
			)
		),
		array_agg(v.number) filter (
			where v.number < $3 and (f.schema_version > $4 or exists (
				select from task
				where task.run_start = v.number + 1
				and (jsonb_typeof(f.task_run_starts) is distinct from 'object' or f.task_run_starts ? task.id)
			))
		)
		from artifact_versions v
		left join public.artifact_version_forms f on f.version_id = v.id
		left join lateral (
			select held.starts from held where held.since <= v.number order by held.since desc limit 1
		) as expected on true
		where v.artifact_id = $1 and v.number >= $2::integer - 1 and v.number <= $3
	`, artifactID, oldest, selected, pmdoc.SchemaVersion(), ids, starts).Scan(&covered, &unstamped, &unread); err != nil || !covered {
		return false, err
	}
	numbers := unread
	if !confirmed {
		if oldest == 1 && len(unstamped) > 0 && len(unstamped) == selected-oldest {
			return false, nil
		}
		numbers = slices.AppendSeq(slices.Concat(unstamped, disputed), maps.Keys(boundaries))
	}
	slices.Sort(numbers)
	for batch := range slices.Chunk(slices.Compact(numbers), firstHistoryPage) {
		history, err := versions.Texts(ctx, q, artifactID, batch)
		if err != nil {
			return false, err
		}
		for _, number := range batch {
			checkRun := number >= oldest
			version, found := history[number]
			if !found || version.File {
				if checkRun {
					return false, nil
				}
				continue
			}
			valid, err := checkTaskRunText(ctx, q, codec, artifactID, version, requested, candidate, boundaries[number], checkRun, verifyMaps)
			if err != nil || !valid {
				return false, err
			}
		}
	}
	return true, nil
}

func checkTaskRunText(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string, version versions.Stored, requested, candidate map[string]int, boundary []string, checkRun, verifyMaps bool) (bool, error) {
	if err := version.AdmitWith(ctx, codec); err != nil {
		return false, doctext.Unanswered(ctx, err)
	}
	blocks, err := doctext.ReadSource(ctx, codec, version.Text)
	if failed := doctext.Unanswered(ctx, err); failed != nil {
		return false, failed
	}
	if err != nil {
		if checkRun || !verifyMaps || !errors.Is(documentSchemaError(err), ErrDocOutsideSchema) {
			return false, nil
		}
		if !strings.Contains(version.Text, versions.PlanTaskBlockType) {
			return true, nil
		}
		// The fill of an earlier release left an unreadable predecessor without
		// a map and began a new run on the next version. The failed parse
		// establishes unreadability and the absent map permits a restart.
		var mapless bool
		err := q.QueryRow(ctx, `
			select f.task_run_starts is null
			from artifact_versions v
			left join public.artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = $1 and v.number = $2
		`, artifactID, version.Number).Scan(&mapless)
		return mapless, err
	}

	tasks := make(map[string]struct{})
	for _, block := range blocks {
		if block.Type == planTaskBlockType {
			tasks[block.SavedID] = struct{}{}
		}
	}
	for _, id := range boundary {
		if _, exists := tasks[id]; exists {
			return false, nil
		}
	}
	if checkRun {
		for id := range requested {
			if _, exists := tasks[id]; !exists && candidate[id] <= version.Number {
				return false, nil
			}
		}
	}
	return true, nil
}

// extendTaskRunsFromBlockIndex lowers each run in starts to the version it began at, read from the
// block index, and reports whether it settled every one of them. The index records a block at each
// version that changed its text and records it with no text at the version that dropped it, so the
// block an id names at a version is its latest row at or before that version (migration 0121). A
// typed block's recorded text opens with its own directive line, which names its type and its id,
// so those rows say which versions the id named a plan task. The read settles nothing unless the
// index holds every version up to the one read: a version no pass indexed records no change of its
// own, and a run that crossed it would read as unbroken. It also settles nothing where a recorded
// text opens as no plan task of that id, which the id naming a block of another type, a fence
// so long that the history's opening cuts the id off and a text another writer cut each make. The
// walk over the stored versions answers each of them, so this read moves nothing into starts until
// it has settled every run.
func extendTaskRunsFromBlockIndex(ctx context.Context, q store.Queryer, artifactID string, selected int, starts map[string]int) (bool, error) {
	var indexed int
	if err := q.QueryRow(ctx, `
		select count(*) from document_indexed_versions where artifact_id = $1 and version between 1 and $2
	`, artifactID, selected).Scan(&indexed); err != nil {
		return false, err
	}
	if indexed != selected {
		return false, nil
	}
	ids := slices.Sorted(maps.Keys(starts))
	openers := make(map[string]string, len(ids))
	for _, id := range ids {
		openers[id] = planTaskBlockType + "{" + pmdoc.TypedBlockIDAttribute(id)
	}
	rows, err := q.Query(ctx, `
		select block_id, version, opening from document_block_history
		where artifact_id = $1 and block_id = any($2) and version <= $3
		order by block_id, version
	`, artifactID, ids, selected)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	runs := make(map[string]int, len(starts))
	for rows.Next() {
		var id string
		var number int
		var head *string
		if err := rows.Scan(&id, &number, &head); err != nil {
			return false, err
		}
		switch {
		case head == nil:
			delete(runs, id)
		case !opensPlanTask(*head, openers[id]):
			return false, nil
		default:
			if _, running := runs[id]; !running {
				runs[id] = number
			}
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, id := range ids {
		if _, running := runs[id]; !running {
			return false, nil
		}
	}
	for id, run := range runs {
		starts[id] = run
	}
	return true, nil
}

// opensPlanTask reports whether head, the opening bytes of a block's recorded text, is a directive
// line that opens with opener, under a fence of at least three colons.
func opensPlanTask(head, opener string) bool {
	named := strings.TrimLeft(head, ":")
	if len(head)-len(named) < 3 {
		return false
	}
	rest, opens := strings.CutPrefix(named, opener)
	return opens && (strings.HasPrefix(rest, "}") || strings.HasPrefix(rest, " "))
}

// firstHistoryPage is how many earlier versions the walk reads first; each later page is twice the
// one before. The driver receives every row a statement selects even after the walk stops, so a
// task that began recently reads one page, and a long run reads about twice the text it needs.
const firstHistoryPage = 8

// The block index can omit intermediate versions. Read consecutive stored versions to detect
// when a slug was absent or named a block of a different type.
func extendTaskRunsFromStoredVersions(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string, selected int, starts map[string]int) error {
	for highest, page := selected-1, firstHistoryPage; highest >= 1; highest, page = highest-page, page*2 {
		lowest := max(highest-page+1, 1)
		reached, err := extendTaskRunsFromPage(ctx, q, codec, artifactID, lowest, highest, starts)
		if err != nil || reached != lowest {
			return err
		}
	}
	return nil
}

// extendTaskRunsFromPage walks versions highest down to lowest and answers the last version that
// extended a task's run, lowest when every version of the page did. A version's text is read
// through the versions accessor, since an earlier version may be stored as a delta of the one after
// it, and it is admitted by the schema version it declares before it is parsed, as every read of a
// stored version is (versions.Stored.AdmitWith).
func extendTaskRunsFromPage(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string, lowest, highest int, starts map[string]int) (int, error) {
	rows, err := storedPlanVersionPage(ctx, q, artifactID, lowest, highest)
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
		stored, err := planTaskVersionSource(ctx, codec, versions.Stored{Number: number, Text: *text, SchemaVersion: schemaVersion})
		if err != nil {
			return 0, err
		}
		extended := false
		for _, block := range stored {
			if block.Type == planTaskBlockType && starts[block.SavedID] == number+1 {
				starts[block.SavedID] = number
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

func storedPlanVersionPage(ctx context.Context, q store.Queryer, artifactID string, lowest, highest int) (pgx.Rows, error) {
	return q.Query(ctx, `
		select number, `+versions.TextOf("")+`, coalesce(`+versions.SchemaVersionOf("")+`, 0) from artifact_versions
		where artifact_id = $1 and number between $2 and $3
		order by number desc
	`, artifactID, lowest, highest)
}

// UnmarkedPlanTaskIDs returns candidate slugs that never named a plan task between the
// selection and the newest document. For a plan without a chosen version, use the newest
// revision that existed when it was selected. The caller has already checked the newest text.
func UnmarkedPlanTaskIDs(ctx context.Context, tx pgx.Tx, codec doctext.Codec, artifactID string, selectedVersion int, selectedAt time.Time, candidates map[string]bool) (map[string]bool, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	var newest, first int
	if err := tx.QueryRow(ctx, `
		select coalesce((select number from artifact_versions where artifact_id = $1 order by number desc limit 1), 0),
			coalesce(nullif($2::int, 0), (select number from artifact_versions
				where artifact_id = $1 and created_at <= $3 order by number desc limit 1), 1)
	`, artifactID, selectedVersion, selectedAt).Scan(&newest, &first); err != nil {
		return nil, err
	}

	unmarked := maps.Clone(candidates)
	for highest, page := newest-1, firstHistoryPage; highest >= first && len(unmarked) != 0; highest, page = highest-page, page*2 {
		lowest := max(highest-page+1, first)
		version, err := removeMarkedPlanTaskIDs(ctx, tx, codec, artifactID, lowest, highest, unmarked)
		if err != nil {
			if version == 0 || doctext.Unanswered(ctx, err) != nil {
				return nil, NoAnswer(artifactID, err)
			}
			slog.WarnContext(ctx, "dispatch: unreadable earlier plan version in timeline", "artifact", artifactID, "version", version, "error", err)
			return nil, nil
		}
	}
	return unmarked, nil
}

func removeMarkedPlanTaskIDs(ctx context.Context, tx pgx.Tx, codec doctext.Codec, artifactID string, lowest, highest int, unmarked map[string]bool) (int, error) {
	var unreadable int
	err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		rows, err := storedPlanVersionPage(ctx, savepoint, artifactID, lowest, highest)
		if err != nil {
			return err
		}
		defer rows.Close()
		for len(unmarked) != 0 && rows.Next() {
			var stored versions.Stored
			var markdown *string
			if err := rows.Scan(&stored.Number, &markdown, &stored.SchemaVersion); err != nil {
				return err
			}
			if markdown == nil {
				continue
			}
			stored.Text = *markdown
			source, err := planTaskVersionSource(ctx, codec, stored)
			if err != nil {
				unreadable = stored.Number
				return err
			}
			for _, block := range source {
				if block.Type == planTaskBlockType {
					delete(unmarked, block.SavedID)
				}
			}
		}
		rows.Close()
		return rows.Err()
	})
	if !store.ReadSQLState(err).Is(pgerrcode.DataCorrupted, pgerrcode.CharacterNotInRepertoire) {
		return unreadable, err
	}
	for number := highest; number >= lowest; number-- {
		probeErr := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
			_, err := versions.Text(ctx, savepoint, artifactID, number)
			return err
		})
		if store.ReadSQLState(probeErr).Is(pgerrcode.DataCorrupted, pgerrcode.CharacterNotInRepertoire) {
			return number, probeErr
		}
		if probeErr != nil && !errors.Is(probeErr, pgx.ErrNoRows) {
			return 0, probeErr
		}
	}
	return 0, err
}

func planTaskVersionSource(ctx context.Context, codec doctext.Codec, stored versions.Stored) ([]pmdoc.SourceBlock, error) {
	if err := stored.AdmitWith(ctx, codec); err != nil {
		return nil, fmt.Errorf("admit version %d: %w", stored.Number, documentSchemaError(err))
	}
	source, err := doctext.ReadSource(ctx, codec, stored.Text)
	if err != nil {
		return nil, fmt.Errorf("parse version %d: %w", stored.Number, documentSchemaError(err))
	}
	return source, nil
}
