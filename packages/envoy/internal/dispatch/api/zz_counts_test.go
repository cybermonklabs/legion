package api

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func TestZZCounts(t *testing.T) {
	w := newZZWorld(t)
	r := newZZReader(w)
	keys := w.texts(`select i.key from public.issues i where exists (select from public.comments c where c.issue_key = i.key) order by md5(i.key) limit 40`)
	sessions := w.texts(`select distinct corpus.session(n) from generate_series(1, 6) n`)
	posts := w.texts(`select id::text from public.messages order by md5(id::text) limit 40`)
	documents := w.texts(`select a.id::text from public.artifacts a where a.kind = 'doc' and a.created_at < $1 order by md5(a.id::text) limit 30`, w.times[2].at)
	routes := []zzRoute{
		{"the large issue", "/api/v1/issues/" + w.key},
		{"the large issue's comments", "/api/v1/issues/" + w.key + "/comments"},
		{"an agent's answers", "/api/v1/agents/" + w.session + "/answers"},
		{"the large issue's messages", "/api/v1/issues/" + w.key + "/messages"},
	}
	others := slices.Concat(zzEach("/api/v1/issues/", keys, ""), zzEach("/api/v1/issues/", keys, "/comments"),
		zzEach("/api/v1/agents/", sessions, "/answers"), zzEach("/api/v1/messages/", posts, ""))
	fmt.Printf("ZZCORPUS comments edited or deleted: %v, history rows %v\n",
		w.texts(`select count(*)::text from public.comments where edited_at is not null or deleted_at is not null`),
		w.texts(`select count(*)::text from public.post_body_history`))
	asof.ZZSet(0)
	r.compare("today", true, slices.Concat(routes, []zzRoute{
		{"a document's text", "/api/v1/artifacts/" + documents[0] + "/text"},
		{"its text with blocks", "/api/v1/artifacts/" + documents[0] + "/text?blocks=true"},
	}), others)
	zzAskBlocks(w, documents)
	asof.ZZSet(asof.ZZRewrite)
	r.compare("edit lookup in the column", false, routes, others)
	asof.ZZSet(asof.ZZCount)
	r.compare("a count of its own", false, routes[:1], others[:40])
	asof.ZZSet(asof.ZZRewrite | asof.ZZCount)
	r.compare("both of these", false, routes, others)
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type = 'comment.delivery'`)
	w.index(`create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type = 'message.delivery'`)
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages)
	r.compare("receipts alone", false, routes, others)
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages | asof.ZZRewrite)
	r.compare("receipts, edit lookup", false, routes, others)
	asof.ZZSet(asof.ZZReceipts | asof.ZZMessages | asof.ZZRewrite | asof.ZZCount)
	r.compare("receipts and both", false, routes, others)
}

func zzAskBlocks(w *zzWorld, documents []string) {
	w.t.Helper()
	statement := `select ` + docs.AskColumns + ` from asks a where a.block_artifact_id = $1 and a.block_id is not null`
	conn, err := pgx.ConnectConfig(w.t.Context(), w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = conn.Close(w.t.Context()) }()
	for _, at := range w.times {
		bound, err := asof.Bind(statement, asof.CutAt(at.at))
		if err != nil {
			w.t.Fatal(err)
		}
		for name, sql := range map[string]string{"past": bound, "now": statement} {
			var took []float64
			for range 7 {
				started := time.Now()
				rows, err := conn.Query(w.t.Context(), sql, documents[0])
				if err != nil {
					w.t.Fatal(err)
				}
				rows.Close()
				if rows.Err() != nil {
					w.t.Fatal(rows.Err())
				}
				took = append(took, float64(time.Since(started).Microseconds())/1000)
			}
			for _, plan := range w.explain(conn, []zzStatement{{sql: sql, args: []any{documents[0]}}}) {
				fmt.Printf("ZZASKBLOCKS %-6s %-4s median %.1f ms | plan %.1f run %.1f ms | buffers %.0f, rows of events %.0f\n", at.name, name, zzMedian(took), plan.planning, plan.execution, plan.buffers, plan.eventRows)
				fmt.Printf("ZZASKPLAN %s %s %.1800s\n", at.name, name, plan.raw)
			}
		}
	}
}
