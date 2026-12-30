package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchIndexReportInterval = 5 * time.Minute

const (
	// searchIndexSmallMost is the most small segments that an index has while the joins keep up. In
	// measurements with 10,000 to 14,000 new segments an hour it had at most 57 segments in all. A
	// search gets slower with each: by about 15 ms at 400, and by 170 ms at 3,200.
	searchIndexSmallMost = 100
	// searchIndexLargeMost leaves two joins until an index has 8 large segments. A step takes 8 of a
	// level, and 8 of these do not fit into one new segment, so it writes several and takes longer.
	searchIndexLargeMost = 5
	// searchIndexLargeLevel is the first level whose segments have more than 512 MB as they are
	// written: pg_textsearch gives a segment its level by its size, from 8 MB on by factors of 8.
	searchIndexLargeLevel = 3
)

const (
	searchIndexReportLine       = "dispatch: segments of a search index"
	searchIndexReportedLine     = "dispatch: segments of the search indexes reported"
	searchIndexReportFailedLine = "dispatch: segments of the search indexes not reported"
)

type searchIndexLevelsReader interface {
	SearchIndexLevels(ctx context.Context) ([]store.SearchIndexLevels, error)
}

// runSearchIndexReport writes how many segments each bm25 index of search_items has, at the start
// and then every searchIndexReportInterval until ctx ends: a line for each index, then one that says
// that the report is whole. Each process whose roles include worker reports for itself, with no
// lease, and beside its own pass, which one step can keep busy for minutes. So the report goes on
// where nobody joins: where a session keeps the lease of the steps, or where the passes hang.
//
// The lines are written for an operator's alert rules, so a change of their words or fields needs
// the rules changed first. No whole report for a while says that no process runs this job. The sizes
// of the segments are not in it, since pg_textsearch tells them to a superuser alone.
func runSearchIndexReport(ctx context.Context, c clock.Clock, indexes searchIndexLevelsReader) {
	for {
		levels, err := indexes.SearchIndexLevels(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Error(searchIndexReportFailedLine, "error", err)
		default:
			reportSearchIndexes(ctx, levels)
		}
		if c.Sleep(ctx, searchIndexReportInterval) != nil {
			return
		}
	}
}

func reportSearchIndexes(ctx context.Context, indexes []store.SearchIndexLevels) {
	reported := 0
	for _, index := range indexes {
		if index.Levels == nil {
			continue
		}
		reported++
		small, large := index.Levels[0], int32(0)
		for _, segments := range index.Levels[searchIndexLargeLevel:] {
			large += segments
		}
		overSmall, overLarge := small > searchIndexSmallMost, large > searchIndexLargeMost
		level := slog.LevelInfo
		if overSmall || overLarge {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, searchIndexReportLine, "index", index.Index, "small", small, "over_small", overSmall,
			"large", large, "over_large", overLarge, "levels", index.Levels)
	}
	slog.Info(searchIndexReportedLine, "indexes", reported)
}
