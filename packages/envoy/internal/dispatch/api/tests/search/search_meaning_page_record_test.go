//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type meaningPageArgument struct {
	Position int    `json:"position"`
	Type     string `json:"type"`
	Value    string `json:"value"`
}

type meaningPageStatement struct {
	At   int                   `json:"at"`
	Pid  uint32                `json:"pid"`
	Via  string                `json:"via"`
	SQL  string                `json:"sql"`
	Args []meaningPageArgument `json:"args"`
}

// meaningPageRecorder keeps each statement that the pool sends while it is on, with its arguments.
type meaningPageRecorder struct {
	mu   sync.Mutex
	on   bool
	seen []meaningPageStatement
}

func (r *meaningPageRecorder) record(conn *pgx.Conn, via, sql string, arguments []any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.on {
		return
	}
	described := make([]meaningPageArgument, len(arguments))
	for at, argument := range arguments {
		value := fmt.Sprintf("%v", argument)
		switch raw := argument.(type) {
		case []byte:
			value = string(raw)
		case json.RawMessage:
			value = string(raw)
		}
		if len(value) > 6000 {
			value = value[:6000] + fmt.Sprintf("...(%d chars)", len(value))
		}
		described[at] = meaningPageArgument{Position: at + 1, Type: fmt.Sprintf("%T", argument), Value: value}
	}
	r.seen = append(r.seen, meaningPageStatement{At: len(r.seen), Pid: conn.PgConn().PID(), Via: via, SQL: sql, Args: described})
}

func (r *meaningPageRecorder) turn(on bool) []meaningPageStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on = on
	seen := r.seen
	r.seen = nil
	return seen
}

func (r *meaningPageRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(conn, "query", data.SQL, data.Args)
	return ctx
}

func (r *meaningPageRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *meaningPageRecorder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *meaningPageRecorder) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.record(conn, "batch", data.SQL, data.Args)
}

func (r *meaningPageRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func meaningPageLog(t *testing.T, name string, value any) {
	t.Helper()
	line, err := json.Marshal(map[string]any{"name": name, "value": value})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("RECORD-JSON " + string(line))
}

// TestRecordTheMeaningPageStatements prints each statement of one search by meaning of all four
// kinds, with every vector arm on, sent by a reader of one project of two. It fails on purpose so
// that its log is printed.
func TestRecordTheMeaningPageStatements(t *testing.T) {
	t.Parallel()
	const words = "keel varnish"
	recorder := &meaningPageRecorder{}
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{words: apitest.QueryVector()}}
	register := func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		requests := storetest.Request(t, deps.Store)
		requests.Pool = storetest.Traced(t, requests.Pool, recorder, nil)
		deps.Requests = requests
		return api.RegisterForTest(mux, lifetime, deps)
	}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Embedder: embedder, MeaningVectorArms: core.MeaningVectorArmsAll, ForceMeaningVectorWalk: true, Tracer: recorder, Register: register})
	ctx := t.Context()
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		issue := rig.Issue(t, project, "Varnish the keel of "+project, nil)
		posted := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The keel needs fresh varnish."})
		apitest.RequireTaken(t, "post a comment", posted, http.StatusCreated)
		apitest.AsOfUpload(t, rig.Handler, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nThe keel needs varnish before the tide.\n")
		rig.OpenAsk(t, issue)
	}
	if err := rig.Database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the partitions of meaning_vectors: %v", err)
	}
	testserver.WindowOwedOwners(t, rig.Deps)
	apitest.ProcessAllPending(t, rig.Database, embedder)
	apitest.FillMeaningVectors(t, ctx, rig.Database)
	if _, err := rig.Database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the graphs of meaning_vectors: %v", err)
	}
	graphs(t, rig.Database)
	markMeaningVectorGraphsResident(t, rig.Database)
	apitest.DrainSearchItems(t, ctx, rig.Database)
	rig.MakePrivate(t)
	var schema string
	if err := rig.Database.Pool.QueryRow(ctx, `select json_build_object(
		'partitions', (select json_agg(json_build_object('name', c.relname, 'bound', pg_get_expr(c.relpartbound, c.oid), 'rows', c.reltuples))
		                 from pg_inherits h join pg_class c on c.oid = h.inhrelid where h.inhparent = 'public.meaning_vectors'::regclass),
		'indexes', (select json_agg(json_build_object('name', x.relname, 'def', pg_get_indexdef(x.oid), 'options', x.reloptions))
		              from pg_class x join pg_index i on i.indexrelid = x.oid
		             where i.indrelid in (select inhrelid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass)),
		'counts', (select json_agg(json_build_object('project', project_key, 'kind', kind, 'n', n))
		             from (select project_key, kind, count(*) as n from public.meaning_vectors group by 1, 2) m),
		'embeddings', (select json_agg(json_build_object('kind', kind, 'n', n)) from (select kind, count(*) as n from public.embeddings group by 1) e),
		'residency', (select count(*) from public.meaning_vectors_residency),
		'fill', (select row_to_json(f) from public.meaning_vectors_fill f limit 1))::text`).Scan(&schema); err != nil {
		t.Fatalf("read the meaning_vectors schema: %v", err)
	}
	t.Log("RECORD-JSON {\"name\":\"schema\",\"value\":" + schema + "}")
	path := "/api/v1/search/results?q=" + url.QueryEscape(words)
	for _, form := range meaningPageForms(rig) {
		for round := 1; round <= 2; round++ {
			form.set()
			recorder.turn(true)
			response := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
			api.ServerDetachedForTest(rig.Served).Wait()
			seen := recorder.turn(false)
			meaningPageLog(t, fmt.Sprintf("%s/%d/answer", form.name, round), map[string]any{"code": response.Code, "body": response.Body.String()})
			for _, statement := range seen {
				meaningPageLog(t, fmt.Sprintf("%s/%d/statement", form.name, round), statement)
			}
		}
	}
	t.Fail()
}

type meaningPageForm struct {
	name string
	set  func()
}

func meaningPageForms(rig *testserver.PrivateProjectRig) []meaningPageForm {
	return []meaningPageForm{
		{"split", func() { rig.Served.Hooks.SearchPageInOne = false }},
		{"inone", func() { rig.Served.Hooks.SearchPageInOne = true }},
	}
}
