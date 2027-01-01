//go:build testhooks

// Package closeprobe_test measures the close of an issue. It is a tool for a throwaway branch and is
// never merged. Put it at packages/envoy/internal/dispatch/api/tests/closeprobe/close_probe_test.go.
//
// In a pod, from packages/envoy:
//
//	DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go test -tags testhooks -count=1 -timeout 30m -v \
//		-run 'TestCloseLarge/(small|middle)$' ./internal/dispatch/api/tests/closeprobe/
//
// The case thin_asked has as many documents as large_asked, each of 5 blocks, so that it fits into a pod.
// large and large_asked do not: run them through $LEGION_REMOTE_TEST.
//
// It prints one line that starts with CLOSE for each close: three through PATCH /api/v1/issues/{key}, then three
// through PUT /api/v2/issues/{key}/state. The closing process has opened none of the
// issue's documents, and a second process answers its messages. TestClosePlans prints the plan
// of each statement that chooses documents, of a close and of docs.IssueOwesSettlement, for an issue of 1,600 documents among 10,000.
package closeprobe_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
}

// messages counts the questions that the closing process sends to the other one, and keeps each
// statement that chooses documents of an issue.
type messages struct {
	sent atomic.Int64

	mu      sync.Mutex
	chooses map[string][]any
}

func (m *messages) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_notify($1, $2)") && len(data.Args) == 2 && data.Args[0] == "dispatch_doc_query" {
		m.sent.Add(1)
	}
	if strings.Contains(data.SQL, "doc_settlements_pending") && strings.Contains(data.SQL, "a.issue_key = $1") && !strings.HasPrefix(data.SQL, "explain") {
		m.mu.Lock()
		if m.chooses == nil {
			m.chooses = map[string][]any{}
		}
		m.chooses[data.SQL] = data.Args
		m.mu.Unlock()
	}
	return ctx
}
func (*messages) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// ordinaryBlocks is the number of blocks of each seeded document but the spec, unless a case says otherwise.
const ordinaryBlocks = 150

type large struct {
	handler  http.Handler
	database *store.Store
	first    *docs.Service
}

type seeded struct {
	key         string
	docs, files int
}

func (l *large) seed(t *testing.T, project string, nDocs, nFiles, nBlocks int, ask bool) seeded {
	t.Helper()
	spec := "A spec"
	if ask {
		spec = apitest.CloseDecision
	}
	issue := apitest.CreateInteractionIssue(t, l.handler, project, "Close probe", spec)
	owner := "/api/v1/issues/" + issue.Key
	for i := range nDocs - 1 {
		var text strings.Builder
		for p := range nBlocks {
			fmt.Fprintf(&text, "Paragraph %d of document %d holds a sentence of ordinary length about nothing.\n\n", p, i)
		}
		apitest.UploadDocument(t, l.handler, owner, fmt.Sprintf("doc-%d.md", i), text.String())
	}
	for i := range nFiles {
		apitest.UploadImage(t, l.handler, issue.Key, fmt.Sprintf("image-%d.png", i), fmt.Sprintf("pixels-%d", i))
	}
	if err := l.first.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatal(err)
	}
	return seeded{key: issue.Key, docs: nDocs, files: nFiles}
}

