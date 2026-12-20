package textversions

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// specText is what a batch measures of a version of a primary document (measureSpecs): the bytes
// of its markdown and its lexemes, 0 where no such version is or it holds none, and when it was
// made, nil where no such version is.
type specText struct {
	bytes, entries int64
	made           *time.Time
}

// specStoredEntriesSQL is the lexemes of the stored vector of the primary document version v,
// artifact_versions.search, which the first cut of a batch counts (readSpecVersions,
// readIssueRows): it parses no markdown. A version stored before migration 20261121060636 keeps
// the vector its trigger made then, which can hold fewer lexemes than the insert writes. A
// version with no vector counts null, which the readers take as none.
const specStoredEntriesSQL = `length(v.search)`

// specEntriesSQL is the lexemes of the primary document version v that the spec's part of an
// issue's vector holds (issue_search_vector, 20261121060636): the length of the vector
// search_vector makes of the version's markdown through search_document_text, Postgres's bound
// on one vector included. It parses the whole markdown, so only the exact count of the specs a
// batch admitted reads it (decider.exactSpecs). A version with no markdown counts null.
const specEntriesSQL = `length(search_vector('', search_document_text(v.markdown)))`

// specMeasureQuery measures each primary document version ($1 its documents' ids and $2 its
// numbers): the bytes of its markdown, read from the column's own length, its lexemes as entries
// counts them, and when it was made. A version that is not there is answered with 0 bytes, 0
// entries and a null time.
func specMeasureQuery(entries string) string {
	return `
	select s.artifact_id, s.number, coalesce(octet_length(v.markdown), 0), coalesce(` + entries + `, 0), v.created_at
	  from unnest($1::text[], $2::integer[]) as s (artifact_id, number)
	  left join public.artifact_versions v on v.artifact_id = s.artifact_id::uuid and v.number = s.number`
}

var (
	specVersionsQuery = specMeasureQuery(specStoredEntriesSQL)
	specEntriesQuery  = specMeasureQuery(specEntriesSQL)
)

// readSpecVersions measures specs in tx by their stored vectors, in one statement
// (specVersionsQuery): each of them is in the map.
func readSpecVersions(ctx context.Context, tx pgx.Tx, specs []specVersion) (map[specVersion]specText, error) {
	return measureSpecs(ctx, tx, specVersionsQuery, specs)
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

// countedEvent is what an event the first cut of decideVersions admitted counts: its bytes, its
// entries with its spec's stored count, the spec that count read, and the versions, the cut
// versions and the held warnings of the batch through it, which a later cut keeps.
type countedEvent struct {
	bytes, entries          int64
	spec                    specVersion
	hasSpec                 bool
	versions, cut, warnings int
}

// exactSpecs ends a batch whose first cut admitted the events of counted. That cut counted each
// spec by its stored vector, which can hold fewer lexemes than the insert writes. So it raises the
// statement bound to the admitted bytes, which hold each spec's markdown (decider.size), counts
// their specs in one statement (specEntriesQuery), and admits the events again with each spec at
// the larger of its two counts. No count falls, so the batch ends at or before the first cut and
// its first event stays in it; it drops the versions, cut versions and warnings of the events
// after the cut, and answers how many events it keeps.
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
	exact, err := measureSpecs(ctx, d.tx, specEntriesQuery, specs)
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
