package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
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
// block of another type under it) ends the run. The starts of the version below are read from
// what earlier reads stored (versionTaskStarts), so a read parses only the versions that no read
// parsed before it (INFRA-9925).
func AddVersionTaskIdentities(ctx context.Context, q TaskStartsStore, artifactID, refKey string, selected int, blocks []model.ArtifactBlock) error {
	if !slices.ContainsFunc(blocks, func(block model.ArtifactBlock) bool { return block.Type == planTaskBlockType }) {
		return nil
	}
	var below taskStarts
	if selected > 1 {
		var err error
		if below, err = versionTaskStarts(ctx, q, artifactID, selected-1); err != nil {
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

// taskStartsPage is how many versions one statement of versionTaskStarts reads. Each page's starts
// are stored before the next page is read, so a read cut short keeps what it computed and the next
// read goes on from there.
const taskStartsPage = 16

// taskStartsParsers is how many versions of a page versionTaskStarts parses at once: half the
// server's processors, so a read that fills a long history leaves the other half to other
// requests. The parse is the fill's cost: a version of BET-2724's plan near version 288 holds about
// 720 KB and parses in about 60 ms on one processor, so its 287 earlier versions take about 17 s
// one after another.
var taskStartsParsers = max(1, runtime.GOMAXPROCS(0)/2)

// versionTaskStarts answers the starts of the version numbered number, or nil where the document
// has no such version. It reads the newest version at or below number whose starts are stored,
// then computes the starts of each version above it, lowest first, from the version below and the
// version's own text, and stores them a page at a time. At a cut the pool refuses every write
// (asof.Bind), so a read there computes the starts and stores none. Stored starts are true at every
// cut where their version stands, since they read only that version and the versions below it,
// whose texts never change.
func versionTaskStarts(ctx context.Context, q TaskStartsStore, artifactID string, number int) (taskStarts, error) {
	reached, starts, err := storedTaskStarts(ctx, q, artifactID, number)
	if err != nil {
		return nil, err
	}
	_, atCut := asof.CutFrom(ctx)
	for lowest := reached + 1; lowest <= number; lowest += taskStartsPage {
		page, err := readVersionTexts(ctx, q, artifactID, lowest, min(lowest+taskStartsPage-1, number))
		if err != nil {
			return nil, err
		}
		held, err := planTaskIDsOf(page)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(page))
		rows := make([]string, 0, len(page))
		for i, version := range page {
			var below taskStarts
			if version.number == reached+1 {
				below = starts
			}
			starts = taskStarts{}
			for _, id := range held[i] {
				start, ran := below[id]
				if !ran {
					start = version.number
				}
				starts[id] = start
			}
			reached = version.number
			row, err := json.Marshal(starts)
			if err != nil {
				return nil, fmt.Errorf("encode the task starts of version %d: %w", version.number, err)
			}
			ids, rows = append(ids, version.id), append(rows, string(row))
		}
		if atCut || len(ids) == 0 {
			continue
		}
		if _, err := q.Exec(ctx, `
			insert into artifact_version_task_starts (version_id, starts)
			select page.version_id, page.starts::jsonb from unnest($1::uuid[], $2::text[]) as page (version_id, starts)
			on conflict (version_id) do nothing`, ids, rows); err != nil {
			return nil, fmt.Errorf("store the task starts of versions %d to %d: %w", lowest, reached, err)
		}
	}
	if reached != number {
		return nil, nil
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

// storedVersionText is one version row as versionTaskStarts reads it.
type storedVersionText struct {
	id            string
	number        int
	text          *string
	schemaVersion int
}

// readVersionTexts reads the versions numbered lowest to highest, lowest first, and closes its rows
// before it answers, so its caller can store on the same pool. A version's text is read through
// the versions accessor, since an earlier version may be stored as a delta of the one after it.
func readVersionTexts(ctx context.Context, q store.Queryer, artifactID string, lowest, highest int) ([]storedVersionText, error) {
	rows, err := q.Query(ctx, `
		select v.id, v.number, `+versions.TextOf("v")+`, coalesce(`+versions.SchemaVersionOf("v")+`, 0)
		from artifact_versions v
		where v.artifact_id = $1 and v.number between $2 and $3
		order by v.number`, artifactID, lowest, highest)
	if err != nil {
		return nil, fmt.Errorf("read versions %d to %d: %w", lowest, highest, err)
	}
	page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedVersionText, error) {
		var version storedVersionText
		err := row.Scan(&version.id, &version.number, &version.text, &version.schemaVersion)
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("read versions %d to %d: %w", lowest, highest, err)
	}
	return page, nil
}

// planTaskIDsOf answers, for each version of page in its order, the ids of the plan tasks it holds,
// parsing up to taskStartsParsers versions at once.
func planTaskIDsOf(page []storedVersionText) ([][]string, error) {
	held := make([][]string, len(page))
	var parses errgroup.Group
	parses.SetLimit(taskStartsParsers)
	for i, version := range page {
		parses.Go(func() error {
			ids, err := version.planTaskIDs()
			held[i] = ids
			return err
		})
	}
	if err := parses.Wait(); err != nil {
		return nil, err
	}
	return held, nil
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
