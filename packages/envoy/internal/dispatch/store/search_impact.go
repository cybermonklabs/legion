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

// ImpactO5bSchema is O5b's extra objects, each named o5b_*, which BuildImpactO5bExtras creates
// after O5's own build (BuildImpactPostings) has committed. It changes none of O5's objects and
// no canonical source row, and it is no migration. The api package's O5b statements
// (search_impact_o5b_plan.go) read these objects; O5's own statements read none of them.
//
//   - o5b_unposted holds every search_items row that has no posting at all: a row with no project,
//     a row whose node was reserved for its author when its postings were last written, and a
//     row with no lexeme. The count change reads the rows of it that have a project and are not
//     author-only now, which no posting list reaches.
//   - o5b_postings_upkeep is a trigger on search_items that runs O5's own refresh (o5_refresh)
//     for each written row, in the transaction that writes search_items, and keeps the row's
//     o5b_unposted entry: so o5_impact_postings and o5b_unposted follow every insert, update and
//     delete of search_items, a change of a row's kind, id or project included. A change of
//     graph_nodes.visibility alone writes no search_items row, so it moves no posting; every read
//     checks the live visibility instead, as O5's do. o5b_postings_truncate empties both tables
//     when search_items is truncated. Both functions run as their owner, the role that ran the
//     build, so the measured server's role gets no write grant on either table.
//   - o5b_search_items_node and o5b_search_items_no_project let the author leg read only the rows
//     that are author-only now or have no project.
//   - o5b_search_items_written, o5b_issues_updated, o5b_issues_status, o5b_comments_written,
//     o5b_comments_issue, o5b_asks_written and o5b_messages_written let the filter change read
//     the rows a status or time filter passes before it reads their vectors. O5's statements test
//     each filter inside an OR on a column of their materialized q, which an index cannot serve,
//     so these indexes are not expected to change O5's plans.
const ImpactO5bSchema = `
create table if not exists public.o5b_unposted (
  kind text not null,
  item text not null,
  primary key (kind, item)
);
create or replace function public.o5b_postings_upkeep() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $o5b$
begin
  if tg_op = 'DELETE' then
    perform public.o5_refresh(old.kind, old.id, null);
    delete from public.o5b_unposted u where u.kind = old.kind and u.item = old.id;
    return null;
  end if;
  if tg_op = 'UPDATE' then
    if old.kind <> new.kind or old.id <> new.id then
      perform public.o5_refresh(old.kind, old.id, null);
      delete from public.o5b_unposted u where u.kind = old.kind and u.item = old.id;
    end if;
  end if;
  perform public.o5_refresh(new.kind, new.id, null);
  delete from public.o5b_unposted u where u.kind = new.kind and u.item = new.id;
  insert into public.o5b_unposted (kind, item)
  select new.kind, new.id
   where not exists(select from public.o5_impact_postings p where p.kind = new.kind and p.item = new.id);
  return null;
end
$o5b$;
create or replace function public.o5b_postings_truncate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public as $o5b$
begin
  truncate public.o5_impact_postings, public.o5b_unposted;
  return null;
end
$o5b$;
drop trigger if exists o5b_postings_upkeep on public.search_items;
create trigger o5b_postings_upkeep after insert or update or delete on public.search_items
  for each row execute function public.o5b_postings_upkeep();
drop trigger if exists o5b_postings_truncate on public.search_items;
create trigger o5b_postings_truncate after truncate on public.search_items
  for each statement execute function public.o5b_postings_truncate();
create index if not exists o5b_search_items_node on public.search_items (node_kind, node_id);
create index if not exists o5b_search_items_no_project on public.search_items (kind, id) where project_key is null;
create index if not exists o5b_search_items_written on public.search_items (written_at);
create index if not exists o5b_issues_updated on public.issues (updated_at);
create index if not exists o5b_issues_status on public.issues (status);
create index if not exists o5b_comments_written on public.comments ((coalesce(edited_at, created_at)));
create index if not exists o5b_comments_issue on public.comments (issue_key);
create index if not exists o5b_asks_written on public.asks ((coalesce(edited_at, created_at)));
create index if not exists o5b_messages_written on public.messages ((coalesce(edited_at, created_at)));
`

// impactO5bFillUnposted lists every search_items row that O5's build left without a posting.
const impactO5bFillUnposted = `truncate public.o5b_unposted;
insert into public.o5b_unposted (kind, item)
select s.kind, s.id from public.search_items s
 where not exists(select from public.o5_impact_postings p where p.kind = s.kind and p.item = s.id);
analyze public.o5b_unposted`

