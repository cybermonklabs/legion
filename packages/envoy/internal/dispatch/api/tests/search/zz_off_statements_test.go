//go:build testhooks

package search_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type zzSent struct {
	mu    sync.Mutex
	lines []string
	texts map[string]string
	sql   string
	args  []any
}

var zzVolatile = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|20[0-9]{2}-[0-9]{2}-[0-9]{2}[T ][0-9:.]+(Z|[+-][0-9:]+)?`)

var zzLimit = regexp.MustCompile(`(statement_timeout (?:=|to) '?)([0-9]+)`)
var zzNumber = regexp.MustCompile(`[0-9]+(\.[0-9]+)?`)

func zzSeconds(digits string) string {
	ms, err := strconv.Atoi(digits)
	if err != nil {
		return digits
	}
	return fmt.Sprintf("up to %d s", (ms+999)/1000)
}

func zzText(sql string) string {
	return zzLimit.ReplaceAllStringFunc(zzVolatile.ReplaceAllString(sql, "V"), func(found string) string {
		part := zzLimit.FindStringSubmatch(found)
		return part[1] + zzSeconds(part[2])
	})
}

func zzRowsInOneOrder(parts []string) {
	columns := make([][]json.RawMessage, len(parts))
	for n, part := range parts {
		if strings.HasPrefix(part, "[") && json.Unmarshal([]byte(part), &columns[n]) != nil {
			columns[n] = nil
		}
	}
	for first := 0; first < len(parts); first++ {
		last := first
		for last < len(parts) && len(columns[first]) > 1 && len(columns[last]) == len(columns[first]) {
			last++
		}
		if last-first < 3 {
			continue
		}
		rows := make([]string, len(columns[first]))
		for row := range rows {
			for n := first; n < last; n++ {
				rows[row] += string(columns[n][row]) + ","
			}
		}
		slices.Sort(rows)
		parts[first] = "rows in one order: " + strings.Join(rows, " / ")
		for n := first + 1; n < last; n++ {
			parts[n] = "with the rows"
		}
		first = last - 1
	}
}

func (z *zzSent) add(sql string, args []any) {
	parts := make([]string, len(args))
	for n, arg := range args {
		raw, err := json.Marshal(arg)
		if err != nil {
			raw = []byte(fmt.Sprintf("%T", arg))
		}
		parts[n] = zzVolatile.ReplaceAllString(string(raw), "V")
		if strings.Contains(sql, "set_config('statement_timeout'") {
			parts[n] = zzNumber.ReplaceAllStringFunc(parts[n], zzSeconds)
		}
		if strings.HasPrefix(strings.TrimSpace(sql), "insert into search_records") {
			parts[n] = zzNumber.ReplaceAllString(parts[n], "N")
		}
	}
	zzRowsInOneOrder(parts)
	for n := range parts {
		if len(parts[n]) > 3000 {
			parts[n] = fmt.Sprintf("sha:%x", sha256.Sum256([]byte(parts[n])))[:20]
		}
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	if strings.Contains(sql, "as w(project_key, id, owner_id)") {
		z.sql, z.args = sql, slices.Clone(args)
	}
	first := strings.Join(strings.Fields(zzText(sql)), " ")
	if z.texts == nil {
		z.texts = map[string]string{}
	}
	z.texts[fmt.Sprintf("%x", sha256.Sum256([]byte(zzText(sql))))] = zzText(sql)
	z.lines = append(z.lines, fmt.Sprintf("%x|%d|%.70s|%s", sha256.Sum256([]byte(zzText(sql))), len(zzText(sql)), first, strings.Join(parts, " ; ")))
}

func (z *zzSent) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	z.add(data.SQL, data.Args)
	return ctx
}
func (z *zzSent) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (z *zzSent) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		z.add(queued.SQL, queued.Arguments)
	}
	return ctx
}
func (z *zzSent) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (z *zzSent) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

var zzWorld int

