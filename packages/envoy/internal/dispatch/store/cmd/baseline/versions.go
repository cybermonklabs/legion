package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type versionRows struct {
	columns  []string
	rows     map[string][]*string
	versions []string
}

func (v versionRows) cell(version, column string) (*string, bool) {
	i := slices.Index(v.columns, column)
	row, ok := v.rows[version]
	if i < 0 || !ok {
		return nil, false
	}
	return row[i], true
}

func recordCells(identity pgmigrate.Identity, applied string) [][2]string {
	return [][2]string{{"name", identity.Name}, {"checksum", identity.Checksum}, {"applied_checksum", applied}}
}

func versionColumns(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	rows, err := conn.Query(ctx, `select a.attname from pg_attribute a
		where a.attrelid = 'public.schema_migrations'::regclass and a.attnum > 0 and not a.attisdropped
		order by a.attnum`)
	if err != nil {
		return nil, fmt.Errorf("read the columns of schema_migrations: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func readVersionRows(ctx context.Context, databaseURL string, columns []string) (versionRows, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return versionRows{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	has, err := versionColumns(ctx, conn)
	if err != nil {
		return versionRows{}, err
	}
	if columns == nil {
		columns = has
	}
	selected := []string{"version::text"}
	for _, c := range columns {
		if !slices.Contains(has, c) {
			return versionRows{}, fmt.Errorf("schema_migrations has no column %s", c)
		}
		selected = append(selected, pgx.Identifier{c}.Sanitize()+"::text")
	}
	rows, err := conn.Query(ctx, "select "+strings.Join(selected, ", ")+" from public.schema_migrations order by version")
	if err != nil {
		return versionRows{}, fmt.Errorf("read schema_migrations: %w", err)
	}
	read := versionRows{columns: columns, rows: map[string][]*string{}}
	for rows.Next() {
		var version string
		cells := make([]*string, len(columns))
		targets := []any{&version}
		for i := range cells {
			targets = append(targets, &cells[i])
		}
		if err := rows.Scan(targets...); err != nil {
			rows.Close()
			return versionRows{}, fmt.Errorf("read schema_migrations: %w", err)
		}
		read.rows[version] = cells
		read.versions = append(read.versions, version)
	}
	return read, rows.Err()
}

// compareColumns reads the columns of the version table of the database databaseURL names,
// labelled label, against olderColumns, those of olderLabel's: it logs each that olderColumns
// lacks, a later runner's, which its own tests hold, and no comparison's, and finds each of
// olderColumns that it lacks.
func compareColumns(ctx context.Context, log io.Writer, label, databaseURL, olderLabel string, olderColumns []string) ([]finding, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("read %s's schema_migrations: %w", label, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	has, err := versionColumns(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("read %s's schema_migrations: %w", label, err)
	}
	for _, c := range has {
		if !slices.Contains(olderColumns, c) {
			_, _ = fmt.Fprintf(log, "versions: %s's schema_migrations has the column %s, which the older side lacks; it is logged, not compared\n", label, c)
		}
	}
	var findings []finding
	for _, c := range olderColumns {
		if !slices.Contains(has, c) {
			findings = append(findings, finding{"versions", fmt.Sprintf("%s's schema_migrations has no column %s, which %s's has", label, c, olderLabel)})
		}
	}
	return findings, nil
}

// compareHistoryVersions holds B's version table to A1's: the baseline's own row is
// pgmigrate.Record's row of the baseline file, each covered row is its pinned record, and every
// other row equals A1's on each of A1's columns but applied_at.
func compareHistoryVersions(ctx context.Context, log io.Writer, a1, b string, baseline pgmigrate.Migration) ([]finding, error) {
	aRows, err := readVersionRows(ctx, a1, nil)
	if err != nil {
		return nil, fmt.Errorf("read A1's schema_migrations: %w", err)
	}
	if lacked, err := compareColumns(ctx, log, "B", b, "A1", aRows.columns); err != nil || len(lacked) > 0 {
		return lacked, err
	}
	compared := slices.DeleteFunc(slices.Clone(aRows.columns), func(c string) bool { return c == "applied_at" })
	bRows, err := readVersionRows(ctx, b, compared)
	if err != nil {
		return nil, fmt.Errorf("read B's schema_migrations on A1's columns: %w", err)
	}
	var findings []finding
	own := strconv.Itoa(baseline.Version)
	if _, ok := bRows.rows[own]; !ok {
		findings = append(findings, finding{"versions", fmt.Sprintf("B records no row of the baseline's version %s", own)})
	}
	for _, cell := range recordCells(baseline.RecordedIdentity(), baseline.AppliedChecksum()) {
		if got, ok := bRows.cell(own, cell[0]); ok && cellText(got) != cellText(&cell[1]) {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s, the baseline's own row: %s is %s in B; Record writes %s", own, cell[0], cellText(got), cellText(&cell[1]))})
		}
	}
	for _, c := range baseline.Baseline.Covers {
		version := strconv.Itoa(c.Version)
		for _, cell := range recordCells(c.Identity, c.Applied) {
			if got, ok := bRows.cell(version, cell[0]); ok && cellText(got) != cellText(&cell[1]) {
				findings = append(findings, finding{"versions", fmt.Sprintf("version %s, which the baseline covers: %s is %s in B; the manifest pins %s", version, cell[0], cellText(got), cellText(&cell[1]))})
			}
		}
	}
	for _, version := range aRows.versions {
		got, ok := bRows.rows[version]
		if !ok {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s: A1 records it and B does not", version)})
			continue
		}
		for i, column := range compared {
			if want, _ := aRows.cell(version, column); cellText(got[i]) != cellText(want) {
				findings = append(findings, finding{"versions", fmt.Sprintf("version %s: %s is %s in A1 and %s in B", version, column, cellText(want), cellText(got[i]))})
			}
		}
	}
	for _, version := range bRows.versions {
		if _, ok := aRows.rows[version]; !ok && version != own {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s: B records it and A1 does not", version)})
		}
	}
	return findings, nil
}

// compareUpgradeVersions holds C's version table to C0's, the rows the release recorded: each C0
// row stays on C0's columns, applied_at among them, but for the identity Reconcile fills into a
// row that records no name; and C's new rows are exactly the versions of head C0 lacked.
func compareUpgradeVersions(ctx context.Context, log io.Writer, c string, c0 versionRows, head []pgmigrate.Migration) ([]finding, error) {
	if lacked, err := compareColumns(ctx, log, "C", c, "C0", c0.columns); err != nil || len(lacked) > 0 {
		return lacked, err
	}
	cRows, err := readVersionRows(ctx, c, c0.columns)
	if err != nil {
		return nil, fmt.Errorf("read C's schema_migrations on C0's columns: %w", err)
	}
	byVersion := map[string]pgmigrate.Migration{}
	for _, m := range head {
		byVersion[strconv.Itoa(m.Version)] = m
	}
	var findings []finding
	for _, version := range c0.versions {
		got, ok := cRows.rows[version]
		if !ok {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s: C0 records it and C does not", version)})
			continue
		}
		want := slices.Clone(c0.rows[version])
		if name, ok := c0.cell(version, "name"); ok && name == nil {
			if m, ok := byVersion[version]; ok {
				filled := m.RecordedIdentity()
				want[slices.Index(c0.columns, "name")] = &filled.Name
				if i := slices.Index(c0.columns, "checksum"); i >= 0 {
					want[i] = &filled.Checksum
				}
			}
		}
		for i, column := range c0.columns {
			if cellText(got[i]) != cellText(want[i]) {
				findings = append(findings, finding{"versions", fmt.Sprintf("version %s: %s is %s in C0 and %s in C", version, column, cellText(want[i]), cellText(got[i]))})
			}
		}
	}
	for _, m := range head {
		version := strconv.Itoa(m.Version)
		if _, recorded := c0.rows[version]; !recorded {
			if _, ok := cRows.rows[version]; !ok {
				findings = append(findings, finding{"versions", fmt.Sprintf("version %s (%s): C0 lacked it, and C records no row of it", version, m.Name)})
			}
		}
	}
	for _, version := range cRows.versions {
		_, recorded := c0.rows[version]
		_, inHead := byVersion[version]
		if !recorded && !inHead {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s: C records it, and it is neither C0's nor a file of this set", version)})
		}
	}
	return findings, nil
}

// checkNothingOwed finds each file of head that the database databaseURL names, labelled label,
// owes, and each row of its version table the runner refuses (pgmigrate.CheckVersions).
func checkNothingOwed(ctx context.Context, label, databaseURL string, head []pgmigrate.Migration) ([]finding, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("check the versions of %s: %w", label, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	check, err := pgmigrate.CheckVersions(ctx, conn, head, "schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("check the versions of %s: %w", label, err)
	}
	var findings []finding
	if len(check.Pending) > 0 {
		findings = append(findings, finding{"pending", fmt.Sprintf("%s owes %s", label, strings.Join(check.Pending, ", "))})
	}
	for _, refusal := range check.Refusals {
		findings = append(findings, finding{"pending", fmt.Sprintf("%s: the runner refuses %v", label, refusal)})
	}
	return findings, nil
}
