package versions

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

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

// TaskRunStartsForWrite answers the task run starts that version number of the document
// artifactID, whose text is markdown, stores: for each plan task it holds, the number of the
// version at which that task's run began. pending is the previous version's starts when the caller
// queued that version and the table does not hold it yet, and nil when the table holds it;
// *pending is nil when that queued version stores no starts. It answers an empty map for a version
// that holds no plan task, and nil, so that the version stores no starts, when the previous version
// has text and stores no starts.
func TaskRunStartsForWrite(ctx context.Context, q Querier, artifactID string, number int, markdown string, pending *map[string]int) (map[string]int, error) {
	ids, err := taskIDs(markdown)
	if err != nil {
		return nil, err
	}
	if number == 1 || len(ids) == 0 {
		return continueTaskRuns(number, ids, nil), nil
	}
	if pending != nil {
		if *pending == nil {
			return nil, nil
		}
		return continueTaskRuns(number, ids, *pending), nil
	}
	prior, legacy, err := ReadTaskRunStarts(ctx, q, artifactID, number-1)
	if err != nil || legacy {
		return nil, err
	}
	return continueTaskRuns(number, ids, prior), nil
}