func TestZzOffStatements(t *testing.T) {
	zzWorld++
	w := newHiddenTwinWorld(t, "the setting off", hiddenRowsArmsOff, kindLists)
	apitest.SeedExec(t, w.database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	graphs(t, w.database)
	w.addRowsOfAnotherProject(t)
	w.settle(t)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	testserver.SafeHorizon(t, w.served)
	cut := apitest.DatabaseCut(t, w.database)
	apitest.FillTextVersionsPast(t, w.database, cut)

	sent := &zzSent{}
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{hiddenRowsMeaningQuery: apitest.QueryVector()}}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: apitest.TracePublicSocketStore(t, w.database, sent), SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder},
	})
	hedged, _, _, hedgedServer := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: apitest.TracePublicSocketStore(t, w.database, sent), SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder, SearchHedgeAfter: time.Hour},
	})
	query := "?q=" + hiddenRowsMeaningQuery
	const results = "/api/v1/search/results"
	type form struct{ name, method, target, header string }
	forms := []form{{"all kinds, all projects", "GET", results + query, ""}, {"all kinds, one project", "GET", results + query + "&project=HOME", ""},
		{"second page", "GET", results + query + "&limit=5&offset=5", ""}, {"since", "GET", results + query + "&since=2020-01-01T00:00:00Z", ""},
		{"status", "GET", results + query + "&kind=issue&status=todo", ""}, {"author", "GET", results + query + "&author=alice", ""},
		{"a number", "GET", results + "?q=HOME-1", ""}, {"older route", "GET", "/api/v1/search" + query, ""}, {"v2 route", "GET", "/api/v2/search-results" + query, ""},
		{"past, all kinds, all projects", "GET", testserver.WithAsOf(t, results+query, cut), ""}, {"past, all kinds, one project", "GET", testserver.WithAsOf(t, results+query+"&project=HOME", cut), ""},
		{"related check", "POST", "/api/v1/projects/HOME/related", ""}}
	for _, kind := range []string{"issue", "ask", "message", "document", "comment"} {
		forms = append(forms, form{"kind " + kind + ", all projects", "GET", results + query + "&kind=" + kind, ""},
			form{"kind " + kind + ", one project", "GET", results + query + "&project=HOME&kind=" + kind, ""},
			form{"past, kind " + kind + ", all projects", "GET", testserver.WithAsOf(t, results+query+"&kind="+kind, cut), ""})
	}
	forms = append(forms, form{"hedge: all kinds, all projects", "GET", results + query, ""}, form{"hedge: all kinds, one project", "GET", results + query + "&project=HOME", ""},
		form{"hedge: kind ask", "GET", results + query + "&kind=ask", ""}, form{"hedge: past, all kinds", "GET", testserver.WithAsOf(t, results+query, cut), ""})
	forms = append(forms, form{"CONTROL header on", "GET", results + query, "on"}, form{"CONTROL header on, kind ask", "GET", results + query + "&kind=ask", "on"})
	for _, server := range []http.Handler{handler, hedged} {
		first := httptest.NewRecorder()
		server.ServeHTTP(first, apitest.NewDispatchRequest(t, http.MethodGet, results+query, nil, hiddenRowsReader))
		if first.Code != http.StatusOK {
			t.Fatalf("the search before the recording: status %d: %s", first.Code, first.Body)
		}
	}
	api.ServerDetachedForTest(served).Wait()
	api.ServerDetachedForTest(hedgedServer).Wait()
	for round := 1; round <= 3; round++ {
		for _, f := range forms {
			var body any
			if f.method == http.MethodPost {
				body = map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}
			}
			request := apitest.NewDispatchRequest(t, f.method, f.target, body, hiddenRowsReader)
			if f.header != "" {
				request.Header.Set(core.MeaningVectorArmsHeader, f.header)
			}
			sent.mu.Lock()
			sent.lines = nil
			sent.mu.Unlock()
			response := httptest.NewRecorder()
			if strings.HasPrefix(f.name, "hedge: ") {
				hedged.ServeHTTP(response, request)
			} else {
				handler.ServeHTTP(response, request)
			}
			api.ServerDetachedForTest(served).Wait()
			api.ServerDetachedForTest(hedgedServer).Wait()
			sent.mu.Lock()
			lines := slices.Clone(sent.lines)
			sent.mu.Unlock()
			fmt.Printf("\nZZ|%d|%d|%s|STATUS %d, %d statements, degraded %t\n", zzWorld, round, f.name, response.Code, len(lines), strings.Contains(response.Body.String(), `"degraded":"`))
			for _, line := range lines {
				fmt.Printf("ZZ|%d|%d|%s|%s\n", zzWorld, round, f.name, line)
			}
		}
	}
	for hash, text := range sent.texts {
		fmt.Printf("\nZT|%s|%q\n", hash, text)
	}
	at := -1
	for n := 0; n+3 < len(sent.args) && at < 0; n++ {
		_, a := sent.args[n].([]string)
		_, b := sent.args[n+1].([]string)
		_, c := sent.args[n+2].([]string)
		if a && b && c {
			at = n + 3
		}
	}
	if at < 0 {
		t.Fatal("no statement of candidates was sent")
	}
	fmt.Printf("\nNULLS as sent: %#v\n", sent.args[at])
	for _, projects := range [][]string{nil, {}} {
		sent.args[at] = projects
		tx, err := w.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(t.Context(), sent.sql, sent.args...)
		if err != nil {
			t.Fatal(err)
		}
		count, size, digest := 0, 0, sha256.New()
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				t.Fatal(err)
			}
			count++
			written, _ := fmt.Fprintf(digest, "%v\n", values)
			size += written
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		var locks int
		if err := tx.QueryRow(t.Context(), `select count(*) from pg_locks l join pg_class c on c.oid = l.relation where l.pid = pg_backend_pid() and c.relname like 'meaning_vectors%'`).Scan(&locks); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("NULLS null=%t rows=%d bytes=%d digest=%.12x locks on meaning_vectors=%d\n", projects == nil, count, size, digest.Sum(nil), locks)
		_ = tx.Rollback(t.Context())
	}
}