// ImpactO5bObject is one relation ImpactO5bSchema creates, with its measured size: pg_table_size
// for the table, pg_relation_size for an index.
type ImpactO5bObject struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Table string `json:"table"`
	Bytes int64  `json:"bytes"`
}

// impactO5bRelations is every relation ImpactO5bSchema creates, in its order.
var impactO5bRelations = []ImpactO5bObject{
	{Name: "o5b_unposted", Kind: "table", Table: "o5b_unposted"},
	{Name: "o5b_unposted_pkey", Kind: "index", Table: "o5b_unposted"},
	{Name: "o5b_search_items_node", Kind: "index", Table: "search_items"},
	{Name: "o5b_search_items_no_project", Kind: "index", Table: "search_items"},
	{Name: "o5b_search_items_written", Kind: "index", Table: "search_items"},
	{Name: "o5b_issues_updated", Kind: "index", Table: "issues"},
	{Name: "o5b_issues_status", Kind: "index", Table: "issues"},
	{Name: "o5b_comments_written", Kind: "index", Table: "comments"},
	{Name: "o5b_comments_issue", Kind: "index", Table: "comments"},
	{Name: "o5b_asks_written", Kind: "index", Table: "asks"},
	{Name: "o5b_messages_written", Kind: "index", Table: "messages"},
}

// ImpactO5bExtraReport is the o5b_extra part of the build's report: each extra relation's bytes,
// the triggers and functions it adds, the rows o5b_unposted holds, and the extras' own elapsed
// wall time through their commit, apart from O5's elapsed_ms.
type ImpactO5bExtraReport struct {
	Objects      []ImpactO5bObject `json:"objects"`
	Triggers     []string          `json:"triggers"`
	Functions    []string          `json:"functions"`
	UnpostedRows int64             `json:"unposted_rows"`
	ElapsedMS    float64           `json:"elapsed_ms"`
}

// ImpactO5bBuildReport is O5's build report with O5b's extras beside it.
type ImpactO5bBuildReport struct {
	ImpactBuildReport
	O5bExtra ImpactO5bExtraReport `json:"o5b_extra"`
}

// BuildImpactO5bPostings runs O5's build exactly (BuildImpactPostings, its own transaction and
// report) and then O5b's extras (BuildImpactO5bExtras) in a second transaction. Nothing may
// write search_items between the two: the extras' list of rows without postings is read from the
// postings the first transaction committed.
func BuildImpactO5bPostings(ctx context.Context, conn *pgx.Conn) (report ImpactO5bBuildReport, err error) {
	if report.ImpactBuildReport, err = BuildImpactPostings(ctx, conn); err != nil {
		return report, err
	}
	report.O5bExtra, err = BuildImpactO5bExtras(ctx, conn)
	return report, err
}

// BuildImpactO5bExtras creates ImpactO5bSchema's objects and fills o5b_unposted in one
// transaction, which holds search_items against writes from its first statement to its commit,
// and measures them. A failure rolls the whole transaction back.
func BuildImpactO5bExtras(ctx context.Context, conn *pgx.Conn) (report ImpactO5bExtraReport, err error) {
	started := time.Now()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return report, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `lock table public.search_items in share mode`); err != nil {
		return report, err
	}
	if _, err = tx.Exec(ctx, ImpactO5bSchema); err != nil {
		return report, fmt.Errorf("create the O5b objects: %w", err)
	}
	if _, err = tx.Exec(ctx, impactO5bFillUnposted); err != nil {
		return report, fmt.Errorf("fill o5b_unposted: %w", err)
	}
	if err = tx.QueryRow(ctx, `select count(*) from public.o5b_unposted`).Scan(&report.UnpostedRows); err != nil {
		return report, err
	}
	report.Objects = make([]ImpactO5bObject, 0, len(impactO5bRelations))
	for _, object := range impactO5bRelations {
		if err = tx.QueryRow(ctx, `select case when $2::text = 'table' then pg_table_size(('public.' || $1::text)::regclass)
		  else pg_relation_size(('public.' || $1::text)::regclass) end`, object.Name, object.Kind).Scan(&object.Bytes); err != nil {
			return report, fmt.Errorf("measure %s: %w", object.Name, err)
		}
		report.Objects = append(report.Objects, object)
	}
	if err = tx.Commit(ctx); err != nil {
		return report, err
	}
	report.Triggers = []string{"o5b_postings_upkeep", "o5b_postings_truncate"}
	report.Functions = []string{"o5b_postings_upkeep", "o5b_postings_truncate"}
	report.ElapsedMS = float64(time.Since(started).Nanoseconds()) / 1e6
	return report, nil
}

