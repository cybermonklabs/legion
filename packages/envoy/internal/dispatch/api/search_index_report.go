package api

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchIndexReportInterval = 5 * time.Minute
	searchIndexReportTimeout  = 30 * time.Second
	searchIndexSmallMost      = 100
	searchIndexLargeLevel     = 3
)

const (
	searchIndexReportLine       = "dispatch: segments of a search index"
	searchIndexReportedLine     = "dispatch: segments of the search indexes reported"
	searchIndexReportFailedLine = "dispatch: segments of the search indexes not reported"
)

type searchIndexLevelsRead func(ctx context.Context) ([]store.SearchIndexLevels, error)

// RunSearchIndexReport writes to log how many segments each bm25 index of search_items has, at the
// start and then every five minutes until ctx ends: a line for each index, then one that says that
// the report is whole and how many indexes it has. A database that ranks without these indexes
// (store.RankerBuiltin) has the last line alone, with none. A round that gets no answer in 30
// seconds, or an error, says that alone.
//
// Each process whose roles include worker reports for itself, with no lease. The report is a job
// beside the joins (RunSearchIndexCompaction), so it goes on where nobody makes any: while one step
// keeps that job busy for minutes, or while a session keeps the lease of the steps.
//
// log takes the lines of a round in one Write, so a log that can lose a write loses all of them or
// none, and the last line never vouches for a line that is gone. The lines are written for an
// operator's alert rules, so a change of their words or fields needs the rules changed first.
func RunSearchIndexReport(ctx context.Context, database *store.Store, log io.Writer) {
	runSearchIndexReportOn(ctx, clock.Real(), func(ctx context.Context) ([]store.SearchIndexLevels, error) {
		ranking, err := database.SearchRanking(ctx, database.Pool)
		if err != nil || ranking.Ranker() == store.RankerBuiltin {
			return nil, err
		}
		return database.SearchIndexLevels(ctx)
	}, log)
}

func runSearchIndexReportOn(ctx context.Context, c clock.Clock, read searchIndexLevelsRead, log io.Writer) {
	for {
		bounded, cancel := c.WithTimeout(ctx, searchIndexReportTimeout)
		indexes, err := read(bounded)
		cancel()
		if ctx.Err() != nil {
			return
		}
		writeSearchIndexReport(ctx, indexes, err, log)
		if c.Sleep(ctx, searchIndexReportInterval) != nil {
			return
		}
	}
}

func writeSearchIndexReport(ctx context.Context, indexes []store.SearchIndexLevels, err error, log io.Writer) {
	var lines bytes.Buffer
	round := slog.New(slog.NewTextHandler(&lines, nil))
	if err != nil {
		round.Error(searchIndexReportFailedLine, "error", err)
	} else {
		reported := 0
		for _, index := range indexes {
			if index.Levels == nil {
				continue
			}
			reported++
			logSearchIndexSegments(ctx, round, index)
		}
		round.Info(searchIndexReportedLine, "indexes", reported)
	}
	_, _ = log.Write(lines.Bytes())
}

func logSearchIndexSegments(ctx context.Context, round *slog.Logger, index store.SearchIndexLevels) {
	var small, large int32
	for level, segments := range index.Levels {
		if level < searchIndexLargeLevel {
			small += segments
		} else {
			large += segments
		}
	}
	level, over := slog.LevelInfo, small > searchIndexSmallMost
	if over {
		level = slog.LevelWarn
	}
	round.Log(ctx, level, searchIndexReportLine, "index", index.Index, "small", small, "over_small", over,
		"large", large, "levels", index.Levels)
}
