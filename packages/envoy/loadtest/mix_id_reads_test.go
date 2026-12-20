package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// idHoleRead is one id hole of a route the replay sends, the row mixUUIDTables takes its ids to
// name, and the table of the item the route's {id} names where the route states its kind.
type idHoleRead struct {
	route     dispatchapi.MountedRoute
	hole      string
	table     mixIDTable
	kindTable string
}

// tracedRouteKey is the context key under which a request the test sends names its route, so the
// tracer keeps that request's statements apart from the server's own background work.
type tracedRouteKey struct{}

// routeTrace is a statement tracer that keeps the statements of each request whose context names
// its route (tracedRouteKey).
type routeTrace struct {
	mu         sync.Mutex
	statements map[string][]string
}

func (trace *routeTrace) keep(ctx context.Context, sql string) {
	route, ok := ctx.Value(tracedRouteKey{}).(string)
	if !ok {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.statements[route] = append(trace.statements[route], sql)
}

func (trace *routeTrace) of(route string) []string {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.Clone(trace.statements[route])
}

func (trace *routeTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.keep(ctx, data.SQL)
	return ctx
}

func (*routeTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *routeTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		trace.keep(ctx, query.SQL)
	}
	return ctx
}

func (*routeTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*routeTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// statementTable finds each table a statement reads or writes.
var statementTable = regexp.MustCompile(`(?i)\b(?:from|join|into|update)\s+(?:only\s+)?(?:public\.)?"?([a-z_][a-z0-9_]*)`)

// tablesNamed are the tables statements name.
func tablesNamed(statements []string) []string {
	var out []string
	for _, statement := range statements {
		for _, match := range statementTable.FindAllStringSubmatch(statement, -1) {
			if table := strings.ToLower(match[1]); !slices.Contains(out, table) {
				out = append(out, table)
			}
		}
	}
	slices.Sort(out)
	return out
}

// The project and issue a trace request names, and the replay's own session.
const (
	traceProject = "TRC"
	traceIssue   = "TRC-1"
	traceSession = "session-1"
)

// mixAgentToken is the stack's shared agent token on a server newAgentTestServer builds, which
// loadgen sends as the bearer of every agent request (api.send).
const mixAgentToken = "replay-agent-token"

// newAgentTestServer is a server at the head over database as newCopyTestServer builds it, which
// also takes mixAgentToken as the stack's shared agent token, a credential that acts for no person.
func newAgentTestServer(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	broker := events.NewBroker()
	ident := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("replay-test-signing-key"), nil)}
	tokens, err := auth.ParseSharedAgentTokens(mixAgentToken)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	docSvc := docs.New(docs.Deps{Store: database, Events: broker, Identity: ident})
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{Store: database, Identity: ident, Docs: docSvc, Events: broker, AgentTokens: tokens})
	if err != nil {
		cancel()
		t.Fatalf("api.NewDeps: %v", err)
	}
	mux := http.NewServeMux()
	bg := dispatchapi.Register(mux, ctx, deps)
	t.Cleanup(func() {
		cancel()
		bg.Wait()
		if err := docSvc.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown docs service: %v", err)
		}
	})
	return mux
}

// sendAsTheReplay sends req through handler as loadgen's run sends it (mixRun.send, api.send): a
// person's under X-Dispatch-User, an agent's under the shared token, its body as requestPayload
// makes it; ctx is the request's.
func sendAsTheReplay(t *testing.T, ctx context.Context, handler http.Handler, req mixRequest) *httptest.ResponseRecorder {
	t.Helper()
	contentType, payload, err := requestPayload(req.body)
	if err != nil {
		t.Fatal(err)
	}
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	r := httptest.NewRequestWithContext(ctx, req.method, req.path, body)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if req.who.person != "" {
		r.Header.Set("X-Dispatch-User", req.who.person)
	} else {
		r.Header.Set("Authorization", "Bearer "+mixAgentToken)
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, r)
	return answer
}

// tracePath is route with each hole filled as a trace request sends it, its ids id.
func tracePath(route, id string) string {
	var segments []string
	for _, segment := range strings.Split(route, "/") {
		if hole, ok := strings.CutPrefix(segment, "{"); ok {
			segment = traceHoleValue(route, strings.TrimSuffix(hole, "}"), id)
		}
		segments = append(segments, segment)
	}
	return strings.Join(segments, "/")
}

