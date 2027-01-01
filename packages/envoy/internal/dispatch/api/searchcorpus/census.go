// Package searchcorpus writes the corpora of the search-at-a-cut cases through Dispatch's API. A
// Bazel action writes the measured corpora (cmd/buildsearchcorpus, //bazel/postgres:search_corpus_snapshot)
// before archiving PostgreSQL, and the tests clone them. The race tests write smaller corpora
// through their own servers.
package searchcorpus

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CensusTable holds, for each corpus a database holds, what its write wrote and measured, keyed by
// the corpus's template Key. It is in a schema of its own, so no table of the product's schema
// changes and a database cloned from the template carries it.
const CensusTable = "search_corpus.census"

// FromArchive requires the service signal and the source database recorded in the cloned census.
// The second check distinguishes a snapshot clone from a corpus filled on demand.
func FromArchive(ctx context.Context, database *store.Store) error {
	if os.Getenv("DISPATCH_TEST_BAZEL_FILLED") != "1" {
		return errors.New("the search corpus requires a restored template (DISPATCH_TEST_BAZEL_FILLED=1)")
	}
	var archived bool
	if err := database.Pool.QueryRow(ctx, `
		select count(template.oid) > 0 and count(template.oid) = count(*)
		  from `+CensusTable+` census
		  left join pg_catalog.pg_database template
		    on template.datname = census.source_database
		   and starts_with(template.datname::text, 'dispatch_snapshot_')
		   and not template.datallowconn and template.datconnlimit <> -2
		   and pg_catalog.shobj_description(template.oid, 'pg_database') is not null
	`).Scan(&archived); err != nil {
		return fmt.Errorf("read the search corpus's source template: %w", err)
	}
	if !archived {
		return errors.New("the search corpus's census does not name a closed archive template on this server")
	}
	return nil
}

// Digest hashes every column of the named public tables, ordered by table name and row hash.
// It omits artifact_versions.id, search_coverage_issues.inputs and search_text_versions_fill.token,
// which contain generated UUIDs or physical transaction IDs. For search_text_versions_spec.fill_token
// it records whether the token matches the fill cursor, since only that comparison affects searches.
func Digest(ctx context.Context, database *store.Store, tables []string) (string, error) {
	return digestRows(ctx, database.Pool, tables)
}

type digestReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func digestRows(ctx context.Context, conn digestReader, tables []string) (string, error) {
	return digestRowsWith(ctx, conn, tables, digestQuery)
}

func digestRowsWith(ctx context.Context, conn digestReader, tables []string, query func(string) string) (string, error) {
	sum := sha256.New()
	for _, table := range slices.Sorted(slices.Values(tables)) {
		var digest string
		if err := conn.QueryRow(ctx, query(table)).Scan(&digest); err != nil {
			return "", fmt.Errorf("digest the rows of %s: %w", table, err)
		}
		fmt.Fprintf(sum, "%q %s\n", table, digest)
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), nil
}

func digestQuery(table string) string {
	columns := "to_jsonb(t)"
	switch table {
	case "artifact_versions":
		columns += " - 'id'"
	case "search_coverage_issues":
		columns += " - 'inputs'"
	case "search_text_versions_fill":
		columns += " - 'token'"
	case "search_text_versions_spec":
		columns = `(to_jsonb(t) - 'fill_token') || jsonb_build_object('fill_token_current',
			t.fill_token = (select token from public.search_text_versions_fill where id = 1))`
	}
	return rowDigestQuery(table, "("+columns+")::text")
}

func rowDigestQuery(table, value string) string {
	return `select md5(coalesce(string_agg(row_digest, '' order by row_digest collate "C"), ''))
		  from (select md5(` + value + `) as row_digest
		          from ` + pgx.Identifier{"public", table}.Sanitize() + ` t) rows`
}

func archiveDigest(ctx context.Context, conn digestReader, tables []string) (string, error) {
	omitted := map[string]string{
		"artifact_versions":         "id",
		"search_coverage_issues":    "inputs",
		"search_text_versions_fill": "token",
		"search_text_versions_spec": "fill_token",
	}
	var columns map[string][]string
	if err := conn.QueryRow(ctx, `
		select jsonb_object_agg(relname, columns)
		  from (
		    select c.relname, array_agg(a.attname order by a.attnum) as columns
		      from pg_catalog.pg_class c
		      join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		      join pg_catalog.pg_attribute a on a.attrelid = c.oid
		     where n.nspname = 'public' and c.relname::text = any($1::text[])
		       and a.attnum > 0 and not a.attisdropped
		     group by c.relname
		  ) shapes`, slices.Sorted(maps.Keys(omitted))).Scan(&columns); err != nil {
		return "", fmt.Errorf("read the nearest archive table columns: %w", err)
	}
	rows := make(map[string]string, len(omitted))
	for table, skip := range omitted {
		names := columns[table]
		if len(names) < 2 || !slices.Contains(names, skip) {
			return "", fmt.Errorf("missing archive digest columns for %s", table)
		}
		var fields []string
		for _, name := range names {
			if name != skip {
				fields = append(fields, pgx.Identifier{"t", name}.Sanitize())
			}
		}
		if table == "search_text_versions_spec" {
			fields = append(fields, `t.fill_token = (select token from public.search_text_versions_fill where id = 1)`)
		}
		rows[table] = "row(" + strings.Join(fields, ", ") + ")"
	}

	// PostgreSQL sends the same typed fields without rendering large vectors and text as JSON.
	// The database clones come from the same migrated cluster, so their type IDs agree.
	return digestRowsWith(ctx, conn, tables, func(table string) string {
		row := rows[table]
		if row == "" {
			row = "t"
		}
		return rowDigestQuery(table, "pg_catalog.record_send("+row+")")
	})
}

// keepCensus writes corpus, as JSON, as key's row of CensusTable, after every write and measure of
// the corpus, so the row is in no measure.
func keepCensus(ctx context.Context, database *store.Store, key string, corpus any) error {
	body, err := json.Marshal(corpus)
	if err != nil {
		return fmt.Errorf("encode the census of %q: %w", key, err)
	}
	for _, statement := range []string{
		`create schema if not exists search_corpus`,
		`create table if not exists ` + CensusTable + ` (
			key text primary key, corpus jsonb not null, source_database name not null default current_database()
		)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("make %s: %w", CensusTable, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into `+CensusTable+` (key, corpus) values ($1, $2)`, key, body); err != nil {
		return fmt.Errorf("keep the census of %q: %w", key, err)
	}
	return nil
}

// readCensus decodes key's row of CensusTable into corpus.
func readCensus(ctx context.Context, database *store.Store, key string, corpus any) error {
	var body []byte
	err := database.Pool.QueryRow(ctx, `select corpus from `+CensusTable+` where key = $1`, key).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s holds no census of %q: no write of that corpus made this database", CensusTable, key)
	}
	if err != nil {
		return fmt.Errorf("read the census of %q from %s: %w", key, CensusTable, err)
	}
	if err := json.Unmarshal(body, corpus); err != nil {
		return fmt.Errorf("decode the census of %q: %w", key, err)
	}
	return nil
}
