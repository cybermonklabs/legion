package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

type kindsQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type kindsIssue struct {
	Key    string `json:"key"`
	Number int64  `json:"number"`
	Status string `json:"status"`
}

type kindsPick struct {
	Status kindsIssue `json:"status"`
	Append kindsIssue `json:"append"`
	Rank   kindsIssue `json:"rank"`
	Anchor kindsIssue `json:"anchor"`
}

func (p kindsPick) OtherStatus() string {
	if p.Status.Status == "todo" {
		return "backlog"
	}
	return "todo"
}

const kindsPickStatement = `
with eligible as materialized (
  select key, number, status, key = any($2::text[]) as listed from public.issues
   where project_key = $1 and status <> 'done' and not ('legion' = any(labels))
), status_issue as (
  select e.key, e.number, e.status from eligible e join public.issues i using (key)
   where e.status in ('todo', 'backlog') and i.parent_key is null
     and not exists (select 1 from public.issues c where c.parent_key = i.key and c.status <> 'done')
   order by e.listed desc, e.number limit 1
), others as (
  select key, number, status, listed from eligible
   where key <> (select key from status_issue) order by listed desc, number limit 3
)
select json_build_object('status', (select row_to_json(s) from status_issue s),
  'others', (select json_agg(json_build_object('key', key, 'number', number, 'status', status) order by listed desc, number) from others))`

func pickKindsIssues(ctx context.Context, q kindsQuerier, project string, listed []string) (kindsPick, error) {
	var raw []byte
	if err := q.QueryRow(ctx, kindsPickStatement, project, listed).Scan(&raw); err != nil {
		return kindsPick{}, fmt.Errorf("read the open issues of %s: %w", project, err)
	}
	var picked struct {
		Status *kindsIssue  `json:"status"`
		Others []kindsIssue `json:"others"`
	}
	if err := json.Unmarshal(raw, &picked); err != nil {
		return kindsPick{}, fmt.Errorf("read the open issues of %s: %w", project, err)
	}
	if picked.Status == nil {
		return kindsPick{}, fmt.Errorf("of the open issues of %s, none is todo or backlog, a root and with no open child, whose status a write changes", project)
	}
	if len(picked.Others) < 3 {
		return kindsPick{}, fmt.Errorf("%s holds fewer than four open issues without the label legion, which the writes go to", project)
	}
	return kindsPick{Status: *picked.Status, Append: picked.Others[0], Rank: picked.Others[1], Anchor: picked.Others[2]}, nil
}

func kindsCreateBody(project, seed string, letters int) map[string]any {
	return map[string]any{"project": project, "title": "Kinds create " + kindsWord(seed, letters)}
}

func kindsRankBody(i int, anchor string) map[string]any {
	side := "before"
	if i%2 == 0 {
		side = "after"
	}
	return map[string]any{"rank": map[string]any{side: anchor}}
}

type walGate struct {
	Every, Span, Limit time.Duration
	Bound              float64
}

type walCount struct {
	Records int64
	Epoch   float64
}

type walSpan struct {
	Records int64
	Seconds float64
}

func (s walSpan) rate() float64 { return float64(s.Records) / s.Seconds }

func (g walGate) wait(ctx context.Context, c clock.Clock, read func(context.Context) (walCount, error)) (walSpan, time.Duration, error) {
	back := int(g.Span / g.Every)
	started := c.Now()
	var counts []walCount
	for {
		count, err := read(ctx)
		if err != nil {
			return walSpan{}, c.Now().Sub(started), err
		}
		if n := len(counts); n > 0 && count.Records < counts[n-1].Records {
			return walSpan{}, c.Now().Sub(started), errors.New("pg_stat_wal's records went back: its statistics were reset inside the quiet gate")
		}
		counts = append(counts, count)
		if len(counts) > back {
			counts = counts[len(counts)-1-back:]
			span := walSpan{Records: count.Records - counts[0].Records, Seconds: count.Epoch - counts[0].Epoch}
			waited := c.Now().Sub(started)
			if span.rate() <= g.Bound {
				return span, waited, nil
			}
			if waited >= g.Limit {
				return span, waited, fmt.Errorf("the WAL never fell to %g records a second over %s in %s of waiting; its last span read %d records in %.1f s, %.1f a second",
					g.Bound, g.Span, waited.Round(time.Second), span.Records, span.Seconds, span.rate())
			}
		}
		if err := c.Sleep(ctx, g.Every); err != nil {
			return walSpan{}, c.Now().Sub(started), err
		}
	}
}

type flushSettle struct {
	Flush, Every, Limit time.Duration
}

