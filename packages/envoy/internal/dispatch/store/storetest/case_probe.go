package storetest

// A scratch reading for INFRA-9347, not for merge: each case's PostgreSQL time, and a pprof label
// naming the case on the goroutine that opens its database (goroutines it starts later inherit it).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var caseProbeMu sync.Mutex

func caseProbeLabel(t testing.TB) {
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("case", t.Name())))
}

func caseProbe(t testing.TB, name string, database *store.Store) {
	testcleanup.Add(t, func() {
		ctx := context.Background()
		config := database.Pool.Config().ConnConfig.Copy()
		config.User, config.Password, config.Database, config.Tracer = "postgres", "ci", "postgres", nil
		line := ""
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			line = fmt.Sprintf("%s\t%s\terror\t%v\n", t.Name(), name, err)
		} else {
			defer conn.Close(ctx)
			_, _ = conn.Exec(ctx, "create extension if not exists pg_stat_statements")
			var oid, calls, plans, dealloc int64
			var planMS, execMS float64
			err = conn.QueryRow(ctx, `select d.oid::bigint, coalesce(sum(s.total_plan_time), 0), coalesce(sum(s.total_exec_time), 0),
				coalesce(sum(s.calls), 0)::bigint, coalesce(sum(s.plans), 0)::bigint, (select dealloc from pg_stat_statements_info)
				from pg_database d left join pg_stat_statements s on s.dbid = d.oid where d.datname = $1 group by d.oid`, name).
				Scan(&oid, &planMS, &execMS, &calls, &plans, &dealloc)
			if err != nil {
				line = fmt.Sprintf("%s\t%s\terror\t%v\n", t.Name(), name, err)
			} else {
				line = fmt.Sprintf("%s\t%s\t%d\t%.1f\t%.1f\t%d\t%d\t%d\n", t.Name(), name, oid, planMS, execMS, calls, plans, dealloc)
			}
		}
		dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if dir == "" {
			return
		}
		caseProbeMu.Lock()
		defer caseProbeMu.Unlock()
		f, err := os.OpenFile(filepath.Join(dir, "case-pg.tsv"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
	})
}
