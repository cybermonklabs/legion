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
)

// The kinds protocol: writes of one kind at a time through Dispatch's HTTP API, on issues of one
// project, each kind between two readings of the database, so that the WAL and the row counts
// between them are that kind's. c-heap-only's kinds phase (loadgen heap-only-kinds, which
// job/issue-list-run.sh runs) and c-continuation-cost's write phases (loadgen continuation-writes)
// share it: the issues the writes go to (pickKindsIssues), the quiet gate before a measurement
// (walGate), the wait for the statistics after a kind's last write (flushSettle), each relation's
// WAL of a range (readWALRelations) and the word of a created issue's title (kindsWord). Each
// command states its own bounds with their reasons.

// kindsQuerier is the database a kinds statement runs on: a connection or a transaction.
type kindsQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// kindsIssue is an issue of the pick.
type kindsIssue struct {
	Key    string `json:"key"`
	Number int64  `json:"number"`
	Status string `json:"status"`
}

// kindsPick is the issues a run writes on, of one project's open issues without the label legion,
// those the run lists first and then the rest by number: Status, the first that is todo or
// backlog, a root and with no open child, whose status a write moves to the other of the two,
// which no rule of a parent's status refuses; then Append, Rank and Anchor, the next three. Each
// kind has issues of its own, so a kind finds its issue as the one before it left it.
type kindsPick struct {
	Status kindsIssue `json:"status"`
	Append kindsIssue `json:"append"`
	Rank   kindsIssue `json:"rank"`
	Anchor kindsIssue `json:"anchor"`
}

// OtherStatus is the other of todo and backlog than Status's.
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

// pickKindsIssues picks the issues of project that the writes go to (kindsPick), listed first.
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

// kindsClock is the clock the protocol waits on: the wall clock, or a test's.
type kindsClock struct {
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

func realKindsClock() kindsClock {
	return kindsClock{now: time.Now, sleep: func(ctx context.Context, d time.Duration) error {
		if !sleepUntil(ctx, time.Now().Add(d)) {
			return ctx.Err()
		}
		return nil
	}}
}

// walGate is the quiet gate before a measurement: the cluster's WAL records read every Every until
// the readings of the last Span hold at most Bound records a second, for at most Limit, past which
// the run fails, naming the rate the last span read, rather than measure on noise.
type walGate struct {
	Every, Span, Limit time.Duration
	Bound              float64
}

// walCount is one reading of the cluster's WAL records (pg_stat_wal's wal_records) and when it was
// read, in seconds since the epoch.
type walCount struct {
	Records int64
	Epoch   float64
}

// walSpan is the WAL records of a gate's last span and its seconds.
type walSpan struct {
	Records int64
	Seconds float64
}

func (s walSpan) rate() float64 { return float64(s.Records) / s.Seconds }

// wait reads the WAL with read until a span is quiet, and answers that span and how long the gate
// waited. A count below the one before it (pg_stat_wal reset) ends the wait with an error.
func (g walGate) wait(ctx context.Context, clock kindsClock, read func(context.Context) (walCount, error)) (walSpan, time.Duration, error) {
	back := int(g.Span / g.Every)
	started := clock.now()
	var counts []walCount
	for {
		count, err := read(ctx)
		if err != nil {
			return walSpan{}, clock.now().Sub(started), err
		}
		if n := len(counts); n > 0 && count.Records < counts[n-1].Records {
			return walSpan{}, clock.now().Sub(started), errors.New("pg_stat_wal's records went back: its statistics were reset inside the quiet gate")
		}
		counts = append(counts, count)
		if len(counts) > back {
			counts = counts[len(counts)-1-back:]
			span := walSpan{Records: count.Records - counts[0].Records, Seconds: count.Epoch - counts[0].Epoch}
			waited := clock.now().Sub(started)
			if span.rate() <= g.Bound {
				return span, waited, nil
			}
			if waited >= g.Limit {
				return span, waited, fmt.Errorf("the WAL never fell to %g records a second over %s in %s of waiting; its last span read %d records in %.1f s, %.1f a second",
					g.Bound, g.Span, waited.Round(time.Second), span.Records, span.Seconds, span.rate())
			}
		}
		if err := clock.sleep(ctx, g.Every); err != nil {
			return walSpan{}, clock.now().Sub(started), err
		}
	}
}

// flushSettle is the wait for the statistics after a kind's last write. A backend adds its WAL
// counts to pg_stat_wal, and its rows' counts to pg_stat_user_tables, when it reports its
// statistics, at most once a second while it works and within 10 s once it is idle (PostgreSQL's
// PGSTAT_IDLE_INTERVAL): so the first reading comes Flush after the last write, and then one every
// Every until two in a row agree, for at most Limit after the first, past which the run fails,
// naming the two that still differ.
type flushSettle struct {
	Flush, Every, Limit time.Duration
}

// errUnsettled ends a settle whose readings still moved past its Limit.
var errUnsettled = errors.New("the readings still moved")

// settle reads with read, as s says, until same holds two readings in a row alike, and answers the
// last two.
func settle[R any](ctx context.Context, s flushSettle, clock kindsClock, read func(context.Context) (R, error), same func(a, b R) (bool, error)) (previous, last R, err error) {
	if err = clock.sleep(ctx, s.Flush); err != nil {
		return previous, last, err
	}
	started := clock.now()
	if last, err = read(ctx); err != nil {
		return previous, last, err
	}
	for {
		if err = clock.sleep(ctx, s.Every); err != nil {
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
		if waited := clock.now().Sub(started); waited >= s.Limit {
			return previous, last, fmt.Errorf("%w %s after the flush pause", errUnsettled, waited.Round(time.Second))
		}
	}
}

// walRelationsStatement is each relation's WAL of one record type in an LSN range, from
// pg_walinspect's schema %[1]s: the records that hold a block of it (a record on two of its blocks
// counts once, a record on two relations on each, and a record that holds no block, a commit, on
// none), each record's whole length once for each relation it references, the block references
// and the full-page images among them. A relation is its tablespace, database and relfilenode,
// resolved (pg_filenode_relation) while the measured database still has it, and only for that
// database or the shared catalogs (database 0), with the table that owns it, so an index's records
// and a TOAST table's or TOAST index's count to their table; one of another database, or one the
// database no longer has, keeps those three numbers and no name.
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

// walRelation is one relation's records of one record type (walRelationsStatement). Bytes counts
// each record whole once for each relation it references, so two relations' rows can count one
// record twice. PostgreSQL writes an oid in JSON as a string.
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

// readWALRelations reads each relation's WAL from from to to (walRelationsStatement), with
// pg_walinspect's functions in the schema schema.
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

// walOfTable sums the records and bytes of the rows whose owning table is table: its heap, its
// indexes, its TOAST table and the TOAST table's index.
func walOfTable(rows []walRelation, table string) (records, bytes int64) {
	for _, r := range rows {
		if r.OwningTable != nil && *r.OwningTable == table {
			records += r.Records
			bytes += r.Bytes
		}
	}
	return records, bytes
}

// kindsWord is n letters of the sha256 of seed, each hexadecimal digit made a letter (0 to 9 as a
// to j, a to f as k to p): a word of a created issue's title that no other issue holds, so the
// near-copy gate finds no issue it copies (api/duplicates.go: a text with fewer than three terms
// another issue holds is not scored).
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