var errUnsettled = errors.New("the readings still moved")

func settle[R any](ctx context.Context, s flushSettle, c clock.Clock, read func(context.Context) (R, error), same func(a, b R) (bool, error)) (previous, last R, err error) {
	if err = c.Sleep(ctx, s.Flush); err != nil {
		return previous, last, err
	}
	started := c.Now()
	if last, err = read(ctx); err != nil {
		return previous, last, err
	}
	for {
		if err = c.Sleep(ctx, s.Every); err != nil {
			return previous, last, err
		}
		previous = last
		if last, err = read(ctx); err != nil {
			return previous, last, err
		}
		alike, err := same(previous, last)
		if err != nil || alike {
			return previous, last, err
		}
		if waited := c.Now().Sub(started); waited >= s.Limit {
			return previous, last, fmt.Errorf("%w %s after the flush pause", errUnsettled, waited.Round(time.Second))
		}
	}
}

const walRelationsStatement = `
with blocks as materialized (
  select * from %[1]s.pg_get_wal_block_info($1::text::pg_lsn, $2::text::pg_lsn, false)
), relation_records as (
  select reltablespace, reldatabase, relfilenode, resource_manager, record_type, start_lsn,
         max(record_length) as bytes, count(*) as block_refs,
         sum(block_fpi_length)::bigint as fpi_bytes,
         count(*) filter (where block_fpi_length > 0) as fpi_images
    from blocks group by 1, 2, 3, 4, 5, 6
), relation_totals as (
  select reltablespace, reldatabase, relfilenode, resource_manager, record_type,
         count(*) as records, sum(bytes)::bigint as bytes, sum(block_refs)::bigint as block_refs,
         sum(fpi_bytes)::bigint as fpi_bytes, sum(fpi_images)::bigint as fpi_images
    from relation_records group by 1, 2, 3, 4, 5
), resolved as (
  select r.*, case when reldatabase in (0, (select oid from pg_database where datname = current_database()))
                   then pg_filenode_relation(reltablespace, relfilenode) end as relid
    from relation_totals r
), related as (
  select r.reltablespace, r.reldatabase, r.relfilenode, d.datname as database,
         c.oid::regclass::text as relation, c.relkind,
         coalesce(owner.oid, tab.oid)::regclass::text as owning_table,
         r.resource_manager, r.record_type, r.records, r.bytes, r.block_refs, r.fpi_bytes, r.fpi_images
    from resolved r
    left join pg_database d on d.oid = r.reldatabase
    left join pg_class c on c.oid = r.relid
    left join pg_index ix on ix.indexrelid = c.oid
    left join pg_class tab on tab.oid = coalesce(ix.indrelid, c.oid)
    left join pg_class owner on owner.reltoastrelid = tab.oid
)
select coalesce(json_agg(r order by reltablespace, reldatabase, relfilenode, resource_manager, record_type), '[]'::json)
  from related r`

type walRelation struct {
	Reltablespace   int64   `json:"reltablespace,string"`
	Reldatabase     int64   `json:"reldatabase,string"`
	Relfilenode     int64   `json:"relfilenode,string"`
	Database        *string `json:"database"`
	Relation        *string `json:"relation"`
	Relkind         *string `json:"relkind"`
	OwningTable     *string `json:"owning_table"`
	ResourceManager string  `json:"resource_manager"`
	RecordType      string  `json:"record_type"`
	Records         int64   `json:"records"`
	Bytes           int64   `json:"bytes"`
	BlockRefs       int64   `json:"block_refs"`
	FPIBytes        int64   `json:"fpi_bytes"`
	FPIImages       int64   `json:"fpi_images"`
}

func readWALRelations(ctx context.Context, q kindsQuerier, schema, from, to string) ([]walRelation, error) {
	var raw []byte
	if err := q.QueryRow(ctx, fmt.Sprintf(walRelationsStatement, pgx.Identifier{schema}.Sanitize()), from, to).Scan(&raw); err != nil {
		return nil, fmt.Errorf("pg_get_wal_block_info from %s to %s: %w", from, to, err)
	}
	rows := []walRelation{}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("pg_get_wal_block_info from %s to %s: %w", from, to, err)
	}
	return rows, nil
}

func kindsWord(seed string, n int) string {
	sum := sha256.Sum256([]byte(seed))
	word := []byte(hex.EncodeToString(sum[:])[:n])
	for i, c := range word {
		if c <= '9' {
			word[i] = 'a' + (c - '0')
		} else {
			word[i] = 'k' + (c - 'a')
		}
	}
	return string(word)
}