// closer is a second server process, new to the issue, whose requests write their access lines to logged.
func (l *large) closer(t *testing.T, counted *messages, logged *apitest.LogBuffer) (closeIt func(issue seeded, route string) (elapsed, dbMS float64, calls int, sent int64), reopen func(seeded)) {
	t.Helper()
	traced := storetest.Reopened(t, l.database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, counted)
	})
	cold := docs.New(docs.Deps{Store: traced, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), cold) })
	apitest.RunDocumentRoomSync(t, traced, cold)
	deps, err := api.NewDeps(api.DepsInput{
		Store: traced, Identity: apitest.HeaderIdentity(l.database), AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Docs: cold, ServerURL: "https://dispatch.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registered := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, api.ServerWaitBackgroundFuncForTest(registered))
	send := func(issue seeded, status, route string) {
		t.Helper()
		method, path, body := http.MethodPatch, "/api/v1/issues/"+issue.key, map[string]string{"status": status}
		if route == "state" {
			method, path, body = http.MethodPut, apitest.IssueStatePath(issue.key), map[string]string{"state": status}
		}
		response := apitest.DispatchRequest(t, mux, method, path, body, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("set %s %s: %d %s", issue.key, status, response.Code, response.Body.String())
		}
	}
	closeIt = func(issue seeded, route string) (elapsed, dbMS float64, calls int, sent int64) {
		before := counted.sent.Load()
		send(issue, "done", route)
		sent = counted.sent.Load() - before
		lines := apitest.AccessLines(t, logged)
		line := lines[len(lines)-1]
		elapsed, err := strconv.ParseFloat(accesslogtest.Field(line, "elapsed_ms"), 64)
		if err != nil {
			t.Fatalf("the close's access line has no elapsed_ms: %s", line)
		}
		timings := accesslogtest.Timings(t, line)
		return elapsed, float64(timings[0]), int(timings[1]), sent
	}
	return closeIt, func(issue seeded) { send(issue, "in_progress", "patch") }
}

func newLarge(t *testing.T) *large {
	t.Helper()
	l := &large{}
	l.handler, l.database, _, _ = testserver.NewInteractionServer(t, func(database *store.Store) docs.API {
		l.first = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), l.first) })
		return l.first
	})
	return l
}

