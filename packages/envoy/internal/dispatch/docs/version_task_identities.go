package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const planTaskBlockType = "plan_task"

// TaskStartsStore is the pool a read of task identities runs on: it reads a document's versions,
// and it stores the run starts it computes from them (artifact_version_task_starts).
type TaskStartsStore interface {
	store.Queryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// taskStarts maps each plan task id of one version to the first version of the task's
// uninterrupted run up to that version, as a row of artifact_version_task_starts holds it.
type taskStarts map[string]int

// AddVersionTaskIdentities sets BlockID on the plan tasks listed by VersionBlocks for selected.
// The graph address may be reused after removal, so an identity also needs the first version of
// this uninterrupted run. A task's run goes on from the version numbered one below when that
// version holds a plan task of the same id, and then starts where that version's run started. A
// version that is missing, holds no text, or holds no plan task of that id (none at all, or a
// block of another type under it) ends the run. So the identities follow from the starts of the
// version below selected (versionTaskStarts).
func AddVersionTaskIdentities(ctx context.Context, q TaskStartsStore, artifactID, refKey string, selected int, blocks []model.ArtifactBlock) error {
	tasks := map[string]bool{}
	for _, block := range blocks {
		if block.Type == planTaskBlockType {
			tasks[block.ID] = true
		}
	}
	if len(tasks) == 0 {
		return nil
	}
	var below taskStarts
	if selected > 1 {
		var err error
		if below, err = versionTaskStarts(ctx, q, artifactID, selected-1, tasks); err != nil {
			return fmt.Errorf("read task identities for document %s at version %d: %w", artifactID, selected, err)
		}
	}
	for i := range blocks {
		if block := &blocks[i]; block.Type == planTaskBlockType {
			start, held := below[block.ID]
			if !held {
				start = selected
			}
			block.BlockID = refs.BlockAddress(refKey, block.ID) + "@" + strconv.Itoa(start)
		}
	}
	return nil
}

// firstHistoryPage is how many versions the walk reads first; each later page is twice the one
// before. The driver receives every row a statement selects even after the walk stops, so a task
// that began recently reads one page, and a long run reads about twice the text it needs.
const firstHistoryPage = 8

// taskStartsParsers is how many versions of a page the walk parses at once: half the server's
// processors, so a walk down a long history leaves the other half to other requests. The parse is
// the walk's cost: a version near 288 of the plan INFRA-9925 timed holds about 720 KB and parses in
// about 60 ms on one processor, so its 287 earlier versions take about 17 s one after another.
var taskStartsParsers = max(1, runtime.GOMAXPROCS(0)/2)

// versionTaskStarts answers the starts that the version numbered number gives tasks, those of its
// plan tasks that tasks names: nil where the document has no such version, and none where it holds
// no text. At the present it answers them from what an earlier read stored for that version
// (artifact_version_task_starts); otherwise it walks down from number, newest first, while a run of
// one of those tasks goes on, and stops at the newest version below whose starts are stored, whose
// starts carry on every run that reaches it. The walk follows the runs of tasks alone, as the walk
// before stored starts did, so a run of a task the read does not ask for, and the history it alone
// reaches, never stops the read. It parses a version only when a run reaches the page that holds it,
// and answers a version's parse error only when a run reaches that version.
//
// Where every plan task of number is one of tasks, which is so unless the version read dropped a
// task, the walk has followed all of number's runs, and it stores number's starts, so a read of a
// later version walks down only to number (INFRA-9925). Otherwise it stores nothing: starts that
// leave out a task of the version would read, to a later walk, as that task's absence. Two reads at
// once may walk the same versions; they store the same starts.
//
// At a cut the walk reads and stores no starts. A cut shows the versions created by then, and a
// version's number need not follow its creation time (docs' version write numbers it under the
// owner's lock, after its transaction began), so a cut can hide a version below one it shows; starts
// stored at the present read through that hidden version, while the walk at the cut ends the run
// there, as a missing version does.
func versionTaskStarts(ctx context.Context, q TaskStartsStore, artifactID string, number int, tasks map[string]bool) (taskStarts, error) {
	_, atCut := asof.CutFrom(ctx)
	floor, floorStarts := 0, taskStarts(nil)
	if !atCut {
		var err error
		if floor, floorStarts, err = storedTaskStarts(ctx, q, artifactID, number); err != nil {
			return nil, err
		}
		if floor == number {
			return floorStarts, nil
		}
	}
	var starts taskStarts
	var id string
	complete := true
	reached, ended := number+1, false
	for highest, page := number, firstHistoryPage; !ended && highest > floor; page *= 2 {
		lowest := max(highest-page+1, floor+1)
		texts, err := readVersionTexts(ctx, q, artifactID, lowest, highest)
		if err != nil {
			return nil, err
		}
		parsed := planTaskIDsOf(ctx, texts)
		for i, version := range texts {
			if version.number != reached-1 {
				ended = true
				break
			}
			if parsed[i].err != nil {
				return nil, parsed[i].err
			}
			reached = version.number
			if starts == nil {
				id, starts = version.id, make(taskStarts, len(parsed[i].ids))
				for _, task := range parsed[i].ids {
					if tasks[task] {
						starts[task] = number
					} else {
						complete = false
					}
				}
				if len(starts) == 0 {
					ended = true
					break
				}
				continue
			}
			extended := false
			for _, task := range parsed[i].ids {
				if starts[task] == version.number+1 {
					starts[task] = version.number
					extended = true
				}
			}
			if !extended {
				ended = true
				break
			}
		}
		if reached != lowest || len(starts) == 0 {
			ended = true
		}
		highest = lowest - 1
	}
	if starts == nil {
		return nil, nil
	}
	if !ended && reached == floor+1 {
		for task, start := range starts {
			if carried, held := floorStarts[task]; held && start == reached {
				starts[task] = carried
			}
		}
	}
	if atCut || !complete {
		return starts, nil
	}
	row, err := json.Marshal(starts)
	if err != nil {
		return nil, fmt.Errorf("encode the task starts of version %d: %w", number, err)
	}
	if _, err := q.Exec(ctx, `
		insert into artifact_version_task_starts (version_id, starts) values ($1, $2::text::jsonb)
		on conflict (version_id) do nothing`, id, string(row)); err != nil {
		return nil, fmt.Errorf("store the task starts of version %d: %w", number, err)
	}
	return starts, nil
}

// storedTaskStarts answers the newest version at or below number whose starts are stored, with
// those starts, or 0 and no starts where no version's are.
func storedTaskStarts(ctx context.Context, q store.Queryer, artifactID string, number int) (int, taskStarts, error) {
	var reached int
	var row []byte
	err := q.QueryRow(ctx, `
		select v.number, s.starts from artifact_versions v
		join artifact_version_task_starts s on s.version_id = v.id
		where v.artifact_id = $1 and v.number <= $2
		order by v.number desc
		limit 1`, artifactID, number).Scan(&reached, &row)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("read the stored task starts: %w", err)
	}
	var starts taskStarts
	if err := json.Unmarshal(row, &starts); err != nil {
		return 0, nil, fmt.Errorf("decode the stored task starts of version %d: %w", reached, err)
	}
	return reached, starts, nil
}

