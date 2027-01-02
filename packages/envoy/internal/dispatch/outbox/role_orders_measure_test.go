package outbox

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cputest"
)

var (
	stagesMu sync.Mutex
	spent    = map[string]time.Duration{}
	times    = map[string]int{}
)

func stage(name string) func() {
	began := time.Now()
	return func() {
		took := time.Since(began)
		stagesMu.Lock()
		defer stagesMu.Unlock()
		spent[name] += took
		times[name]++
	}
}

func measuredWorlds() int {
	worlds, err := strconv.Atoi(os.Getenv("ORDER_WORLDS"))
	if err != nil {
		return 4
	}
	return worlds
}

func statOf(pid int) (parent int, own, children time.Duration) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, 0
	}
	fields := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	at := func(index int) int { value, _ := strconv.Atoi(fields[index]); return value }
	const tick = 10 * time.Millisecond
	return at(1), time.Duration(at(11)+at(12)) * tick, time.Duration(at(13)+at(14)) * tick
}

func measure(t *testing.T) func(worlds, ran int) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("DISPATCH_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	var backend int
	if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `select pg_stat_statements_reset()`); err != nil {
		t.Fatal(err)
	}
	postmaster, _, _ := statOf(backend)
	postgres := func() time.Duration {
		_, own, children := statOf(postmaster)
		total := own + children
		all, _ := filepath.Glob("/proc/[0-9]*")
		for _, one := range all {
			pid, _ := strconv.Atoi(filepath.Base(one))
			if parent, its, _ := statOf(pid); parent == postmaster {
				total += its
			}
		}
		return total
	}
	began, goBegan, pgBegan := time.Now(), cputest.Process(), postgres()
	return func(worlds, ran int) {
		wall, goCPU, pgCPU := time.Since(began), cputest.Process()-goBegan, postgres()-pgBegan
		t.Logf("MEASURED worlds=%d orders=%d wall=%.1fs go_cpu=%.1fs pg_cpu=%.1fs cores=%.2f cpu_per_order=%.0fms wall_per_order_in_world=%.0fms",
			worlds, ran, wall.Seconds(), goCPU.Seconds(), pgCPU.Seconds(), (goCPU+pgCPU).Seconds()/wall.Seconds(),
			1000*(goCPU+pgCPU).Seconds()/float64(ran), 1000*wall.Seconds()*float64(worlds)/float64(ran))
		stagesMu.Lock()
		for _, name := range slices.Sorted(maps.Keys(spent)) {
			t.Logf("STAGE %-18s %6d times %7.1fs in all worlds %6.1fms each %6.1fms an order", name, times[name], spent[name].Seconds(),
				1000*spent[name].Seconds()/float64(times[name]), 1000*spent[name].Seconds()/float64(ran))
		}
		stagesMu.Unlock()
		rows, err := conn.Query(ctx, `select sum(calls)::bigint, sum(total_exec_time)::float8, sum(total_plan_time)::float8, sum(rows)::bigint,
			left(regexp_replace(query, '\s+', ' ', 'g'), 260) from pg_stat_statements group by 5 order by sum(total_exec_time + total_plan_time) desc`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var calls, count, number int64
		var exec, plan, execAll, planAll float64
		var query string
		for index := 0; rows.Next(); index++ {
			if err := rows.Scan(&calls, &exec, &plan, &number, &query); err != nil {
				t.Fatal(err)
			}
			count, execAll, planAll = count+calls, execAll+exec, planAll+plan
			if index < 40 {
				t.Logf("STATEMENT %6d calls exec %7.0fms plan %7.0fms rows %7d %s", calls, exec, plan, number, query)
			}
		}
		t.Logf("STATEMENTS %d calls (%.0f an order) exec %.1fs plan %.1fs", count, float64(count)/float64(ran), execAll/1000, planAll/1000)
	}
}
