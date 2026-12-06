package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ImpactSchema belongs only to the seeded O5 measurement prototype. It is not a
// migration, and no online worker maintains it after BuildImpactPostings returns.
const ImpactSchema = `
create table if not exists public.o5_impact_postings (
  lexeme text collate "C" not null,
  project_key text not null,
  kind text not null,
  impact float8 not null,
  item text not null,
  primary key (kind, item, lexeme)
);
create or replace function public.o5_impact(v tsvector, word text) returns float8
language sql immutable strict parallel safe as $o5$
  select tf * 2.2::float8 / (tf + 1.2::float8 *
    (1::float8 - 0.75::float8 + 0.75::float8 * length(v)::float8 / 100::float8))
  from (select ts_rank_cd('{1,1,1,1}', v,
    ('''' || replace(replace(word, '\', '\\'), '''', '''''') || '''')::tsquery, 0)::float8 as tf offset 0) t
$o5$;
create or replace function public.o5_lexemes(q tsquery) returns text[]
language sql immutable strict parallel safe as $o5$
  select coalesce(array_agg(word order by word collate "C"), '{}'::text[])
  from (select distinct (tsvector_to_array(m[1]::tsvector))[1] as word
    from regexp_matches(querytree(q), '''(?:[^'']|'''')*''', 'g') m) words
$o5$;
create or replace function public.o5_score(k text, ident text, v tsvector, nk text, ni text, project text, words text[])
returns float8 language plpgsql stable parallel safe as $o5$
declare word text; part float8; score float8 := 0; author_only boolean;
begin
  select exists(select from public.graph_nodes g
    where g.kind = nk and g.id = ni and g.visibility = 'author') into author_only;
  -- Both paths add exactly the same float8 terms, left to right in C lexeme order.
  foreach word in array words loop
    if author_only or project is null then
      part := public.o5_impact(v, word);
    else
      select p.impact into part from public.o5_impact_postings p
        where p.kind = k and p.item = ident and p.lexeme = word;
    end if;
    score := score + coalesce(part, 0::float8);
  end loop;
  return score;
end
$o5$;
create or replace function public.o5_refresh(k text default null, ident text default null, override_vector tsvector default null)
returns table(inserted bigint, updated bigint, deleted bigint)
language sql volatile as $o5$
  with desired as materialized (
    select l.lexeme, s.project_key, s.kind,
           public.o5_impact(coalesce(override_vector, s.search), l.lexeme) as impact, s.id as item
    from public.search_items s
    cross join lateral unnest(tsvector_to_array(coalesce(override_vector, s.search))) l(lexeme)
    where (k is null or s.kind = k) and (ident is null or s.id = ident)
      and s.project_key is not null
      and not exists(select from public.graph_nodes g
        where g.kind = s.node_kind and g.id = s.node_id and g.visibility = 'author')
  ), removed as (
    delete from public.o5_impact_postings p
    where (k is null or p.kind = k) and (ident is null or p.item = ident)
      and not exists(select from desired d where (d.kind, d.item, d.lexeme) = (p.kind, p.item, p.lexeme))
    returning 1
  ), changed as (
    update public.o5_impact_postings p set impact = d.impact, project_key = d.project_key
    from desired d where (d.kind, d.item, d.lexeme) = (p.kind, p.item, p.lexeme)
      and (p.impact, p.project_key) is distinct from (d.impact, d.project_key)
    returning 1
  ), added as (
    insert into public.o5_impact_postings (lexeme, project_key, kind, impact, item)
    select d.lexeme, d.project_key, d.kind, d.impact, d.item from desired d
    where not exists(select from public.o5_impact_postings p
      where (p.kind, p.item, p.lexeme) = (d.kind, d.item, d.lexeme))
    returning 1
  ) select (select count(*) from added), (select count(*) from changed), (select count(*) from removed)
$o5$;
`

// ImpactBuildReport reports actual persisted rows and relation bytes, not estimates.
type ImpactBuildReport struct {
	Stage       string  `json:"stage"`
	Rows        int64   `json:"rows"`
	SourceItems int64   `json:"source_items"`
	TableBytes  int64   `json:"table_bytes"`
	IndexBytes  int64   `json:"index_bytes"`
	ElapsedMS   float64 `json:"elapsed_ms"`
}

type ImpactWriteCounts struct {
	Inserted int64 `json:"inserted"`
	Updated  int64 `json:"updated"`
	Deleted  int64 `json:"deleted"`
}