// TestCloseLarge prints one line for each close. Run one size with -run 'TestCloseLarge/<name>$'.
func TestCloseLarge(t *testing.T) {
	for _, size := range []struct {
		name                string
		docs, files, blocks int
		ask                 bool
	}{
		{"small", 10, 10, ordinaryBlocks, false},
		{"small_asked", 10, 10, ordinaryBlocks, true},
		{"middle", 100, 100, ordinaryBlocks, false},
		{"middle_asked", 100, 100, ordinaryBlocks, true},
		{"thin_asked", 1200, 400, 5, true},
		{"large", 1200, 400, ordinaryBlocks, false},
		{"large_asked", 1200, 400, ordinaryBlocks, true},
	} {
		t.Run(size.name, func(t *testing.T) {
			logged := apitest.CaptureLog(t)
			l := newLarge(t)
			issue := l.seed(t, "PROBE", size.docs, size.files, size.blocks, size.ask)
			apitest.RunDocumentRoomSync(t, l.database, l.first)
			if _, err := l.database.Pool.Exec(context.Background(), "analyze"); err != nil {
				t.Fatal(err)
			}
			for pass, route := range []string{"patch", "patch", "patch", "state", "state", "state"} {
				counted := &messages{}
				closeIt, reopen := l.closer(t, counted, logged)
				elapsed, dbMS, calls, sent := closeIt(issue, route)
				fmt.Printf("CLOSE %s route=%s pass=%d docs=%d files=%d blocks=%d elapsed_ms=%.0f db_ms=%.0f db_calls=%d messages=%d\n",
					size.name, route, pass+1, issue.docs, issue.files, size.blocks, elapsed, dbMS, calls, sent)
				reopen(issue)
				if err := l.first.SettleIssueDocuments(context.Background(), issue.key); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestCloseOrdinary closes 20 issues of 3 to 5 documents, each new to the process that closes it.
func TestCloseOrdinary(t *testing.T) {
	logged := apitest.CaptureLog(t)
	l := newLarge(t)
	issues := make([]seeded, 20)
	for i := range issues {
		issues[i] = l.seed(t, fmt.Sprintf("ORD%d", i), 3+i%3, 1, ordinaryBlocks, i%4 == 0)
	}
	apitest.RunDocumentRoomSync(t, l.database, l.first)
	closeIt, _ := l.closer(t, &messages{}, logged)
	took := make([]float64, 0, len(issues))
	for _, issue := range issues {
		elapsed, dbMS, calls, sent := closeIt(issue, "patch")
		took = append(took, elapsed)
		fmt.Printf("CLOSE ordinary docs=%d elapsed_ms=%.0f db_ms=%.0f db_calls=%d messages=%d\n", issue.docs, elapsed, dbMS, calls, sent)
	}
	slices.Sort(took)
	fmt.Printf("ORDINARY middle_ms=%.0f p95_ms=%.0f\n", took[len(took)/2], took[len(took)*95/100-1])
}

// bigIssue makes BIG-1, an issue of 1,600 documents of 150 blocks, among 10,000 documents of all issues.
const bigIssue = `
	insert into artifacts (project_key, issue_key, slug, name, kind, created_by, ref_key)
	select 'BIG', case when n <= 1600 then 'BIG-1' else 'OTH-' || (n % 900) end, 'd-' || n, 'd-' || n || '.md', 'doc', '{"kind":"user","id":"a"}', 'BIGREF/' || n
	from generate_series(1, 10000) n;
	insert into document_block_versions (artifact_id, version)
	select id, 3 from artifacts where project_key = 'BIG' on conflict (artifact_id) do update set version = 3;
	insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
	select a.id, gen_random_uuid()::text, gen_random_uuid()::text, 'paragraph', md5(b::text), repeat('An excerpt of a block. ', 6), 1, now()
	from artifacts a, lateral generate_series(1, case when a.issue_key = 'BIG-1' then 150 else 60 end) b where a.project_key = 'BIG'`

func literal(t *testing.T, value any) string {
	t.Helper()
	quoted := func(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }
	switch value := value.(type) {
	case string:
		return quoted(value)
	case []string:
		return quoted("{" + strings.Join(value, ",") + "}")
	case bool:
		return strconv.FormatBool(value)
	default:
		t.Fatalf("a statement that chooses documents has an argument of type %T: teach literal how to write it", value)
		return ""
	}
}

// TestClosePlans catches the statements of a small close and explains them for BIG-1.
func TestClosePlans(t *testing.T) {
	ctx := context.Background()
	logged := apitest.CaptureLog(t)
	l := newLarge(t)
	issue := l.seed(t, "PLAN", 3, 1, ordinaryBlocks, true)
	apitest.RunDocumentRoomSync(t, l.database, l.first)
	counted := &messages{}
	closeIt, reopen := l.closer(t, counted, logged)
	closeIt(issue, "patch")
	reopen(issue)
	closeIt(issue, "state")
	asked := storetest.Reopened(t, l.database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = counted })
	if _, err := docs.IssueOwesSettlement(ctx, asked.Pool, issue.key); err != nil {
		t.Fatal(err)
	}
	if len(counted.chooses) == 0 {
		t.Skip("no statement of this close chooses its documents by the work that they owe: the base commit")
	}
	conn, err := l.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	run := func(sql string) {
		t.Helper()
		if _, err := conn.Conn().PgConn().Exec(ctx, sql).ReadAll(); err != nil {
			t.Fatalf("%.200s: %v", sql, err)
		}
	}
	run("set statement_timeout = 0")
	run("set session_replication_role = replica")
	run(bigIssue)
	run("set session_replication_role = origin")
	run("vacuum analyze")
	for sql, args := range counted.chooses {
		run("deallocate all")
		run("prepare choice as " + sql)
		literals := make([]string, len(args))
		for index, arg := range args {
			literals[index] = literal(t, arg)
			if arg == issue.key {
				literals[index] = "'BIG-1'"
			}
		}
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			run("set plan_cache_mode = " + mode)
			rows, err := conn.Query(ctx, "explain (analyze, buffers) execute choice("+strings.Join(literals, ", ")+")", pgx.QueryExecModeSimpleProtocol)
			if err != nil {
				t.Fatal(err)
			}
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			fmt.Printf("PLAN %s %s\n  %s\n", mode, strings.Join(strings.Fields(sql), " "), strings.Join(lines, "\n  "))
		}
	}
}