// traceWrite is a request of route as the replay draws one, from session where an agent sends it
// ("" for a person's), its body by its generator, none where it has none.
func traceWrite(t *testing.T, setup *mixSetup, route dispatchapi.MountedRoute, path, session string) mixRequest {
	t.Helper()
	entry := &mixEntry{Method: route.Method, Route: route.Pattern, source: &mixRoute{AnswerBytes: mixBytes{P50: 100, P95: 200}}}
	req := mixRequest{entry: entry, method: route.Method, path: path}
	if session == "" {
		req.who = who{person: "alice"}
	}
	if gen := mixBodyGens[route.Method+" "+route.Pattern]; gen != nil {
		req.body, _ = gen(setup, entry, rand.New(rand.NewPCG(1, 1)), "trace", session)
	}
	return req
}

// checkIDHoleReads sends each route of reads once through a server at the head over a fresh
// database and fails naming each hole whose table none of the route's statements names: the
// table the replay draws the hole's ids from is then not the one the server reads them from. A
// route goes out as the replay sends it, its query template and its generator's body, its {key}
// the copy's issue or project, an {id} of the issue's document where its kind is a document's and
// else one no row holds, of the column's type; as a person and, where the server refuses that
// caller, as an agent writing as the replay does (writeSession). A PUT of a row of a stated kind
// that answers 2xx makes the row its {id} names, which must then be a row of that kind of the
// hole's table.
func checkIDHoleReads(t *testing.T, reads []idHoleRead) {
	t.Helper()
	trace := &routeTrace{statements: map[string][]string{}}
	database := storetest.Open(t)
	handler := newAgentTestServer(t, storetest.TracedStore(t, database, trace))
	copyTestPost(t, handler, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Trace"}`, traceProject))
	copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"Trace the id holes","spec":"# Spec\n\nText.\n"}`, traceProject))
	var document string
	if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, traceIssue).Scan(&document); err != nil {
		t.Fatalf("read %s's document: %v", traceIssue, err)
	}
	// The copy holds production's delivery settings, without which a read of a delivery run reads
	// no run.
	if _, err := delivery.PutSettings(t.Context(), database.Pool, delivery.DeliverySettings{DeployRepo: "octo/deploy", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"production"}, PRChecksWorkflowPath: ".github/workflows/ci.yml"}, model.Actor{Kind: "person", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	meta, err := loadCopyTableMeta(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	setup := mixTestSetup(t, mixReplayOptions{})
	for i, read := range reads {
		name := read.route.Method + " " + read.route.Pattern
		id := fmt.Sprintf("6f9619ff-8b86-4d11-b42d-%012d", i+1)
		switch column := meta[read.table.Table].column(read.table.Column); {
		case read.kindTable == "artifacts":
			id = document
		case column.UDT == "int2" || column.UDT == "int4" || column.UDT == "int8" || column.UDT == "numeric":
			id = fmt.Sprint(900000000 + i)
		}
		path := tracePath(read.route.Pattern, id)
		if query := mixReadQueries[name].Query; query != "" {
			if strings.Contains(query, "{") {
				t.Fatalf("UNKNOWN: the trace fills no draw of %s's query %q", name, query)
			}
			path += "?" + query
		}
		var statements []string
		var answer *httptest.ResponseRecorder
		for _, session := range []string{"", writeSession(name, traceSession, traceIssue)} {
			traced := name + " as " + cmp.Or(session, "a person")
			answer = sendAsTheReplay(t, context.WithValue(t.Context(), tracedRouteKey{}, traced), handler, traceWrite(t, setup, read.route, path, session))
			statements = trace.of(traced)
			if answer.Code != http.StatusUnauthorized && answer.Code != http.StatusForbidden {
				break
			}
		}
		tables := tablesNamed(statements)
		if !slices.Contains(tables, read.table.Table) {
			t.Errorf("%s's {%s} names a row of %s (mixUUIDTables), and the server's statements for %s name %v (it answered %d %.300s)",
				name, read.hole, read.table.Table, path, tables, answer.Code, answer.Body.String())
			continue
		}
		if read.table.Where == "" || read.route.Method != http.MethodPut || answer.Code/100 != 2 || read.hole != "id" {
			continue
		}
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.`+read.table.Table+` where `+read.table.Column+`::text = $1 and `+read.table.Where, id).Scan(&rows); err != nil {
			t.Fatalf("count %s's rows of %s: %v", name, read.table.pool(), err)
		}
		if rows == 0 {
			t.Errorf("%s %s answered %d, and %s holds no row %s: the route writes its {id} elsewhere", read.route.Method, path, answer.Code, read.table.pool(), id)
		}
	}
}

