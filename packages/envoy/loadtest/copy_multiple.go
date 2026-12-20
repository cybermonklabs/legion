package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyFloorFactor is how many times its count of 2026-12-01 each kind of stored item must reach.
const copyFloorFactor = 10

// copyBaselineCounts are each kind's count of 2026-12-01 in
// dispatch://INFRA-6722/artifact/baseline-md. Documents, comments and asks have no count of that
// day there: copyFloors takes theirs from the run (copyBaselines).
var copyBaselineCounts = map[string]int64{
	copyKindIssues:           16371,
	copyKindEvents:           1671455,
	copyKindDocumentVersions: 599204,
	copyKindResults:          325096,
	copyKindSearchWindows:    2514360,
}

// copyFloorKinds are the kinds the multiple brings to their floors, in the order the copy prints
// them.
var copyFloorKinds = []string{
	copyKindIssues, copyKindDocuments, copyKindDocumentVersions, copyKindComments,
	copyKindEvents, copyKindAsks, copyKindResults, copyKindSearchWindows,
}

// The rules copyMultipleRule.Rule names.
const (
	copyRuleSmallestMultiple = "smallest whole multiple at which every kind reaches its floor"
	copyRuleGivenMultiple    = "given by the run (-multiple)"
)

// copyBaselines are the counts of documents, comments and asks created on or before 2026-12-01,
// which a read of production gives the run; 0 is a count the run did not give.
type copyBaselines struct {
	Documents, Comments, Asks int64
}

// copyFloors is each kind's floor: copyFloorFactor times its count of 2026-12-01. A baseline the
// run did not give leaves its kind out.
func copyFloors(b copyBaselines) map[string]int64 {
	floors := map[string]int64{}
	for kind, n := range copyBaselineCounts {
		floors[kind] = copyFloorFactor * n
	}
	for kind, n := range map[string]int64{copyKindDocuments: b.Documents, copyKindComments: b.Comments, copyKindAsks: b.Asks} {
		if n > 0 {
			floors[kind] = copyFloorFactor * n
		}
	}
	return floors
}

// chooseCopyMultiple is the smallest whole multiple m at which m times each kind's source count
// reaches its floor. A kind with a floor and none in the source, or one the source does not
// count, can reach no floor at any multiple and is refused by name.
func chooseCopyMultiple(floors, source map[string]int64) (int, error) {
	m := int64(1)
	for _, kind := range copyFloorKinds {
		floor, ok := floors[kind]
		if !ok {
			return 0, fmt.Errorf("the floor of %s is unknown: the run gave no count of 2026-12-01 for it", kind)
		}
		n := source[kind]
		if n <= 0 {
			return 0, fmt.Errorf("the source holds no %s, so no multiple reaches its floor of %d", kind, floor)
		}
		m = max(m, (floor+n-1)/n)
	}
	return int(m), nil
}

// copySourceCounts are the counts the multiple is chosen from, on one side of the copy: each kind
// of copyFloorKinds, the search windows of every kind together, and openChecks.
func copySourceCounts(rec *copyRecord, side func(copyKindCount) int64, openChecks int64) map[string]int64 {
	counts := map[string]int64{copyKindOpenChecks: openChecks}
	for _, k := range rec.Kinds {
		if slices.Contains(copyFloorKinds, k.Kind) {
			counts[k.Kind] = side(k)
		}
	}
	var windows int64
	for _, w := range rec.Census.SearchWindows {
		windows += side(w)
	}
	counts[copyKindSearchWindows] = windows
	return counts
}

// readCopySource is the database's source: the dump the restore recorded in it, or, where no
// restore loaded it, a seed (a target of the run's own) or a database outside the pod (a Cloud SQL
// target), whose snapshot is recoveryPoint, or now where the run gives none.
func readCopySource(ctx context.Context, database *store.Store, target copyTarget, recoveryPoint time.Time) (copySource, error) {
	src, restored, err := readRestoreSource(ctx, database.Pool)
	if err != nil {
		return copySource{}, err
	}
	if restored {
		if !recoveryPoint.IsZero() && !recoveryPoint.Equal(src.SnapshotTime) {
			return copySource{}, fmt.Errorf("-recovery-point %s is not the snapshot of the dump this database was restored from (%s)",
				recoveryPoint.UTC().Format(time.RFC3339Nano), src.SnapshotTime.UTC().Format(time.RFC3339Nano))
		}
		return src, nil
	}
	if recoveryPoint.IsZero() {
		recoveryPoint = time.Now()
	}
	kind := copySourceSeed
	if target.targetKind() == "cloudsql" {
		kind = copySourceOutside
	}
	return copySource{Kind: kind, SnapshotTime: recoveryPoint.UTC()}, nil
}

// sqlOpenCheckIssues selects the open issues that hold an unretracted production or graph result,
// as the recording issue or as the check's owner: the issues the deploy fan-out announces a deploy
// on (delivery.liveCheckIssues) over every program and repository, which a test holds it to.
const sqlOpenCheckIssues = `
	select distinct candidate.issue_key
	from check_results r
	cross join lateral (values (r.issue_key), (r.check_issue_key)) candidate(issue_key)
	join issues issue on issue.key = candidate.issue_key and issue.closed_at is null
	where r.check_subject in ('production', 'graph')
		and not exists (select 1 from check_result_retractions x where x.result_id = r.id)`

// countOpenChecks counts the issues sqlOpenCheckIssues selects.
func countOpenChecks(ctx context.Context, pool *store.Pool) (int64, error) {
	var n int64
	if err := pool.QueryRow(ctx, `select count(*)::bigint from (`+sqlOpenCheckIssues+`) open_checks`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count the open issues with a live production or graph result: %w", err)
	}
	return n, nil
}

// countCopySearchWindows fills each search window kind's Copy count.
func countCopySearchWindows(ctx context.Context, pool *store.Pool, rec *copyRecord) error {
	windows, err := countSearchWindows(ctx, pool)
	if err != nil {
		return err
	}
	byKind := map[string]int64{}
	for _, w := range windows {
		byKind[w.Kind] = w.Clone
	}
	for i := range rec.Census.SearchWindows {
		rec.Census.SearchWindows[i].Copy = byKind[rec.Census.SearchWindows[i].Kind]
	}
	return nil
}

// logCopyMultiple prints the times the multiple's freshness is judged by, each kind's count in
// the source (and in the copy, once it is made) beside its floor, and the multiple.
func logCopyMultiple(logger *log.Logger, rec *copyRecord, runStart time.Time) {
	logger.Printf("source %s, snapshot at %s; the run started at %s (%s after the snapshot)",
		rec.Source.Kind, rec.Source.SnapshotTime.UTC().Format(time.RFC3339Nano), runStart.UTC().Format(time.RFC3339),
		runStart.Sub(rec.Source.SnapshotTime).Round(time.Second))
	kinds := slices.Clone(copyFloorKinds)
	kinds = append(kinds, copyKindOpenChecks)
	for _, kind := range kinds {
		floor := "none"
		if f, ok := rec.MultipleRule.Floors[kind]; ok {
			floor = fmt.Sprint(f)
		}
		line := fmt.Sprintf("%-17s source %12d", kind, rec.MultipleRule.SourceCounts[kind])
		if rec.MultipleRule.CopyCounts != nil {
			line += fmt.Sprintf("  copy %12d", rec.MultipleRule.CopyCounts[kind])
		}
		logger.Printf("%s  floor %s", line, floor)
	}
	logger.Printf("multiple %d: %s", rec.Multiple, rec.MultipleRule.Rule)
}
