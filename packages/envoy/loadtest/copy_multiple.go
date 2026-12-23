package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// checkCopyFloors refuses a copy whose multiple the floors chose (copyRuleSmallestMultiple) and
// that holds a kind below its floor, naming each such kind with its count and floor: the multiple
// was chosen to bring every kind to its floor, so a copy short of one did not write what its
// multiple promised. A multiple the run gives promises no floor, as R1 lets a run take one, such
// as 1 for the runs that check the replay and the probe.
func checkCopyFloors(r copyMultipleRule) error {
	if r.Rule != copyRuleSmallestMultiple {
		return nil
	}
	var short []string
	for _, kind := range copyFloorKinds {
		if n, floor := r.CopyCounts[kind], r.Floors[kind]; n < floor {
			short = append(short, fmt.Sprintf("%s %d, below its floor of %d", kind, n, floor))
		}
	}
	if len(short) > 0 {
		return fmt.Errorf("the copy holds %s, at the multiple chosen to bring every kind to its floor", strings.Join(short, "; "))
	}
	return nil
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

// readCopySource is the database's source: the dump or seed the restore recorded in it, or, where
// no restore loaded it, a seed (a target of the run's own) or a database outside the pod (a Cloud
// SQL target), whose snapshot is recoveryPoint and whose build start is buildStart. Such a source
// records neither time of its own, and the judge reads both from copy.json, so a missing
// recoveryPoint is refused rather than taken as now, which would read as a source made at the
// copy's own start. A seed is made at its snapshot, so its build starts there unless the run gives
// another start; a database outside the pod was made from its recovery point later, at a time only
// the run knows, so it needs buildStart. A build that starts more than buildMaxAge after the
// snapshot is refused, but for a restored seed's: its data is made, not copied from production,
// so no snapshot bounds its build.
func readCopySource(ctx context.Context, database *store.Store, target copyTarget, recoveryPoint, buildStart time.Time) (copySource, error) {
	src, restored, err := readRestoreSource(ctx, database.Pool)
	if err != nil {
		return copySource{}, err
	}
	switch {
	case restored:
		if !recoveryPoint.IsZero() && !recoveryPoint.Equal(src.SnapshotTime) {
			return copySource{}, fmt.Errorf("-recovery-point %s is not the snapshot of the dump this database was restored from (%s)",
				recoveryPoint.UTC().Format(time.RFC3339Nano), src.SnapshotTime.UTC().Format(time.RFC3339Nano))
		}
		if !buildStart.IsZero() && !buildStart.Equal(src.BuildStartedAt) {
			return copySource{}, fmt.Errorf("-build-start %s is not the start of the restore that loaded this database (%s)",
				buildStart.UTC().Format(time.RFC3339Nano), src.BuildStartedAt.UTC().Format(time.RFC3339Nano))
		}
	case recoveryPoint.IsZero():
		return copySource{}, errors.New("-recovery-point is required: no restore loaded this database, so it records no snapshot of its source, and the run gives the time its source was taken")
	default:
		kind := copySourceSeed
		if target.targetKind() == "cloudsql" {
			kind = copySourceOutside
			if buildStart.IsZero() {
				return copySource{}, errors.New("-build-start is required: no restore loaded this database outside the pod, so the run gives its creation, the start of the copy's build")
			}
		}
		if buildStart.IsZero() {
			buildStart = recoveryPoint
		}
		src = copySource{Kind: kind, SnapshotTime: recoveryPoint.UTC(), BuildStartedAt: buildStart.UTC()}
	}
	if restored && src.Kind == copySourceSeed {
		return src, nil
	}
	if err := checkBuildFresh(src.SnapshotTime, src.BuildStartedAt); err != nil {
		return copySource{}, err
	}
	return src, nil
}

// sqlOpenCheckIssues selects the open issues that hold an unretracted production or graph result,
// as the recording issue or as the check's owner, and that resolve to a repository through the
// walk the deploy fan-out reads (refs.IssueRepoTerms): the issues it announces a deploy on
// (delivery.liveCheckIssues) over every program and repository, so an issue of no repository, or
// one whose parent chain runs past refs.IssueDepthCap, is none.
// TestTheOpenChecksAreTheIssuesTheDeployFanOutAnnouncesTo holds it to the fan-out's own events.
var sqlOpenCheckIssues = `
	with recursive subjects as (
		select distinct candidate.issue_key as key
		from check_results r
		cross join lateral (values (r.issue_key), (r.check_issue_key)) candidate(issue_key)
		join issues issue on issue.key = candidate.issue_key and issue.closed_at is null
		where r.check_subject in ('production', 'graph')
			and not exists (select 1 from check_result_retractions x where x.result_id = r.id)
	), ` + refs.IssueRepoTerms + `
	select i.key
	from issues i ` + refs.IssueRepoJoin + `
	where i.key in (select key from subjects)
		and not ` + refs.IssueRepoTooDeep + ` and ` + refs.IssueRepoResolved + ` is not null`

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

// logCopyTimes prints the times the copy's freshness is judged by: its source's snapshot, the start
// of its build and, once the copy is marked ready, the time it is ready.
func logCopyTimes(logger *log.Logger, rec *copyRecord) {
	ready := "not yet"
	if rec.ReadyAt != nil {
		ready = rec.ReadyAt.UTC().Format(time.RFC3339Nano)
	}
	logger.Printf("source %s, snapshot at %s; the copy's build started at %s (%s after the snapshot); the copy is ready: %s",
		rec.Source.Kind, rec.Source.SnapshotTime.UTC().Format(time.RFC3339Nano), rec.Source.BuildStartedAt.UTC().Format(time.RFC3339Nano),
		rec.Source.BuildStartedAt.Sub(rec.Source.SnapshotTime).Round(time.Second), ready)
}

// logCopyMultiple prints the copy's times (logCopyTimes), each kind's count in the source (and in
// the copy, once it is made) beside its floor, and the multiple.
func logCopyMultiple(logger *log.Logger, rec *copyRecord) {
	logCopyTimes(logger, rec)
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
