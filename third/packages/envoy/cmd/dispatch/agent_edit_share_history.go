package main

import (
	"context"
	"fmt"
	"slices"
	"time"
)

type agentEditVersion struct {
	cursor    int64
	createdAt time.Time
}

type agentEditUpdate struct {
	version   int64
	createdAt time.Time
}

type agentEditHistory struct {
	base     int64
	versions []agentEditVersion
	updates  []agentEditUpdate
}

func readAgentEditHistory(ctx context.Context, db agentEditDB, document string) (agentEditHistory, error) {
	var history agentEditHistory
	versions, err := db.Query(ctx, `
		select doc_update_version, created_at from artifact_versions where artifact_id = $1 order by number
	`, document)
	if err != nil {
		return history, fmt.Errorf("read a document's versions: %w", err)
	}
	for versions.Next() {
		var version agentEditVersion
		if err := versions.Scan(&version.cursor, &version.createdAt); err != nil {
			versions.Close()
			return history, fmt.Errorf("scan a document's version: %w", err)
		}
		history.versions = append(history.versions, version)
	}
	versions.Close()
	if err := versions.Err(); err != nil {
		return history, fmt.Errorf("read a document's versions: %w", err)
	}
	updates, err := db.Query(ctx, `
		select version, created_at from doc_updates where artifact_id = $1 order by version
	`, document)
	if err != nil {
		return history, fmt.Errorf("read a document's stored updates: %w", err)
	}
	defer updates.Close()
	for updates.Next() {
		var update agentEditUpdate
		if err := updates.Scan(&update.version, &update.createdAt); err != nil {
			return history, fmt.Errorf("scan a document's stored update: %w", err)
		}
		history.updates = append(history.updates, update)
	}
	if err := updates.Err(); err != nil {
		return history, fmt.Errorf("read a document's stored updates: %w", err)
	}
	if len(history.updates) > 0 {
		history.base = history.updates[0].version
	}
	return history, nil
}

func (h agentEditHistory) cursors(request agentEditRequest) []int64 {
	before := h.base
	var dated time.Time
	for _, version := range h.versions {
		if version.cursor == 0 || version.createdAt.After(request.start.Add(-agentEditVersionBound)) {
			continue
		}
		if dated.IsZero() || !version.createdAt.Before(dated) {
			before, dated = version.cursor, version.createdAt
		}
	}
	if before == 0 {
		return nil
	}
	var after int64
	for _, update := range h.updates {
		if !update.createdAt.After(request.end.Add(agentEditStoreBound)) {
			after = update.version
		}
	}
	cursors := []int64{before}
	for _, update := range h.updates {
		if update.version > before && update.version <= after {
			cursors = append(cursors, update.version)
		}
	}
	for _, version := range h.versions {
		if version.cursor > before && version.cursor <= after && !slices.Contains(cursors, version.cursor) {
			cursors = append(cursors, version.cursor)
		}
	}
	return cursors
}

func (h agentEditHistory) boundaries(cursors []int64) (before, after int64) {
	before = cursors[0]
	for _, version := range h.versions {
		if version.cursor > max(before, after) && slices.Contains(cursors, version.cursor) {
			after = version.cursor
		}
	}
	if after == 0 {
		for _, cursor := range cursors {
			after = max(after, cursor)
		}
	}
	return before, after
}

func (h agentEditHistory) versionAbove(cursor int64) bool {
	return slices.ContainsFunc(h.versions, func(version agentEditVersion) bool { return version.cursor > cursor })
}
