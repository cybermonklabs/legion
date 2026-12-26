package store

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func supersedeValueStage(stage string, databases []supersedeDatabase) func() {
	start := time.Now()
	history := databases[0].history
	supersedeTraceWrite(map[string]any{"k": "value_begin", "stage": stage, "history": history, "start": start.UnixMicro()})
	return func() {
		supersedeTraceWrite(map[string]any{"k": "value_stage", "stage": stage, "history": history, "start": start.UnixMicro(), "us": time.Since(start).Microseconds()})
	}
}

var supersedeTraceMu sync.Mutex

type supersedeAcquireStart struct{}

type supersedeAdminTracer struct{}

func (supersedeAdminTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (supersedeAdminTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (supersedeAdminTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, supersedeAcquireStart{}, time.Now())
}

func (supersedeAdminTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if start, ok := ctx.Value(supersedeAcquireStart{}).(time.Time); ok {
		supersedeTraceWrite(map[string]any{"k": "acquire", "start": start.UnixMicro(), "us": time.Since(start).Microseconds(), "failed": data.Err != nil})
	}
}

func supersedeTraceWrite(record map[string]any) {
	line, err := json.Marshal(record)
	if err != nil {
		return
	}
	supersedeTraceMu.Lock()
	defer supersedeTraceMu.Unlock()
	fmt.Fprintf(os.Stderr, "\nsupersede-trace %s\n", line)
}

func supersedeTraceCase(t *testing.T) string {
	_, name, _ := strings.Cut(t.Name(), "/")
	return name
}

func supersedeStage(t *testing.T, stage, detail string) func() {
	start := time.Now()
	supersedeTraceWrite(map[string]any{"k": "begin", "case": supersedeTraceCase(t), "stage": stage, "detail": detail, "start": start.UnixMicro()})
	return func() {
		supersedeTraceWrite(map[string]any{"k": "stage", "case": supersedeTraceCase(t), "stage": stage, "detail": detail,
			"start": start.UnixMicro(), "us": time.Since(start).Microseconds()})
	}
}

type supersedeTotals struct {
	mu    sync.Mutex
	us    map[string]int64
	calls map[string]int
}

func newSupersedeTotals() *supersedeTotals {
	return &supersedeTotals{us: map[string]int64{}, calls: map[string]int{}}
}

func (s *supersedeTotals) add(name string) func() {
	start := time.Now()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.us[name] += time.Since(start).Microseconds()
		s.calls[name]++
	}
}

func supersedeTraceResources() map[string]any {
	record := map[string]any{"k": "res", "at": time.Now().UnixMicro()}
	for _, name := range []string{"cpu.stat", "cpu.pressure", "io.pressure", "memory.pressure", "io.stat", "memory.current"} {
		if body, err := os.ReadFile("/sys/fs/cgroup/" + name); err == nil {
			record[name] = strings.TrimSpace(string(body))
		}
	}
	for name, who := range map[string]int{"self": syscall.RUSAGE_SELF, "children": syscall.RUSAGE_CHILDREN} {
		var usage syscall.Rusage
		if syscall.Getrusage(who, &usage) == nil {
			record[name] = []int64{usage.Utime.Nano() / 1000, usage.Stime.Nano() / 1000}
		}
	}
	return record
}

func supersedeTraceObserve(admin url.URL) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		connectCtx, connectCancel := context.WithTimeout(ctx, 3*time.Second)
		conn, err := pgx.Connect(connectCtx, admin.String())
		connectCancel()
		if err != nil {
			supersedeTraceWrite(map[string]any{"k": "observer", "error": "could not connect to PostgreSQL"})
			return
		}
		defer func() {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer closeCancel()
			_ = conn.Close(closeCtx)
		}()
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			at := time.Now()
			var activity, checkpointer string
			queryCtx, queryCancel := context.WithTimeout(ctx, 500*time.Millisecond)
			err := conn.QueryRow(queryCtx, `select
				coalesce((select jsonb_agg(jsonb_build_array(kind, wait, statement, n)) from (
					select backend_type as kind, coalesce(wait_event_type || '/' || wait_event, 'running') as wait,
						lower(left(regexp_replace(query, '\s+', ' ', 'g'), 24)) as statement, count(*) as n
					from pg_stat_activity
					where pid <> pg_backend_pid() and (state = 'active' or backend_type = 'checkpointer')
					group by 1, 2, 3) s), '[]')::text,
				(select to_jsonb(c) from pg_stat_checkpointer c)::text`).Scan(&activity, &checkpointer)
			queryCancel()
			record := supersedeTraceResources()
			record["pg_us"] = time.Since(at).Microseconds()
			if err == nil {
				record["activity"] = json.RawMessage(activity)
				record["checkpointer"] = json.RawMessage(checkpointer)
			} else if ctx.Err() == nil {
				record["error"] = err.Error()
			}
			supersedeTraceWrite(record)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		began := time.Now()
		cancel()
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-done:
			supersedeTraceWrite(map[string]any{"k": "observer_end", "us": time.Since(began).Microseconds()})
		case <-timer.C:
			supersedeTraceWrite(map[string]any{"k": "observer_end", "error": "observer shutdown exceeded one second"})
		}
	}
}