// traceHoleValue is what a trace request sends in route's hole.
func traceHoleValue(route, hole, id string) string {
	resolver, _ := holeResolver(route, hole)
	switch {
	case hole == "id" || hole == "room":
		return id
	case hole == "block_id":
		return "b1"
	case resolver == resolveProject:
		return traceProject
	case resolver == resolveIssue:
		return traceIssue
	case resolver == resolveSession:
		return traceSession
	case resolver == resolveNumber:
		return "1"
	}
	return hole
}

// The writes the server takes from an issue's Legion daemon alone are mixDaemonWrites: each write
// of an issue the replay has a body for that the server refuses 403 from the replay's own session
// and takes from the issue's daemon, on the stack's shared token as loadgen sends it; and the
// replay sends each of them as a writer the server takes for it (writeSession).
func TestTheReplayWritesAnIssuesDaemonRecordsAsThatDaemon(t *testing.T) {
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	copyTestPost(t, handler, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Trace"}`, traceProject))
	copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"Write as the daemon","spec":"# Spec\n\nText.\n"}`, traceProject))
	setup := mixTestSetup(t, mixReplayOptions{})
	daemon := legionDaemonSessionOf(traceIssue)
	checked := 0
	for i, mount := range sortedKeys(mixBodyGens) {
		method, pattern, _ := strings.Cut(mount, " ")
		route := dispatchapi.MountedRoute{Method: method, Pattern: pattern}
		if resolver, _ := holeResolver(pattern, "key"); !slices.Contains(routeHoles(pattern), "key") || resolver != resolveIssue {
			continue
		}
		checked++
		path := tracePath(pattern, fmt.Sprintf("7a9619ff-8b86-4d11-b42d-%012d", i+1))
		answers := map[string]*httptest.ResponseRecorder{}
		replays := writeSession(mount, traceSession, traceIssue)
		for _, session := range []string{traceSession, daemon, replays} {
			if answers[session] == nil {
				answers[session] = sendAsTheReplay(t, t.Context(), handler, traceWrite(t, setup, route, path, session))
			}
		}
		own, daemons := answers[traceSession], answers[daemon]
		if daemonOnly := own.Code == http.StatusForbidden && daemons.Code != http.StatusForbidden; daemonOnly != mixDaemonWrites[mount] {
			t.Errorf("%s answers %d from the replay's session (%.200s) and %d from the issue's daemon, and mixDaemonWrites holds it %v",
				mount, own.Code, own.Body.String(), daemons.Code, mixDaemonWrites[mount])
		}
		if mixDaemonWrites[mount] && answers[replays].Code == http.StatusForbidden {
			t.Errorf("%s as the replay writes it, from %s, answered 403: %.300s", mount, replays, answers[replays].Body.String())
		}
	}
	if checked == 0 {
		t.Fatal("UNKNOWN: the replay has a body for no write of an issue")
	}
	for mount := range mixDaemonWrites {
		if mixBodyGens[mount] == nil {
			t.Errorf("mixDaemonWrites holds %s, which the replay has no body for", mount)
		}
	}
}

// checkHeldIsTheCopysRemap fails naming each table of mixUUIDTables the copy replicates for which
// held disagrees with the copy's own expression of the hole's column (columnExpr) in the migrated
// schema: an id names one of its replicas exactly where the copy writes the column through
// loadtest_copy.uid, which gives each replica its own uuid of a row keyed by one uuid; any other
// expression of an id column keeps the clone's id, a text id holding no such uuid as it is.
func checkHeldIsTheCopysRemap(t *testing.T) {
	t.Helper()
	database := storetest.Open(t)
	meta, err := loadCopyTableMeta(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, segment := range sortedKeys(mixUUIDTables) {
		table := mixUUIDTables[segment]
		how, _ := table.held()
		rule := copyRules[table.Table]
		if how == "" || rule.Table != copyRuleReplicate || rule.ReplicaWhere != "" {
			continue
		}
		m := meta[table.Table]
		if m == nil || m.column(table.Column).Name == "" {
			t.Errorf("mixUUIDTables[%q] names %s.%s, which the migrated schema does not hold", segment, table.Table, table.Column)
			continue
		}
		checked++
		expr, _ := columnExpr(table.Table, rule, m.column(table.Column))
		remapped := strings.HasPrefix(expr, "loadtest_copy.uid(")
		if (how == mixIDReplicated) != remapped {
			t.Errorf("mixUUIDTables[%q] names %s.%s, which held takes as %s, and the copy writes it as %s", segment, table.Table, table.Column, how, expr)
		}
	}
	if checked == 0 {
		t.Fatal("UNKNOWN: mixUUIDTables names no table the copy replicates")
	}
}
