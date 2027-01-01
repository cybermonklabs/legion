//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZThePlanOfARestore(t *testing.T) {
	ctx := context.Background()
	database, writer := batchService(t)
	var mu sync.Mutex
	var plans []string
	passing := blockIndexProcess(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			mu.Lock()
			defer mu.Unlock()
			plans = append(plans, notice.Message)
		}
		before := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if before != nil {
				if err := before(ctx, conn); err != nil {
					return err
				}
			}
			for _, setting := range []string{`load 'auto_explain'`, `set auto_explain.log_min_duration = 40`, `set auto_explain.log_analyze = on`,
				`set auto_explain.log_buffers = off`, `set auto_explain.log_triggers = on`, `set auto_explain.log_level = notice`} {
				if _, err := conn.Exec(ctx, setting); err != nil {
					return fmt.Errorf("%s: %w", setting, err)
				}
			}
			return nil
		}
	}), "")
	passing.blockIndexBound = 1
	for run := range 3 {
		var markdown strings.Builder
		for n := range 4000 {
			fmt.Fprintf(&markdown, "Paragraph %d of document %d says something of its own.\n\n", n, run)
		}
		d := newBatchedDocument(t, database, writer, fmt.Sprintf("planned-%d", run), markdown.String())
		d.watch(passing)
		pass := func(what string) {
			t.Helper()
			mu.Lock()
			plans = nil
			mu.Unlock()
			for passes := 0; ; passes++ {
				indexed, err := d.run(ctx, 2*time.Minute)
				if err != nil || passes > 20 {
					t.Fatalf("%s: pass %d: %v", what, passes, err)
				}
				if indexed {
					break
				}
			}
		}
		pass("new blocks")
		whole := copiedNode(d.newest().tree)
		d.edit(t, func(node *pmdoc.Node) *pmdoc.Node {
			few := copiedNode(node)
			few.Children = few.Children[:5]
			return few
		})
		pass("removed blocks")
		d.edit(t, func(*pmdoc.Node) *pmdoc.Node { return copiedNode(whole) })
		pass("restored blocks")
		if _, err := database.Pool.Exec(ctx, `analyze graph_tuples, graph_nodes, events, document_blocks`); err != nil {
			t.Fatal(err)
		}
		if run < 2 {
			continue
		}
		mu.Lock()
		for index, plan := range plans {
			statement, tree, _ := strings.Cut(plan, "Query Text:")
			text, steps, _ := strings.Cut(tree, "\nInsert on ")
			if steps == "" {
				at := strings.LastIndex(tree, "(actual time=")
				first := strings.Index(tree, "(cost=")
				_ = at
				if first > 0 {
					from := strings.LastIndex(tree[:first], "\n")
					text, steps = tree[:from], tree[from:]
				}
			}
			fmt.Printf("PLAN == %d %s about %.160s\n", index, strings.TrimSpace(statement), strings.Join(strings.Fields(text), " "))
			for _, line := range strings.Split(steps, "\n") {
				if strings.TrimSpace(line) != "" {
					fmt.Printf("PLAN %.230s\n", line)
				}
			}
		}
		mu.Unlock()
	}
}
