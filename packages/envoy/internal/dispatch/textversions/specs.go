package textversions

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type specText struct {
	bytes, entries int64
	made           *time.Time
}

func specStoredEntriesOf(form versions.Form) string {
	return `coalesce(length(` + form.SearchOf("v") + `), ` + specEntriesOf(form) + `)`
}

func specEntriesOf(form versions.Form) string {
	return `length(search_vector('', search_document_text(` + form.TextOf("v") + `)))`
}

func specMeasureQuery(form versions.Form, entries string) string {
	return `
	select s.artifact_id, s.number, coalesce(` + form.DocumentSizeOf("v") + `, 0), coalesce(` + entries + `, 0), v.created_at
	  from unnest($1::text[], $2::integer[]) as s (artifact_id, number)
	  left join public.artifact_versions v on v.artifact_id = s.artifact_id::uuid and v.number = s.number`
}

func readSpecVersions(ctx context.Context, tx pgx.Tx, reads *versionReads, specs []specVersion) (map[specVersion]specText, error) {
	return measureSpecs(ctx, tx, reads.specVersions, specs)
}

func measureSpecs(ctx context.Context, tx pgx.Tx, query string, specs []specVersion) (map[specVersion]specText, error) {
	texts := make(map[specVersion]specText, len(specs))
	if len(specs) == 0 {
		return texts, nil
	}
	artifacts := make([]string, len(specs))
	numbers := make([]int32, len(specs))
	for index, key := range specs {
		artifacts[index], numbers[index] = key.artifact, key.number
	}
	rows, err := tx.Query(ctx, query, artifacts, numbers)
	if err != nil {
		return nil, fmt.Errorf("measure %d versions of the issues' primary documents: %w", len(specs), err)
	}
	defer rows.Close()
	for rows.Next() {
		var key specVersion
		var text specText
		if err := rows.Scan(&key.artifact, &key.number, &text.bytes, &text.entries, &text.made); err != nil {
			return nil, fmt.Errorf("measure %d versions of the issues' primary documents: %w", len(specs), err)
		}
		texts[key] = text
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("measure %d versions of the issues' primary documents: %w", len(specs), err)
	}
	return texts, nil
}

type countedEvent struct {
	bytes, entries          int64
	spec                    specVersion
	hasSpec                 bool
	versions, cut, warnings int
}

func (d *decider) exactSpecs(ctx context.Context, bound batchBound) (int, error) {
	var specs []specVersion
	named := map[specVersion]bool{}
	for _, c := range d.counted {
		if c.hasSpec && !named[c.spec] {
			named[c.spec] = true
			specs = append(specs, c.spec)
		}
	}
	if len(specs) == 0 {
		return len(d.counted), nil
	}
	if _, err := d.tx.Exec(ctx, batchStatementQuery, statementTimeout(d.out.Bytes)); err != nil {
		return 0, fmt.Errorf("bound the exact count of %d specs: %w", len(specs), err)
	}
	exact, err := measureSpecs(ctx, d.tx, d.reads.specEntries, specs)
	if err != nil {
		return 0, fmt.Errorf("count %d specs exactly: %w", len(specs), err)
	}
	var again decided
	for index, c := range d.counted {
		entries := c.entries
		if c.hasSpec {
			entries += max(exact[c.spec].entries-d.specs[c.spec].entries, 0)
		}
		if !again.admit(bound, index, c.bytes, entries) {
			kept := d.counted[index-1]
			d.out.Versions, d.out.Cut, d.held = d.out.Versions[:kept.versions], kept.cut, d.held[:kept.warnings]
			d.out.Bytes, d.out.Entries = again.Bytes, again.Entries
			return index, nil
		}
	}
	d.out.Entries = again.Entries
	return len(d.counted), nil
}
