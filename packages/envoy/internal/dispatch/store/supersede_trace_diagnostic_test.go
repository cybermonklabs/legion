package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

const supersedeObserverSQL = `with observed as (
	select pid, datname, backend_type as kind, coalesce(state, '') as state,
		coalesce(wait_event_type || '/' || wait_event, 'running') as wait,
		case
			when query ~* '^\s*select\s+pg_terminate_backend\(' then 'terminate'
			when query ~* '^\s*drop\s+database\s' then 'drop'
			when query ~* '^\s*create\s+database\s' then 'create'
			when query ~* '^\s*alter\s+database\s' and query ~* '\sset\s+jit\s*=\s*off\s*$' then 'without_jit'
			else 'other'
		end as statement,
		backend_start, xact_start, query_start, state_change
	from pg_stat_activity
	where pid <> pg_backend_pid() and (
		state = 'active'
		or backend_type in ('checkpointer', 'background writer', 'walwriter', 'autovacuum launcher', 'autovacuum worker')
		or datname like 'dispatch_test_%' or datname like 'dispatch_template_%'
	)
)
select
	coalesce((select jsonb_agg(jsonb_build_array(kind, wait, statement, n)) from (
		select kind, wait, statement, count(*) as n from observed group by 1, 2, 3
	) s), '[]')::text,
	coalesce((select jsonb_agg(to_jsonb(o)) from observed o), '[]')::text,
	(select to_jsonb(c) from pg_stat_checkpointer c)::text`

var (
	supersedeTraceEpoch          = time.Now()
	supersedeTraceMu             sync.Mutex
	supersedeTraceID             atomic.Uint64
	errSupersedeTraceInterrupted = errors.New("diagnostic span interrupted")
)

type supersedeAcquireStart struct{}
type supersedeQueryStart struct{}
type supersedeTraceIdentityKey struct{}

type supersedeTraceIdentity struct {
	worker   int
	database string
	owner    string
	cleanup  string
}

type supersedeAdminTracer struct{}

func (supersedeAdminTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	category, database := supersedeTraceStatement(data.SQL, data.Args)
	fields := map[string]any{"category": category}
	supersedeTraceContext(fields, ctx)
	if database != "" {
		fields["database"] = database
	}
	done := supersedeTraceSpan("query_begin", "query", fields, nil)
	return context.WithValue(ctx, supersedeQueryStart{}, done)
}

func (supersedeAdminTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if done, ok := ctx.Value(supersedeQueryStart{}).(func(...error)); ok {
		done(data.Err)
	}
}

func (supersedeAdminTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	fields := map[string]any{}
	supersedeTraceContext(fields, ctx)
	done := supersedeTraceSpan("acquire_begin", "acquire", fields, nil)
	return context.WithValue(ctx, supersedeAcquireStart{}, done)
}

func (supersedeAdminTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if done, ok := ctx.Value(supersedeAcquireStart{}).(func(...error)); ok {
		done(data.Err)
	}
}

func supersedeTraceContext(record map[string]any, ctx context.Context) {
	if identity, ok := ctx.Value(supersedeTraceIdentityKey{}).(supersedeTraceIdentity); ok {
		record["worker"] = identity.worker
		record["database"] = identity.database
		record["owner"] = identity.owner
		record["cleanup"] = identity.cleanup
	}
}

func supersedeTraceStatement(statement string, args []any) (string, string) {
	text := strings.TrimSpace(statement)
	lower := strings.ToLower(text)
	category, rest := "other", ""
	switch {
	case strings.HasPrefix(lower, "select pg_terminate_backend("):
		category = "terminate"
		if strings.Contains(lower, "from pg_stat_activity") && strings.Contains(lower, "datname = $1") && len(args) > 0 {
			if name, ok := args[0].(string); ok {
				return category, name
			}
		}
	case strings.HasPrefix(lower, "drop database "):
		category, rest = "drop", text[len("drop database "):]
		if strings.HasPrefix(strings.ToLower(rest), "if exists ") {
			rest = rest[len("if exists "):]
		}
	case strings.HasPrefix(lower, "create database "):
		category, rest = "create", text[len("create database "):]
	case strings.HasPrefix(lower, "alter database ") && strings.HasSuffix(lower, " set jit = off"):
		category, rest = "without_jit", text[len("alter database "):]
	}
	if !strings.HasPrefix(rest, `"`) {
		return category, ""
	}
	var name strings.Builder
	for i := 1; i < len(rest); i++ {
		if rest[i] == '"' {
			if i+1 < len(rest) && rest[i+1] == '"' {
				name.WriteByte('"')
				i++
				continue
			}
			return category, name.String()
		}
		name.WriteByte(rest[i])
	}
	return category, ""
}

