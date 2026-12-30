//go:build !race && testhooks

package documents_test

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var (
	plansMode     = os.Getenv("EDIT_TIME_PLAN_MODE")
	plansAsFilled = os.Getenv("EDIT_TIME_AS_FILLED")
	planStart     = regexp.MustCompile(`(?m)^.*\(cost=`)
	planParameter = regexp.MustCompile(`\$\d`)
	planPrint     sync.Mutex
)

func printPlan(conn *pgconn.PgConn, notice *pgconn.Notice) {
	head, text, found := strings.Cut(notice.Message, " plan:\n")
	if !strings.HasPrefix(head, "duration: ") || !found {
		return
	}
	query, plan := text, ""
	if at := planStart.FindStringIndex(text); at != nil {
		query, plan = text[:at[0]], text[at[0]:]
	}
	kind := "no-parameter-in-the-plan"
	if planParameter.MatchString(plan) {
		kind = "GENERAL"
	}
	planPrint.Lock()
	defer planPrint.Unlock()
	words := strings.Join(strings.Fields(query), " ")
	fmt.Printf("PLAN %s backend=%d %s: %s\n", strings.TrimSpace(head), conn.PID(), kind, words[:min(170, len(words))])
	for line := range strings.Lines(query + plan) {
		fmt.Printf("    | %s\n", strings.TrimRight(line, "\n"))
	}
}

func explainedEdits(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	printStatistics(t, database, "before")
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = plansMode
		config.ConnConfig.OnNotice = printPlan
		connected := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if connected != nil {
				if err := connected(ctx, conn); err != nil {
					return err
				}
			}
			for _, statement := range []string{
				"load 'auto_explain'",
				"set auto_explain.log_min_duration = 20",
				"set auto_explain.log_analyze = on",
				"set auto_explain.log_timing = off",
				"set auto_explain.log_buffers = on",
				"set auto_explain.log_triggers = on",
				"set auto_explain.log_settings = on",
				"set auto_explain.log_nested_statements = on",
				"set auto_explain.log_parameter_max_length = 0",
				"set auto_explain.log_level = notice",
			} {
				if _, err := conn.Exec(ctx, statement); err != nil {
					fmt.Printf("PLANS OFF on backend %d: %s: %v\n", conn.PgConn().PID(), statement, err)
					return nil
				}
			}
			return nil
		}
	})
}

func printStatistics(t *testing.T, database *store.Store, when string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select c.relname, c.reltuples::int8, c.relpages::int8, coalesce(s.n_live_tup, 0), coalesce(s.n_mod_since_analyze, 0),
		       coalesce(s.analyze_count, 0), coalesce(s.autoanalyze_count, 0), exists (select 1 from pg_statistic p where p.starelid = c.oid)
		from pg_class c left join pg_stat_user_tables s on s.relid = c.oid
		where c.relkind = 'r' and c.relnamespace = 'public'::regnamespace and pg_relation_size(c.oid) > 0
		order by pg_relation_size(c.oid) desc, c.relname limit 40`)
	if err != nil {
		t.Fatalf("read the tables' statistics: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var estimated, pages, live, changed, analysed, itself int64
		var known bool
		if err := rows.Scan(&name, &estimated, &pages, &live, &changed, &analysed, &itself, &known); err != nil {
			t.Fatalf("read a table's statistics: %v", err)
		}
		fmt.Printf("STATISTICS %s %s estimated=%d pages=%d live=%d changed=%d analysed=%d by-itself=%d known=%t\n", when, name, estimated, pages, live, changed, analysed, itself, known)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tables' statistics: %v", err)
	}
}
