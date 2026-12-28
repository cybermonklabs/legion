//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func measureSize(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return otherwise
}

const measuredKind = `(array['check_run','check_run','check_run','check_run','workflow_job','workflow_job','check_suite','workflow_run','status'])[1 + n %% 9]`

func TestMeasureReceiptAge(t *testing.T) {
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	say := func(form string, args ...any) { fmt.Fprintf(os.Stderr, "MEASURE "+form+"\n", args...) }
	unbounded := func(sql string, args ...any) (int64, error) {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return 0, err
		}
		defer conn.Release()
		defer func() { _ = conn.Conn().Close(ctx) }()
		if _, err := conn.Exec(ctx, `set statement_timeout = 0`); err != nil {
			return 0, err
		}
		tag, err := conn.Exec(ctx, sql, args...)
		return tag.RowsAffected(), err
	}
	run := func(what, sql string, args ...any) {
		started := time.Now()
		rows, err := unbounded(sql, args...)
		say("%s: %s, %d rows, %v", what, time.Since(started).Round(time.Millisecond), rows, err)
	}
	show := func(what, sql string, args ...any) {
		started := time.Now()
		rows, err := pool.Query(ctx, sql, args...)
		if err == nil {
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				say("%s | %s", what, line)
			}
			err = rows.Err()
			rows.Close()
		}
		say("%s: %s: %v", what, time.Since(started).Round(time.Millisecond), err)
	}
	const explain = `explain (analyze, buffers, settings) `
	read := func(what string) {
		show(what, explain+awaitedReceiptsQuery, cievidence.CopiesStream, bus.DispatchCICopiesPosition, bus.DispatchCIDurable, copyRetention)
	}
	pass := func(what string) int64 {
		started := time.Now()
		n, err := DiscardSettledReceipts(ctx, pool, time.Now().Add(-4*24*time.Hour))
		say("%s: %s, %d receipts, %v", what, time.Since(started).Round(time.Millisecond), n, err)
		return n
	}
	sizes := func(what string) {
		show(what+" sizes", `select relname || ' ' || reltuples::bigint || ' rows, heap ' || pg_size_pretty(pg_relation_size(oid)) || ', whole ' || pg_size_pretty(pg_total_relation_size(oid)) from pg_class where relname in ('ci_receipt_debts','applied_deliveries')`)
	}
	parallel := func(what string, from, to, parts int, insert func(from, to int) string) {
		started := time.Now()
		var wait sync.WaitGroup
		step := (to - from + parts) / parts
		for first := from; first <= to; first += step {
			wait.Go(func() {
				if _, err := unbounded(insert(first, min(first+step-1, to))); err != nil {
					t.Errorf("%s from %d: %v", what, first, err)
				}
			})
		}
		wait.Wait()
		say("%s: %s", what, time.Since(started).Round(time.Millisecond))
	}
	applied, settled := measureSize("MEASURE_APPLIED", 163000000), measureSize("MEASURE_SETTLED", 7000000)
	batch, backlog := measureSize("MEASURE_BATCH", 81000), measureSize("MEASURE_BACKLOG", 1000000)
	receipts := func(every string) func(from, to int) string {
		return func(from, to int) string {
			return fmt.Sprintf(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
				select 'octo-org/repo-' || n %% 20, n %% 20, substr(encode(sha256((n / 400)::text::bytea), 'hex'), 1, 40), `+measuredKind+`, n / 3, '', 0, md5(n::text)::uuid::text, 700, 300000000 - n,
					now() - %s, 400000000 - n, '%s' from generate_series(%d, %d) n`, every, cievidence.CopiesStream, from, to)
		}
	}
	run("position", `insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, stream_epoch)
		values ($1, 0, $2, now(), now(), 700)`, bus.DispatchCICopiesPosition, 300000000-applied)
	run("unlogged", `alter table applied_deliveries set unlogged`)
	run("no key", `alter table applied_deliveries drop constraint applied_deliveries_pkey`)
	run("no index", `drop index applied_deliveries_applied_at`)
	parallel("applied", 1, applied, 4, func(from, to int) string {
		return fmt.Sprintf(`insert into applied_deliveries (delivery_id, effect, applied_at)
			select md5(n::text)::uuid::text, 'ci_' || `+measuredKind+`, now() - make_interval(secs => n * 604800.0 / %d) from generate_series(%d, %d) n`, applied, from, to)
	})
	run("key", `do $$ begin set local maintenance_work_mem = '6GB'; set local max_parallel_maintenance_workers = 8; alter table applied_deliveries add primary key (delivery_id, effect); end $$`)
	if t.Failed() {
		t.FailNow()
	}
	run("index", `do $$ begin set local maintenance_work_mem = '6GB'; create index applied_deliveries_applied_at on applied_deliveries (applied_at); end $$`)
	run("vacuum", `vacuum analyze applied_deliveries`)

	parallel("first pass, settled receipts", 1, settled, 4, receipts("make_interval(secs => n * 259200.0 / "+strconv.Itoa(settled)+")"))
	run("first pass, vacuum", `vacuum analyze ci_receipt_debts`)
	sizes("first pass")
	read("first pass, the read before it")
	for i := 1; i <= 40; i++ {
		n := pass("first pass, " + strconv.Itoa(i))
		if n == 0 {
			break
		}
		if i%2 == 0 {
			read("first pass, the read after " + strconv.Itoa(i))
		}
	}
	sizes("first pass, end")
	run("first pass, vacuum after", `vacuum analyze ci_receipt_debts`)
	sizes("first pass, vacuumed")
	read("first pass, the read after the vacuum")

	for _, load := range []struct {
		name          string
		rows, backlog int
	}{{"five minutes today", batch / 10, 0}, {"five minutes at ten times", batch, 0}, {"an hour behind at ten times", batch, backlog}, {"three hours behind at ten times", batch, 3 * backlog}} {
		run(load.name+", empty", `truncate ci_receipt_debts`)
		run(load.name+", vacuum", `vacuum analyze ci_receipt_debts`)
		behind := "0"
		if load.backlog > 0 {
			behind = strconv.Itoa(load.backlog * 36 / 10000)
		}
		parallel(load.name+", applied receipts", 1, load.rows, 1, receipts("make_interval(secs => "+behind+" + n * 300.0 / "+strconv.Itoa(load.rows)+")"))
		if load.backlog > 0 {
			parallel(load.name+", waiting receipts", 1+applied, applied+load.backlog, 4, func(from, to int) string {
				return fmt.Sprintf(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
					select 'octo-org/repo-' || n %% 20, n %% 20, substr(encode(sha256((n / 400)::text::bytea), 'hex'), 1, 40), `+measuredKind+`, n / 3, '', 0, md5(n::text)::uuid::text, 700, 300000000 + n,
						now() - make_interval(secs => (n - %d) * %s.0 / %d), 400000000 + n, '%s' from generate_series(%d, %d) n`, applied, behind, load.backlog, cievidence.CopiesStream, from, to)
			})
		}
		read(load.name + ", the read, no statistics")
		run(load.name+", analyze", `analyze ci_receipt_debts`)
		sizes(load.name)
		read(load.name + ", the read")
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, explain+settledReceiptsDelete, int64(0), int64(settledReceiptPages), time.Now().Add(-4*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			say("%s | %s", load.name+", one transaction of the discard", line)
		}
		say("%s: %v", load.name+", one transaction of the discard", rows.Err())
		rows.Close()
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		pass(load.name + ", the discard")
		read(load.name + ", the read after the discard")
	}
}
