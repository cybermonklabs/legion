package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func zzPlainTable(sql, table string) (string, bool) {
	head := table + " as not materialized ("
	at := strings.Index(sql, head)
	if at < 0 || at > 0 && !strings.ContainsRune(" \n\t", rune(sql[at-1])) {
		return sql, false
	}
	depth, quoted, end := 1, false, at+len(head)
	for ; depth > 0; end++ {
		switch c := sql[end]; {
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
		}
	}
	return sql[:at] + head + "select * from public." + table + ")" + sql[end:], true
}

func TestZZSearchPlanning(t *testing.T) {
	zzNow = true
	counts := zzCountsNow
	counts.asks, counts.askAnswers, counts.askEdits, counts.askResolutions = 32_000, 23_700, 14_600, 8_150
	counts.messages, counts.messageAnswers = 51_200, 7_600
	counts.issueWindows, counts.askWindows, counts.messageWindows = 30_000, 54_000, 102_000
	database := storetest.Open(t)
	w := &zzWorld{t: t, database: database, started: time.Now(), timing: true}
	database.TextVersionsReachMargin = asOfReachMargin
	for _, step := range zzBuildSearchCorpus(t, database, counts.scaled(zzScale(t)), "1GB", 0) {
		fmt.Println("ZZSTEP " + step)
	}
	seedPeople(t, database, "alice")
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select max(created_at) from public.events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	at := newest.Add(-time.Hour)
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	query := strings.Join(strings.Fields(w.texts(`select c.body from public.comments c where length(c.body) > 200 order by md5(c.id::text) limit 1`)[0])[3:6], " ")
	embedder.vectors[query] = zzVector(t, database, 0)
	capture := &zzCapture{}
	captured := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 8, 0, 0
		config.ConnConfig.Tracer = capture
	})
	captured.TextVersionsReachMargin = asOfReachMargin
	server := func(database *store.Store, embedder *fakeEmbedder) http.Handler {
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, embedder: embedder, cutStatementBound: pastTheRun})
		return handler
	}
	record, words := server(captured, embedder), server(captured, &fakeEmbedder{err: errors.New("no embedding")})
	connect := func() *pgx.Conn {
		conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	plan := func(conn *pgx.Conn, settings []string, sql string, args []any) (float64, float64) {
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		for _, setting := range settings {
			if _, err := tx.Exec(t.Context(), setting); err != nil {
				t.Fatal(err)
			}
		}
		var text []byte
		begun := time.Now()
		if err := tx.QueryRow(t.Context(), "explain (summary, format json) "+sql, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...).Scan(&text); err != nil {
			t.Fatalf("plan %d characters: %v", len(sql), err)
		}
		whole := float64(time.Since(begun).Microseconds()) / 1000
		var explained []struct {
			Planning float64 `json:"Planning Time"`
		}
		if err := json.Unmarshal(text, &explained); err != nil {
			t.Fatal(err)
		}
		return explained[0].Planning, whole
	}
	conn := connect()
	defer func() { _ = conn.Close(t.Context()) }()
	price := func(shape, what string, settings []string, sql string, args []any) {
		var planned, whole []float64
		for turn := range 8 {
			a, b := plan(conn, settings, sql, args)
			if turn > 0 {
				planned, whole = append(planned, a), append(whole, b)
			}
		}
		fmt.Printf("ZZPLAN %s | %-34s | planning median %.1f ms, least %.1f | the whole call %.1f | %d characters\n", shape, what, zzMedian(planned), slices.Min(planned), zzMedian(whole), len(sql))
	}
	limits := func(join, from int) []string {
		return []string{fmt.Sprintf("set local join_collapse_limit = %d", join), fmt.Sprintf("set local from_collapse_limit = %d", from)}
	}
	project := w.texts(`select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`)[0]
	for _, shape := range []struct{ name, filter string }{{"no filter", ""}, {"largest project", "&project=" + project}, {"asks alone", "&kind=ask"}} {
		target := "/api/v1/search?limit=50&q=" + url.QueryEscape(query) + shape.filter
		for _, form := range []struct {
			name string
			form int32
		}{{"today", 0}, {"per item", zzPerItem}, {"documents last", zzPerItem | zzDocumentsLast}} {
			zzSearchForm.Store(form.form)
			capture.take()
			w.ask(record, target, at)
			statements := capture.take()
			main := slices.MaxFunc(statements, func(a, b zzStatement) int { return len(a.sql) - len(b.sql) })
			price(shape.name, form.name, searchMeaningScan, main.sql, main.args)
			if form.form == 0 {
				w.ask(words, target, at)
				keyword := slices.MaxFunc(capture.take(), func(a, b zzStatement) int { return len(a.sql) - len(b.sql) })
				price(shape.name, "keyword read, today", searchKeywordScan, keyword.sql, keyword.args)
				var first []float64
				for range 6 {
					fresh := connect()
					a, _ := plan(fresh, searchMeaningScan, main.sql, main.args)
					first = append(first, a)
					_ = fresh.Close(t.Context())
				}
				fmt.Printf("ZZFIRST %s | today, the first plan of a new connection: median %.1f ms\n", shape.name, zzMedian(first))
				continue
			}
			if form.form != zzPerItem|zzDocumentsLast {
				continue
			}
			for _, limit := range [][2]int{{1, 8}, {8, 1}, {1, 1}, {2, 2}, {4, 4}} {
				price(shape.name, fmt.Sprintf("join limit %d, from limit %d", limit[0], limit[1]), append(slices.Clone(searchMeaningScan), limits(limit[0], limit[1])...), main.sql, main.args)
			}
			plain := main.sql
			for _, table := range asof.ShadowedTables() {
				replaced, found := zzPlainTable(main.sql, table)
				if !found {
					continue
				}
				uses := len(regexp.MustCompile(`(?:from|join) `+table+`\b`).FindAllString(main.sql, -1))
				price(shape.name, fmt.Sprintf("plain %s (%d uses)", table, uses), searchMeaningScan, replaced, main.args)
				plain, _ = zzPlainTable(plain, table)
			}
			price(shape.name, "every shadow plain", searchMeaningScan, plain, main.args)
			price(shape.name, "every shadow plain, limits 1", append(slices.Clone(searchMeaningScan), limits(1, 1)...), plain, main.args)
		}
	}
	zzSearchForm.Store(0)
}