// storedVersionText is one version row as the walk reads it.
type storedVersionText struct {
	id            string
	number        int
	text          *string
	schemaVersion int
}

// readVersionTexts reads the versions numbered highest down to lowest, newest first, and closes its
// rows before it answers, so its caller can store on the same pool. A version's text is read
// through the versions accessor, since an earlier version may be stored as a delta of the one after
// it.
func readVersionTexts(ctx context.Context, q store.Queryer, artifactID string, lowest, highest int) ([]storedVersionText, error) {
	rows, err := q.Query(ctx, `
		select v.id, v.number, `+versions.TextOf("v")+`, coalesce(`+versions.SchemaVersionOf("v")+`, 0)
		from artifact_versions v
		where v.artifact_id = $1 and v.number between $2 and $3
		order by v.number desc`, artifactID, lowest, highest)
	if err != nil {
		return nil, fmt.Errorf("read versions %d to %d: %w", lowest, highest, err)
	}
	texts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedVersionText, error) {
		var version storedVersionText
		err := row.Scan(&version.id, &version.number, &version.text, &version.schemaVersion)
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("read versions %d to %d: %w", lowest, highest, err)
	}
	return texts, nil
}

// parsedVersion is the ids of the plan tasks one version holds, or why they could not be read.
type parsedVersion struct {
	ids []string
	err error
}

// planTaskIDsOf parses each version of texts, up to taskStartsParsers at once, and answers each
// version's plan task ids or error in texts' order. An error belongs to its version alone, so the
// walk answers it only if a run reaches that version.
func planTaskIDsOf(ctx context.Context, texts []storedVersionText) []parsedVersion {
	parsed := make([]parsedVersion, len(texts))
	var parses errgroup.Group
	parses.SetLimit(taskStartsParsers)
	for i, version := range texts {
		parses.Go(func() error {
			if err := ctx.Err(); err != nil {
				parsed[i].err = err
				return nil
			}
			parsed[i].ids, parsed[i].err = version.planTaskIDs()
			return nil
		})
	}
	_ = parses.Wait()
	return parsed
}

// planTaskIDs answers the ids of the plan tasks the version holds. A version with no text, a
// file's, holds none. Its text is admitted by the schema version it declares before it is parsed,
// as every read of a stored version is (versions.Stored.Admit).
func (v storedVersionText) planTaskIDs() ([]string, error) {
	if v.text == nil {
		return nil, nil
	}
	if err := (versions.Stored{Number: v.number, Text: *v.text, SchemaVersion: v.schemaVersion}).Admit(); err != nil {
		return nil, fmt.Errorf("admit version %d: %w", v.number, documentSchemaError(err))
	}
	blocks, err := pmdoc.VersionSource(*v.text)
	if err != nil {
		return nil, fmt.Errorf("parse version %d: %w", v.number, documentSchemaError(err))
	}
	var ids []string
	for _, block := range blocks {
		if block.Type == planTaskBlockType && block.SavedID != "" {
			ids = append(ids, block.SavedID)
		}
	}
	return ids, nil
}
