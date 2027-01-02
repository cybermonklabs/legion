package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	loadStartTablesFlag = "load-start-tables"
	loadStartBlocks     = 200
	loadStartBlocksMin  = 10
	loadStartReadLimit  = 30 * time.Second
	loadStartSlowUs     = 500
)

type loadStartTables struct {
	At        time.Time      `json:"at"`
	Unwritten unwrittenRows  `json:"search_items_unwritten"`
	Unread    string         `json:"search_items_unwritten_unread,omitempty"`
	Reads     loadStartReads `json:"search_items_reads"`
}

type loadStartReads struct {
	Blocks    int                 `json:"blocks"`
	TookS     float64             `json:"took_s"`
	Relations []loadStartRelation `json:"relations"`
	Unread    string              `json:"unread,omitempty"`
}

type loadStartRelation struct {
	Name      string  `json:"name"`
	Bytes     int64   `json:"bytes"`
	MedianUs  int64   `json:"median_us"`
	P95Us     int64   `json:"p95_us"`
	Over500Us int     `json:"over_500_us"`
	TimesUs   []int64 `json:"times_us,omitempty"`

	oid uint32
}

const loadStartRelationsSQL = `select w.name, w.oid, pg_relation_size(w.oid)
  from pg_class t
 cross join lateral (
   select 1, t.oid, 'table'::text
   union all
   select 2, t.reltoastrelid, 'long texts'
   union all
   select 3, i.indexrelid, 'index of the long texts' from pg_index i where i.indrelid = t.reltoastrelid
   union all
   select 4, i.indexrelid, x.relname::text from pg_index i join pg_class x on x.oid = i.indexrelid where i.indrelid = t.oid
 ) w(step, oid, name)
 where t.oid = to_regclass('public.search_items') and w.oid <> 0
 order by w.step, w.name`

const loadStartReadSQL = `with began as materialized (select clock_timestamp() at),
	read as materialized (select pg_prewarm($1::oid::regclass, 'read', 'main', $2, $2) from began),
	ended as materialized (select clock_timestamp() at from read)
	select (extract(epoch from ended.at - began.at) * 1e6)::bigint from ended, began`

func blocksByRelation(relations []loadStartRelation) []int {
	var all int64
	for _, r := range relations {
		all += r.Bytes
	}
	blocks := make([]int, len(relations))
	for i, r := range relations {
		share := math.Round(loadStartBlocks * float64(r.Bytes) / float64(max(all, 1)))
		blocks[i] = int(min(max(int64(share), loadStartBlocksMin), r.Bytes/prewarmBlockBytes))
	}
	return blocks
}

func readLoadStartTables(ctx context.Context, clk clock.Clock, url string, wait time.Duration, lg *log.Logger) *loadStartTables {
	t := &loadStartTables{}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.At, t.Unread, t.Reads.Unread = clk.Now().UTC(), err.Error(), err.Error()
		lg.Printf("load start: search_items was not read: %v", err)
		return t
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if wait == 0 {
		t.Unwritten.NotWaited = "-" + loadStartTablesFlag + " 0s"
	}
	if err := waitUnwritten(ctx, clk, conn, &t.Unwritten, wait); err != nil {
		t.Unread = err.Error()
	}
	t.At = clk.Now().UTC()
	began := time.Now()
	if err := t.Reads.read(ctx, conn); err != nil {
		t.Reads.Unread = err.Error()
	}
	t.Reads.TookS = time.Since(began).Seconds()
	lg.Print(t.text())
	return t
}

func (r *loadStartReads) read(ctx context.Context, conn *pgx.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, loadStartReadLimit)
	defer cancel()
	rows, err := conn.Query(ctx, loadStartRelationsSQL)
	if err != nil {
		return fmt.Errorf("read the sizes of search_items: %w", err)
	}
	r.Relations, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (relation loadStartRelation, err error) {
		err = row.Scan(&relation.Name, &relation.oid, &relation.Bytes)
		return relation, err
	})
	if err != nil {
		return fmt.Errorf("read the sizes of search_items: %w", err)
	}
	var installed bool
	if err := conn.QueryRow(ctx, `select to_regprocedure('pg_prewarm(regclass, text, text, bigint, bigint)') is not null`).Scan(&installed); err != nil {
		return fmt.Errorf("read whether pg_prewarm is installed: %w", err)
	}
	if !installed {
		return errors.New("pg_prewarm is not installed, so no block was read")
	}
	type block struct {
		relation int
		number   int64
	}
	var blocks []block
	for i, n := range blocksByRelation(r.Relations) {
		held := r.Relations[i].Bytes / prewarmBlockBytes
		for k := range int64(n) {
			from, to := k*held/int64(n), (k+1)*held/int64(n)
			blocks = append(blocks, block{i, from + rand.Int64N(to-from)})
		}
	}
	rand.Shuffle(len(blocks), func(i, k int) { blocks[i], blocks[k] = blocks[k], blocks[i] })
	timed := func(b block) (us int64, err error) {
		err = conn.QueryRow(ctx, loadStartReadSQL, r.Relations[b.relation].oid, b.number).Scan(&us)
		return us, err
	}
	if len(blocks) > 0 {
		_, err = timed(block{blocks[0].relation, 0})
	}
	for _, b := range blocks {
		var us int64
		if err == nil {
			us, err = timed(b)
		}
		if err != nil {
			err = fmt.Errorf("read a block of search_items after %d of %d: %w", r.Blocks, len(blocks), err)
			break
		}
		r.Blocks++
		r.Relations[b.relation].TimesUs = append(r.Relations[b.relation].TimesUs, us)
	}
	for i := range r.Relations {
		r.Relations[i].summarize()
	}
	return err
}

func (r *loadStartRelation) summarize() {
	if len(r.TimesUs) == 0 {
		return
	}
	slices.Sort(r.TimesUs)
	r.MedianUs, r.P95Us = nearestRank(r.TimesUs, 0.5), nearestRank(r.TimesUs, 0.95)
	first, _ := slices.BinarySearch(r.TimesUs, loadStartSlowUs+1)
	r.Over500Us = len(r.TimesUs) - first
}

func (t *loadStartTables) text() string {
	s := "load start: the database has no " + searchUnwrittenTable
	if t.Unwritten.Table {
		s = fmt.Sprintf("load start: %s holds %d rows, %d at the first count", searchUnwrittenTable, t.Unwritten.Rows, t.Unwritten.FirstRows)
	}
	if t.Unread != "" {
		s += " (" + t.Unread + ")"
	}
	s += fmt.Sprintf("; read %d blocks of search_items in %.1f s", t.Reads.Blocks, t.Reads.TookS)
	for _, r := range t.Reads.Relations {
		s += fmt.Sprintf("; %s: %d blocks, median %d us, p95 %d us, %d over %d us", r.Name, len(r.TimesUs), r.MedianUs, r.P95Us, r.Over500Us, loadStartSlowUs)
	}
	if t.Reads.Unread != "" {
		s += " (" + t.Reads.Unread + ")"
	}
	return s
}