// BuildImpactPostings atomically replaces only the prototype's own data. A failure
// rolls back the complete build, including DDL, rather than publishing a partial table.
func BuildImpactPostings(ctx context.Context, conn *pgx.Conn) (report ImpactBuildReport, err error) {
	started := time.Now()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return report, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, ImpactSchema); err != nil {
		return report, fmt.Errorf("create impact prototype: %w", err)
	}
	if _, err = tx.Exec(ctx, `truncate public.o5_impact_postings`); err != nil {
		return report, err
	}
	if _, err = RefreshImpactItem(ctx, tx, nil, nil, nil); err != nil {
		return report, err
	}
	if _, err = tx.Exec(ctx, `create index if not exists o5_impact_ordered on public.o5_impact_postings
	  (lexeme, project_key, kind, impact desc, item); analyze public.o5_impact_postings`); err != nil {
		return report, err
	}
	err = tx.QueryRow(ctx, `select count(*), (select count(*) from public.search_items),
	  pg_table_size('public.o5_impact_postings'), pg_indexes_size('public.o5_impact_postings')
	  from public.o5_impact_postings`).Scan(&report.Rows, &report.SourceItems, &report.TableBytes, &report.IndexBytes)
	if err != nil {
		return report, err
	}
	if err = tx.Commit(ctx); err != nil {
		return report, err
	}
	report.Stage, report.ElapsedMS = "impact-built", float64(time.Since(started).Nanoseconds())/1e6
	return report, nil
}

// RefreshImpactItem is the same DML path for a full build and for single-item
// maintenance probes. A nil vector reads the canonical search_items vector;
// an override changes only the desired postings, never the source text or vector.
func RefreshImpactItem(ctx context.Context, tx pgx.Tx, kind, id, vector *string) (counts ImpactWriteCounts, err error) {
	err = tx.QueryRow(ctx, `select inserted, updated, deleted from public.o5_refresh($1, $2, $3::tsvector)`, kind, id, vector).
		Scan(&counts.Inserted, &counts.Updated, &counts.Deleted)
	return counts, err
}

// ImpactWriteProbe is one measured refresh. Lexemes is the selected item's distinct
// lexeme count before the probe's change, the size the refresh's DML scales with.
type ImpactWriteProbe struct {
	Kind    string `json:"kind"`
	Item    string `json:"item"`
	Lexemes int64  `json:"lexemes"`
	ImpactWriteCounts
	ElapsedMS float64 `json:"elapsed_ms"`
}

// ImpactWriteSample says how each probe's item was chosen: deterministically, and
// not as a representative or typical item of its kind.
const ImpactWriteSample = "deterministic: the lowest-id public item of each kind with at least two lexemes; not representative or typical"

type ImpactWriteReport struct {
	Stage             string                      `json:"stage"`
	Rollback          bool                        `json:"rollback"`
	SourceTextChanged bool                        `json:"source_text_changed"`
	Sample            string                      `json:"sample"`
	Kinds             map[string]ImpactWriteProbe `json:"kinds"`
}

// ProbeImpactWrites refreshes one deterministically selected public item of every
// kind (ImpactWriteSample) with a changed vector: remove its first lexeme and add
// two probe lexemes. All DML is real and measured; the transaction is rolled back
// before the report is returned.
func ProbeImpactWrites(ctx context.Context, conn *pgx.Conn) (report ImpactWriteReport, err error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return report, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	report.Kinds = make(map[string]ImpactWriteProbe, 5)
	for _, kind := range []string{"issue", "document", "comment", "ask", "message"} {
		var id, vector string
		var lexemes int64
		err = tx.QueryRow(ctx, `select s.id, length(s.search),
		  (ts_delete(s.search, (tsvector_to_array(s.search))[1]) || to_tsvector('simple', 'o5writeprobe o5writeprobetwo'))::text
		  from public.search_items s where s.kind = $1 and length(s.search) > 1
		    and exists(select from public.o5_impact_postings p where p.kind = s.kind and p.item = s.id)
		  order by s.id limit 1`, kind).Scan(&id, &lexemes, &vector)
		if err != nil {
			return report, fmt.Errorf("select %s write probe: %w", kind, err)
		}
		started := time.Now()
		counts, err := RefreshImpactItem(ctx, tx, &kind, &id, &vector)
		if err != nil {
			return report, fmt.Errorf("refresh %s write probe: %w", kind, err)
		}
		report.Kinds[kind] = ImpactWriteProbe{Kind: kind, Item: id, Lexemes: lexemes, ImpactWriteCounts: counts,
			ElapsedMS: float64(time.Since(started).Nanoseconds()) / 1e6}
	}
	if err = tx.Rollback(ctx); err != nil {
		return report, err
	}
	report.Stage, report.Rollback, report.Sample = "impact-write-probes", true, ImpactWriteSample
	return report, nil
}
