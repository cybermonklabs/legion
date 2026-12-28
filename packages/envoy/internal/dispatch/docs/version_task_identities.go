package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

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
func AddVersionTaskIdentities(ctx context.Context, q store.Queryer, artifactID, refKey string, selected int, blocks []model.ArtifactBlock) error {
	var savedStarts map[string]int
	loaded := selected <= 1
	for i := range blocks {
		block := &blocks[i]
		if block.Type != planTaskBlockType {
			continue
		}
		if !loaded {
			var err error
			savedStarts, err = readVersionTaskRunStarts(ctx, q, artifactID, selected, blocks)
			if err != nil {
				return fmt.Errorf("read task identities for document %s at version %d: %w", artifactID, selected, err)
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

func readVersionTaskRunStarts(ctx context.Context, q store.Queryer, artifactID string, selected int, blocks []model.ArtifactBlock) (map[string]int, error) {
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
	if saved != nil {
		valid, err := admitsTaskRuns(ctx, q, artifactID, selected, starts, saved, true)
		if err != nil || valid {
			return saved, err
		}
		// An unqualified map must not hide text the established reader
		// would need, even if the block index also covers this document.
		return starts, extendTaskRunsFromStoredVersions(ctx, q, artifactID, selected, starts)
	}
	indexed, err := extendTaskRunsFromBlockIndex(ctx, q, artifactID, selected, starts)
	if err != nil {
		return nil, err
	}
	if indexed {
		valid, err := admitsTaskRuns(ctx, q, artifactID, selected, starts, starts, false)
		if err != nil || valid {
			return starts, err
		}
		for id := range starts {
			starts[id] = selected
		}
	}
	return starts, extendTaskRunsFromStoredVersions(ctx, q, artifactID, selected, starts)
}

// admitsTaskRuns checks a candidate against the versions its runs cover.
// A historical row may have been written by a newer parser, or an older
// loader may have filled a previously absent boundary.
func admitsTaskRuns(ctx context.Context, q store.Queryer, artifactID string, selected int, requested, candidate map[string]int, verifyMaps bool) (bool, error) {
	oldest := selected
	var ids []string
	var starts []int
	if verifyMaps {
		ids = make([]string, 0, len(requested))
		starts = make([]int, 0, len(requested))
	}
	var boundaries map[int][]string
	for id := range requested {
		start := candidate[id]
		if start < 1 || start > selected {
			return false, nil
		}
		oldest = min(oldest, start)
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
	// The live writer derives the schema from the tree that produced the
	// stamped rendering. The corpus loader can store unparsed text with
	// its own schema number. Check those versions' text individually when
	// the saved maps agree. The selected version has already been parsed.
	var covered bool
	var unqualified []int
	if err := q.QueryRow(ctx, `
		select count(*) = ($3::integer - $2::integer + 1) and coalesce(bool_and(
			(v.markdown is not null or f.text_form is not null) and
			not exists (
				select from unnest($5::text[], $6::integer[]) as task(id, run_start)
				where task.run_start <= v.number
				and (f.task_run_starts -> task.id) is distinct from to_jsonb(task.run_start)
			)
		), false),
		array_agg(v.number order by v.number) filter (
			where v.number < $3 and not coalesce(
				v.renderer_version = $7 and v.document_token is not null and f.schema_version <= $4,
				false
			)
		)
		from artifact_versions v
		left join public.artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number >= $2 and v.number <= $3
	`, artifactID, oldest, selected, pmdoc.SchemaVersion(), ids, starts, pmdoc.RendererVersion).Scan(&covered, &unqualified); err != nil || !covered {
		return false, err
	}
	// Without a saved map, an unqualified stamp still needs the text walk.
	// Use that walk also when every predecessor back to version 1 needs
	// parsing. A later start has a boundary the saved map can explain.
	if len(unqualified) > 0 && (!verifyMaps || oldest == 1 && len(unqualified) == selected-oldest) {
		return false, nil
	}

	numbers := slices.AppendSeq(slices.Clone(unqualified), maps.Keys(boundaries))
	slices.Sort(numbers)
	// Bound the number of reconstructed bodies held at once.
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
			valid, err := checkTaskRunText(ctx, q, artifactID, version, requested, candidate, boundaries[number], checkRun, verifyMaps)
			if err != nil || !valid {
				return false, err
			}
		}
	}
	return true, nil
}

func checkTaskRunText(ctx context.Context, q store.Queryer, artifactID string, version versions.Stored, requested, candidate map[string]int, boundary []string, checkRun, verifyMaps bool) (bool, error) {
	if err := version.Admit(); err != nil {
		return false, nil
	}
	blocks, err := pmdoc.VersionSource(version.Text)
	if err != nil {
		if checkRun || !verifyMaps || !errors.Is(documentSchemaError(err), ErrDocOutsideSchema) {
			return false, nil
		}
		// A save reads no task from a text without plan_task and gives the version after it new
		// runs, so such a predecessor ends every run whether it holds an empty value or none.
		if !strings.Contains(version.Text, versions.PlanTaskBlockType) {
			return true, nil
		}
		// The fill can leave an unreadable predecessor without a map
		// and begin a new run on the next version. The failed parse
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

// taskOpenerFence is how many bytes of a nesting fence the read allows before a recorded text's
// type name. A plan task holds paragraphs alone, so its own fence is three colons; the slack costs
// only the bytes the read takes of each recorded text.
const taskOpenerFence = 16

// extendTaskRunsFromBlockIndex lowers each run in starts to the version it began at, read from the
// block index, and reports whether it settled every one of them. The index records a block at each
// version that changed its text and records it with no text at the version that dropped it, so the
// block an id names at a version is its latest row at or before that version (migration 0121). A
// typed block's recorded text opens with its own directive line, which names its type and its id,
// so those rows say which versions the id named a plan task. The read settles nothing unless the
// index holds every version up to the one read: a version no pass indexed records no change of its
// own, and a run that crossed it would read as unbroken. It also settles nothing where a recorded
// text opens as no plan task of that id, which the id naming a block of another type, a fence
// deeper than taskOpenerFence and a text another writer cut each make. The walk over the stored
// versions answers each of them, so this read moves nothing into starts until it has settled
// every run.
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
	opener := 0
	for _, id := range ids {
		openers[id] = planTaskBlockType + "{" + pmdoc.TypedBlockIDAttribute(id)
		opener = max(opener, taskOpenerFence+len(openers[id])+1)
	}
	rows, err := q.Query(ctx, `
		select block_id, version, left(text, $4) from document_block_texts
		where artifact_id = $1 and block_id = any($2) and version <= $3
		order by block_id, version
	`, artifactID, ids, selected, opener)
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
func extendTaskRunsFromStoredVersions(ctx context.Context, q store.Queryer, artifactID string, selected int, starts map[string]int) error {
	for highest, page := selected-1, firstHistoryPage; highest >= 1; highest, page = highest-page, page*2 {
		lowest := max(highest-page+1, 1)
		reached, err := extendTaskRunsFromPage(ctx, q, artifactID, lowest, highest, starts)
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
// stored version is (versions.Stored.Admit).
func extendTaskRunsFromPage(ctx context.Context, q store.Queryer, artifactID string, lowest, highest int, starts map[string]int) (int, error) {
	rows, err := q.Query(ctx, `
		select number, `+versions.TextOf("")+`, coalesce(`+versions.SchemaVersionOf("")+`, 0) from artifact_versions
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
		if err := (versions.Stored{Number: number, Text: *text, SchemaVersion: schemaVersion}).Admit(); err != nil {
			return 0, fmt.Errorf("admit version %d: %w", number, documentSchemaError(err))
		}
		stored, err := pmdoc.VersionSource(*text)
		if err != nil {
			return 0, fmt.Errorf("parse version %d: %w", number, documentSchemaError(err))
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