func supersedeTraceError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errSupersedeTraceInterrupted):
		return "interrupted"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "postgres_sqlstate_" + pgErr.Code
	}
	return fmt.Sprintf("%T", err)
}

func supersedeTraceWrite(record map[string]any) {
	record["at"] = time.Now().UnixMicro()
	record["elapsed_us"] = time.Since(supersedeTraceEpoch).Microseconds()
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

func supersedeTraceSpan(begin, end string, fields map[string]any, t *testing.T) func(...error) {
	start := time.Now()
	fields["k"] = begin
	fields["id"] = supersedeTraceID.Add(1)
	fields["start"] = start.UnixMicro()
	fields["start_us"] = time.Since(supersedeTraceEpoch).Microseconds()
	if t != nil {
		if _, ok := fields["owner"]; !ok {
			fields["owner"] = t.Name()
		}
		giveUp, bounded := testwait.GiveUpAt(t)
		fields["give_up_at"] = giveUp
		fields["give_up_bounded"] = bounded
		if bounded {
			fields["give_up_remaining_us"] = time.Until(giveUp).Microseconds()
		}
	}
	supersedeTraceWrite(fields)
	var once sync.Once
	return func(result ...error) {
		once.Do(func() {
			var err error
			if len(result) > 0 {
				err = result[0]
			}
			fields["k"] = end
			fields["end"] = time.Now().UnixMicro()
			fields["end_us"] = time.Since(supersedeTraceEpoch).Microseconds()
			fields["us"] = time.Since(start).Microseconds()
			fields["completed"] = true
			fields["outcome"] = "ok"
			if err != nil {
				fields["outcome"] = "error"
				fields["error"] = supersedeTraceError(err)
				if errors.Is(err, errSupersedeTraceInterrupted) {
					fields["outcome"] = "interrupted"
					fields["completed"] = false
				}
			}
			if t != nil {
				fields["test_failed"] = t.Failed()
				giveUp, bounded := testwait.GiveUpAt(t)
				fields["end_give_up_at"] = giveUp
				fields["end_give_up_bounded"] = bounded
				if bounded {
					fields["end_give_up_remaining_us"] = time.Until(giveUp).Microseconds()
				}
			}
			supersedeTraceWrite(fields)
		})
	}
}

func supersedeStage(t *testing.T, stage, detail string) func(...error) {
	return supersedeTraceSpan("begin", "stage", map[string]any{
		"case": supersedeTraceCase(t), "stage": stage, "detail": detail,
	}, t)
}

func supersedeDatabaseStage(t *testing.T, stage, database string) func(...error) {
	return supersedeTraceSpan("begin", "stage", map[string]any{
		"case": supersedeTraceCase(t), "stage": stage, "database": database,
	}, t)
}

func supersedeValueStage(stage string, databases []supersedeDatabase) func(...error) {
	return supersedeTraceSpan("value_begin", "value_stage", map[string]any{
		"stage": stage, "history": databases[0].history,
	}, nil)
}

func supersedeTraceReturned(done func(...error), result *error) {
	if *result != nil {
		done(*result)
	} else {
		done(errSupersedeTraceInterrupted)
	}
}

type supersedeTotals struct {
	mu      sync.Mutex
	us      map[string]int64
	calls   map[string]int
	t       *testing.T
	history string
}

func newSupersedeTotals(t *testing.T, history string) *supersedeTotals {
	return &supersedeTotals{us: map[string]int64{}, calls: map[string]int{}, t: t, history: history}
}

func (s *supersedeTotals) add(name, detail string) func(...error) {
	start := time.Now()
	done := supersedeStage(s.t, name, s.history+" "+detail)
	var once sync.Once
	return func(result ...error) {
		once.Do(func() {
			s.mu.Lock()
			s.us[name] += time.Since(start).Microseconds()
			s.calls[name]++
			s.mu.Unlock()
			done(result...)
		})
	}
}

func supersedeTraceResources() map[string]any {
	record := map[string]any{"k": "res"}
	for _, name := range []string{"cpu.stat", "cpu.pressure", "io.pressure", "memory.pressure", "io.stat", "memory.current", "memory.peak", "memory.events"} {
		body, err := os.ReadFile("/sys/fs/cgroup/" + name)
		if err == nil {
			record[name] = strings.TrimSpace(string(body))
		} else {
			record[name+"_error"] = supersedeTraceError(err)
		}
	}
	for _, name := range []string{"io", "status"} {
		body, err := os.ReadFile("/proc/self/" + name)
		if err == nil {
			record["process_"+name] = strings.TrimSpace(string(body))
		} else {
			record["process_"+name+"_error"] = supersedeTraceError(err)
		}
	}
	for name, who := range map[string]int{"self": syscall.RUSAGE_SELF, "children": syscall.RUSAGE_CHILDREN} {
		var usage syscall.Rusage
		if err := syscall.Getrusage(who, &usage); err == nil {
			record[name] = map[string]int64{
				"user_us": usage.Utime.Nano() / 1000, "system_us": usage.Stime.Nano() / 1000,
				"max_rss_kb": usage.Maxrss, "input_blocks": usage.Inblock, "output_blocks": usage.Oublock,
				"voluntary_switches": usage.Nvcsw, "involuntary_switches": usage.Nivcsw,
			}
		} else {
			record[name+"_error"] = supersedeTraceError(err)
		}
	}
	return record
}

func supersedeTraceObserve(admin url.URL) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var observerErr error
	supersedeTraceWrite(map[string]any{"k": "observer_begin", "epoch": supersedeTraceEpoch.UnixMicro()})
	supersedeTraceWrite(supersedeTraceResources())
	go func() {
		defer close(done)
		doneConnect := supersedeTraceSpan("observer_connect_begin", "observer_connect", map[string]any{}, nil)
		connectCtx, connectCancel := context.WithTimeout(ctx, 3*time.Second)
		conn, err := pgx.Connect(connectCtx, admin.String())
		connectCancel()
		doneConnect(err)
		observerErr = err
		if err == nil {
			defer func() {
				doneClose := supersedeTraceSpan("observer_close_begin", "observer_close", map[string]any{}, nil)
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer closeCancel()
				closeErr := conn.Close(closeCtx)
				doneClose(closeErr)
				if closeErr != nil {
					observerErr = errors.Join(observerErr, closeErr)
				}
			}()
		}
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			at := time.Now()
			record := supersedeTraceResources()
			if conn != nil && err == nil {
				var activity, backends, checkpointer string
				queryCtx, queryCancel := context.WithTimeout(ctx, 500*time.Millisecond)
				queryErr := conn.QueryRow(queryCtx, supersedeObserverSQL).Scan(&activity, &backends, &checkpointer)
				queryCancel()
				if queryErr == nil {
					record["activity"] = json.RawMessage(activity)
					record["backends"] = json.RawMessage(backends)
					record["checkpointer"] = json.RawMessage(checkpointer)
				} else {
					record["error"] = supersedeTraceError(queryErr)
					record["stopping"] = ctx.Err() != nil
					if observerErr == nil && ctx.Err() == nil {
						observerErr = queryErr
					}
				}
			} else {
				record["error"] = supersedeTraceError(err)
			}
			record["pg_us"] = time.Since(at).Microseconds()
			supersedeTraceWrite(record)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		supersedeTraceWrite(supersedeTraceResources())
		doneStop := supersedeTraceSpan("observer_stop_begin", "observer_end", map[string]any{}, nil)
		cancel()
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-done:
			doneStop(observerErr)
		case <-timer.C:
			doneStop(context.DeadlineExceeded)
		}
	}
}
