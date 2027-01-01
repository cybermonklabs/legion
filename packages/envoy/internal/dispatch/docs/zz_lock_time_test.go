//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type lockTimer struct {
	mu     sync.Mutex
	since  map[*pgx.Conn]time.Time
	graph  map[*pgx.Conn]bool
	ending map[*pgx.Conn]bool
	held   []time.Duration
}

func (l *lockTimer) note(conn *pgx.Conn, statement string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, locked := l.since[conn]; !locked && strings.Contains(statement, store.OwnerLockStatement) {
		l.since[conn] = time.Now()
	}
	if strings.Contains(statement, "insert into graph_tuples") {
		l.graph[conn] = true
	}
	l.ending[conn] = statement == "commit" || statement == "rollback"
}

func (l *lockTimer) end(conn *pgx.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ending[conn] {
		return
	}
	if since, locked := l.since[conn]; locked && l.graph[conn] {
		l.held = append(l.held, time.Since(since))
	}
	delete(l.since, conn)
	delete(l.graph, conn)
	delete(l.ending, conn)
}

func (l *lockTimer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.note(conn, data.SQL)
	return ctx
}

func (l *lockTimer) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) { l.end(conn) }

func (l *lockTimer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		l.note(conn, queued.SQL)
	}
	return ctx
}

func (*lockTimer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*lockTimer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (l *lockTimer) take() []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	held := l.held
	l.held = nil
	return held
}

func TestZZTheTimeUnderTheOwnersLock(t *testing.T) {
	ctx := context.Background()
	database, writer := batchService(t)
	timer := &lockTimer{since: map[*pgx.Conn]time.Time{}, graph: map[*pgx.Conn]bool{}, ending: map[*pgx.Conn]bool{}}
	passing := blockIndexProcess(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = timer }), "")
	passing.blockIndexBound = 1
	const paragraphs = 4000
	measure := func(d *batchedDocument, what string, run int) {
		t.Helper()
		var after int64
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		timer.take()
		for passes := 0; ; passes++ {
			indexed, err := d.run(ctx, 2*time.Minute)
			if err != nil || passes > 20 {
				t.Fatalf("%s, run %d, pass %d: %v", what, run, passes, err)
			}
			if indexed {
				break
			}
		}
		held := timer.take()
		var transactions, rows, most, events, whole int
		if err := database.Pool.QueryRow(ctx, `
			select count(*), sum(n), max(n), max(e), sum(w) from (
				select count(*) as n, count(distinct source_event) filter (where source_event > 0) as e, count(who) as w
				from graph_tuples where seq > $1 group by xmin::text
			) batch`, after).Scan(&transactions, &rows, &most, &events, &whole); err != nil {
			t.Fatal(err)
		}
		longest, total := slices.Max(held), time.Duration(0)
		for _, one := range held {
			total += one
		}
		t.Logf("LOCK %s run %d: %d locked transactions, longest %d ms, together %d ms; %d rows in %d transactions, at most %d rows and %d events in one; %d rows hold who",
			what, run, len(held), longest.Milliseconds(), total.Milliseconds(), rows, transactions, most, events, whole)
	}
	for run := range 5 {
		var markdown strings.Builder
		for n := range paragraphs {
			fmt.Fprintf(&markdown, "Paragraph %d of document %d says something of its own.", n, run)
			if n%20 == 0 {
				markdown.WriteString(" It cites dispatch://CORE-2.")
			}
			markdown.WriteString("\n\n")
		}
		d := newBatchedDocument(t, database, writer, fmt.Sprintf("locked-%d", run), markdown.String())
		d.watch(passing)
		measure(d, "new blocks", run)
		whole := copiedNode(d.newest().tree)
		d.edit(t, func(node *pmdoc.Node) *pmdoc.Node {
			few := copiedNode(node)
			few.Children = few.Children[:5]
			return few
		})
		measure(d, "removed blocks", run)
		d.edit(t, func(*pmdoc.Node) *pmdoc.Node { return copiedNode(whole) })
		measure(d, "restored blocks", run)
		if _, err := database.Pool.Exec(ctx, `analyze graph_tuples, graph_nodes, events, document_blocks`); err != nil {
			t.Fatal(err)
		}
	}
}
