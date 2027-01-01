package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchIndexCompactionLoop = "search index compaction"

type segmentCount struct {
	parts      []backgroundCount
	unread     string
	unmeasured string
}

func countSearchIndexSegments(ctx context.Context, conn *pgx.Conn) (segmentCount, error) {
	var ranked bool
	if err := conn.QueryRow(ctx, `select exists (select from pg_extension where extname = 'pg_textsearch')`).Scan(&ranked); err != nil {
		return segmentCount{}, fmt.Errorf("look for the extension pg_textsearch: %w", err)
	}
	if !ranked {
		return segmentCount{unmeasured: "the database has no extension pg_textsearch, so it holds no bm25 index and the loop ends at its start"}, nil
	}
	rows, err := conn.Query(ctx, store.SearchIndexLevelsQuery)
	if err != nil {
		return segmentCount{}, fmt.Errorf("read the segments of the bm25 indexes: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[store.SearchIndexLevels])
	if err != nil {
		return segmentCount{}, fmt.Errorf("read the segments of the bm25 indexes: %w", err)
	}
	var count segmentCount
	for _, index := range indexes {
		if index.Levels == nil {
			count.unread += "; " + index.Index + " is not valid, so its segments are not counted"
			continue
		}
		for level, segments := range index.Levels {
			count.parts = append(count.parts, backgroundCount{Name: fmt.Sprintf("%s, level %d", index.Index, level), Owed: int64(segments), Unit: "segments"})
		}
	}
	return count, nil
}
