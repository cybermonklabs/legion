//go:build !race && testhooks

package documents_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	waitsEvery  = 50 * time.Millisecond
	countsAfter = 300 * time.Millisecond
	slowHold    = 800 * time.Millisecond
	slowRequest = 1500 * time.Millisecond
)

const waitsRead = `
	select a.pid::int8, case when a.backend_type = 'autovacuum worker' then left(a.query, 90) else a.backend_type end,
	       case when a.wait_event_type is not null then a.wait_event_type || ':' || a.wait_event
	            when a.state = 'active' then 'running' else coalesce(a.state, 'running') end
	       || case when a.wait_event_type = 'Lock' then coalesce((
	            select ' held by ' || string_agg(b.pid || ' [' || left(regexp_replace(btrim(b.query), '\s+', ' ', 'g'), 70) || ']', ' and ')
	            from pg_stat_activity b where b.pid = any(pg_blocking_pids(a.pid))), '') else '' end,
	       coalesce(i.reads, 0)::float8, coalesce(i.read_ms, 0)::float8, coalesce(i.extends, 0)::float8, coalesce(i.extend_ms, 0)::float8,
	       coalesce(i.writes, 0)::float8, coalesce(i.write_ms, 0)::float8,
	       coalesce(i.wal_writes, 0)::float8, coalesce(i.wal_write_ms, 0)::float8, coalesce(i.wal_syncs, 0)::float8, coalesce(i.wal_sync_ms, 0)::float8,
	       coalesce(w.wal_bytes, 0)::float8, coalesce(w.wal_fpi, 0)::float8
	from pg_stat_activity a
	left join lateral (
		select sum(reads) filter (where object = 'relation') as reads, sum(read_time) filter (where object = 'relation') as read_ms,
		       sum(extends) filter (where object = 'relation') as extends, sum(extend_time) filter (where object = 'relation') as extend_ms,
		       sum(writes) filter (where object = 'relation') as writes, sum(write_time) filter (where object = 'relation') as write_ms,
		       sum(writes) filter (where object = 'wal') as wal_writes, sum(write_time) filter (where object = 'wal') as wal_write_ms,
		       sum(fsyncs) filter (where object = 'wal') as wal_syncs, sum(fsync_time) filter (where object = 'wal') as wal_sync_ms
		from pg_stat_get_backend_io(a.pid)
	) i on a.backend_type = 'client backend'
	left join lateral pg_stat_get_backend_wal(a.pid) w on a.backend_type = 'client backend'
	where a.pid <> pg_backend_pid()
	  and (a.backend_type in ('checkpointer', 'background writer', 'walwriter', 'autovacuum worker')
	       or a.backend_type = 'client backend' and a.datname = current_database())`

type waitSample struct {
	at     time.Time
	wait   string
	counts [12]float64
}

type waitSamples struct {
	backends map[uint32][]waitSample
	others   map[string][]waitSample
	failure  error
}

func sampleWaits(t *testing.T, pool *store.Pool) (stop func() *waitSamples) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pool.Dedicated(ctx, "edit-time-waits")
	if err != nil {
		cancel()
		t.Fatalf("connect the wait sampler: %v", err)
	}
	samples := &waitSamples{backends: map[uint32][]waitSample{}, others: map[string][]waitSample{}}
	read := func() error {
		at := time.Now()
		rows, err := conn.Query(ctx, waitsRead)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pid int64
			var kind string
			sample := waitSample{at: at}
			into := []any{&pid, &kind, &sample.wait}
			for index := range sample.counts {
				into = append(into, &sample.counts[index])
			}
			if err := rows.Scan(into...); err != nil {
				return err
			}
			if kind == "client backend" {
				samples.backends[uint32(pid)] = append(samples.backends[uint32(pid)], sample)
			} else {
				samples.others[kind] = append(samples.others[kind], sample)
			}
		}
		return rows.Err()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(waitsEvery)
		defer ticker.Stop()
		for {
			if err := read(); err != nil {
				if ctx.Err() == nil {
					samples.failure = err
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	end := func() {
		cancel()
		<-done
		_ = conn.Close(context.Background())
	}
	t.Cleanup(func() { once.Do(end) })
	return func() *waitSamples {
		time.Sleep(countsAfter)
		once.Do(end)
		return samples
	}
}

func shares(samples []waitSample, from, to time.Time) string {
	counts, total := map[string]int{}, 0
	for _, sample := range samples {
		if !sample.at.Before(from) && !sample.at.After(to) {
			counts[sample.wait]++
			total++
		}
	}
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(counts[b], counts[a]), strings.Compare(a, b)) })
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%d%% %s", 100*counts[name]/total, name))
	}
	return fmt.Sprintf("%d samples: %s", total, strings.Join(parts, ", "))
}

func (e timedEdit) printWaits(samples *waitSamples, from, to time.Time) {
	if samples.failure != nil {
		fmt.Printf("WAITS FAILED: %v\n", samples.failure)
	}
	own, committed := samples.backends[e.backend], e.granted.Add(e.hold)
	aside := to.Sub(from) - e.request
	inStatements := map[editPhase]time.Duration{}
	for _, statement := range e.statements {
		if statement.own {
			inStatements[statement.phase] += statement.took
		}
	}
	before, after := e.granted.Sub(from)-aside, to.Sub(committed)
	fmt.Printf("WAITS hold=%.3f request=%.3f: before the lock %.3f (statements %.3f), under it %.3f (statements %.3f), after the commit %.3f (statements %.3f); under it %s\n",
		e.hold.Seconds(), e.request.Seconds(), before.Seconds(), inStatements[beforeTheLock].Seconds(), e.hold.Seconds(), inStatements[underTheLock].Seconds(),
		after.Seconds(), inStatements[afterTheCommit].Seconds(), shares(own, e.granted, committed))
	if e.hold <= slowHold && e.request <= slowRequest {
		return
	}
	fmt.Printf("SLOW whole request, the backend of the lock: %s\n", shares(own, from, to))
	slowest := slices.Clone(e.statements)
	slices.SortStableFunc(slowest, func(a, b editStatement) int { return cmp.Compare(b.took, a.took) })
	for _, statement := range slowest[:min(8, len(slowest))] {
		sql := strings.Join(strings.Fields(statement.sql), " ")
		fmt.Printf("SLOW statement %.3f s, started %.3f s after the request, %s, own=%t: %s\n", statement.took.Seconds(),
			statement.ended.Add(-statement.took).Sub(from).Seconds(), statement.phase, statement.own, sql[:min(130, len(sql))])
	}
	var first, last [12]float64
	for _, sample := range own {
		if sample.at.Before(e.granted) {
			first = sample.counts
		}
		last = sample.counts
	}
	for count := range last {
		last[count] -= first[count]
	}
	fmt.Printf("SLOW work under the lock: read %.0f pages in %.0f ms, added %.0f in %.0f ms, wrote %.0f in %.0f ms; log written %.0f times in %.0f ms, synced %.0f times in %.0f ms, %.1f MiB with %.0f full pages\n",
		last[0], last[1], last[2], last[3], last[4], last[5], last[6], last[7], last[8], last[9], last[10]/(1<<20), last[11])
	kinds := make([]string, 0, len(samples.others))
	for kind := range samples.others {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	for _, kind := range kinds {
		fmt.Printf("SLOW beside it, %s: %s\n", kind, shares(samples.others[kind], from, to))
	}
}
