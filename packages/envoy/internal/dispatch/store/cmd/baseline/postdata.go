package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func dumpPostData(ctx context.Context, databaseURL string, recompute []string) (string, error) {
	scratch, err := os.MkdirTemp("", "baseline-post-data-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	archive := filepath.Join(scratch, "post-data.dump")
	if _, err := dbcompare.Client(ctx, dbcompare.Command{
		Program: "pg_dump", Shown: "--section=post-data --format=custom of the database", DatabaseURL: databaseURL,
		Args: append(slices.Clone(dumpFlags), "--section=post-data", "--no-privileges", "--format=custom", "--file="+archive),
	}); err != nil {
		return "", err
	}
	list, err := dbcompare.Client(ctx, dbcompare.Command{Program: "pg_restore", Shown: "--list of the post-data archive", Args: []string{"--list", archive}})
	if err != nil {
		return "", err
	}
	built, err := indexesBuilt(ctx, databaseURL)
	if err != nil {
		return "", err
	}
	builders, rest, err := splitPostData(list, built)
	if err != nil {
		return "", err
	}
	first, err := restoreText(ctx, archive, filepath.Join(scratch, "builders.list"), builders)
	if err != nil {
		return "", err
	}
	second, err := restoreText(ctx, archive, filepath.Join(scratch, "rest.list"), rest)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	text.WriteString(first)
	for _, statement := range recompute {
		text.WriteString(statement + "\n")
	}
	text.WriteString(second)
	return text.String(), nil
}

func restoreText(ctx context.Context, archive, listFile, list string) (string, error) {
	if err := os.WriteFile(listFile, []byte(list), 0o644); err != nil {
		return "", err
	}
	text, err := dbcompare.Client(ctx, dbcompare.Command{
		Program: "pg_restore", Shown: "--use-list=" + filepath.Base(listFile) + " of the post-data archive",
		Args: []string{"--no-owner", "--no-comments", "--restrict-key=" + dbcompare.RestrictKey, "--use-list=" + listFile, "--file=-", archive},
	})
	if err != nil {
		return "", err
	}
	return withoutSessionLines(text)
}

func splitPostData(list string, built map[catalogRow]uint32) (builders, rest string, err error) {
	type entry struct {
		line  string
		index uint32
	}
	var first, second strings.Builder
	var found []entry
	for line := range strings.Lines(list) {
		if strings.HasPrefix(line, ";") || strings.TrimSpace(line) == "" {
			first.WriteString(line)
			second.WriteString(line)
			continue
		}
		var id int
		var row catalogRow
		if _, err := fmt.Sscanf(line, "%d; %d %d", &id, &row.catalog, &row.row); err != nil {
			return "", "", fmt.Errorf("read the archive's list line %q: %w", strings.TrimSpace(line), err)
		}
		if index, ok := built[row]; ok {
			found = append(found, entry{line, index})
		} else {
			second.WriteString(line)
		}
	}
	slices.SortStableFunc(found, func(a, b entry) int { return cmp.Compare(a.index, b.index) })
	for _, e := range found {
		first.WriteString(e.line)
	}
	return first.String(), second.String(), nil
}

type catalogRow struct{ catalog, row uint32 }

func indexesBuilt(ctx context.Context, databaseURL string) (map[catalogRow]uint32, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `select 'pg_class'::regclass::oid, indexrelid, indexrelid from pg_index
		union all
		select 'pg_constraint'::regclass::oid, oid, conindid from pg_constraint where contype in ('p', 'u', 'x')`)
	if err != nil {
		return nil, fmt.Errorf("read the indexes' OIDs: %w", err)
	}
	built := map[catalogRow]uint32{}
	var row catalogRow
	var index uint32
	if _, err := pgx.ForEachRow(rows, []any{&row.catalog, &row.row, &index}, func() error {
		built[row] = index
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the indexes' OIDs: %w", err)
	}
	return built, nil
}