// ImpactTriggerWriteReport measures search_items UPDATEs with O5b's postings trigger enabled,
// not direct calls to o5_refresh. The source vector changes inside the rolled-back transaction;
// the source text never changes. The elapsed time per kind includes the UPDATE and its trigger,
// but excludes the before/after measurements.
type ImpactTriggerWriteReport struct {
	ImpactWriteReport
	Trigger             string `json:"trigger"`
	SourceVectorChanged bool   `json:"source_vector_changed"`
}

func ProbeImpactTriggerWrites(ctx context.Context, conn *pgx.Conn) (report ImpactTriggerWriteReport, err error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return report, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var enabled bool
	if err = tx.QueryRow(ctx, `select exists(select from pg_trigger
	  where tgrelid = 'public.search_items'::regclass and tgname = 'o5b_postings_upkeep'
	    and tgenabled in ('O', 'A'))`).Scan(&enabled); err != nil {
		return report, err
	}
	if !enabled {
		return report, fmt.Errorf("o5b_postings_upkeep must be enabled for the trigger write probe")
	}
	if _, err = tx.Exec(ctx, `create temporary table o5c_probe_before on commit drop as
	  select lexeme, project_key, impact from public.o5_impact_postings where false`); err != nil {
		return report, err
	}
	report.Kinds = make(map[string]ImpactWriteProbe, 5)
	for _, kind := range []string{"issue", "document", "comment", "ask", "message"} {
		var id, vector string
		var lexemes int64
		if err = tx.QueryRow(ctx, `select s.id, length(s.search),
		  (ts_delete(s.search, (tsvector_to_array(s.search))[1]) ||
		    to_tsvector('simple', 'o5writeprobe o5writeprobetwo'))::text
		  from public.search_items s where s.kind = $1 and length(s.search) > 1
		    and exists(select from public.o5_impact_postings p where p.kind = s.kind and p.item = s.id)
		  order by s.id limit 1`, kind).Scan(&id, &lexemes, &vector); err != nil {
			return report, fmt.Errorf("select %s trigger probe: %w", kind, err)
		}
		if _, err = tx.Exec(ctx, `truncate pg_temp.o5c_probe_before`); err != nil {
			return report, err
		}
		if _, err = tx.Exec(ctx, `insert into pg_temp.o5c_probe_before
		  select lexeme, project_key, impact from public.o5_impact_postings where kind = $1 and item = $2`, kind, id); err != nil {
			return report, err
		}
		started := time.Now()
		if _, err = tx.Exec(ctx, `update public.search_items set search = $3::tsvector where kind = $1 and id = $2`,
			kind, id, vector); err != nil {
			return report, fmt.Errorf("write %s trigger probe: %w", kind, err)
		}
		elapsed := float64(time.Since(started).Nanoseconds()) / 1e6
		var counts ImpactWriteCounts
		if err = tx.QueryRow(ctx, `select
		    count(*) filter(where b.lexeme is null),
		    count(*) filter(where b.lexeme is not null and a.lexeme is not null
		      and (b.project_key, b.impact) is distinct from (a.project_key, a.impact)),
		    count(*) filter(where a.lexeme is null)
		  from pg_temp.o5c_probe_before b full join
		    (select lexeme, project_key, impact from public.o5_impact_postings where kind = $1 and item = $2) a
		  using(lexeme)`, kind, id).Scan(&counts.Inserted, &counts.Updated, &counts.Deleted); err != nil {
			return report, err
		}
		report.Kinds[kind] = ImpactWriteProbe{Kind: kind, Item: id, Lexemes: lexemes,
			ImpactWriteCounts: counts, ElapsedMS: elapsed}
	}
	if err = tx.Rollback(ctx); err != nil {
		return report, err
	}
	report.Stage, report.Rollback, report.Sample = "impact-trigger-write-probes", true, ImpactWriteSample
	report.Trigger, report.SourceVectorChanged = "o5b_postings_upkeep", true
	return report, nil
}
