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

// dumpPostData is the post-data section of the database databaseURL names, as dumpSection writes
// it but in two runs of one archive's entries (pg_restore --use-list), whose list (pg_restore
// --list) names each entry by its catalog row (splitPostData), with recompute, the baseline's
// UPDATE statements (recomputeVarying), between them.
//
// The first run is each index, and each constraint that builds one, in the order of the indexes'
// OIDs: the order the replayed files built them in. pg_dump writes them by name, and the planner
// reads a table's indexes in OID order and keeps the first of two plans of equal cost, so a
// database the baseline built would plan some queries otherwise than every database the files
// migrated. The second run is every other entry in pg_dump's order: the check constraints, the
// triggers, the rules and the foreign keys among them.
//
// Before its indexes exist, an UPDATE of a table can be HOT, and an index built later in the same
// transaction over a row it updated so gets indcheckxmin: the planner leaves that index out of a
// statement's plans while a transaction that holds a transaction ID older than the index's
// pg_index row runs, in any database of the server. After the indexes, no index is built over a
// row the load updated; before the second run, no trigger fires on the UPDATEs, and no constraint
// NOT VALID, which still holds each row an UPDATE writes, refuses one.
func dumpPostData(ctx context.Context, databaseURL string, recompute []string) (string, error) {
	scratch, err := os.MkdirTemp("", "baseline-post-data-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	archive := filepath.Join(scratch, "post-data.dump")
	if _, err := dbcompare.Client(ctx, dbcompare.Command{
		Program: "pg_dump", Shown: "--section=post-data --format=custom of the database", DatabaseURL: databaseURL,
		Args: append(slices.Clone(dumpFlags), "--section=post-data", "--format=custom", "--file="+archive),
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

// restoreText is the text pg_restore writes of the entries of archive that list names, in list's
// order, without its session lines (withoutSessionLines), list written to listFile first.
func restoreText(ctx context.Context, archive, listFile, list string) (string, error) {
	if err := os.WriteFile(listFile, []byte(list), 0o644); err != nil {
		return "", err
	}
	text, err := dbcompare.Client(ctx, dbcompare.Command{
		Program: "pg_restore", Shown: "--use-list=" + filepath.Base(listFile) + " of the post-data archive",
		Args: []string{"--no-owner", "--no-privileges", "--no-comments", "--restrict-key=" + dbcompare.RestrictKey, "--use-list=" + listFile, "--file=-", archive},
	})
	if err != nil {
		return "", err
	}
	return withoutSessionLines(text), nil
}

// splitPostData is list, a pg_restore --list, as two lists that each keep every comment line of
// list: builders, each entry whose catalog row built maps, in the order of the OIDs built maps them
// to, and rest, every other entry, in list's order. Nothing an index needs is an entry of rest, and
// whatever needs an index (a foreign key, an attachment) is one, so builders runs whole before it.
// It refuses an entry line that does not begin `<id>; <catalog> <row>`.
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

// catalogRow names a row of a system catalog as pg_restore --list does: the catalog's OID and the
// row's.
type catalogRow struct{ catalog, row uint32 }

// indexesBuilt maps each index of the database databaseURL names, and each primary key, unique and
// exclusion constraint, which builds one, to the OID of its index.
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
