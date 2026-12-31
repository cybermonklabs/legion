//go:build testhooks

package membershipmeasure

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func number(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}

const mine = `kind = 'message_block' and split_part(id, '#', 1) = $1`

// TestMeasureTheRepairOfOneLargeMessage times the repair of a message whose blocks alone are stale,
// on a table whose message index holds as many vectors as MEASURE_ROWS says.
func TestMeasureTheRepairOfOneLargeMessage(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	rows, paragraphs, chars := number("MEASURE_ROWS", 98988), number("MEASURE_PARAGRAPHS", 254), number("MEASURE_CHARS", 570)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(sql string, args ...any) time.Duration {
		t.Helper()
		at := time.Now()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
		return time.Since(at)
	}
	var settings string
	if err := conn.QueryRow(ctx, `select string_agg(name || '=' || setting || coalesce(unit, ''), ' ' order by name) from pg_settings
		where name in ('fsync', 'synchronous_commit', 'full_page_writes', 'shared_buffers', 'server_version', 'statement_timeout')`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE server: %s", settings)
	exec(`set statement_timeout = 0`)
	exec(`set lock_timeout = 0`)
	exec(`set maintenance_work_mem = '2GB'`)
	exec(`set max_parallel_maintenance_workers = 7`)
	exec(`insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`)

	var create string
	if err := conn.QueryRow(ctx, `select pg_get_indexdef('embeddings_cosine_message_block'::regclass)`).Scan(&create); err != nil {
		t.Fatal(err)
	}
	exec(`drop index embeddings_cosine_message_block`)
	exec(`alter table embeddings disable trigger user`)
	filled := exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'message_block', 'message/' || gen_random_uuid() || '#b1', repeat(md5(n::text) || ' ', 34), md5(n::text), md5(n::text), 'm',
			(select array_agg((random() - 0.5)::real) from generate_series(1, 1536) where n > 0)::vector, now(), array['b1'], 'CORE'
		from generate_series(1, $1::int) n`, rows)
	exec(`alter table embeddings enable trigger user`)
	built := exec(create)
	var size string
	if err := conn.QueryRow(ctx, `select pg_size_pretty(pg_relation_size('embeddings_cosine_message_block'))`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE index: %d vectors in %s, built in %s, %s", rows, filled.Round(time.Second), built.Round(time.Second), size)
	exec(`analyze embeddings`)

	words := []string{"window", "server", "the", "writer", "holds", "of", "a", "lock", "until", "commit", "and", "row", "index", "vector", "issue", "repair"}
	var body strings.Builder
	for p := range paragraphs {
		start := body.Len()
		for w := 0; body.Len()-start < chars; w++ {
			fmt.Fprintf(&body, "%s%d ", words[(p*7+w*w+w)%len(words)], (p*31+w*17)%997)
		}
		body.WriteString("end.\n\n")
	}
	var message string
	if err := conn.QueryRow(ctx, `insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text`, body.String()).Scan(&message); err != nil {
		t.Fatal(err)
	}
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	defer func() { _ = service.Shutdown(context.Background()) }()
	for range 3 {
		if _, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	owner := "message/" + message
	stored := exec(`update embeddings e set covers = array['obsolete'], model = 'm', embedded_hash = content_hash, embedded_at = now(),
		embedding = (select array_agg((random() - 0.5)::real) from generate_series(1, 1536) where e.id is not null)::vector where `+mine, owner)
	exec(`delete from embedding_queue where `+mine, owner)
	var windows, compressed int
	if err := conn.QueryRow(ctx, `select count(*), count(*) filter (where pg_column_compression(text_snapshot) is not null) from embeddings where `+mine, owner).Scan(&windows, &compressed); err != nil {
		t.Fatal(err)
	}
	if windows == 0 {
		t.Fatal("the message has no windows: nothing to measure")
	}
	t.Logf("MEASURE message: %d chars, %d windows, %d with compressed text; storing its vectors took %s", body.Len(), windows, compressed, stored.Round(time.Millisecond))

	counts := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) (updated, hot int64) {
		t.Helper()
		if err := q.QueryRow(ctx, `select pg_stat_get_xact_tuples_updated('embeddings'::regclass), pg_stat_get_xact_tuples_hot_updated('embeddings'::regclass)`).Scan(&updated, &hot); err != nil {
			t.Fatal(err)
		}
		return updated, hot
	}
	pages := func() (touched int64) {
		t.Helper()
		if err := conn.QueryRow(ctx, `select idx_blks_read + idx_blks_hit from pg_statio_user_indexes where indexrelname = 'embeddings_cosine_message_block'`).Scan(&touched); err != nil {
			t.Fatal(err)
		}
		return touched
	}
	repair := func(name string, wantStale bool) {
		t.Helper()
		if wantStale {
			exec(`update embeddings set covers = array['obsolete'] where `+mine, owner)
		}
		exec(`select pg_stat_force_next_flush()`)
		before := pages()
		tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		at := time.Now()
		settled, err := refs.RepairItemWindowMembership(ctx, tx, refs.ItemMessage, message)
		statement := time.Since(at)
		if err != nil || !settled {
			t.Errorf("MEASURE %s: repair ended after %s: settled %t, %v", name, statement.Round(time.Millisecond), settled, err)
			return
		}
		updated, hot := counts(tx)
		if _, err := tx.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		whole := time.Since(at)
		var right int
		if err := conn.QueryRow(ctx, `select count(*) from embeddings where covers <> array['obsolete'] and `+mine, owner).Scan(&right); err != nil {
			t.Fatal(err)
		}
		t.Logf("MEASURE %s: lock to commit %s; %d of %d windows right after; %d rows updated, %d of them skipped the indexes; %d pages of the message index touched", name, whole.Round(time.Millisecond), right, windows, updated, hot, pages()-before)
	}
	repair("first", false)
	repair("again", true)
	repair("again", true)
	repair("already right", false)

	exec(`alter table embeddings set (fillfactor = 30)`)
	exec(`update embeddings set covers = array['moved'] where `+mine, owner)
	exec(`update embeddings set covers = array['moved again'], next_attempt_at = now() + interval '1 second' where `+mine, owner)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if _, err := tx.Exec(ctx, `update embeddings set covers = array['obsolete'] where `+mine, owner); err != nil {
		t.Fatal(err)
	}
	updated, hot := counts(tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE control, pages with room, covers alone set: %s; %d rows updated, %d skipped the indexes", time.Since(at).Round(time.Millisecond), updated, hot)
	exec(`update embeddings set covers = array['moved'], next_attempt_at = now() + interval '2 seconds' where `+mine, owner)
	repair("pages with room, the repair's own writer", false)
}
