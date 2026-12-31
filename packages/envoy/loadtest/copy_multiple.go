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

const copyFloorFactor = 10

var copyBaselineCounts = map[string]int64{
	copyKindIssues:           16371,
	copyKindEvents:           1671455,
	copyKindDocumentVersions: 599204,
	copyKindResults:          325096,
	copyKindSearchWindows:    2514360,
}

var copyFloorKinds = []string{
	copyKindIssues, copyKindDocuments, copyKindDocumentVersions, copyKindComments,
	copyKindEvents, copyKindAsks, copyKindResults, copyKindSearchWindows,
}

const (
	copyRuleSmallestMultiple = "smallest whole multiple at which every kind reaches its floor"
	copyRuleGivenMultiple    = "given by the run (-multiple)"
)

type copyBaselines struct {
	Documents, Comments, Asks int64
}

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

// copyDataEnd is when the source's rows end, the time the copy moves to its own start: a dump's
// snapshot, and just past its newest event for a restored seed, whose manifest gives the window its
// rows were made from and not the time they carry. The copy's own servers write events once its build
// has started, and those are none of the source's.
func copyDataEnd(ctx context.Context, pool *store.Pool, src copySource) (time.Time, error) {
	if src.SeedManifest == "" {
		return src.SnapshotTime, nil
	}
	var newest *time.Time
	if err := pool.QueryRow(ctx, `select max(created_at) from events where created_at < $1`, src.BuildStartedAt).Scan(&newest); err != nil {
		return time.Time{}, fmt.Errorf("read the seed's newest event: %w", err)
	}
	if newest == nil {
		return src.SnapshotTime, nil
	}
	return newest.UTC().Add(time.Microsecond), nil
}

func readCopySource(ctx context.Context, database *store.Store, target copyTarget, recoveryPoint, buildStart time.Time, accept *acceptedDump) (copySource, error) {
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
	if accept == nil {
		if restored && src.Kind == copySourceSeed {
			return src, nil
		}
		if taken, err := sourceTaken(ctx, database.Pool, src); err != nil || taken {
			return src, err
		}
	}
	if err := src.checkFresh(accept); err != nil {
		return copySource{}, err
	}
	return src, nil
}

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

func countOpenChecks(ctx context.Context, pool *store.Pool) (int64, error) {
	var n int64
	if err := pool.QueryRow(ctx, `select count(*)::bigint from (`+sqlOpenCheckIssues+`) open_checks`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count the open issues with a live production or graph result: %w", err)
	}
	return n, nil
}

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

func logCopyTimes(logger *log.Logger, rec *copyRecord) {
	ready := "not yet"
	if rec.ReadyAt != nil {
		ready = rec.ReadyAt.UTC().Format(time.RFC3339Nano)
	}
	logger.Printf("source %s, snapshot at %s; the copy's build started at %s (%s after the snapshot); the copy is ready: %s",
		rec.Source.Kind, rec.Source.SnapshotTime.UTC().Format(time.RFC3339Nano), rec.Source.BuildStartedAt.UTC().Format(time.RFC3339Nano),
		rec.Source.BuildStartedAt.Sub(rec.Source.SnapshotTime).Round(time.Second), ready)
	if a := rec.Source.AcceptedDump; a != nil {
		logger.Printf("the source was accepted by -%s, %.2f hours old at the build's start: %s", acceptDumpFlag, a.AgeHours, a.Reason)
	}
}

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
	for _, k := range rec.Kinds {
		if k.Kind == copyKindMeaningVectors && k.Copy > 0 && rec.Multiple > 0 {
			logger.Printf("%-17s source %12d  copy %12d  a replica %d", k.Kind, k.Clone, k.Copy, k.Copy/int64(rec.Multiple))
		}
	}
	logger.Printf("multiple %d: %s", rec.Multiple, rec.MultipleRule.Rule)
}
