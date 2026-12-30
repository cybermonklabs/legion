//go:build testhooks

package issues_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	continuationLiveRole = "continuation-live"
	continuationDeadRole = "continuation-dead"
)

type continuationTrace struct {
	*testserver.SpeedTrace
	mu   sync.Mutex
	hook func(ctx context.Context, connection *pgx.Conn, sql string, arguments []any)
}

func (c *continuationTrace) setHook(hook func(ctx context.Context, connection *pgx.Conn, sql string, arguments []any)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hook = hook
}

func (c *continuationTrace) TraceQueryStart(ctx context.Context, connection *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.CountedRead{}) != nil {
		c.mu.Lock()
		hook := c.hook
		c.mu.Unlock()
		if hook != nil {
			hook(ctx, connection, data.SQL, data.Args)
		}
	}
	return c.SpeedTrace.TraceQueryStart(ctx, connection, data)
}

func (c *continuationTrace) TraceBatchStart(ctx context.Context, connection *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if ctx.Value(apitest.CountedRead{}) != nil {
		for _, query := range data.Batch.QueuedQueries {
			c.mu.Lock()
			hook := c.hook
			c.mu.Unlock()
			if hook != nil {
				hook(ctx, connection, query.SQL, query.Arguments)
			}
		}
	}
	return c.SpeedTrace.TraceBatchStart(ctx, connection, data)
}

type continuationRig struct {
	database *store.Store
	handler  http.Handler
	served   *api.ServerForTest
	sent     *storetest.SentStatements
	trace    *continuationTrace
}

func newContinuationRig(t *testing.T, database *store.Store, listenerURL string) *continuationRig {
	t.Helper()
	sent := &storetest.SentStatements{}
	trace := &continuationTrace{SpeedTrace: &testserver.SpeedTrace{Settings: true}}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: storetest.SentStore(t, database, sent), Tracer: trace, EnvoyURL: listenerURL, Clock: clocktest.Held(),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0
	return &continuationRig{database: database, handler: handler, served: served, sent: sent, trace: trace}
}

type continuationAnswer struct {
	resp       *httptest.ResponseRecorder
	statements []apitest.SpeedStatement
}

func (rig *continuationRig) serve(t *testing.T, login, target string) *httptest.ResponseRecorder {
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
	request = request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))
	resp := httptest.NewRecorder()
	rig.handler.ServeHTTP(resp, request)
	return resp
}

func (rig *continuationRig) get(t *testing.T, login, target string) continuationAnswer {
	t.Helper()
	rig.trace.Take()
	before := len(rig.sent.Statements())
	resp := rig.serve(t, login, target)
	statements, _ := rig.trace.Take()
	rig.requireTraced(t, target, before, statements)
	return continuationAnswer{resp: resp, statements: statements}
}

func (rig *continuationRig) requireTraced(t *testing.T, target string, before int, statements []apitest.SpeedStatement) {
	t.Helper()
	if blind := rig.sent.Blind(); len(blind) > 0 {
		t.Fatalf("SentStatements could not read connections: %v", blind)
	}
	next := 0
	for _, wire := range rig.sent.Statements()[before:] {
		text := strings.TrimSpace(wire.SQL)
		if !strings.Contains(text, "issues") && !namesContinuationTable(text) {
			continue
		}
		if wire.Failed {
			t.Fatalf("%s: the database refused a statement (%s): %s", target, wire.Code, abbreviatedStatement(text))
		}
		for next < len(statements) && strings.TrimSpace(statements[next].Sent) != text {
			next++
		}
		if next == len(statements) {
			t.Fatalf("%s: the database ran a statement the request's trace does not hold in its order: %s", target, abbreviatedStatement(text))
		}
		next++
	}
}

func isBeginStatement(sql string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(sql)), "begin")
}

func isCommitStatement(sql string) bool {
	return strings.EqualFold(strings.TrimSpace(sql), "commit")
}

func readsRouteRoster(sql string) bool { return strings.Contains(sql, "route_roster") }

func namesContinuationTable(sql string) bool { return strings.Contains(sql, "issue_continuation") }

func listStatements(statements []apitest.SpeedStatement) []string {
	var texts []string
	for _, statement := range statements {
		if isBeginStatement(statement.Sent) || isCommitStatement(statement.Sent) || readsRouteRoster(statement.Sent) {
			continue
		}
		texts = append(texts, statement.Sent)
	}
	return texts
}

func abbreviatedStatement(sql string) string {
	line := strings.Join(strings.Fields(sql), " ")
	if len(line) > 160 {
		return line[:160] + "…"
	}
	return line
}

func abbreviatedAll(texts []string) string {
	lines := make([]string, len(texts))
	for i, text := range texts {
		lines[i] = fmt.Sprintf("  %d. %s", i+1, abbreviatedStatement(text))
	}
	return strings.Join(lines, "\n")
}

func countMatching(statements []apitest.SpeedStatement, match func(string) bool) int {
	count := 0
	for _, statement := range statements {
		if match(statement.Sent) {
			count++
		}
	}
	return count
}

func requireNoNextLink(t testing.TB, label string, resp *httptest.ResponseRecorder) {
	t.Helper()
	for _, value := range resp.Header().Values("Link") {
		if strings.Contains(value, `rel="next"`) {
			t.Errorf(`%s: the answer carries Link %q, want no rel="next"`, label, value)
		}
	}
}

type storedContinuation struct {
	owner, route, path, filters string
	projects                    []string
	total                       int
	createdAt, expiresAt        time.Time
	chunks                      [][]string
}

func readStoredContinuation(t testing.TB, database *store.Store, id uuid.UUID) storedContinuation {
	t.Helper()
	ctx := context.Background()
	var stored storedContinuation
	if err := database.Pool.QueryRow(ctx, `
		select owner, route, path, filters, projects, total, created_at, expires_at
		from issue_continuations where id = $1::uuid
	`, id.String()).Scan(&stored.owner, &stored.route, &stored.path, &stored.filters, &stored.projects, &stored.total,
		&stored.createdAt, &stored.expiresAt); err != nil {
		t.Fatalf("read the continuation %s: %v", id, err)
	}
	rows, err := database.Pool.Query(ctx, `select chunk, keys from issue_continuation_keys where continuation_id = $1::uuid order by chunk`, id.String())
	if err != nil {
		t.Fatalf("read the key rows of %s: %v", id, err)
	}
	defer rows.Close()
	for rows.Next() {
		var chunk int
		var keys []string
		if err := rows.Scan(&chunk, &keys); err != nil {
			t.Fatalf("scan a key row of %s: %v", id, err)
		}
		if chunk != len(stored.chunks) {
			t.Fatalf("the key rows of %s skip from chunk %d to %d", id, len(stored.chunks)-1, chunk)
		}
		stored.chunks = append(stored.chunks, keys)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the key rows of %s: %v", id, err)
	}
	return stored
}

func (stored storedContinuation) keptKeys() []string {
	return slices.Concat(stored.chunks...)
}

func readContinuedList(t *testing.T, database *store.Store, send func(target string) *httptest.ResponseRecorder, first string) ([]apitest.V2IssueListTestItem, int) {
	t.Helper()
	resp := send(first)
	if resp.Code != http.StatusOK {
		t.Fatalf("a first page with continuation=true: status=%d body=%s", resp.Code, resp.Body.String())
	}
	page := apitest.DecodeV2IssueListPage(t, resp)
	if page.Total == nil {
		t.Fatalf("a first page with continuation=true answered total null: %s", resp.Body.String())
	}
	if !hasNextLink(resp) {
		return page.Items, *page.Total
	}
	_, token := apitest.NextLinkOf(t, resp)
	kept := readStoredContinuation(t, database, token.ID).keptKeys()
	items := slices.Clone(page.Items)
	for hasNextLink(resp) {
		next, _ := apitest.NextTargetOf(t, resp)
		resp = send(targetWith(t, next, "limit", "250"))
		if resp.Code != http.StatusOK {
			t.Fatalf("a later page of %s: status=%d body=%s", first, resp.Code, resp.Body.String())
		}
		items = append(items, apitest.DecodeV2IssueListPage(t, resp).Items...)
	}
	if got := v2ItemKeys(items); !slices.Equal(got, kept) {
		t.Fatalf("the pages of %s answer %v, not the keys its continuation kept, %v", first, got, kept)
	}
	return items, *page.Total
}

func continuedKeys(t *testing.T, database *store.Store, send func(target string) *httptest.ResponseRecorder, first string) []string {
	t.Helper()
	resp := send(first)
	if resp.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", first, resp.Code, resp.Body.String())
	}
	if !hasNextLink(resp) {
		return pageKeys(apitest.DecodeV2IssueListPage(t, resp))
	}
	_, token := apitest.NextLinkOf(t, resp)
	return readStoredContinuation(t, database, token.ID).keptKeys()
}

func requireNoContinuationRows(t testing.TB, label string, database *store.Store) {
	t.Helper()
	for _, table := range []string{"issue_continuations", "issue_continuation_keys"} {
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from `+table).Scan(&rows); err != nil {
			t.Errorf("%s: count %s: %v", label, table, err)
			continue
		}
		if rows != 0 {
			t.Errorf("%s: %s holds %d rows, want none", label, table, rows)
		}
	}
}

func pageKeys(page apitest.V2IssueListTestPage) []string {
	keys := make([]string, len(page.Items))
	for i, item := range page.Items {
		keys[i] = item.Key
	}
	return keys
}

func oracleKeys(issues map[string]apitest.StoredIssueMeta, keep func(apitest.StoredIssueMeta) bool) []string {
	var kept []apitest.StoredIssueMeta
	for _, issue := range issues {
		if keep(issue) {
			kept = append(kept, issue)
		}
	}
	slices.SortFunc(kept, oracleCompareIssues)
	keys := make([]string, len(kept))
	for i, issue := range kept {
		keys[i] = issue.Key
	}
	return keys
}

type continuationCorpus struct {
	issuelistseed.Corpus
	issues   map[string]apitest.StoredIssueMeta
	subtree  map[string]bool
	keys     []string
	keySet   map[string]bool
	pinned   map[string]bool
	linked   map[string]bool
	ghRef    string
	stated   map[string][]string
	advanced string
	level    int16
}

func newContinuationCorpus(t *testing.T, database *store.Store) continuationCorpus {
	t.Helper()
	ctx := t.Context()
	seeded, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	corpus := continuationCorpus{Corpus: seeded, ghRef: "example-org/example-repo#7641"}
	stored := apitest.LoadStoredIssues(t, database)
	all := slices.Sorted(maps.Keys(stored))
	var reopened, live, dead, pins []string
	for index, key := range all {
		if stored[key].ClosedAt != nil && index%9 != 0 {
			reopened = append(reopened, key)
		}
		if index%7 != 0 {
			live = append(live, key)
		} else {
			dead = append(dead, key)
		}
		if index%5 != 0 {
			pins = append(pins, key)
		}
	}
	corpus.subtree = oracleSubtree(stored, seeded.Root)
	var stating string
	for key, priorities := range loadStatedAdvances(t, database) {
		for _, priority := range priorities {
			if corpus.subtree[key] && priority > corpus.advanced {
				corpus.advanced, stating = priority, key
			}
		}
	}
	if stating == "" {
		t.Fatalf("no issue of AccessTree's tree states a priority")
	}
	below := oracleSubtree(stored, stating)
	parents := map[string]bool{}
	for _, issue := range stored {
		if issue.Parent != nil {
			parents[*issue.Parent] = true
		}
	}
	var leaves []string
	for _, key := range all {
		if corpus.subtree[key] && !parents[key] && !below[key] && key != stating {
			leaves = append(leaves, key)
		}
	}
	for _, write := range []struct {
		what, sql string
		args      []any
	}{
		{"reopen the closed issues", `update issues set status = 'todo', closed_at = null where key = any($1::text[])`, []any{reopened}},
		{"route the live issues", `update issues set route = $2 where key = any($1::text[])`, []any{live, "role:" + continuationLiveRole}},
		{"route the dead issues", `update issues set route = $2 where key = any($1::text[])`, []any{dead, "role:" + continuationDeadRole}},
		{"pin the reader's issues", `
			insert into user_issue_state (login, issue_key, pinned)
			select $2, k, true from unnest($1::text[]) as k
			on conflict (login, issue_key) do update set pinned = true`, []any{pins, seeded.Member}},
		{"state the priority on the tree's other leaves", `
			insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select $2, k, $3, $4, $5, now(), jsonb_build_object('kind', 'user', 'id', $6::text), $7, true
			from unnest($1::text[]) as k`, []any{leaves, prioritystore.KindIssue, prioritystore.RelationAdvances,
			prioritystore.KindPriority, corpus.advanced, seeded.Owner, prioritystore.NoEvent}},
	} {
		if _, err := database.Pool.Exec(ctx, write.sql, write.args...); err != nil {
			t.Fatalf("%s: %v", write.what, err)
		}
	}
	descendants := slices.Sorted(maps.Keys(corpus.subtree))
	corpus.keySet, corpus.linked = map[string]bool{}, map[string]bool{}
	for index, key := range descendants {
		if index%4 == 0 && len(corpus.keys) < 200 {
			corpus.keys = append(corpus.keys, key)
			corpus.keySet[key] = true
		}
	}
	if len(corpus.keys) != 200 {
		t.Fatalf("Root has %d descendants, too few for 200 keys", len(descendants))
	}
	linked := []string{descendants[1], descendants[2]}
	if _, err := database.Pool.Exec(ctx, `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/example-org/example-repo/issues/7641', 'github_issue'),
		       ($2, 'https://github.com/example-org/example-repo/pull/7641', 'github_pr')
	`, linked[0], linked[1]); err != nil {
		t.Fatalf("link %v to %s: %v", linked, corpus.ghRef, err)
	}
	for _, key := range linked {
		corpus.linked[key] = true
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the corpus: %v", err)
	}
	corpus.issues = apitest.LoadStoredIssues(t, database)
	corpus.stated = loadStatedAdvances(t, database)
	levels := map[int16]int{}
	for key := range corpus.issues {
		if level := oracleResolvedPriority(corpus.issues, key); level != nil {
			levels[*level]++
		}
	}
	for level, count := range levels {
		if count > levels[corpus.level] || count == levels[corpus.level] && level < corpus.level {
			corpus.level = level
		}
	}
	corpus.pinned = map[string]bool{}
	rows, err := database.Pool.Query(ctx, `select issue_key from user_issue_state where login = $1 and pinned`, seeded.Member)
	if err != nil {
		t.Fatalf("read the reader's pins: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan a pin: %v", err)
		}
		corpus.pinned[key] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reader's pins: %v", err)
	}
	return corpus
}

func (c continuationCorpus) live(issue apitest.StoredIssueMeta) bool {
	return issue.ClosedAt == nil && issue.Route != nil && *issue.Route == "role:"+continuationLiveRole
}

func loadStatedAdvances(t testing.TB, database *store.Store) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select newest.from_id, newest.to_id
		from (`+prioritystore.AdvancesTupleRead(`, t.asserted`, ``)+`) newest
		join priority_nodes n on n.kind = $1 and n.id = newest.to_id and n.state = $2
		where newest.asserted
		order by newest.from_id, newest.to_id`, prioritystore.KindPriority, prioritystore.StateLive)
	if err != nil {
		t.Fatalf("read the stated advances relations: %v", err)
	}
	defer rows.Close()
	stated := map[string][]string{}
	for rows.Next() {
		var key, priority string
		if err := rows.Scan(&key, &priority); err != nil {
			t.Fatalf("scan a stated relation: %v", err)
		}
		stated[key] = append(stated[key], priority)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stated advances relations: %v", err)
	}
	return stated
}

func oracleAncestors(issues map[string]apitest.StoredIssueMeta, key string) []string {
	var above []string
	for parent := issues[key].Parent; parent != nil && len(above) < refs.IssueDepthCap; parent = issues[*parent].Parent {
		above = append(above, *parent)
	}
	return above
}

func oracleResolvesTo(issues map[string]apitest.StoredIssueMeta, key string, level int16) bool {
	priority := oracleResolvedPriority(issues, key)
	return priority != nil && *priority == level
}

func oracleResolvedPriority(issues map[string]apitest.StoredIssueMeta, key string) *int16 {
	priority, _ := apitest.OracleReadablePriority(issues, key, func(apitest.StoredIssueMeta) bool { return true })
	return priority
}

func oracleAdvances(issues map[string]apitest.StoredIssueMeta, stated map[string][]string, key string, named func(string) bool, own bool) bool {
	above := oracleAncestors(issues, key)
	for _, priority := range stated[key] {
		if named(priority) && (!own || !slices.ContainsFunc(above, func(a string) bool { return slices.Contains(stated[a], priority) })) {
			return true
		}
	}
	return !own && slices.ContainsFunc(above, func(a string) bool { return slices.ContainsFunc(stated[a], named) })
}

func pageItemRows(rep issueScanReport, planKind string) (own, children, blockers, lastEvent float64) {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	for _, scan := range scans {
		switch {
		case scan.Part != issueScanPageItem:
		case scan.Relation == lastEventTable:
			lastEvent += scan.RowsRead
		case scan.Node.Alias == "c" || strings.HasPrefix(scan.Node.Alias, "c_"):
			children += scan.RowsRead
		case scan.CTE == "page_targets":
			blockers += scan.RowsRead
		default:
			own += scan.RowsRead
		}
	}
	return own, children, blockers, lastEvent
}

func keyStatementName(prefix string, pinned, priority, advances, routes bool) string {
	name := prefix
	for _, part := range []struct {
		set  bool
		name string
	}{{pinned, "_pinned"}, {priority, "_priority"}, {advances, "_advances"}, {routes, "_routes"}} {
		if part.set {
			name += part.name
		}
	}
	return name + "_continued"
}

func storedKeyStatementName(prefix string, pinned, drops, routes bool) string {
	name := prefix
	for _, part := range []struct {
		set  bool
		name string
	}{{pinned, "_pinned"}, {true, "_stored"}, {drops, "_drops"}, {routes, "_routes"}} {
		if part.set {
			name += part.name
		}
	}
	return name + "_continued"
}

func isKeyStatementName(name string) bool {
	for _, order := range core.V2OrdersForTest {
		if base, ok := strings.CutSuffix(name, core.V2OrderNameForTest(order)); ok && order != core.V2OrderStatusForTest {
			name = base
			break
		}
	}
	return strings.HasSuffix(name, "_continued") && name != "route_status_continued"
}

func readKeyStatementPlan(t testing.TB, database *store.Store, text string) map[string]bool {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take a connection to explain a key statement: %v", err)
	}
	defer connection.Release()
	results, err := connection.Conn().PgConn().Exec(t.Context(), "explain (generic_plan, format json) "+text).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("explain the generic plan of the key statement: %d results, %v: %s", len(results), err, abbreviatedStatement(text))
	}
	reads := map[string]bool{}
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, results[0].Rows[0][0])) {
		if node.Relation != "" {
			reads[node.Relation] = true
		}
		if term, ok := strings.CutPrefix(node.SubplanName, "CTE "); ok {
			reads[term] = true
		}
	}
	return reads
}

var keyStatementFilterReads = []string{
	"issue_resolved", "priority_members", "priority_tuples",
	"advances_above", "advances_spread", "filter_chain", "filter_priority", "priority_descent",
}

func filterReadsOf(reads map[string]bool) []string {
	var held []string
	for _, read := range keyStatementFilterReads {
		if reads[read] {
			held = append(held, read)
		}
	}
	return held
}

func requireKeyStatementReads(t testing.TB, name string, reads map[string]bool) {
	t.Helper()
	priority, advances := strings.Contains(name, "_priority"), strings.Contains(name, "_advances")
	stored := strings.Contains(name, "_stored_")
	needs := map[string]bool{
		"issue_resolved":   stored,
		"priority_members": stored,
		"priority_tuples":  advances,
		"filter_chain":     priority || advances,
		"filter_priority":  priority,
	}
	var want []string
	for _, read := range keyStatementFilterReads {
		if needs[read] {
			want = append(want, read)
		}
	}
	if held := filterReadsOf(reads); !slices.Equal(held, want) {
		t.Errorf("the key statement %s plans the filters' reads %v, want %v (its plan reads %v)", name, held, want, slices.Sorted(maps.Keys(reads)))
	}
}

func requireStoredPrioritySide(t testing.TB, database *store.Store, name string, statement apitest.SpeedStatement, level int16, drops bool) {
	t.Helper()
	arguments := slices.Clone(statement.Arguments)
	if !strings.Contains(name, "_routes_") {
		arguments[len(arguments)-core.IssueContinuationRowArgumentCountForTest] = uuid.NewString()
	}
	plan := explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool, statement.Sql, nil, arguments...)
	read := 0.0
	for _, scan := range explaintest.Scans(t, plan) {
		if scan.Relation == "issue_resolved" {
			read += scan.Loops * scan.Rows
		}
	}
	var asked, every int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where priority = $1), count(*) from issue_resolved`, level).Scan(&asked, &every); err != nil {
		t.Fatalf("count the stored rows of priority %d: %v", level, err)
	}
	want, side := asked, "priority_keys, its rows of priority"
	if drops {
		want, side = every-asked, "priority_drop, its rows of a priority other than"
	}
	if read != float64(want) {
		t.Errorf("the key statement %s answers %.0f rows of issue_resolved, want the %d of %s %d (of %d rows)\n%s",
			name, read, want, side, level, every, explaintest.Outline(t, plan))
	}
}

const transactionSettingsText = `select set_config('synchronous_commit', 'off', true), set_config('plan_cache_mode', 'force_custom_plan', true)`

func aroundKeyStatement(texts map[string]string, name string) []string {
	switch {
	case !strings.HasPrefix(name, "plain"):
		return []string{texts[name]}
	case strings.Contains(name, "_index_"):
		return []string{core.KeyStatementSettingsSetForTest(&core.IssueKeyStatementPinsForTest), texts[name], core.KeyStatementSettingsRestoreForTest(&core.IssueKeyStatementPinsForTest)}
	default:
		return []string{core.KeyStatementSettingsSetForTest(&core.IssueKeyStatementPlannerForTest), texts[name], core.KeyStatementSettingsRestoreForTest(&core.IssueKeyStatementPlannerForTest)}
	}
}

func requireOneRead(t testing.TB, label string, statements []apitest.SpeedStatement, want []string, routeStatus bool) {
	t.Helper()
	begin := slices.IndexFunc(statements, func(s apitest.SpeedStatement) bool { return isBeginStatement(s.Sent) })
	commit := slices.IndexFunc(statements, func(s apitest.SpeedStatement) bool { return isCommitStatement(s.Sent) })
	if begin < 0 || commit < begin {
		t.Errorf("%s: sent no BEGIN before a COMMIT:\n%s", label, abbreviatedAll(listStatements(statements)))
		return
	}
	var between []string
	for _, statement := range statements[begin+1 : commit] {
		between = append(between, statement.Sent)
		writes, readable := apitest.DriveWritesOf(statement.Sent)
		for _, write := range writes {
			if write != "insert issue_continuations" && write != "insert issue_continuation_keys" {
				t.Errorf("%s: a statement of its transaction writes %s (every write word placed: %v): %s", label, write, readable, abbreviatedStatement(statement.Sent))
			}
		}
	}
	if want = append([]string{transactionSettingsText}, want...); !slices.Equal(between, want) {
		t.Errorf("%s: between its BEGIN and its COMMIT the first page sent\n%s\nwant\n%s", label, abbreviatedAll(between), abbreviatedAll(want))
	}
	for index, statement := range statements {
		if (index < begin || index > commit) && (strings.Contains(statement.Sent, "issues") || namesContinuationTable(statement.Sent)) {
			t.Errorf("%s: statement %d, outside its transaction (%d to %d), reads the list: %s", label, index, begin, commit, abbreviatedStatement(statement.Sent))
		}
	}
	if routeStatus {
		rosterAt := slices.IndexFunc(statements, func(s apitest.SpeedStatement) bool { return readsRouteRoster(s.Sent) })
		if reads := countMatching(statements, readsRouteRoster); reads != 1 || rosterAt > begin {
			t.Errorf("%s: read the roster %d times, the first at statement %d, want once before its BEGIN at %d", label, reads, rosterAt, begin)
		}
	}
}

// TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuation is the inventory of the first page's
// key statements: one row for each key statement the builder writes in the status order, each set
// of ancestor= and key=, pinned or not, in each form of the filter terms (priority=, advances=,
// advances= with own=true, both and none), the plain list with none of them and, for each, from the
// stored membership, and each in its routes form under route_status, on both
// routes, listed by name from v2IssueListBuiltByKey so a key statement with no row fails, one row
// for ref=, the index form with status= on both routes (the statuses that hold more than a page,
// short of all), in each other order of sort= the index form on both routes and ancestor=, whose
// oracle is in that order, and the time windows, which the key statements over the plain list
// read from issue_list_times, on both routes in the status and rank orders (updated_from,
// updated_to, closed_from and closed_to in the plain form, updated_to in its routes form, and
// updated_to and closed_to in the stored form with priority=). Each row reads the list without
// continuation=true whole by offset pages, then a first page with continuation=true over
// continuationCorpus, more than 250 matches where its filters allow, so its key rows cross a
// chunk, and holds: the list read whole, the Go oracle's keys (oracleCompareIssues); its items,
// the oracle's first keys; its total, the oracle's count; its Link, the literal next target; one
// issue_continuations row with the owner, route, path, digest, projects, total and an expires_at
// 15 minutes after its created_at; and key rows holding the list read whole, in order, 250 to a
// chunk. It reads the list once (requireOneRead): between its BEGIN and its COMMIT it sends the
// key statement of its form, under route_status the statement that keeps the kept keys, and the
// read by key, and no other, so no statement is the page statement of the list without
// continuation=true, and under route_status it reads the roster once, before its BEGIN. The key
// statement's plan reads each filter its form needs, priority= and advances= of the plain list from
// the stored membership and of the other sets from each issue's parent chain, and nothing of a
// filter its form leaves out (requireKeyStatementReads); a stored row's key statement that reads priority= hashes the side
// of the stored rows its row's side names (requireStoredPrioritySide). No statement reads a
// summary of a key past the page: no statement but the read by key names a summary term, and the
// read by key's own rows read through issues_pkey (issueScanReport's page_item scans) are at most
// the page's length. Twelve tests read the rows, each on a corpus of its own: this one and its
// parts 2 to 12 (firstPageParts), so that none holds Bazel's 60 s case cap.
// Each holds the rows to the builder.
func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuation(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 0)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart2(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 1)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart3(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 2)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart4(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 3)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart5(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 4)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart6(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 5)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart7(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 6)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart8(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 7)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart9(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 8)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart10(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 9)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart11(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 10)
}

func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuationPart12(t *testing.T) {
	t.Parallel()
	everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t, 11)
}

const firstPageParts = 12

func everyFirstPageReadPathKeepsItsWholeListAsAContinuation(t *testing.T, part int) {
	roster := &apitest.FakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus := newContinuationCorpus(t, database)
	roster.Set("ses_continuation_live", continuationLiveRole)
	rig := newContinuationRig(t, database, listenerURL)
	texts := apitest.BuiltV2IssueListTexts(rig.served)
	byKeyText := texts["key_paged"]
	reader, owner := corpus.Member, model.CanonicalLogin(corpus.Member)
	advanced := func(priority string) bool { return priority == corpus.advanced }
	const limit, keyLimit = 40, 20

	type row struct {
		name, label   string
		path, route   string
		query         url.Values
		limit         int
		routeStatus   bool
		crossesChunk  bool
		keep          func(apitest.StoredIssueMeta) bool
		compare       func(a, b apitest.StoredIssueMeta) int
		stored, drops bool
	}
	forms := []struct{ priority, advances, own bool }{
		{}, {priority: true}, {advances: true}, {advances: true, own: true}, {priority: true, advances: true}, {priority: true, advances: true, own: true},
	}
	var rows []row
	for _, on := range []struct {
		path, route, project string
	}{
		{"/api/v2/issues", "GET /api/v2/issues", ""},
		{"/api/v2/projects/" + corpus.PublicProject + "/issues", "GET /api/v2/projects/{key}/issues", corpus.PublicProject},
	} {
		plainPrefix := "plain"
		if on.project != "" {
			plainPrefix = "plain_project"
		}
		rows = append(rows, row{
			name: plainPrefix + "_index_continued",
			path: on.path, route: on.route, query: url.Values{"limit": {strconv.Itoa(limit)}},
			limit: limit, crossesChunk: true,
			keep: func(m apitest.StoredIssueMeta) bool { return on.project == "" || m.Project == on.project },
		})
		inScope := map[string]int{}
		for _, m := range corpus.issues {
			if on.project == "" || m.Project == on.project {
				inScope[m.Status]++
			}
		}
		byCount := slices.SortedFunc(maps.Keys(inScope), func(a, b string) int { return cmp.Or(inScope[b]-inScope[a], strings.Compare(a, b)) })
		var statuses []string
		for held := 0; held <= limit && len(statuses) < len(byCount); held += inScope[statuses[len(statuses)-1]] {
			statuses = append(statuses, byCount[len(statuses)])
		}
		if len(statuses) == len(byCount) {
			t.Fatalf("on %s no set of statuses short of all of them holds more than %d issues: %v", on.path, limit, inScope)
		}
		rows = append(rows, row{
			name: plainPrefix + "_index_continued", label: " by status",
			path: on.path, route: on.route, query: url.Values{"limit": {strconv.Itoa(limit)}, "status": statuses},
			limit: limit,
			keep: func(m apitest.StoredIssueMeta) bool {
				return (on.project == "" || m.Project == on.project) && slices.Contains(statuses, m.Status)
			},
		})
		for _, set := range []struct {
			prefix        string
			ancestor, key bool
		}{{plainPrefix, false, false}, {"ancestor", true, false}, {"key", false, true}, {"ancestor_key", true, true}} {
			for _, pinned := range []bool{false, true} {
				for _, form := range forms {
					if set.prefix == plainPrefix && (form.priority || form.advances) {
						continue
					}
					for _, routes := range []bool{false, true} {
						limit := limit
						if set.key {
							limit = keyLimit
						}
						query := url.Values{"limit": {strconv.Itoa(limit)}}
						openOnly := !set.ancestor && !set.key && !pinned && !routes
						if openOnly {
							query.Set("open", "true")
						}
						if set.ancestor {
							query.Set("ancestor", corpus.Root)
						}
						if set.key {
							query["key"] = corpus.keys
						}
						if pinned {
							query.Set("pinned", "true")
						}
						if form.priority {
							query.Set("priority", strconv.Itoa(int(corpus.level)))
						}
						if form.advances {
							query.Set("advances", corpus.advanced)
						}
						if form.own {
							query.Set("own", "true")
						}
						if routes {
							query.Set("route_status", model.RouteLive)
						}
						rows = append(rows, row{
							name: keyStatementName(set.prefix, pinned, form.priority, form.advances, routes),
							path: on.path, route: on.route, query: query, limit: limit, routeStatus: routes,
							crossesChunk: !set.key && !form.priority && !form.advances,
							keep: func(m apitest.StoredIssueMeta) bool {
								return (on.project == "" || m.Project == on.project) && (!openOnly || m.ClosedAt == nil) &&
									(!set.ancestor || corpus.subtree[m.Key]) &&
									(!set.key || corpus.keySet[m.Key]) && (!pinned || corpus.pinned[m.Key]) && (!routes || corpus.live(m)) &&
									(!form.priority || oracleResolvesTo(corpus.issues, m.Key, corpus.level)) &&
									(!form.advances || oracleAdvances(corpus.issues, corpus.stated, m.Key, advanced, form.own))
							},
						})
					}
				}
			}
		}
	}
	for _, on := range []struct {
		path, route, project, prefix string
	}{
		{"/api/v2/issues", "GET /api/v2/issues", "", "plain"},
		{"/api/v2/projects/" + corpus.PublicProject + "/issues", "GET /api/v2/projects/{key}/issues", corpus.PublicProject, "plain_project"},
	} {
		for _, form := range forms[1:] {
			for _, set := range []struct{ pinned, routes bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
				query := url.Values{"limit": {strconv.Itoa(limit)}}
				if form.priority {
					query.Set("priority", strconv.Itoa(int(corpus.level)))
				}
				if form.advances {
					query.Set("advances", corpus.advanced)
				}
				if form.own {
					query.Set("own", "true")
				}
				if set.pinned {
					query.Set("pinned", "true")
				}
				if set.routes {
					query.Set("route_status", model.RouteLive)
				}
				keep := func(m apitest.StoredIssueMeta) bool {
					return (on.project == "" || m.Project == on.project) && (!set.pinned || corpus.pinned[m.Key]) && (!set.routes || corpus.live(m)) &&
						(!form.priority || oracleResolvesTo(corpus.issues, m.Key, corpus.level)) &&
						(!form.advances || oracleAdvances(corpus.issues, corpus.stated, m.Key, advanced, form.own))
				}
				for _, drops := range []bool{false, true} {
					if drops && !form.priority {
						continue
					}
					rows = append(rows, row{
						name: storedKeyStatementName(on.prefix, set.pinned, drops, set.routes), label: " " + query.Encode(),
						path: on.path, route: on.route, query: query, limit: limit,
						routeStatus: set.routes, stored: true, drops: drops, keep: keep,
					})
				}
			}
		}
	}
	var closes []time.Time
	for _, m := range corpus.issues {
		if m.ClosedAt != nil {
			closes = append(closes, *m.ClosedAt)
		}
	}
	slices.SortFunc(closes, time.Time.Compare)
	if len(closes) == 0 {
		t.Fatal("the corpus closed no issue, so no row can read a closed_at window")
	}
	updatedAt := func(m apitest.StoredIssueMeta) *time.Time { return &m.UpdatedAt }
	closedAt := func(m apitest.StoredIssueMeta) *time.Time { return m.ClosedAt }
	for _, on := range []struct {
		path, route, project, prefix string
	}{
		{"/api/v2/issues", "GET /api/v2/issues", "", "plain"},
		{"/api/v2/projects/" + corpus.PublicProject + "/issues", "GET /api/v2/projects/{key}/issues", corpus.PublicProject, "plain_project"},
	} {
		for _, o := range []struct {
			order   core.V2OrderForTest
			sort    string
			compare func(a, b apitest.StoredIssueMeta) int
		}{{core.V2OrderStatusForTest, "", nil}, {core.V2OrderRankForTest, "rank", oracleCompareRank}} {
			for _, w := range []struct {
				param      string
				bound      time.Time
				at         func(apitest.StoredIssueMeta) *time.Time
				limit      int
				older, big bool
			}{
				{"updated_from", corpus.UpdatedWindow.From, updatedAt, limit, false, false},
				{"updated_to", corpus.UpdatedWindow.From, updatedAt, limit, true, true},
				{"closed_from", closes[len(closes)/2], closedAt, 10, false, false},
				{"closed_to", closes[len(closes)/2], closedAt, 10, true, false},
			} {
				inWindow := func(m apitest.StoredIssueMeta) bool {
					at := w.at(m)
					return (on.project == "" || m.Project == on.project) && at != nil && at.Before(w.bound) == w.older
				}
				window := w.bound
				query := func(more url.Values) url.Values {
					q := url.Values{"limit": {strconv.Itoa(w.limit)}, w.param: {window.Format(time.RFC3339Nano)}}
					if o.sort != "" {
						q.Set("sort", o.sort)
					}
					maps.Copy(q, more)
					return q
				}
				label := " " + w.param
				rows = append(rows, row{
					name: on.prefix + "_continued" + core.V2OrderNameForTest(o.order), label: label,
					path: on.path, route: on.route, query: query(nil), limit: w.limit, crossesChunk: w.big,
					compare: o.compare, keep: inWindow,
				})
				if !w.older {
					continue
				}
				rows = append(rows, row{
					name: on.prefix + "_stored_continued" + core.V2OrderNameForTest(o.order), label: label,
					path: on.path, route: on.route, query: query(url.Values{"priority": {strconv.Itoa(int(corpus.level))}}), limit: w.limit,
					stored: true, compare: o.compare,
					keep: func(m apitest.StoredIssueMeta) bool {
						return inWindow(m) && oracleResolvesTo(corpus.issues, m.Key, corpus.level)
					},
				})
				if w.param == "updated_to" {
					rows = append(rows, row{
						name: on.prefix + "_routes_continued" + core.V2OrderNameForTest(o.order), label: label,
						path: on.path, route: on.route, query: query(url.Values{"route_status": {model.RouteLive}}), limit: w.limit,
						routeStatus: true, compare: o.compare,
						keep: func(m apitest.StoredIssueMeta) bool { return inWindow(m) && corpus.live(m) },
					})
				}
			}
		}
	}
	for _, o := range []struct {
		order   core.V2OrderForTest
		sort    string
		compare func(a, b apitest.StoredIssueMeta) int
	}{
		{core.V2OrderStatusReversedForTest, "-status", func(a, b apitest.StoredIssueMeta) int { return oracleCompareIssues(b, a) }},
		{core.V2OrderRankForTest, "rank", oracleCompareRank},
		{core.V2OrderRankReversedForTest, "-rank", func(a, b apitest.StoredIssueMeta) int { return oracleCompareRank(b, a) }},
	} {
		for _, r := range slices.Clone(rows) {
			unfiltered := (r.name == "plain_index_continued" || r.name == "plain_project_index_continued" || r.name == "ancestor_continued") && r.label == ""
			pinnedStored := r.name == storedKeyStatementName("plain", true, false, false) || r.name == storedKeyStatementName("plain_project", true, false, false)
			if !unfiltered && !pinnedStored {
				continue
			}
			r.name += core.V2OrderNameForTest(o.order)
			r.query = maps.Clone(r.query)
			r.query.Set("sort", o.sort)
			r.compare = o.compare
			rows = append(rows, r)
		}
	}
	rows = append(rows,
		row{
			name: "plain_project_index_continued", label: " by project query",
			path: "/api/v2/issues", route: "GET /api/v2/issues",
			query: url.Values{"limit": {strconv.Itoa(limit)}, "project": {corpus.PublicProject}},
			limit: limit, crossesChunk: true,
			keep: func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PublicProject },
		},
		row{
			name: keyStatementName("key", false, false, false, false), label: " by ref",
			path: "/api/v2/issues", route: "GET /api/v2/issues",
			query: url.Values{"limit": {"1"}, "ref": {corpus.ghRef}}, limit: 1,
			keep: func(m apitest.StoredIssueMeta) bool { return corpus.linked[m.Key] },
		},
	)

	routesOf := map[string]map[string]bool{}
	for _, r := range rows {
		if _, ok := texts[r.name]; !ok {
			t.Errorf("a row reads the key statement %s, which the builder does not write", r.name)
		}
		if routesOf[r.name] == nil {
			routesOf[r.name] = map[string]bool{}
		}
		routesOf[r.name][r.route] = true
	}
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		if !isKeyStatementName(name) || !strings.HasSuffix(name, "_continued") {
			continue
		}
		wantRoutes := 2
		if strings.HasPrefix(name, "plain_") {
			wantRoutes = 1
		}
		if len(routesOf[name]) < wantRoutes {
			t.Errorf("the key statement %s has a row on %d route(s), want at least %d", name, len(routesOf[name]), wantRoutes)
		}
	}
	for at := part; at < len(rows); at += firstPageParts {
		r := rows[at]
		t.Run(r.name+" on "+r.path+r.label, func(t *testing.T) {
			if r.stored {
				(*api.ServerPrioritySideForTest(rig.served)) = core.PrioritySideKeepForTest
				if r.drops {
					(*api.ServerPrioritySideForTest(rig.served)) = core.PrioritySideDropForTest
				}
				defer func() { (*api.ServerPrioritySideForTest(rig.served)) = core.PrioritySideOfStatisticsForTest }()
			}
			want := oracleKeys(corpus.issues, r.keep)
			if r.compare != nil {
				slices.SortStableFunc(want, func(a, b string) int { return r.compare(corpus.issues[a], corpus.issues[b]) })
			}
			if len(want) <= r.limit {
				t.Fatalf("the row lists %d issues, which leaves none after a page of %d", len(want), r.limit)
			}
			if r.crossesChunk && len(want) <= continuation.ChunkSize {
				t.Fatalf("the row lists %d issues, too few to cross a chunk of %d", len(want), continuation.ChunkSize)
			}
			whole := r.path
			for key, values := range r.query {
				for _, value := range values {
					if key != "limit" {
						whole = apitest.WithQuery(whole, url.Values{key: {value}}.Encode())
					}
				}
			}
			listed, listedTotal := apitest.FetchAllV2IssuePages(t, func(target string) *httptest.ResponseRecorder { return rig.serve(t, reader, target) }, whole, 250)
			if got := v2ItemKeys(listed); !slices.Equal(got, want) || listedTotal != len(want) {
				t.Fatalf("the list without continuation=true answers %d keys of total %d, want the oracle's %d:\n%v\n%v", len(got), listedTotal, len(want), got, want)
			}
			opted := url.Values{"continuation": {"true"}}
			for key, values := range r.query {
				opted[key] = values
			}
			answer := rig.get(t, reader, r.path+"?"+opted.Encode())
			if answer.resp.Code != http.StatusOK {
				t.Fatalf("continuation=true: status=%d body=%s", answer.resp.Code, answer.resp.Body.String())
			}
			page := apitest.DecodeV2IssueListPage(t, answer.resp)
			if got := pageKeys(page); !slices.Equal(got, want[:r.limit]) {
				t.Errorf("the page answers %v, want the oracle's first %d keys %v", got, r.limit, want[:r.limit])
			}
			if page.Total == nil || *page.Total != len(want) {
				t.Errorf("total=%v, want the oracle's %d", page.Total, len(want))
			}

			link, token := apitest.NextLinkOf(t, answer.resp)
			stored := readStoredContinuation(t, database, token.ID)
			wantLink := "<" + r.path + "?" + r.query.Encode() + "&page_token=" +
				continuation.Token{ID: token.ID, Place: uint32(r.limit), Expires: stored.expiresAt}.Encode() + `>; rel="next"`
			if link != wantLink {
				t.Errorf("Link %q, want %q", link, wantLink)
			}
			sees := []string{corpus.PublicProject, corpus.PrivateProject}
			path := ""
			if r.route != "GET /api/v2/issues" {
				path = corpus.PublicProject
			}
			switch {
			case stored.owner != owner:
				t.Errorf("owner %q, want %q", stored.owner, owner)
			case stored.route != r.route || stored.path != path:
				t.Errorf("route %q path %q, want %q and %q", stored.route, stored.path, r.route, path)
			case stored.filters != continuation.FilterDigest(r.query):
				t.Errorf("filters %q, want the digest of %s, %q", stored.filters, r.query.Encode(), continuation.FilterDigest(r.query))
			case !slices.Equal(stored.projects, sees):
				t.Errorf("projects %v, want each project the reader sees %v", stored.projects, sees)
			case stored.total != len(want):
				t.Errorf("total %d, want %d", stored.total, len(want))
			case stored.expiresAt.Sub(stored.createdAt) != 15*time.Minute:
				t.Errorf("expires_at %s is %s after created_at %s, want the spec's 15 minutes", stored.expiresAt, stored.expiresAt.Sub(stored.createdAt), stored.createdAt)
			}
			for chunk, keys := range stored.chunks {
				if wantKeys := want[chunk*continuation.ChunkSize : min(len(want), (chunk+1)*continuation.ChunkSize)]; !slices.Equal(keys, wantKeys) {
					t.Errorf("chunk %d holds %d keys %v, want the oracle's places %d to %d", chunk, len(keys), keys, chunk*continuation.ChunkSize, chunk*continuation.ChunkSize+len(wantKeys)-1)
				}
			}
			if got := stored.keptKeys(); !slices.Equal(got, v2ItemKeys(listed)) {
				t.Errorf("the key rows hold %d keys in %d chunks, want the %d the list without continuation=true answers, in its order", len(got), len(stored.chunks), len(listed))
			}
			if r.crossesChunk && len(stored.chunks) < 2 {
				t.Errorf("the list of %d issues wrote %d chunk, want at least two so the row crosses a chunk boundary", len(want), len(stored.chunks))
			}

			inTransaction := aroundKeyStatement(texts, r.name)
			if r.routeStatus {
				inTransaction = append(inTransaction, texts["route_status_continued"])
			}
			inTransaction = append(inTransaction, byKeyText)
			requireOneRead(t, "continuation=true", answer.statements, inTransaction, r.routeStatus)
			requireKeyStatementReads(t, r.name, readKeyStatementPlan(t, database, texts[r.name]))
			if r.stored && r.query.Has("priority") {
				sent := slices.IndexFunc(answer.statements, func(s apitest.SpeedStatement) bool { return s.Sent == texts[r.name] })
				if sent < 0 {
					t.Fatalf("the first page sent no key statement %s", r.name)
				}
				requireStoredPrioritySide(t, database, r.name, answer.statements[sent], corpus.level, r.drops)
			}

			for _, text := range inTransaction {
				for _, summary := range []string{"subjects_chain", "blockers", "open_asks"} {
					if text != byKeyText && regexp.MustCompile(`\b`+summary+`\b`).MatchString(text) {
						t.Errorf("a statement of the page that is not its read by key names the summary term %s: %s", summary, abbreviatedStatement(text))
					}
				}
			}
			var measured []apitest.SpeedStatement
			for _, statement := range answer.statements {
				if statement.Sent == byKeyText {
					measured = append(measured, statement)
				}
			}
			rep := analyzeStatementsIssuesScans(t, database, measured, true)
			for _, kind := range []string{"custom", "generic"} {
				own, children, blockers, lastEvent := pageItemRows(rep, kind)
				if own > float64(len(page.Items)) {
					t.Errorf("(%s) the statements read %.0f page items' own rows through issues_pkey, more than the page's %d: a summary past the page\n%s",
						kind, own, len(page.Items), rep.summary())
				}
				if lastEvent > float64(len(page.Items)) {
					t.Errorf("(%s) the statements read %.0f rows of issue_last_event for the page's items, more than the page's %d: a last_event_id past the page\n%s",
						kind, lastEvent, len(page.Items), rep.summary())
				}
				t.Logf("(%s) page items' own rows %.0f, their children for progress %.0f, their blockers' rows %.0f, their rows of issue_last_event %.0f, the page %d", kind, own, children, blockers, lastEvent, len(page.Items))
			}
		})
	}
}

func v2ItemKeys(items []apitest.V2IssueListTestItem) []string {
	keys := make([]string, len(items))
	for i, item := range items {
		keys[i] = item.Key
	}
	return keys
}

type collectedFailures struct {
	testing.TB
	failures []string
}

func (f *collectedFailures) Errorf(format string, args ...any) {
	f.failures = append(f.failures, fmt.Sprintf(format, args...))
}

func (f *collectedFailures) Helper() {}

func requireNothingKept(t testing.TB, label string, database *store.Store, opted, plain continuationAnswer, keyStatements map[string]bool) {
	t.Helper()
	if opted.resp.Code != http.StatusOK || plain.resp.Code != http.StatusOK {
		t.Errorf("%s: status=%d (%s) and without continuation %d (%s), want both 200", label, opted.resp.Code, opted.resp.Body.String(), plain.resp.Code, plain.resp.Body.String())
		return
	}
	requireSameAnswer(t, label, opted, plain)
	requireNoKeptList(t, label, database, opted, keyStatements)

	if got, want := listStatements(opted.statements), listStatements(plain.statements); !slices.Equal(got, want) {
		t.Errorf("%s: the list statements\n%s\ndiffer from the same request's without continuation\n%s", label, abbreviatedAll(got), abbreviatedAll(want))
	}
	for _, bound := range []struct {
		what  string
		match func(string) bool
	}{{"BEGIN", isBeginStatement}, {"COMMIT", isCommitStatement}, {"roster read", readsRouteRoster}} {
		if more := countMatching(opted.statements, bound.match) - countMatching(plain.statements, bound.match); more > 0 {
			t.Errorf("%s: sent %d more %s statements than without continuation, want none", label, more, bound.what)
		}
	}
}

func requireNoKeptList(t testing.TB, label string, database *store.Store, answer continuationAnswer, keyStatements map[string]bool) {
	t.Helper()
	requireNoNextLink(t, label, answer.resp)
	requireNoContinuationRows(t, label, database)
	for _, statement := range answer.statements {
		switch {
		case namesContinuationTable(statement.Sent):
			at := strings.Index(statement.Sent, "insert into issue_continuation")
			if at < 0 {
				at = strings.Index(statement.Sent, "issue_continuation")
			}
			t.Errorf("%s: sent a statement of the continuation tables: …%s", label, abbreviatedStatement(statement.Sent[at:]))
		case keyStatements[statement.Sent]:
			t.Errorf("%s: sent a key statement: %s", label, abbreviatedStatement(statement.Sent))
		case statement.Sent == transactionSettingsText:
			t.Errorf("%s: set a continued first page's transaction settings", label)
		}
	}
}

func requireSameAnswer(t testing.TB, label string, opted, plain continuationAnswer) {
	t.Helper()
	optedPage := apitest.DecodeBody[apitest.V2IssueListTestPage](t, opted.resp)
	plainPage := apitest.DecodeBody[apitest.V2IssueListTestPage](t, plain.resp)
	if !slices.Equal(pageKeys(optedPage), pageKeys(plainPage)) || optedPage.Total == nil || plainPage.Total == nil || *optedPage.Total != *plainPage.Total {
		t.Errorf("%s: answers %v (total %v), want the same request's without continuation %v (total %v)", label, pageKeys(optedPage), optedPage.Total, pageKeys(plainPage), plainPage.Total)
	}
}

func keyStatementTexts(texts map[string]string) map[string]bool {
	listed := map[string]bool{}
	for name, text := range texts {
		if !strings.HasSuffix(name, "_continued") {
			listed[text] = true
		}
	}
	keyStatements := map[string]bool{}
	for name, text := range texts {
		if strings.HasSuffix(name, "_continued") && !listed[text] {
			keyStatements[text] = true
		}
	}
	return keyStatements
}

// TestAFirstPageThatNeedsNoContinuationKeepsNothingAndSendsNoMoreStatements reads, on both routes
// and with and without route_status (every open issue routed to a role the fake listener lists), a
// first page without continuation, held to requireNoKeptList (no rel="next", no row, no key
// statement, no asynchronous commit), and one with continuation=false, held to requireNothingKept
// beside the same request without continuation: today's statements, no key statement, no row. It
// reads a first page with continuation=true over a list that fits one page,
// over an empty list, over a key= set that matches nothing and with own=true alone, and holds each
// to the same items and total as without continuation, no rel="next" and no row in either table,
// having read the list once (requireOneRead): the key statement, or under route_status its routes
// form, and the read by key where it answered keys. Its lean-terms row holds the plan of each of the
// builder's key statements to reading each filter its form needs and nothing of the others
// (requireKeyStatementReads), and requires that a request with no priority=, advances= or own=
// filter runs one whose plan reads neither filter. Its negative control lets a scratch hook
// (continuationTrace) run the key statement under a request without continuation, beside an
// ancestor= page's read of its candidates' routes, and requires requireNothingKept to fail,
// naming the statement.
func TestAFirstPageThatNeedsNoContinuationKeepsNothingAndSendsNoMoreStatements(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &apitest.FakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where closed_at is null`, "role:"+continuationLiveRole); err != nil {
		t.Fatalf("route the open issues: %v", err)
	}
	roster.Set("ses_continuation_live", continuationLiveRole)
	rig := newContinuationRig(t, database, listenerURL)
	texts := apitest.BuiltV2IssueListTexts(rig.served)
	keyStatements := keyStatementTexts(texts)
	reader := corpus.Member

	paths := []string{"/api/v2/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"}
	for _, path := range paths {
		for _, routeStatus := range []bool{false, true} {
			for _, row := range []struct{ name, continued string }{
				{"without continuation", ""},
				{"with continuation=false", "continuation=false"},
			} {
				filters := "limit=5"
				label := row.name + " on " + path
				if routeStatus {
					filters += "&route_status=" + model.RouteLive
					label += " with route_status"
				}
				t.Run(label, func(t *testing.T) {
					plain := rig.get(t, reader, path+"?"+filters)
					if row.continued == "" {
						requireNoKeptList(t, label, database, plain, keyStatements)
						return
					}
					requireNothingKept(t, label, database, rig.get(t, reader, path+"?"+filters+"&"+row.continued), plain, keyStatements)
				})
			}
		}
	}

	for _, path := range paths {
		for _, routeStatus := range []bool{false, true} {
			for _, row := range []struct {
				name, filters, set string
			}{
				{"over a list that fits one page", "limit=250&parent=" + corpus.ThreeBelowRoot, "plain"},
				{"over an empty list", "parent=" + corpus.Leaf, "plain"},
				{"over a key= set that matches nothing", "key=NOPE-1", "key"},
				{"with own=true alone over a list that fits one page", "limit=250&own=true&parent=" + corpus.ThreeBelowRoot, "plain"},
			} {
				filters, label := row.filters, "with continuation=true "+row.name+" on "+path
				if routeStatus {
					filters += "&route_status=" + model.RouteLive
					label += " with route_status"
				}
				t.Run(label, func(t *testing.T) {
					plain := rig.get(t, reader, path+"?"+filters)
					opted := rig.get(t, reader, path+"?"+filters+"&continuation=true")
					if opted.resp.Code != http.StatusOK || plain.resp.Code != http.StatusOK {
						t.Fatalf("status=%d (%s) and without continuation %d (%s), want both 200", opted.resp.Code, opted.resp.Body.String(), plain.resp.Code, plain.resp.Body.String())
					}
					requireSameAnswer(t, label, opted, plain)
					requireNoNextLink(t, label, opted.resp)
					requireNoContinuationRows(t, label, database)
					prefix := row.set
					if prefix == "plain" && path != "/api/v2/issues" {
						prefix = "plain_project"
					}
					name := keyStatementName(prefix, false, false, false, routeStatus)
					inTransaction := aroundKeyStatement(texts, name)
					if len(apitest.DecodeV2IssueListPage(t, opted.resp).Items) > 0 {
						inTransaction = append(inTransaction, texts["key_paged"])
					}
					requireOneRead(t, label, opted.statements, inTransaction, routeStatus)
				})
			}
		}
	}

	t.Run("the key statements without a filter's terms plan none of its reads", func(t *testing.T) {
		lean := 0
		for _, name := range slices.Sorted(maps.Keys(texts)) {
			if !isKeyStatementName(name) {
				continue
			}
			requireKeyStatementReads(t, name, readKeyStatementPlan(t, database, texts[name]))
			if !strings.Contains(name, "_priority") && !strings.Contains(name, "_advances") && !strings.Contains(name, "_stored_") {
				lean++
			}
		}
		if lean == 0 {
			t.Fatal("the builder writes no key statement without the priority and the advances terms")
		}
		answer := rig.get(t, reader, "/api/v2/issues?continuation=true&limit=5")
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", answer.resp.Code, answer.resp.Body.String())
		}
		ran := ""
		for _, statement := range answer.statements {
			for name, text := range texts {
				if isKeyStatementName(name) && statement.Sent == text {
					ran = name
				}
			}
		}
		if ran == "" {
			t.Fatalf("a first page with continuation=true ran no key statement")
		}
		if held := filterReadsOf(readKeyStatementPlan(t, database, texts[ran])); len(held) > 0 {
			t.Errorf("a first page with no priority=, advances= or own= filter ran the key statement %s, whose plan reads %v, want none of their reads", ran, held)
		}
		if _, err := database.Pool.Exec(ctx, `delete from issue_continuations`); err != nil {
			t.Fatalf("delete the row's continuation: %v", err)
		}
	})

	t.Run("negative control: a hook that runs the key statement on a request without continuation", func(t *testing.T) {
		keyText, ok := texts["ancestor_continued"]
		if !ok {
			t.Fatalf("the builder writes no ancestor_continued text, the key statement the control runs")
		}
		filters := "limit=5&ancestor=" + corpus.ThreeBelowRoot + "&route_status=" + model.RouteLive
		routesText := core.V2IssueListBuiltByKeyForTest[(*core.NewV2IssueListTextKeyForTest(core.V2IssueListTextKeyFieldsForTest{Filters: core.V2IssueFilterSetForTest{Ancestor: true}, Routes: true}))]
		plain := rig.get(t, reader, "/api/v2/issues?"+filters)
		ran := false
		rig.trace.setHook(func(_ context.Context, _ *pgx.Conn, sql string, arguments []any) {
			if sql != routesText {
				return
			}
			rig.trace.setHook(nil)
			row := core.NewIssueContinuationRowForTest(uuid.New(), model.CanonicalLogin(reader), "GET /api/v2/issues", "", strings.Repeat("0", 64), []string{corpus.PublicProject, corpus.PrivateProject})
			keyArguments := append(append(slices.Clone(arguments[:core.IssueListFiltersV2WithAccessParametersForTest+1]), 5), core.IssueContinuationRowArgumentsForTest(row)...)
			var total int
			var pageKeys []string
			var expires *time.Time
			counted := context.WithValue(t.Context(), apitest.CountedRead{}, true)
			if err := api.ServerDepsForTest(rig.served).Store.Pool.QueryRow(counted, keyText, keyArguments...).Scan(&total, &pageKeys, &expires); err != nil {
				t.Errorf("the control's key statement: %v", err)
				return
			}
			ran = true
		})
		opted := rig.get(t, reader, "/api/v2/issues?"+filters)
		rig.trace.setHook(nil)
		if !ran {
			t.Fatalf("the control's hook found no routes read to run the key statement beside")
		}
		failures := &collectedFailures{TB: t}
		requireNothingKept(failures, "the control", database, opted, plain, keyStatements)
		named := slices.ContainsFunc(failures.failures, func(failure string) bool { return strings.Contains(failure, "insert into issue_continuations") })
		if !named {
			t.Errorf("the check passes a request without continuation that ran the key statement, or fails it without naming the statement: %q", failures.failures)
		} else {
			t.Logf("the check fails the control, as it must:\n  %s", strings.Join(failures.failures, "\n  "))
		}
		if _, err := database.Pool.Exec(ctx, `delete from issue_continuations`); err != nil {
			t.Fatalf("delete the control's continuation: %v", err)
		}
	})

	t.Run("first-page refusals keep nothing and follow the spec's order", func(t *testing.T) {
		for _, refusal := range []struct {
			name, login, target string
			status              int
			code                apicode.Code
		}{
			{"decoder beats project 404", corpus.Outsider, "/api/v2/projects/" + corpus.PrivateProject + "/issues?continuation=true&offset=x", http.StatusBadRequest, apicode.InvalidOffset},
			{"project 404 beats offset beside continuation", corpus.Outsider, "/api/v2/projects/" + corpus.PrivateProject + "/issues?continuation=true&offset=0", http.StatusNotFound, apicode.ProjectNotFound},
			{"changed_after beside continuation=true", reader, "/api/v2/issues?changed_after=0&continuation=true", http.StatusBadRequest, apicode.InvalidQuery},
			{"changed_after beside page_token and offset", reader, "/api/v2/issues?changed_after=0&page_token=bad&offset=0", http.StatusBadRequest, apicode.InvalidQuery},
			{"changed_after beside continuation=true on project route", reader, "/api/v2/projects/" + corpus.PublicProject + "/issues?changed_after=0&continuation=true", http.StatusBadRequest, apicode.InvalidQuery},
			{"offset=0 beside continuation=true", reader, "/api/v2/issues?continuation=true&offset=0", http.StatusBadRequest, apicode.PageTokenOffset},
			{"offset=5 beside continuation=true on project route", reader, "/api/v2/projects/" + corpus.PublicProject + "/issues?continuation=true&offset=5", http.StatusBadRequest, apicode.PageTokenOffset},
			{"offset=0 beside page_token", reader, "/api/v2/issues?page_token=bad&offset=0", http.StatusBadRequest, apicode.PageTokenOffset},
			{"offset=0 beside empty page_token", reader, "/api/v2/issues?page_token=&offset=0", http.StatusBadRequest, apicode.PageTokenOffset},
		} {
			resp := rig.serve(t, refusal.login, refusal.target)
			got := apitest.DecodeBody[struct {
				Code string `json:"code"`
			}](t, resp)
			if resp.Code != refusal.status || got.Code != refusal.code.Name() {
				t.Errorf("%s (%s): status=%d code=%s body=%s, want %d %s", refusal.name, refusal.target, resp.Code, got.Code, resp.Body.String(), refusal.status, refusal.code.Name())
			}
			requireNoNextLink(t, refusal.name, resp)
		}
		requireNoContinuationRows(t, "after the refusals", database)
	})
}

// TestAFirstPageReadsItsKeysInOneSnapshotWithItsPage holds the first page's key statement and its
// read by key to one snapshot: a second transaction holds a write open while the page is read and
// commits once the key statement has run, just before the read by key is sent
// (continuationTrace's hook), and the kept keys and the page's items agree with the list as it
// stood before that write. One row closes an issue of the page of an open=true list on the project
// route, one unpins an issue of the page of a pinned=true list and moves it to done; under one
// snapshot the page answers each issue as it stood before, where a read by key of a later snapshot
// would answer it done. A route_status row holds the fake listener's answer until the server has
// asked for it, while the server must have sent no BEGIN and no read of issues, and then holds the
// roster read to once and before the transaction's first statement.
func TestAFirstPageReadsItsKeysInOneSnapshotWithItsPage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &apitest.FakeRoster{}
	upstream, err := url.Parse(newFakeListenerServer(t, roster))
	if err != nil {
		t.Fatalf("parse the fake listener's URL: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var holding atomic.Bool
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	held := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if holding.Load() {
			arrived <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, held.Close)

	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where closed_at is null`, "role:"+continuationLiveRole); err != nil {
		t.Fatalf("route the open issues: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_issue_state (login, issue_key, pinned)
		select $1, key, true from issues
		on conflict (login, issue_key) do update set pinned = true
	`, corpus.Member); err != nil {
		t.Fatalf("pin every issue for %s: %v", corpus.Member, err)
	}
	roster.Set("ses_continuation_live", continuationLiveRole)
	rig := newContinuationRig(t, database, held.URL)
	texts := apitest.BuiltV2IssueListTexts(rig.served)
	byKeyText := texts["key_paged"]
	reader := corpus.Member
	const limit = 50

	commitBefore := func(t *testing.T, writes ...func(pgx.Tx) error) *atomic.Bool {
		t.Helper()
		committed := &atomic.Bool{}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		for _, write := range writes {
			if err := write(tx); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		rig.trace.setHook(func(hookCtx context.Context, _ *pgx.Conn, sql string, _ []any) {
			if sql != byKeyText {
				return
			}
			rig.trace.setHook(nil)
			if err := tx.Commit(context.WithoutCancel(hookCtx)); err != nil {
				t.Errorf("commit the write before the read by key: %v", err)
				return
			}
			committed.Store(true)
		})
		return committed
	}
	requireSnapshot := func(t *testing.T, answer continuationAnswer, want, inTransaction []string, changed, status string) {
		t.Helper()
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", answer.resp.Code, answer.resp.Body.String())
		}
		page := apitest.DecodeV2IssueListPage(t, answer.resp)
		if got := pageKeys(page); !slices.Equal(got, want[:limit]) {
			t.Errorf("the page answers %v, want %v", got, want[:limit])
		}
		if page.Total == nil || *page.Total != len(want) {
			t.Errorf("total=%v, want %d, the list as the page's snapshot holds it", page.Total, len(want))
		}
		_, token := apitest.NextLinkOf(t, answer.resp)
		if kept := readStoredContinuation(t, database, token.ID).keptKeys(); !slices.Equal(kept, want) {
			t.Errorf("the kept keys are %d keys %v, want the %d of the page's snapshot %v", len(kept), kept, len(want), want)
		}
		if changed != "" {
			at := slices.IndexFunc(page.Items, func(item apitest.V2IssueListTestItem) bool { return item.Key == changed })
			if at < 0 || page.Items[at].Status != status {
				t.Errorf("the page answers %s at place %d, want it in its page standing %s, as the snapshot of the key statement holds it", changed, at, status)
			}
		}
		if inTransaction != nil {
			requireOneRead(t, "continuation=true", answer.statements, inTransaction, false)
		}
	}

	t.Run("an issue closed between the key statement and the read by key", func(t *testing.T) {
		issues := apitest.LoadStoredIssues(t, database)
		want := oracleKeys(issues, func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PublicProject && m.ClosedAt == nil })
		if len(want) <= limit {
			t.Fatalf("PA has %d open issues, too few to leave one past a page of %d", len(want), limit)
		}
		closed := want[limit/2]
		committed := commitBefore(t, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, closed)
			return err
		})
		answer := rig.get(t, reader, fmt.Sprintf("/api/v2/projects/%s/issues?continuation=true&limit=%d&open=true", corpus.PublicProject, limit))
		if !committed.Load() {
			t.Fatalf("the close of %s was never committed before a read by key", closed)
		}
		requireSnapshot(t, answer, want, append(aroundKeyStatement(texts, "plain_project_continued"), byKeyText), closed, issues[closed].Status)
		if after := apitest.LoadStoredIssues(t, database)[closed]; after.ClosedAt == nil {
			t.Fatalf("%s is still open after its close committed", closed)
		}
	})

	t.Run("an issue unpinned and closed between the key statement and the read by key", func(t *testing.T) {
		issues := apitest.LoadStoredIssues(t, database)
		want := oracleKeys(issues, func(apitest.StoredIssueMeta) bool { return true })
		unpinned := want[limit/2]
		if issues[unpinned].ClosedAt != nil {
			t.Fatalf("%s, the page's issue the row changes, is already closed", unpinned)
		}
		committed := commitBefore(t,
			func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update user_issue_state set pinned = false where login = $1 and issue_key = $2`, reader, unpinned)
				return err
			},
			func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, unpinned)
				return err
			})
		answer := rig.get(t, reader, fmt.Sprintf("/api/v2/issues?continuation=true&limit=%d&pinned=true", limit))
		if !committed.Load() {
			t.Fatalf("the unpin of %s was never committed before a read by key", unpinned)
		}
		requireSnapshot(t, answer, want, append(aroundKeyStatement(texts, "plain_pinned_continued"), byKeyText), unpinned, issues[unpinned].Status)
	})

	t.Run("route_status reads the roster once, before the transaction", func(t *testing.T) {
		issues := apitest.LoadStoredIssues(t, database)
		want := oracleKeys(issues, func(m apitest.StoredIssueMeta) bool { return m.ClosedAt == nil && m.Route != nil })
		if len(want) <= limit {
			t.Fatalf("%d issues are routed, too few to leave one past a page of %d", len(want), limit)
		}
		lookups := roster.Lookups.Load()
		rig.trace.Take()
		before := len(rig.sent.Statements())
		holding.Store(true)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- rig.serve(t, reader, fmt.Sprintf("/api/v2/issues?continuation=true&limit=%d&route_status=live", limit))
		}()
		testwait.Receive(t, "the roster read's call of the listener", arrived)
		for _, statement := range rig.trace.Peek() {
			if isBeginStatement(statement.Sent) || strings.Contains(statement.Sent, "issues") {
				t.Errorf("while the listener held its answer the request sent %s: the roster is read before the transaction opens", abbreviatedStatement(statement.Sent))
			}
		}
		holding.Store(false)
		close(release)
		resp := testwait.Receive(t, "the first page's answer", answered)
		statements, _ := rig.trace.Take()
		rig.requireTraced(t, "route_status=live", before, statements)
		if calls := roster.Lookups.Load() - lookups; calls != 1 {
			t.Errorf("the first page called the listener %d times, want once", calls)
		}
		requireOneRead(t, "route_status=live", statements,
			append(aroundKeyStatement(texts, "plain_routes_continued"), texts["route_status_continued"], byKeyText), true)
		requireSnapshot(t, continuationAnswer{resp: resp, statements: statements}, want, nil, "", "")
	})
}

// TestAChangedAfterReadLinksItsNextCursor reads changed_after pages over newChangedAfterFixture
// on both routes (GET /api/v2/issues?project=P02 and GET /api/v2/projects/P02/issues): a page with
// items and an empty page, each incomplete and complete. An incomplete page carries the literal
// next target, Link: <the request's path and query without offset, continuation and page_token,
// with changed_after set to its changed_through, encoded by url.Values.Encode>; rel="next", and
// its total null, changed_through and changed_complete as they are; a complete page carries no
// rel="next"; following each incomplete page's link reads the next cursor page; and neither
// continuation table gains a row.
func TestAChangedAfterReadLinksItsNextCursor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	fixture := newChangedAfterFixture(t, database, corpus)
	mux, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Clock: clocktest.Held(), Settle: apitest.PastTheRun})
	handler := underTheSharedWaitCounted(t, "a changed_after read", mux)
	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, corpus.Owner))
		return resp
	}
	routes := []struct {
		path  string
		query url.Values
	}{
		{"/api/v2/issues", url.Values{"project": {"P02"}}},
		{"/api/v2/projects/P02/issues", url.Values{}},
	}
	queryOf := func(route url.Values, more url.Values) url.Values {
		query := url.Values{}
		for _, values := range []url.Values{route, more} {
			for key, value := range values {
				query[key] = value
			}
		}
		return query
	}
	requireLinked := func(t *testing.T, resp *httptest.ResponseRecorder, path string, kept url.Values, page v2ChangedAfterTestPage) v2ChangedAfterTestPage {
		t.Helper()
		next := queryOf(kept, url.Values{"changed_after": {strconv.FormatInt(page.ChangedThrough, 10)}})
		want := "<" + path + "?" + next.Encode() + `>; rel="next"`
		if got := resp.Header().Values("Link"); !slices.Equal(got, []string{want}) {
			t.Fatalf("an incomplete page carries Link %q, want %q", got, want)
		}
		return decodeChangedAfterPage(t, read(t, path+"?"+next.Encode()))
	}

	t.Run("a page with items, incomplete then complete", func(t *testing.T) {
		cursor := fixture.maxEventID()
		ids := fixture.change(fixture.flat[:30]...)
		horizon := fixture.maxEventID()
		for _, route := range routes {
			kept := queryOf(route.query, url.Values{"limit": {"10"}, "status": {"todo"}})
			sent := queryOf(kept, url.Values{"changed_after": {strconv.FormatInt(cursor, 10)}, "offset": {"0"}, "continuation": {"false"}})
			resp := read(t, route.path+"?"+sent.Encode())
			page := decodeChangedAfterPage(t, resp)
			if !slices.Equal(page.Keys(), fixture.flat[:10]) || page.ChangedComplete || page.ChangedThrough != ids[fixture.flat[9]] {
				t.Fatalf("%s: %v changed_through=%d changed_complete=%v, want the first ten changes, the tenth's id %d and false",
					route.path, page.Keys(), page.ChangedThrough, page.ChangedComplete, ids[fixture.flat[9]])
			}
			next := requireLinked(t, resp, route.path, kept, page)
			if !slices.Equal(next.Keys(), fixture.flat[10:20]) {
				t.Fatalf("%s: the linked page answers %v, want the next ten changes", route.path, next.Keys())
			}

			whole := queryOf(route.query, url.Values{"limit": {"250"}, "changed_after": {strconv.FormatInt(cursor, 10)}})
			resp = read(t, route.path+"?"+whole.Encode())
			page = decodeChangedAfterPage(t, resp)
			if len(page.Items) != 30 || !page.ChangedComplete || page.ChangedThrough != horizon {
				t.Fatalf("%s: %d items changed_through=%d changed_complete=%v, want 30, the horizon %d and true", route.path, len(page.Items), page.ChangedThrough, page.ChangedComplete, horizon)
			}
			requireNoNextLink(t, route.path+" complete", resp)
		}
	})

	t.Run("an empty page, incomplete then complete", func(t *testing.T) {
		cursor := fixture.maxEventID()
		ids := fixture.change(fixture.flat...)
		horizon := fixture.maxEventID()
		for _, route := range routes {
			kept := queryOf(route.query, url.Values{"limit": {"50"}, "status": {"retro"}})
			resp := read(t, route.path+"?"+queryOf(kept, url.Values{"changed_after": {strconv.FormatInt(cursor, 10)}}).Encode())
			page := decodeChangedAfterPage(t, resp)
			if len(page.Items) != 0 || page.ChangedComplete || page.ChangedThrough != ids[fixture.flat[changedAfterBound-1]] {
				t.Fatalf("%s: %v changed_through=%d changed_complete=%v, want no item, the 1,000th change %d and false",
					route.path, page.Keys(), page.ChangedThrough, page.ChangedComplete, ids[fixture.flat[changedAfterBound-1]])
			}
			next := requireLinked(t, resp, route.path, kept, page)
			if !slices.Equal(next.Keys(), []string{fixture.retro}) || !next.ChangedComplete || next.ChangedThrough != horizon {
				t.Fatalf("%s: the linked page answers %v changed_through=%d changed_complete=%v, want [%s], the horizon %d and true",
					route.path, next.Keys(), next.ChangedThrough, next.ChangedComplete, fixture.retro, horizon)
			}

			resp = read(t, route.path+"?"+queryOf(kept, url.Values{"changed_after": {strconv.FormatInt(horizon, 10)}}).Encode())
			page = decodeChangedAfterPage(t, resp)
			if len(page.Items) != 0 || !page.ChangedComplete || page.ChangedThrough != horizon {
				t.Fatalf("%s from the horizon: %v changed_through=%d changed_complete=%v, want no item, the horizon %d and true",
					route.path, page.Keys(), page.ChangedThrough, page.ChangedComplete, horizon)
			}
			requireNoNextLink(t, route.path+" from the horizon", resp)
		}
	})

	requireNoContinuationRows(t, "after the changed_after reads", database)
}

type pageSender func(t *testing.T, target string) *httptest.ResponseRecorder

func signedInAs(handler http.Handler, login string) pageSender {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	}
}

func bearing(handler http.Handler, token, address, agent string) pageSender {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("User-Agent", agent)
		request.RemoteAddr = address
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
}

func presentingBrokerToken(rig *testserver.BrokerTokenRig, caller *testserver.BrokerCaller, token string) pageSender {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
	}
}

func hasNextLink(resp *httptest.ResponseRecorder) bool {
	return slices.ContainsFunc(resp.Header().Values("Link"), func(value string) bool { return strings.Contains(value, `rel="next"`) })
}

func withToken(t testing.TB, target string, token, next continuation.Token) string {
	t.Helper()
	named := "page_token=" + token.Encode()
	if !strings.Contains(target, named) {
		t.Fatalf("%s names no page_token %s", target, token.Encode())
	}
	return strings.Replace(target, named, "page_token="+next.Encode(), 1)
}

func targetWith(t testing.TB, target, key, value string) string {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %s: %v", target, err)
	}
	query := parsed.Query()
	query.Set(key, value)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

type continuedWalk struct {
	responses []*httptest.ResponseRecorder
	items     []apitest.V2IssueListTestItem
}

func (walk continuedWalk) keys() []string {
	keys := make([]string, len(walk.items))
	for i, item := range walk.items {
		keys[i] = item.Key
	}
	return keys
}

func walkContinuedList(t *testing.T, send pageSender, first string, between func(read []string)) continuedWalk {
	t.Helper()
	var walk continuedWalk
	total := -1
	for target := first; ; {
		resp := send(t, target)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, resp.Code, resp.Body.String())
		}
		page := apitest.DecodeV2IssueListPage(t, resp)
		switch {
		case page.Total == nil:
			t.Fatalf("GET %s answered total null", target)
		case total >= 0 && *page.Total != total:
			t.Fatalf("GET %s answered total %d, where the first page answered %d", target, *page.Total, total)
		case page.Offset != len(walk.items):
			t.Fatalf("GET %s answered offset %d after %d keys", target, page.Offset, len(walk.items))
		}
		total = *page.Total
		walk.responses = append(walk.responses, resp)
		walk.items = append(walk.items, page.Items...)
		if !hasNextLink(resp) {
			return walk
		}
		target, _ = apitest.NextTargetOf(t, resp)
		if between != nil {
			between(walk.keys())
		}
	}
}

func requireListRefusal(t *testing.T, label string, resp *httptest.ResponseRecorder, status int, code apicode.Code) {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Errorf("%s: decode the answer %q: %v", label, resp.Body.String(), err)
		return
	}
	if got := apitest.ResponseCode(t, resp); resp.Code != status || got != code.Name() {
		t.Errorf("%s: status=%d code=%s body=%s, want %d %s", label, resp.Code, got, resp.Body.String(), status, code.Name())
	}
	for _, member := range []string{"items", "total", "limit", "offset"} {
		if _, ok := body[member]; ok {
			t.Errorf("%s: the refusal answers the list's %s: %s", label, member, resp.Body.String())
		}
	}
	requireNoNextLink(t, label, resp)
}

func continuationTablesDigest(t testing.TB, database *store.Store) string {
	t.Helper()
	var digest string
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) || ':' || coalesce(md5(string_agg(c::text, ',' order by c::text)), '') from issue_continuations c)
		    || '/' ||
		       (select count(*) || ':' || coalesce(md5(string_agg(k::text, ',' order by k::text)), '') from issue_continuation_keys k)
	`).Scan(&digest); err != nil {
		t.Fatalf("digest the continuation tables: %v", err)
	}
	return digest
}

type keyRowsRead struct {
	rows, blocks float64
}

func readKeyRows(t *testing.T, database *store.Store, statement apitest.SpeedStatement) keyRowsRead {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the explain: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatalf("turn sequential scans off: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `explain (analyze, buffers, serialize binary, format json) `+statement.Sql, statement.Arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", abbreviatedStatement(statement.Sql), err)
	}
	var serialized []struct {
		Serialization struct {
			SharedHit  float64 `json:"Shared Hit Blocks"`
			SharedRead float64 `json:"Shared Read Blocks"`
		} `json:"Serialization"`
	}
	if err := json.Unmarshal(raw, &serialized); err != nil || len(serialized) != 1 {
		t.Fatalf("decode the plan of %s (%v): %s", abbreviatedStatement(statement.Sql), err, raw)
	}
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	var read keyRowsRead
	for _, node := range nodes {
		if node.Relation == "issue_continuation_keys" {
			read.rows += node.Rows*node.Loops + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck
		}
	}
	serialization := serialized[0].Serialization
	read.blocks = nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks + serialization.SharedHit + serialization.SharedRead
	return read
}

func sentKeyStatement(t *testing.T, label string, statements []apitest.SpeedStatement) apitest.SpeedStatement {
	t.Helper()
	var sent []apitest.SpeedStatement
	for _, statement := range statements {
		if statement.Sent == continuation.KeyRowsStatement {
			sent = append(sent, statement)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("%s sent %d key statements, want one:\n%s", label, len(sent), abbreviatedAll(listStatements(statements)))
	}
	return sent[0]
}

// TestALaterPageMayChangeItsLimit reads one continuation of issuelistseed.Scale(600)'s 600 issues
// on GET /api/v2/projects/PS/issues in pages of 200 (its first page), 100 (across the chunk
// boundary at 250), 250 and a short last page of 50, each later page its link's target with
// another limit: each page's offset is the count of keys already answered, its total stays 600,
// its limit is its own request's, rel="next" stands until the last page, the pages join to the kept
// keys in their order, and each later page's key statement reads the chunks from its place / 250 to
// (its place + its limit - 1) / 250, at most two rows of issue_continuation_keys.
func TestALaterPageMayChangeItsLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(600))
	if err != nil {
		t.Fatalf("seed Scale(600): %v", err)
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &apitest.FakeRoster{}))
	reader := issuelistseed.Login(1)
	const total = 600
	first := rig.get(t, reader, "/api/v2/projects/"+corpus.LargestProject+"/issues?limit=200&continuation=true")
	if first.resp.Code != http.StatusOK {
		t.Fatalf("the first page: status=%d body=%s", first.resp.Code, first.resp.Body.String())
	}
	if page := apitest.DecodeV2IssueListPage(t, first.resp); page.Total == nil || *page.Total != total || len(page.Items) != 200 {
		t.Fatalf("the first page answers %d items of total %v, want 200 of %d", len(page.Items), page.Total, total)
	}
	target, token := apitest.NextTargetOf(t, first.resp)
	kept := readStoredContinuation(t, database, token.ID).keptKeys()
	got := pageKeys(apitest.DecodeV2IssueListPage(t, first.resp))
	for _, limit := range []int{100, 250, 250} {
		place := len(got)
		label := fmt.Sprintf("the page at %d with limit=%d", place, limit)
		answer := rig.get(t, reader, targetWith(t, target, "limit", strconv.Itoa(limit)))
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", label, answer.resp.Code, answer.resp.Body.String())
		}
		page := apitest.DecodeV2IssueListPage(t, answer.resp)
		if page.Offset != place || page.Total == nil || *page.Total != total || page.Limit != limit || len(page.Items) != min(limit, total-place) {
			t.Errorf("%s answers offset %d, total %v, limit %d and %d items, want offset %d, total %d, limit %d and %d items",
				label, page.Offset, page.Total, page.Limit, len(page.Items), place, total, limit, min(limit, total-place))
		}
		got = append(got, pageKeys(page)...)
		statement := sentKeyStatement(t, label, answer.statements)
		if from, to := fmt.Sprint(statement.Arguments[1]), fmt.Sprint(statement.Arguments[2]); from != strconv.Itoa(place/continuation.ChunkSize) ||
			to != strconv.Itoa((place+limit-1)/continuation.ChunkSize) {
			t.Errorf("%s reads the chunks %s to %s, want %d to %d", label, from, to, place/continuation.ChunkSize, (place+limit-1)/continuation.ChunkSize)
		}
		if read := readKeyRows(t, database, statement); read.rows > 2 {
			t.Errorf("%s reads %.0f key rows, want at most two", label, read.rows)
		}
		if place+len(page.Items) < total {
			target, _ = apitest.NextTargetOf(t, answer.resp)
		} else {
			requireNoNextLink(t, label, answer.resp)
		}
	}
	if !slices.Equal(got, kept) {
		t.Errorf("the pages join to %d keys %v, want the %d kept keys in their order %v", len(got), got, len(kept), kept)
	}
}

func judgeKeyReads(second, last keyRowsRead, chunkBlocks float64) []string {
	var failures []string
	for _, page := range []struct {
		name string
		read keyRowsRead
	}{{"second", second}, {"last", last}} {
		if page.read.rows != 1 {
			failures = append(failures, fmt.Sprintf("the %s page reads %.0f key rows, want one", page.name, page.read.rows))
		}
	}
	if last.blocks > second.blocks+chunkBlocks {
		failures = append(failures, fmt.Sprintf("the last page reads %.0f shared blocks, more than the second page's %.0f and one chunk row's %.0f",
			last.blocks, second.blocks, chunkBlocks))
	}
	return failures
}

// TestALaterPageReadsAtMostTwoKeyRowsWhateverItsPlace reads one continuation of
// issuelistseed.Scale(2600)'s 2,600 issues on GET /api/v2/projects/PS/issues at limit=250, its key
// rows chunks 0 to 10, and runs again under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE BINARY) the key
// statement each later page sent (readKeyRows): the second page (place 250, chunk 1) and the last
// page (place 2,500, chunk 10) each read one key row, and the last page's shared blocks are at most
// the second page's plus the blocks of one chunk row (judgeKeyReads); a page at place 125 with
// limit=250 reads two. Each of these pages gives its read by key exactly the keys of the issues
// it answers: a later page answers every key it reads, or is refused with PAGE_TOKEN_EXPIRED.
// Its negative control runs the same statements from chunk 0 to the chunk of
// each page's own last place, a prefix read, which reads 2 rows on the second page and 11 on the
// last page, and requires judgeKeyReads to fail it naming that growth.
func TestALaterPageReadsAtMostTwoKeyRowsWhateverItsPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(2600))
	if err != nil {
		t.Fatalf("seed Scale(2600): %v", err)
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &apitest.FakeRoster{}))
	reader := issuelistseed.Login(1)
	first := rig.get(t, reader, "/api/v2/projects/"+corpus.LargestProject+"/issues?limit=250&continuation=true")
	if first.resp.Code != http.StatusOK {
		t.Fatalf("the first page: status=%d body=%s", first.resp.Code, first.resp.Body.String())
	}
	if page := apitest.DecodeV2IssueListPage(t, first.resp); page.Total == nil || *page.Total != 2600 {
		t.Fatalf("the first page answers total %v, want 2600", page.Total)
	}
	second, token := apitest.NextTargetOf(t, first.resp)
	if chunks := len(readStoredContinuation(t, database, token.ID).chunks); token.Place != 250 || chunks != 11 {
		t.Fatalf("the first page's token names place %d of a continuation of %d chunks, want 250 and 11", token.Place, chunks)
	}
	byKeyText := apitest.BuiltV2IssueListTexts(rig.served)["key_paged"]
	keyStatement := func(t *testing.T, label, target string) apitest.SpeedStatement {
		t.Helper()
		answer := rig.get(t, reader, target)
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", label, answer.resp.Code, answer.resp.Body.String())
		}
		var read []string
		for _, statement := range answer.statements {
			if statement.Sent == byKeyText {
				keysLimitOffset := statement.Arguments[len(statement.Arguments)-3:]
				keys, ok := keysLimitOffset[0].([]string)
				if !ok {
					t.Fatalf("%s: its read by key takes a %T before its limit and offset, want the page's keys", label, keysLimitOffset[0])
				}
				read = append(read, keys...)
			}
		}
		if answered := v2ItemKeys(apitest.DecodeV2IssueListPage(t, answer.resp).Items); !slices.Equal(read, answered) {
			same := 0
			for same < min(len(read), len(answered)) && read[same] == answered[same] {
				same++
			}
			t.Errorf("%s: its read by key takes %d keys, want exactly the %d of the issues it answers: at place %d it reads %q, and the page answers %q",
				label, len(read), len(answered), same, read[same:min(same+1, len(read))], answered[same:min(same+1, len(answered))])
		}
		return sentKeyStatement(t, label, answer.statements)
	}
	at := func(place uint32) string {
		return withToken(t, second, token, continuation.Token{ID: token.ID, Place: place, Expires: token.Expires})
	}
	secondPage := keyStatement(t, "the second page", second)
	lastPage := keyStatement(t, "the last page", at(2500))
	straddling := keyStatement(t, "the page at place 125", at(125))
	var chunkBytes int
	if err := database.Pool.QueryRow(ctx, `select max(pg_column_size(k.*)) from issue_continuation_keys k where continuation_id = $1::uuid`,
		token.ID.String()).Scan(&chunkBytes); err != nil {
		t.Fatalf("read the size of a chunk row: %v", err)
	}
	chunkBlocks := math.Ceil(float64(chunkBytes) / 8192)

	secondRead, lastRead := readKeyRows(t, database, secondPage), readKeyRows(t, database, lastPage)
	if failures := judgeKeyReads(secondRead, lastRead, chunkBlocks); len(failures) > 0 {
		t.Errorf("the later pages' key reads fail the bound:\n  %s", strings.Join(failures, "\n  "))
	}
	if read := readKeyRows(t, database, straddling); read.rows != 2 {
		t.Errorf("the page at place 125 with limit=250 reads %.0f key rows, want two", read.rows)
	}
	t.Logf("the second page reads %.0f key row and %.0f shared blocks, the last page %.0f and %.0f; a chunk row is %d bytes",
		secondRead.rows, secondRead.blocks, lastRead.rows, lastRead.blocks, chunkBytes)

	t.Run("negative control: a prefix read from chunk 0", func(t *testing.T) {
		prefix := func(statement apitest.SpeedStatement) apitest.SpeedStatement {
			arguments := slices.Clone(statement.Arguments)
			arguments[1] = 0
			return apitest.SpeedStatement{Sent: statement.Sent, Sql: statement.Sql, Arguments: arguments}
		}
		controlSecond, controlLast := readKeyRows(t, database, prefix(secondPage)), readKeyRows(t, database, prefix(lastPage))
		if controlSecond.rows != 2 || controlLast.rows != 11 {
			t.Errorf("the prefix read reads %.0f key rows on the second page and %.0f on the last, want 2 and 11", controlSecond.rows, controlLast.rows)
		}
		failures := judgeKeyReads(controlSecond, controlLast, chunkBlocks)
		if !slices.ContainsFunc(failures, func(failure string) bool { return strings.Contains(failure, "the last page reads 11 key rows") }) {
			t.Errorf("the check passes the prefix read, or fails it without naming its growth to 11 key rows: %q", failures)
		} else {
			t.Logf("the check fails the prefix read, as it must, which grows from %.0f key rows and %.0f blocks on the second page to %.0f and %.0f on the last:\n  %s",
				controlSecond.rows, controlSecond.blocks, controlLast.rows, controlLast.blocks, strings.Join(failures, "\n  "))
		}
	})
}

// TestTheNextLinkStandsBesideAnotherLinkValue serves both lists through the router's handler
// wrapped by one that adds Link: </api/v2/openapi.json>; rel="service-desc" first, as a layer of
// the server that links its own document would: a first page with continuation=true and a later
// page answer that value and their own rel="next" after it, and a refused later page and the last
// page answer the outer value alone.
func TestTheNextLinkStandsBesideAnotherLinkValue(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	const serviceDesc = `</api/v2/openapi.json>; rel="service-desc"`
	send := signedInAs(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Link", serviceDesc)
		handler.ServeHTTP(w, r)
	}), issuelistseed.Login(1))
	requireLinks := func(t *testing.T, label string, resp *httptest.ResponseRecorder, status int, next bool) {
		t.Helper()
		values := resp.Header().Values("Link")
		want := 1
		if next {
			want = 2
		}
		if resp.Code != status || len(values) != want || values[0] != serviceDesc || (next && !strings.Contains(values[1], `rel="next"`)) {
			t.Errorf("%s: status=%d Link %q, want %d with the outer value first and %d values in all", label, resp.Code, values, status, want)
		}
	}
	for _, path := range []string{"/api/v2/issues?project=" + corpus.LargestProject + "&", "/api/v2/projects/" + corpus.LargestProject + "/issues?"} {
		first := send(t, path+"limit=50&continuation=true")
		requireLinks(t, "the first page of "+path, first, http.StatusOK, true)
		target, token := apitest.NextTargetOf(t, first)
		later := send(t, target)
		requireLinks(t, "the second page of "+path, later, http.StatusOK, true)
		refused := send(t, withToken(t, target, token, continuation.Token{ID: uuid.New(), Place: token.Place, Expires: token.Expires}))
		requireLinks(t, "a refused later page of "+path, refused, http.StatusBadRequest, false)
		lastTarget, _ := apitest.NextTargetOf(t, later)
		last := send(t, lastTarget)
		requireLinks(t, "the last page of "+path, last, http.StatusOK, false)
		if page := apitest.DecodeV2IssueListPage(t, last); page.Total == nil || page.Offset+len(page.Items) != *page.Total {
			t.Errorf("the last page of %s answers %d items at offset %d of total %v, want the list's end", path, len(page.Items), page.Offset, page.Total)
		}
	}
}

// TestTheIssueListContinuationRefusesInTheSpecsOrder sends each request of the refusals' decision
// table, one subtest each, on both routes where a row applies, over issuelistseed.AccessTree: PA
// public, PB private, Member on PB's access list and Outsider not. Each refusal asserts its status
// and code, a body with no member of the list, no rel="next", and no write anywhere in the
// database (databaseFingerprint). The rows that answer 200 assert their own answers: row 4 the
// cursor page of changed_after and no change to either continuation table; row 16 a new
// continuation, its row, key rows and rel="next", beside the one that answered 410 (row 15's on
// GET /api/v2/issues, one whose stored expires_at passed on the project route); row 17 the same
// items, total, offset and Link as the same page without continuation=true, and no new row. The
// expired rows set no clock: row 7 re-encodes the token's own expiry into the past and sends it
// while its row is live, then moves the row's stored expires_at into the past by SQL, runs one
// maintenancePass, holds by SQL the row and its key rows gone, and sends the same token again; row
// 9 moves the stored expires_at alone and sends the token its first page answered, whose own
// expiry is still to come; row 10 re-encodes another expiry still to come, its row live. Rows 15,
// 16 and 18 run last, as row 15 takes Member off PB's access list. Row 13 also sends another
// owner's token at a place at and past its list's total and on another route, each 400
// PAGE_TOKEN_CALLER, since a row's owner is compared before its other fields. Row 14 also sends a
// sort the first page did not, and another filter at a place outside the list, which is 400
// PAGE_TOKEN_FILTERS too, since the filters are compared before the place.
func TestTheIssueListContinuationRefusesInTheSpecsOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Settle: apitest.PastTheRun})
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	member, owner, outsider := corpus.Member, corpus.Owner, corpus.Outsider
	issuesPath := "/api/v2/issues"
	pbPath := "/api/v2/projects/" + corpus.PrivateProject + "/issues"
	routes := []struct{ name, path string }{
		{"GET /api/v2/issues", issuesPath},
		{"GET /api/v2/projects/{key}/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"},
	}

	type continued struct {
		target string
		token  continuation.Token
		total  int
	}
	firstPage := func(t *testing.T, login, path, query string) continued {
		t.Helper()
		resp := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?"+query+"&continuation=true", nil, login)
		if resp.Code != http.StatusOK {
			t.Fatalf("the first page of %s?%s: status=%d body=%s", path, query, resp.Code, resp.Body.String())
		}
		page := apitest.DecodeV2IssueListPage(t, resp)
		target, token := apitest.NextTargetOf(t, resp)
		return continued{target: target, token: token, total: *page.Total}
	}
	if _, err := database.Pool.Exec(t.Context(), `update people set last_request_at = now()`); err != nil {
		t.Fatalf("stamp each reader's request, which a stale stamp's next request writes: %v", err)
	}
	refused := func(t *testing.T, row int, label, login, target string, status int, code apicode.Code) {
		t.Helper()
		label = fmt.Sprintf("row %d, %s", row, label)
		before := apitest.DatabaseFingerprint(t, database)
		resp := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
		requireListRefusal(t, label, resp, status, code)
		apitest.AssertUnchanged(t, label, before, apitest.DatabaseFingerprint(t, database))
		t.Logf("%s: GET %s as %s answered %d %s", label, target, login, resp.Code, apitest.ResponseCode(t, resp))
	}
	lists := map[string]continued{}
	for _, route := range routes {
		lists[route.path] = firstPage(t, member, route.path, "limit=40")
	}

	t.Run("row 1: the decoder's refusal of a malformed value comes first", func(t *testing.T) {
		for _, route := range routes {
			refused(t, 1, "offset=x beside page_token on "+route.name, member,
				route.path+"?offset=x&page_token="+lists[route.path].token.Encode(), http.StatusBadRequest, apicode.InvalidOffset)
			refused(t, 1, "offset=x beside continuation=true on "+route.name, member,
				route.path+"?continuation=true&offset=x", http.StatusBadRequest, apicode.InvalidOffset)
		}
		refused(t, 1, "offset=x beside page_token on a project the caller may not see", outsider,
			pbPath+"?offset=x&page_token="+lists[routes[1].path].token.Encode(), http.StatusBadRequest, apicode.InvalidOffset)
	})

	t.Run("row 2: the project route's 404 for a project the caller may not see", func(t *testing.T) {
		for _, query := range []struct{ label, query string }{
			{"with a token", "page_token=" + lists[routes[1].path].token.Encode()},
			{"with continuation=true", "continuation=true&limit=5"},
			{"with neither", "limit=5"},
		} {
			refused(t, 2, "a project the caller may not see "+query.label, outsider, pbPath+"?"+query.query, http.StatusNotFound, apicode.ProjectNotFound)
		}
	})

	t.Run("row 3: changed_after takes neither continuation nor page_token", func(t *testing.T) {
		for _, route := range routes {
			token := lists[route.path].token.Encode()
			for _, query := range []struct{ label, query string }{
				{"continuation=true", "changed_after=0&continuation=true"},
				{"page_token", "changed_after=0&page_token=" + token},
				{"page_token and offset", "changed_after=0&page_token=" + token + "&offset=0"},
			} {
				refused(t, 3, "changed_after with "+query.label+" on "+route.name, member, route.path+"?"+query.query, http.StatusBadRequest, apicode.InvalidQuery)
			}
		}
	})

	t.Run("row 4: changed_after with continuation=false reads its cursor page", func(t *testing.T) {
		read := apitest.UnderTheSharedWait(t, "a changed_after read beside continuation=false", handler)
		for _, route := range routes {
			before := continuationTablesDigest(t, database)
			target := route.path + "?changed_after=0&continuation=false&limit=5"
			resp := apitest.DispatchRequest(t, read, http.MethodGet, target, nil, member)
			page := decodeChangedAfterPage(t, resp)
			if len(page.Items) == 0 || page.Total != nil {
				t.Errorf("row 4 on %s: %d items, total %v, want a cursor page of items and total null", route.name, len(page.Items), page.Total)
			}
			if hasNextLink(resp) {
				if next, _, _ := strings.Cut(resp.Header().Get("Link"), ">"); strings.Contains(next, "page_token") || !strings.Contains(next, "changed_after=") {
					t.Errorf("row 4 on %s links %s, want its next cursor and no page_token", route.name, next)
				}
			}
			if after := continuationTablesDigest(t, database); after != before {
				t.Errorf("row 4 on %s changed the continuation tables from %s to %s", route.name, before, after)
			}
			t.Logf("row 4, changed_after with continuation=false on %s: GET %s as %s answered %d, a cursor page of %d items, changed_through %d, no row",
				route.name, target, member, resp.Code, len(page.Items), page.ChangedThrough)
		}
	})

	t.Run("row 5: offset beside page_token or continuation=true", func(t *testing.T) {
		for _, route := range routes {
			for _, query := range []struct{ label, query string }{
				{"offset=0 beside page_token", "offset=0&page_token=" + lists[route.path].token.Encode()},
				{"offset=5 beside continuation=true", "continuation=true&offset=5"},
				{"offset beside a token that does not decode", "offset=0&page_token=not-a-token"},
			} {
				refused(t, 5, query.label+" on "+route.name, member, route.path+"?"+query.query, http.StatusBadRequest, apicode.PageTokenOffset)
			}
		}
	})

	t.Run("row 6: a token that does not decode", func(t *testing.T) {
		valid := lists[issuesPath].token.Encode()
		raw, err := base64.RawURLEncoding.DecodeString(valid)
		if err != nil {
			t.Fatalf("decode %s: %v", valid, err)
		}
		versionTwo := slices.Clone(raw)
		versionTwo[0] = 2
		for _, route := range routes {
			for _, token := range []struct{ label, text string }{
				{"a token that is not base64url", strings.Repeat("*", len(valid))},
				{"a token of 28 bytes", base64.RawURLEncoding.EncodeToString(raw[:28])},
				{"a token whose version byte is 2", base64.RawURLEncoding.EncodeToString(versionTwo)},
			} {
				refused(t, 6, token.label+" on "+route.name, member, route.path+"?limit=40&page_token="+token.text, http.StatusBadRequest, apicode.PageTokenInvalid)
			}
		}
	})

	t.Run("row 7: a token whose own expiry has passed, its row live and then swept", func(t *testing.T) {
		for _, route := range routes {
			list := firstPage(t, member, route.path, "limit=40")
			forged := list.token
			forged.Expires = list.token.Expires.Add(-2 * continuation.Life)
			target := withToken(t, list.target, list.token, forged)
			refused(t, 7, "a past expiry re-encoded against its live row on "+route.name, member, target, http.StatusGone, apicode.PageTokenExpired)
			apitest.ExpireContinuation(t, database, list.token.ID)
			api.MaintenancePassForTest(ctx, database.Pool)
			var rows, keyRows int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from issue_continuations where id = $1::uuid),
				       (select count(*) from issue_continuation_keys where continuation_id = $1::uuid)`,
				list.token.ID.String()).Scan(&rows, &keyRows); err != nil {
				t.Fatalf("count the swept continuation's rows: %v", err)
			}
			if rows != 0 || keyRows != 0 {
				t.Fatalf("after one maintenance pass the expired continuation holds %d rows and %d key rows, want none", rows, keyRows)
			}
			t.Logf("row 7 on %s: one maintenance pass deleted the expired continuation's row and its key rows", route.name)
			refused(t, 7, "the same token once the sweep deleted its row on "+route.name, member, target, http.StatusGone, apicode.PageTokenExpired)
		}
	})

	t.Run("row 8: a live expiry and an id that names no row", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			ghost := continuation.Token{ID: uuid.New(), Place: list.token.Place, Expires: list.token.Expires}
			refused(t, 8, "an id that names no row on "+route.name, member, withToken(t, list.target, list.token, ghost), http.StatusBadRequest, apicode.PageTokenInvalid)
		}
	})

	t.Run("row 9: a row whose stored expires_at has passed", func(t *testing.T) {
		for _, route := range routes {
			list := firstPage(t, member, route.path, "limit=40")
			apitest.ExpireContinuation(t, database, list.token.ID)
			refused(t, 9, "the token its first page answered, its stored row expired, on "+route.name, member, list.target, http.StatusGone, apicode.PageTokenExpired)
		}
	})

	t.Run("row 10: a token whose expiry is not its row's", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			later := list.token
			later.Expires = list.token.Expires.Add(time.Minute)
			refused(t, 10, "another expiry still to come on "+route.name, member, withToken(t, list.target, list.token, later), http.StatusBadRequest, apicode.PageTokenInvalid)
		}
	})

	t.Run("row 11: another route's or another project path's token", func(t *testing.T) {
		issues, project := lists[routes[0].path].token.Encode(), lists[routes[1].path].token.Encode()
		refused(t, 11, "GET /api/v2/issues's token on the project route", member, routes[1].path+"?limit=40&page_token="+issues, http.StatusBadRequest, apicode.PageTokenInvalid)
		refused(t, 11, "the project route's token on GET /api/v2/issues", member, issuesPath+"?limit=40&page_token="+project, http.StatusBadRequest, apicode.PageTokenInvalid)
		refused(t, 11, "another project path's token", member, pbPath+"?limit=40&page_token="+project, http.StatusBadRequest, apicode.PageTokenInvalid)
	})

	t.Run("row 12: a place outside the list", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			for _, place := range []struct {
				label string
				place uint32
			}{{"place 0", 0}, {"a place equal to total", uint32(list.total)}, {"a place above total", uint32(list.total) + 1}} {
				at := list.token
				at.Place = place.place
				refused(t, 12, place.label+" on "+route.name, member, withToken(t, list.target, list.token, at), http.StatusBadRequest, apicode.PageTokenInvalid)
			}
		}
	})

	t.Run("row 13: another owner's token", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			refused(t, 13, "another owner's token on "+route.name, owner, list.target, http.StatusBadRequest, apicode.PageTokenCaller)
			refused(t, 13, "another owner's token with changed filters on "+route.name, owner, targetWith(t, list.target, "status", "todo"), http.StatusBadRequest, apicode.PageTokenCaller)
			for _, place := range []struct {
				label string
				place uint32
			}{{"a place equal to total", uint32(list.total)}, {"a place above total", uint32(list.total) + 1}} {
				at := list.token
				at.Place = place.place
				refused(t, 13, "another owner's token at "+place.label+" on "+route.name, owner, withToken(t, list.target, list.token, at), http.StatusBadRequest, apicode.PageTokenCaller)
			}
		}
		refused(t, 13, "another owner's token of GET /api/v2/issues on the project route", owner,
			routes[1].path+"?limit=40&page_token="+lists[routes[0].path].token.Encode(), http.StatusBadRequest, apicode.PageTokenCaller)
	})

	t.Run("row 14: another filter set", func(t *testing.T) {
		for _, route := range routes {
			list := firstPage(t, member, route.path, "status=done&status=todo&limit=5")
			token := list.token.Encode()
			for _, place := range []uint32{0, uint32(list.total), uint32(list.total) + 1} {
				at := list.token
				at.Place = place
				refused(t, 14, fmt.Sprintf("another filter value at place %d of %d on %s", place, list.total, route.name), member,
					route.path+"?status=done&status=backlog&limit=5&page_token="+at.Encode(), http.StatusBadRequest, apicode.PageTokenFilters)
			}
			for _, query := range []struct{ label, query string }{
				{"another filter value", "status=done&status=backlog"},
				{"moved alone added", "status=done&status=todo&moved=true"},
				{"a repeated key's values in another order", "status=todo&status=done"},
				{"sort=rank, where the first page sent none", "status=done&status=todo&sort=rank"},
				{"sort=status, where the first page sent none", "status=done&status=todo&sort=status"},
			} {
				refused(t, 14, query.label+" on "+route.name, member, route.path+"?"+query.query+"&limit=5&page_token="+token, http.StatusBadRequest, apicode.PageTokenFilters)
			}
		}
	})

	t.Run("a token's refusal comes before a filter's", func(t *testing.T) {
		named := make([]string, contracts.MaxIssuePageLimit+1)
		for i := range named {
			named[i] = fmt.Sprintf("key=PA-%d", i+1)
		}
		for _, route := range routes {
			list := firstPage(t, member, route.path, "limit=40")
			expired := list.token
			expired.Expires = list.token.Expires.Add(-2 * continuation.Life)
			for _, filter := range []struct {
				label, query string
				code         apicode.Code
			}{
				{"closed_from later than closed_to", "closed_from=2026-12-02T00:00:00Z&closed_to=2026-12-01T00:00:00Z", apicode.InvalidClosedWindow},
				{"updated_from later than updated_to", "updated_from=2026-12-02T00:00:00Z&updated_to=2026-12-01T00:00:00Z", apicode.InvalidQuery},
				{"q of 201 characters", "q=" + strings.Repeat("a", 201), apicode.InvalidQuery},
				{"a blank advances", "advances=%20", apicode.InvalidAdvances},
				{"one key too many", strings.Join(named, "&"), apicode.InvalidQuery},
			} {
				first := apitest.DispatchRequest(t, handler, http.MethodGet, route.path+"?"+filter.query, nil, member)
				if code := apitest.ResponseCode(t, first); first.Code != http.StatusBadRequest || code != filter.code.Name() {
					t.Errorf("control: %s on %s without a token answers %d %s, want 400 %s", filter.label, route.name, first.Code, code, filter.code.Name())
				}
				beside := route.path + "?limit=40&" + filter.query + "&page_token="
				refused(t, 7, filter.label+" beside an expired token on "+route.name, member, beside+expired.Encode(), http.StatusGone, apicode.PageTokenExpired)
				refused(t, 14, filter.label+" beside a live token on "+route.name, member, beside+list.token.Encode(), http.StatusBadRequest, apicode.PageTokenFilters)
			}
		}
	})

	t.Run("row 17: continuation=true beside a page_token reads as the same page without it", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			before := continuationTablesDigest(t, database)
			with := apitest.DispatchRequest(t, handler, http.MethodGet, list.target+"&continuation=true", nil, member)
			without := apitest.DispatchRequest(t, handler, http.MethodGet, list.target, nil, member)
			if with.Code != http.StatusOK || without.Code != http.StatusOK {
				t.Fatalf("row 17 on %s: status=%d (%s) and without continuation=true %d (%s), want both 200",
					route.name, with.Code, with.Body.String(), without.Code, without.Body.String())
			}
			withPage, withoutPage := apitest.DecodeV2IssueListPage(t, with), apitest.DecodeV2IssueListPage(t, without)
			if !slices.Equal(pageKeys(withPage), pageKeys(withoutPage)) || *withPage.Total != *withoutPage.Total || withPage.Offset != withoutPage.Offset ||
				!slices.Equal(with.Header().Values("Link"), without.Header().Values("Link")) {
				t.Errorf("row 17 on %s answers %v (total %d, offset %d, Link %q), want the same page without continuation=true: %v (total %d, offset %d, Link %q)",
					route.name, pageKeys(withPage), *withPage.Total, withPage.Offset, with.Header().Values("Link"),
					pageKeys(withoutPage), *withoutPage.Total, withoutPage.Offset, without.Header().Values("Link"))
			}
			if !hasNextLink(with) {
				t.Errorf("row 17 on %s carries no rel=\"next\" though its list goes on", route.name)
			}
			if after := continuationTablesDigest(t, database); after != before {
				t.Errorf("row 17 on %s changed the continuation tables", route.name)
			}
			t.Logf("row 17 on %s: GET %s&continuation=true as %s answered %d, the %d items at offset %d of %d and the Link of the same page without it, no new row",
				route.name, list.target, member, with.Code, len(withPage.Items), withPage.Offset, *withPage.Total)
		}
	})

	var lost continuation.Token
	var lostTarget string
	pbList := firstPage(t, member, pbPath, "limit=5")
	if !t.Run("row 15: the caller lost a project of the list", func(t *testing.T) {
		first := apitest.DispatchRequest(t, handler, http.MethodGet, issuesPath+"?limit=3&continuation=true", nil, member)
		if first.Code != http.StatusOK {
			t.Fatalf("the first page: status=%d body=%s", first.Code, first.Body.String())
		}
		secondTarget, token := apitest.NextTargetOf(t, first)
		second := apitest.DispatchRequest(t, handler, http.MethodGet, secondTarget, nil, member)
		if second.Code != http.StatusOK {
			t.Fatalf("the second page before the loss: status=%d body=%s", second.Code, second.Body.String())
		}
		thirdTarget, _ := apitest.NextTargetOf(t, second)
		kept := readStoredContinuation(t, database, token.ID)
		if !slices.Contains(kept.projects, corpus.PrivateProject) {
			t.Fatalf("the list keeps the projects %v, none of them %s", kept.projects, corpus.PrivateProject)
		}
		issues := apitest.LoadStoredIssues(t, database)
		keys := kept.keptKeys()
		elsewhere := -1
		for place := 6; place+3 <= len(keys) && elsewhere < 0; place++ {
			if !slices.ContainsFunc(keys[place:place+3], func(key string) bool { return issues[key].Project == corpus.PrivateProject }) {
				elsewhere = place
			}
		}
		if elsewhere < 0 {
			t.Fatalf("no unread page of three holds none of %s's issues", corpus.PrivateProject)
		}
		tag, err := database.Pool.Exec(ctx, `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`,
			corpus.PrivateProject, member)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("take %s off %s's access list: %v (%d rows)", member, corpus.PrivateProject, err, tag.RowsAffected())
		}
		lost, lostTarget = token, thirdTarget
		refused(t, 15, "the page the reader reads next", member, thirdTarget, http.StatusGone, apicode.PageTokenExpired)
		refused(t, 15, fmt.Sprintf("a page at place %d that holds none of %s's issues", elsewhere, corpus.PrivateProject), member,
			withToken(t, secondTarget, token, continuation.Token{ID: token.ID, Place: uint32(elsewhere), Expires: token.Expires}), http.StatusGone, apicode.PageTokenExpired)
		refused(t, 15, "a page already read", member, secondTarget, http.StatusGone, apicode.PageTokenExpired)
		refused(t, 15, "the same page read again later", member, thirdTarget, http.StatusGone, apicode.PageTokenExpired)
	}) {
		return
	}

	t.Run("row 16: after a 410 a new first page keeps a new continuation", func(t *testing.T) {
		for _, route := range routes {
			gone, goneTarget := lost, lostTarget
			if route.path != issuesPath {
				list := firstPage(t, member, route.path, "limit=3")
				apitest.ExpireContinuation(t, database, list.token.ID)
				requireListRefusal(t, "row 16's expired continuation on "+route.name,
					apitest.DispatchRequest(t, handler, http.MethodGet, list.target, nil, member), http.StatusGone, apicode.PageTokenExpired)
				gone, goneTarget = list.token, list.target
			}
			resp := apitest.DispatchRequest(t, handler, http.MethodGet, route.path+"?limit=3&continuation=true", nil, member)
			if resp.Code != http.StatusOK {
				t.Fatalf("the new first page on %s: status=%d body=%s", route.name, resp.Code, resp.Body.String())
			}
			_, token := apitest.NextTargetOf(t, resp)
			if token.ID == gone.ID {
				t.Fatalf("the new first page on %s names the continuation %s that answered 410", route.name, gone.ID)
			}
			kept := readStoredContinuation(t, database, token.ID)
			if len(kept.chunks) == 0 || slices.Contains(kept.projects, corpus.PrivateProject) {
				t.Errorf("the new continuation on %s holds %d key rows of the projects %v, want key rows of none of %s's issues",
					route.name, len(kept.chunks), kept.projects, corpus.PrivateProject)
			}
			var beside int
			if err := database.Pool.QueryRow(ctx, `select count(*) from issue_continuations where id = $1::uuid`, gone.ID.String()).Scan(&beside); err != nil || beside != 1 {
				t.Errorf("the continuation that answered 410 on %s holds %d rows (%v), want it still beside the new one", route.name, beside, err)
			}
			t.Logf("row 16 on %s: GET %s?limit=3&continuation=true as %s answered %d with a new continuation of %d keys in %d key rows and rel=\"next\", beside the one %s answered 410",
				route.name, route.path, member, resp.Code, kept.total, len(kept.chunks), goneTarget)
		}
	})

	t.Run("row 18: a project route's token after the caller lost that project", func(t *testing.T) {
		refused(t, 18, "the project route's token for the project the caller lost", member, pbList.target, http.StatusNotFound, apicode.ProjectNotFound)
	})
}

// TestAContinuationBelongsToItsKeyOwner reads continuations of GET /api/v2/projects/PS/issues over
// issuelistseed.Scale(120) as callers of each kind, the row's owner being the caller's key owner
// (requestKeyLogin, as the spec binds it): one person by a cookie and by a personal token reads one
// continuation, either way round; two persons answer each other's tokens 400 PAGE_TOKEN_CALLER; two
// services, two broker tokens naming no person, answer 400 PAGE_TOKEN_CALLER where one service reads
// its own; and two callers of the shared agent token, from two addresses, read one continuation,
// since neither names an owner and both are agent-token.
func TestAContinuationBelongsToItsKeyOwner(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	corpus, err := issuelistseed.Seed(t.Context(), rig.Database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	first := "/api/v2/projects/" + corpus.LargestProject + "/issues?limit=10&continuation=true"
	person, other := issuelistseed.Login(1), issuelistseed.Login(2)
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "continuation reader"}, person)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's personal token: status=%d body=%s", person, minted.Code, minted.Body.String())
	}
	personal := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	fleet, readerService := testserver.NewBrokerCaller(t), testserver.NewBrokerCaller(t)
	const fleetToken, readerToken = "a-fleet-token-reading-a-continued-list", "a-reader-token-reading-a-continued-list"
	rig.Broker.Says(fleetToken, apitest.ServiceOnlyToken(fleet.Jkt))
	rig.Broker.Says(readerToken, apitest.ReadOnlyToken(readerService.Jkt))
	byCookie := signedInAs(rig.Handler, person)
	byPersonalToken := bearing(rig.Handler, personal, "192.0.2.10:40000", "continuation-test/personal-token")
	byOtherPerson := signedInAs(rig.Handler, other)
	byFleet := presentingBrokerToken(rig, fleet, fleetToken)
	byReaderService := presentingBrokerToken(rig, readerService, readerToken)
	bySharedFirst := bearing(rig.Handler, "agent-token", "192.0.2.21:40001", "continuation-test/first-caller")
	bySharedSecond := bearing(rig.Handler, "agent-token", "192.0.2.22:40002", "continuation-test/second-caller")

	begin := func(t *testing.T, send pageSender, owner string) string {
		t.Helper()
		resp := send(t, first)
		if resp.Code != http.StatusOK {
			t.Fatalf("the first page: status=%d body=%s", resp.Code, resp.Body.String())
		}
		target, token := apitest.NextTargetOf(t, resp)
		if stored := readStoredContinuation(t, rig.Database, token.ID); stored.owner != owner {
			t.Errorf("the continuation's owner is %q, want %q", stored.owner, owner)
		}
		return target
	}
	reads := func(t *testing.T, label string, send pageSender, target string) {
		t.Helper()
		resp := send(t, target)
		if resp.Code != http.StatusOK {
			t.Errorf("%s: status=%d body=%s, want the second page", label, resp.Code, resp.Body.String())
			return
		}
		if page := apitest.DecodeV2IssueListPage(t, resp); page.Offset != 10 || len(page.Items) != 10 {
			t.Errorf("%s answers %d items at offset %d, want the 10 at offset 10", label, len(page.Items), page.Offset)
		}
	}

	t.Run("one person by a cookie and by a personal token reads one continuation", func(t *testing.T) {
		reads(t, "the personal token after the cookie", byPersonalToken, begin(t, byCookie, person))
		reads(t, "the cookie after the personal token", byCookie, begin(t, byPersonalToken, person))
	})
	t.Run("two persons answer PAGE_TOKEN_CALLER", func(t *testing.T) {
		requireListRefusal(t, "another person", byOtherPerson(t, begin(t, byCookie, person)), http.StatusBadRequest, apicode.PageTokenCaller)
		requireListRefusal(t, "the first person", byCookie(t, begin(t, byOtherPerson, other)), http.StatusBadRequest, apicode.PageTokenCaller)
	})
	t.Run("two services answer PAGE_TOKEN_CALLER", func(t *testing.T) {
		target := begin(t, byFleet, core.ServiceLoginPrefixForTest+apitest.BrokerTestService)
		reads(t, "the same service", byFleet, target)
		requireListRefusal(t, "another service", byReaderService(t, target), http.StatusBadRequest, apicode.PageTokenCaller)
	})
	t.Run("two callers of the shared agent token read one continuation", func(t *testing.T) {
		reads(t, "the second caller", bySharedSecond, begin(t, bySharedFirst, api.RequestKeyAgentTokenForTest))
	})
}

// TestAContinuedFirstPageCommitsOnlyItsContinuationAsynchronously holds the transaction of a
// first page with continuation=true, whose synchronous_commit it turns off
// (transactionSettingsText), to writing nothing a crash may not lose: a caller by a cookie, by a
// personal token, whose first use the request records in agent_tokens.last_used_at, and by a
// broker token under DPoP, whose proof the request records in dpop_proofs, each reads the first
// page of GET /api/v2/projects/{key}/issues?continuation=true. The caller's own write comes
// before the transaction's BEGIN, and between its BEGIN and its COMMIT the first statement turns
// synchronous_commit off and every write is an insert into issue_continuations or
// issue_continuation_keys (requireOneRead). Its negative control writes agent_tokens on the
// page's own connection just before the key statement, inside the transaction, and requires
// requireOneRead to fail naming that write.
func TestAContinuedFirstPageCommitsOnlyItsContinuationAsynchronously(t *testing.T) {
	t.Parallel()
	trace := &continuationTrace{SpeedTrace: &testserver.SpeedTrace{Settings: true}}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: clocktest.Held(), Tracer: trace})
	corpus, err := issuelistseed.Seed(t.Context(), rig.Database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	first := "/api/v2/projects/" + corpus.LargestProject + "/issues?limit=10&continuation=true"
	person := issuelistseed.Login(1)
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "continuation reader"}, person)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's personal token: status=%d body=%s", person, minted.Code, minted.Body.String())
	}
	personal := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	reader := testserver.NewBrokerCaller(t)
	const readerToken = "a-reader-token-reading-a-continued-list-asynchronously"
	rig.Broker.Says(readerToken, apitest.ReadOnlyToken(reader.Jkt))
	if known := rig.Serve(reader.Presenting(t, http.MethodGet, "/api/v1/whoami", readerToken, nil)); known.Code != http.StatusOK {
		t.Fatalf("record the session's first use, a transaction of its own: status=%d body=%s", known.Code, known.Body.String())
	}
	texts := apitest.BuiltV2IssueListTexts(rig.Served)
	want := append(aroundKeyStatement(texts, "plain_project_index_continued"), texts["key_paged"])

	byPersonalToken := httptest.NewRequest(http.MethodGet, first, nil)
	byPersonalToken.Header.Set("Authorization", "Bearer "+personal)
	for _, caller := range []struct {
		name, callerWrite string
		request           *http.Request
	}{
		{"a cookie", "", apitest.NewDispatchRequest(t, http.MethodGet, first, nil, person)},
		{"a personal token", "update agent_tokens", byPersonalToken},
		{"a broker token under DPoP", "insert dpop_proofs", reader.Presenting(t, http.MethodGet, first, readerToken, nil)},
	} {
		t.Run(caller.name, func(t *testing.T) {
			trace.Take()
			resp := rig.Serve(caller.request.WithContext(context.WithValue(caller.request.Context(), apitest.CountedRead{}, true)))
			statements, _ := trace.Take()
			if resp.Code != http.StatusOK || !hasNextLink(resp) {
				t.Fatalf("the first page: status=%d next=%v body=%s, want 200 with rel=\"next\"", resp.Code, hasNextLink(resp), resp.Body.String())
			}
			requireOneRead(t, caller.name, statements, want, false)
			if caller.callerWrite == "" {
				return
			}
			begin := slices.IndexFunc(statements, func(s apitest.SpeedStatement) bool { return isBeginStatement(s.Sent) })
			wrote := slices.IndexFunc(statements, func(s apitest.SpeedStatement) bool {
				writes, _ := apitest.DriveWritesOf(s.Sent)
				return slices.Contains(writes, caller.callerWrite)
			})
			if wrote < 0 || wrote > begin {
				t.Errorf("the request's %s is statement %d, want one before the transaction's BEGIN at %d:\n%s", caller.callerWrite, wrote, begin, abbreviatedAll(listStatements(statements)))
			}
		})
	}

	t.Run("negative control: a write of agent_tokens inside the transaction fails the check", func(t *testing.T) {
		keyText := texts["plain_project_index_continued"]
		ran := false
		trace.setHook(func(hookCtx context.Context, connection *pgx.Conn, sql string, _ []any) {
			if sql != keyText {
				return
			}
			trace.setHook(nil)
			if _, err := connection.Exec(hookCtx, `update agent_tokens set last_used_at = now()`); err != nil {
				t.Errorf("control: write agent_tokens inside the first page's transaction: %v", err)
				return
			}
			ran = true
		})
		trace.Take()
		request := apitest.NewDispatchRequest(t, http.MethodGet, first, nil, person)
		resp := rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		trace.setHook(nil)
		statements, _ := trace.Take()
		if !ran {
			t.Fatalf("the control's hook wrote nothing before the key statement")
		}
		if resp.Code != http.StatusOK || !hasNextLink(resp) {
			t.Fatalf("the control's first page: status=%d next=%v body=%s, want 200 with rel=\"next\"", resp.Code, hasNextLink(resp), resp.Body.String())
		}
		failures := &collectedFailures{TB: t}
		requireOneRead(failures, "the control", statements, want, false)
		if !slices.ContainsFunc(failures.failures, func(failure string) bool { return strings.Contains(failure, "writes update agent_tokens") }) {
			t.Errorf("requireOneRead passed a first page whose transaction wrote agent_tokens, or failed without naming the write: %q", failures.failures)
		} else {
			t.Logf("the check fails the control, as it must:\n  %s", strings.Join(failures.failures, "\n  "))
		}
	})
}

// TestAContinuedFirstPageKeepsItsTransactionSettingsInsideItsTransaction holds the settings a
// first page with continuation=true sets for its own transaction (transactionSettingsText) to that
// transaction, on a database whose own defaults differ from them: synchronous_commit on, and
// plan_cache_mode force_generic_plan, so a connection that sets neither runs generic plans. For
// each setting, the page's read by key, inside its transaction, runs under the page's value, and
// the pooled connection that ran the transaction reads the database's value again once the page
// has answered (requireRestored). A setting made for the whole session would stay on that
// connection for every later statement of the server, and fails the read: each setting's negative
// control sets the page's value for the session on the page's own connection, inside its
// transaction, and requires requireRestored to fail naming the setting.
func TestAContinuedFirstPageKeepsItsTransactionSettingsInsideItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `do $$ begin
		execute format('alter database %I set synchronous_commit = on', current_database());
		execute format('alter database %I set plan_cache_mode = force_generic_plan', current_database());
	end $$`); err != nil {
		t.Fatalf("set the database's transaction defaults: %v", err)
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &apitest.FakeRoster{}))
	pool := api.ServerDepsForTest(rig.served).Store.Pool
	byKey := apitest.BuiltV2IssueListTexts(rig.served)["key_paged"]
	first := "/api/v2/projects/" + corpus.LargestProject + "/issues?limit=10&continuation=true"
	for _, row := range []struct {
		name, baseline, during string
	}{
		{"synchronous_commit", "on", "off"},
		{"plan_cache_mode", "force_generic_plan", "force_custom_plan"},
	} {
		t.Run(row.name, func(t *testing.T) {
			readSetting := func(query func(context.Context, string, ...any) pgx.Row) (string, error) {
				var value string
				err := query(ctx, `select current_setting($1)`, row.name).Scan(&value)
				return value, err
			}
			if got, err := readSetting(pool.QueryRow); err != nil || got != row.baseline {
				t.Fatalf("before the page, %s=%q (%v), want %q", row.name, got, err, row.baseline)
			}
			serve := func(t *testing.T, leak bool) uint32 {
				t.Helper()
				var served atomic.Uint32
				rig.trace.setHook(func(_ context.Context, connection *pgx.Conn, sql string, _ []any) {
					if sql != byKey {
						return
					}
					served.Store(connection.PgConn().PID())
					if got, err := readSetting(connection.QueryRow); err != nil || got != row.during {
						t.Errorf("inside the first page, %s=%q (%v), want %q", row.name, got, err, row.during)
					}
					if leak {
						if _, err := connection.Exec(ctx, `select set_config($1, $2, false)`, row.name, row.during); err != nil {
							t.Errorf("set the control's session value: %v", err)
						}
					}
				})
				resp := rig.serve(t, issuelistseed.Login(1), first)
				rig.trace.setHook(nil)
				if resp.Code != http.StatusOK || !hasNextLink(resp) {
					t.Fatalf("the first page: status=%d next=%v body=%s", resp.Code, hasNextLink(resp), resp.Body.String())
				}
				if served.Load() == 0 {
					t.Fatal("the first page never read its items on the transaction's connection")
				}
				return served.Load()
			}
			requireRestored := func(t testing.TB, pid uint32) {
				t.Helper()
				idle := pool.AcquireAllIdle(ctx)
				defer func() {
					for _, connection := range idle {
						connection.Release()
					}
				}()
				for _, connection := range idle {
					if connection.Conn().PgConn().PID() != pid {
						continue
					}
					if got, err := readSetting(connection.QueryRow); err != nil {
						t.Errorf("read %s after the page on backend %d: %v", row.name, pid, err)
					} else if got != row.baseline {
						t.Errorf("%s=%q after the page on backend %d, want %q: the setting outlived its transaction", row.name, got, pid, row.baseline)
					}
					if _, err := connection.Exec(ctx, `select set_config($1, $2, false)`, row.name, row.baseline); err != nil {
						t.Errorf("restore the control's session value: %v", err)
					}
					return
				}
				t.Errorf("backend %d is not idle in the request's pool", pid)
			}
			requireRestored(t, serve(t, false))
			t.Run("a session setting leaks into the next request", func(t *testing.T) {
				pid := serve(t, true)
				failures := &collectedFailures{TB: t}
				requireRestored(failures, pid)
				if !slices.ContainsFunc(failures.failures, func(failure string) bool {
					return strings.Contains(failure, row.name+"=") && strings.Contains(failure, "outlived its transaction")
				}) {
					t.Errorf("the scope check accepted the leaked setting or reported another failure: %v", failures.failures)
				}
			})
		})
	}
}

type keyPlanSettings struct {
	seqScan        string
	bitmapScan     string
	sort           string
	workMem        string
	randomPageCost string
}

type observedPlanSettings struct {
	sql      string
	settings keyPlanSettings
}

func readKeyPlanSettings(t testing.TB, ctx context.Context, connection *pgx.Conn) keyPlanSettings {
	t.Helper()
	var got keyPlanSettings
	if err := connection.QueryRow(ctx, `select current_setting('enable_seqscan'), current_setting('enable_bitmapscan'), current_setting('enable_sort'), current_setting('work_mem'), current_setting('random_page_cost')`).Scan(
		&got.seqScan, &got.bitmapScan, &got.sort, &got.workMem, &got.randomPageCost,
	); err != nil {
		t.Fatalf("read planner settings: %v", err)
	}
	return got
}

func requirePlanPins(t testing.TB, label string, observed []observedPlanSettings, sent []apitest.SpeedStatement, keyText, set, restore string, baseline keyPlanSettings) {
	t.Helper()
	texts := make([]string, len(sent))
	for i, statement := range sent {
		texts[i] = statement.Sent
	}
	want := []string{transactionSettingsText}
	if set != "" {
		want = append(want, set)
	}
	want = append(want, keyText)
	if restore != "" {
		want = append(want, restore)
	}
	key := slices.Index(texts, keyText)
	from := key - slices.Index(want, keyText)
	if key < 0 || from < 0 || from+len(want) > len(texts) || !slices.Equal(texts[from:from+len(want)], want) {
		t.Errorf("%s: sent\n%s\nwant, in this order,\n%s", label, abbreviatedAll(texts), abbreviatedAll(want))
	} else {
		for index, text := range texts {
			if (index < from || index >= from+len(want)) && strings.Contains(text, "set_config") {
				t.Errorf("%s: statement %d sent a settings statement outside the key statement's (%s)", label, index, abbreviatedStatement(text))
			}
		}
	}
	for index, entry := range observed {
		if entry.settings != baseline {
			t.Errorf("%s: statement %d (%s) ran with settings %+v, want baseline %+v", label, index, abbreviatedStatement(entry.sql), entry.settings, baseline)
		}
	}
}

// TestAPlainContinuedFirstPagePinsItsKeyStatementAlone holds the settings of a first page with
// continuation=true to the form of its key statement: the index form, on both routes, and a union
// that keeps every issue, which reads as no filter, send the plan pins and their restore around
// the key statement; any other list of the plain set, filtered by a time window, open=true or
// route_status, sends the planner's settings (work_mem and random_page_cost) and their restore; an
// ancestor= first page sends neither. Each sends them in the batch that opens with the
// asynchronous commit, and every statement of the request, its read by key among them, runs with
// the values the connection held before the transaction (requirePlanPins). Its negative control
// runs a scratch hook that turns enable_seqscan off right before readPageSummaries and requires
// requirePlanPins to fail naming that statement.
func TestAPlainContinuedFirstPagePinsItsKeyStatementAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &apitest.FakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where closed_at is null`, "role:"+continuationLiveRole); err != nil {
		t.Fatalf("route the open issues: %v", err)
	}
	roster.Set("ses_continuation_live", continuationLiveRole)
	rig := newContinuationRig(t, database, listenerURL)
	texts := apitest.BuiltV2IssueListTexts(rig.served)
	byKeyText := texts["key_paged"]
	reader := corpus.Member

	observe := func(t *testing.T, target string, extraHook func(connection *pgx.Conn, sql string)) ([]observedPlanSettings, []apitest.SpeedStatement, keyPlanSettings) {
		t.Helper()
		var observed []observedPlanSettings
		var baseline keyPlanSettings
		haveBaseline := false
		rig.trace.setHook(func(_ context.Context, connection *pgx.Conn, sql string, _ []any) {
			if extraHook != nil {
				extraHook(connection, sql)
			}
			settings := readKeyPlanSettings(t, ctx, connection)
			if !haveBaseline {
				baseline = settings
				haveBaseline = true
			}
			observed = append(observed, observedPlanSettings{sql: sql, settings: settings})
		})
		defer rig.trace.setHook(nil)
		answer := rig.get(t, reader, target)
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, answer.resp.Code, answer.resp.Body.String())
		}
		if !haveBaseline {
			t.Fatalf("GET %s: trace hook observed no statements", target)
		}
		return observed, answer.statements, baseline
	}

	const window = "&updated_from=2000-01-01T00:00:00Z"
	pins := [2]string{core.KeyStatementSettingsSetForTest(&core.IssueKeyStatementPinsForTest), core.KeyStatementSettingsRestoreForTest(&core.IssueKeyStatementPinsForTest)}
	planner := [2]string{core.KeyStatementSettingsSetForTest(&core.IssueKeyStatementPlannerForTest), core.KeyStatementSettingsRestoreForTest(&core.IssueKeyStatementPlannerForTest)}
	project := "/api/v2/projects/" + corpus.PublicProject + "/issues"
	for _, row := range []struct {
		name, target, keyName string
		settings              [2]string
	}{
		{"plain index on /api/v2/issues", "/api/v2/issues?continuation=true&limit=5", "plain_index_continued", pins},
		{"plain index on project route", project + "?continuation=true&limit=5", "plain_project_index_continued", pins},
		{"advances=none&advances=any reads as no filter", "/api/v2/issues?continuation=true&limit=5&advances=none&advances=any", "plain_index_continued", pins},
		{"every priority level with none reads as no filter", project + "?continuation=true&limit=5&priority=0&priority=1&priority=2&priority=3&priority=none", "plain_project_index_continued", pins},
		{"a time window takes the planner's settings", "/api/v2/issues?continuation=true&limit=5" + window, "plain_continued", planner},
		{"a time window under route_status takes the planner's settings", "/api/v2/issues?continuation=true&limit=5&route_status=" + model.RouteLive + window, "plain_routes_continued", planner},
		{"open=true takes the planner's settings", "/api/v2/issues?continuation=true&limit=5&open=true", "plain_continued", planner},
		{"plain routes on /api/v2/issues take the planner's settings", "/api/v2/issues?continuation=true&limit=5&route_status=" + model.RouteLive, "plain_routes_continued", planner},
		{"plain routes on project route take the planner's settings", project + "?continuation=true&limit=5&route_status=" + model.RouteLive, "plain_project_routes_continued", planner},
		{"ancestor key statement takes neither", "/api/v2/issues?continuation=true&limit=5&ancestor=" + corpus.Root, "ancestor_continued", [2]string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			keyText, ok := texts[row.keyName]
			if !ok {
				t.Fatalf("builder wrote no key statement %q", row.keyName)
			}
			observed, sent, baseline := observe(t, row.target, nil)
			if baseline != (keyPlanSettings{seqScan: "on", bitmapScan: "on", sort: "on", workMem: "4MB", randomPageCost: "4"}) {
				t.Fatalf("connection baseline settings %+v, want the defaults", baseline)
			}
			requirePlanPins(t, row.name, observed, sent, keyText, row.settings[0], row.settings[1], baseline)
		})
	}

	t.Run("negative control: a hook that keeps enable_seqscan off for readPageSummaries fails the check", func(t *testing.T) {
		keyText, ok := texts["plain_index_continued"]
		if !ok {
			t.Fatalf("builder wrote no key statement plain_index_continued")
		}
		observed, sent, baseline := observe(t, "/api/v2/issues?continuation=true&limit=5", func(connection *pgx.Conn, sql string) {
			if sql != byKeyText {
				return
			}
			if _, err := connection.Exec(ctx, `select set_config('enable_seqscan', 'off', true)`); err != nil {
				t.Errorf("control set_config: %v", err)
			}
		})
		failures := &collectedFailures{TB: t}
		requirePlanPins(failures, "the control", observed, sent, keyText, pins[0], pins[1], baseline)
		named := slices.ContainsFunc(failures.failures, func(failure string) bool {
			return strings.Contains(failure, abbreviatedStatement(byKeyText))
		})
		if !named {
			t.Errorf("requirePlanPins passed a request whose readPageSummaries ran with enable_seqscan=off, or failed without naming the statement: %q", failures.failures)
		} else {
			t.Logf("the check fails the control, as it must:\n  %s", strings.Join(failures.failures, "\n  "))
		}
	})
}

func requireSettingsPutBack(t testing.TB, ctx context.Context, connection *pgx.Conn, label, set, restore string, session, want keyPlanSettings) {
	t.Helper()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin: %v", label, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, set); err != nil {
		t.Fatalf("%s: set: %v", label, err)
	}
	if got := readKeyPlanSettings(t, ctx, connection); got != want {
		t.Errorf("%s: after the set the settings are %+v, want %+v", label, got, want)
	}
	if _, err := tx.Exec(ctx, restore); err != nil {
		t.Fatalf("%s: restore: %v", label, err)
	}
	if got := readKeyPlanSettings(t, ctx, connection); got != session {
		t.Errorf("%s: after the restore the settings are %+v, want the session's %+v", label, got, session)
	}
}

// TestTheKeyStatementSettingsPutBackTheirEarlierValues runs the set and the restore of each of the
// key statement's settings (keyStatementSettings), the plan pins and the planner's settings, in a
// transaction on a connection whose session holds values other than the defaults (enable_seqscan
// off, work_mem 5MB and random_page_cost 2): after the set the key statement's settings hold, and
// after the restore, which takes the earlier values from the placeholder settings the set wrote,
// every setting holds the session's value again. Its negative control restores with a statement
// that sets nothing and requires the check to fail.
func TestTheKeyStatementSettingsPutBackTheirEarlierValues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, `set enable_seqscan = off; set work_mem = '5MB'; set random_page_cost = 2`); err != nil {
		t.Fatalf("set the session's values: %v", err)
	}
	defer func() {
		_, _ = connection.Exec(context.WithoutCancel(ctx), `reset enable_seqscan; reset work_mem; reset random_page_cost`)
	}()
	session := keyPlanSettings{seqScan: "off", bitmapScan: "on", sort: "on", workMem: "5MB", randomPageCost: "2"}
	pinned := keyPlanSettings{seqScan: "off", bitmapScan: "off", sort: "off", workMem: "5MB", randomPageCost: "2"}
	planner := keyPlanSettings{seqScan: "off", bitmapScan: "on", sort: "on", workMem: core.IssueKeyStatementWorkMemForTest, randomPageCost: core.IssueKeyStatementRandomPageCostForTest}
	requireSettingsPutBack(t, ctx, connection.Conn(), "the plan pins", core.KeyStatementSettingsSetForTest(&core.IssueKeyStatementPinsForTest), core.KeyStatementSettingsRestoreForTest(&core.IssueKeyStatementPinsForTest), session, pinned)
	requireSettingsPutBack(t, ctx, connection.Conn(), "the planner's settings", core.KeyStatementSettingsSetForTest(&core.IssueKeyStatementPlannerForTest), core.KeyStatementSettingsRestoreForTest(&core.IssueKeyStatementPlannerForTest), session, planner)

	failures := &collectedFailures{TB: t}
	requireSettingsPutBack(failures, ctx, connection.Conn(), "the control", core.KeyStatementSettingsSetForTest(&core.IssueKeyStatementPinsForTest), `select 1`, session, pinned)
	if len(failures.failures) == 0 {
		t.Errorf("requireSettingsPutBack passed a restore that sets nothing")
	}
}

func requireContinuedIndexPlan(t testing.TB, label string, plan json.RawMessage, wantIndex string) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	reads := 0
	for index, node := range nodes {
		if node.Relation == issuesTable {
			reads++
			if node.Type != "Index Only Scan" || node.Index != wantIndex {
				t.Errorf("%s: plan runs %s on issues, want Index Only Scan of %s\n%s", label, node, wantIndex, explaintest.Outline(t, plan))
			}
		}
		if node.Type == "Sort" {
			sortsIssues := false
			for _, sub := range explaintest.Subtree(nodes, index) {
				if nodes[sub].Relation == issuesTable {
					sortsIssues = true
					break
				}
			}
			if sortsIssues {
				t.Errorf("%s: plan runs a Sort node over issues (%s), want no sort over issues\n%s", label, node, explaintest.Outline(t, plan))
			}
		}
	}
	if reads != 1 {
		t.Errorf("%s: plan reads issues %d times, want one Index Only Scan of %s\n%s", label, reads, wantIndex, explaintest.Outline(t, plan))
	}
}

// TestTheContinuedIndexKeyStatementReadsThroughTheListOrderIndex explains the index form of the
// first page's key statement as a first page runs it: with its values, in a transaction with the
// page's own settings (issueContinuationTransactionStatement, which plans each statement for its
// values) and the three plan pins (issueKeyStatementPins). On both project shapes it reads issues
// once, by an Index Only Scan of issues_list_order (every project) or issues_project_list_order (one
// project) with no Sort node over issues, and across every project in sort=rank and sort=-rank by
// one of issues_rank_list_order, forward or backward. Its negative control explains the lean plain
// form (plain_continued, which names columns no index holds) without the pins and verifies that the
// planner picks a Seq Scan on issues (failing requireContinuedIndexPlan).
func TestTheContinuedIndexKeyStatementReadsThroughTheListOrderIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus := newContinuationCorpus(t, database)
	for _, stmt := range []string{`vacuum (analyze) issues`, `vacuum issues`} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	viewer := model.Viewer{
		Person: corpus.Member,
		Open:   true,
		Sees:   []string{corpus.PublicProject, corpus.PrivateProject},
	}
	viewerArg := access.VisibilityArgument(viewer)

	for _, row := range []struct {
		name, keyName, wantIndex, route, path string
		projects                              []string
	}{
		{
			name: "every project", keyName: "plain_index_continued", wantIndex: "issues_list_order",
			route: "GET /api/v2/issues", path: "", projects: []string{},
		},
		{
			name: "one project", keyName: "plain_project_index_continued", wantIndex: "issues_project_list_order",
			route: "GET /api/v2/projects/{key}/issues", path: corpus.PublicProject, projects: []string{corpus.PublicProject},
		},
		{
			name: "every project by rank", keyName: "plain_index_continued_rank", wantIndex: "issues_rank_list_order",
			route: "GET /api/v2/issues", path: "", projects: []string{},
		},
		{
			name: "every project by rank descending", keyName: "plain_index_continued_rank_desc", wantIndex: "issues_rank_list_order",
			route: "GET /api/v2/issues", path: "", projects: []string{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			text, ok := apitest.BuiltV2IssueListTexts(&api.ServerForTest{Server: &core.Server{}})[row.keyName]
			if !ok {
				t.Fatalf("builder wrote no key statement %q", row.keyName)
			}
			kept := core.NewIssueContinuationRowForTest(uuid.New(), model.CanonicalLogin(corpus.Member), row.route, row.path, strings.Repeat("0", 64), viewer.Sees)
			args := append([]any{row.projects, []string{}, viewerArg, 40}, core.IssueContinuationRowArgumentsForTest(kept)...)
			plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, text, []string{core.IssueContinuationTransactionStatementForTest, core.KeyStatementSettingsSetForTest(&core.IssueKeyStatementPinsForTest)}, args...)
			t.Logf("%s (%s, under the page's settings and pins):\n%s", row.name, row.keyName, explaintest.Outline(t, plan))
			requireContinuedIndexPlan(t, row.name, plan, row.wantIndex)
		})
	}

	t.Run("negative control: lean plain form without pins", func(t *testing.T) {
		text, ok := apitest.BuiltV2IssueListTexts(&api.ServerForTest{Server: &core.Server{}})["plain_continued"]
		if !ok {
			t.Fatalf("builder wrote no key statement plain_continued")
		}
		rig := newContinuationRig(t, database, newFakeListenerServer(t, &apitest.FakeRoster{}))
		answer := rig.get(t, corpus.Member, "/api/v2/issues?continuation=true&limit=40&open=true")
		at := slices.IndexFunc(answer.statements, func(s apitest.SpeedStatement) bool { return s.Sent == text })
		if at < 0 {
			t.Fatalf("a first page with open=true sent no plain_continued: status=%d", answer.resp.Code)
		}
		args := slices.Clone(answer.statements[at].Arguments)
		args[len(args)-core.IssueContinuationRowArgumentCountForTest] = uuid.NewString()
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, text, []string{core.IssueContinuationTransactionStatementForTest}, args...)
		t.Logf("negative control (plain_continued, under the page's settings without pins):\n%s", explaintest.Outline(t, plan))
		if !explaintest.SeqScansRelation(t, plan, issuesTable) {
			t.Errorf("negative control: plain_continued without pins did not Seq Scan issues:\n%s", explaintest.Outline(t, plan))
		}
		failures := &collectedFailures{TB: t}
		requireContinuedIndexPlan(failures, "negative control", plan, "issues_list_order")
		if len(failures.failures) == 0 {
			t.Errorf("requireContinuedIndexPlan passed the unpinned lean plain form")
		} else {
			t.Logf("the check fails the negative control, as it must:\n  %s", strings.Join(failures.failures, "\n  "))
		}
	})
}

// Every page of a continued list, and a changed_after page that links its next cursor, answers
// each item's display tree under `Dispatch-Trees: 1`, and none without it, as a plain page does.
func TestEveryContinuedPageCarriesItsItemsTreesUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewComponentTreeServer(t)
	for _, reason := range []string{"Hiring, **not** code.", "Process *alone*: see dispatch://CORE-1.", "A **third** reason."} {
		apitest.CreateComponentIssue(t, handler, "Process work", nil, map[string]any{"mode": "none", "reason": reason})
	}
	first := "/api/v2/issues?continuation=true&limit=1"
	later, _ := apitest.NextTargetOf(t, apitest.TreesRequest(t, handler, first, false))
	for _, test := range []struct{ name, target string }{
		{"the first page with continuation=true", first},
		{"the later page its Link names", later},
		{"a changed_after page", "/api/v2/issues?changed_after=0&limit=1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			apitest.RequireDisplayTree(t, handler, test.target, "items.0.components.reason", "items.0.components_reason_tree")
		})
	}
}

func TestEachPageOfAContinuedIssueListCarriesItsBillingOwners(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := createRoutedIssues(t, handler, "LEG", 5)
	apitest.SeedPeople(t, database, "assigned@example.test", "default@example.test")
	apitest.PutDefaultAssignee(t, handler, "LEG", "default@example.test")
	owners := map[string]string{}
	for index, key := range keys {
		var assignee any
		owners[key] = `"default@example.test"`
		if index%2 == 0 {
			assignee, owners[key] = "assigned@example.test", `"assigned@example.test"`
		}
		apitest.WantStatus(t, "assign "+key, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"assignee": assignee}, "alice"), http.StatusOK)
	}
	alice := signedInAs(handler, "alice")
	ownersOf := func(walk continuedWalk) map[string]string {
		read := map[string]string{}
		for _, resp := range walk.responses {
			var page struct {
				Items []struct {
					Key   string          `json:"key"`
					Owner json.RawMessage `json:"billing_owner_email"`
				} `json:"items"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil {
				t.Fatalf("decode a page: %v (%s)", err, resp.Body.String())
			}
			for _, item := range page.Items {
				read[item.Key] = string(item.Owner)
			}
		}
		return read
	}
	for _, list := range continuedStepsLists {
		first := apitest.WithQuery(list, "limit=2&continuation=true&include=billing_owner_email")
		walk := walkContinuedList(t, alice, first, nil)
		if walked := walk.keys(); !slices.Equal(slices.Sorted(slices.Values(walked)), slices.Sorted(slices.Values(keys))) {
			t.Errorf("%s walks the issues %v, want each of %v once", first, walked, keys)
		}
		if read := ownersOf(walk); len(walk.responses) != 3 || !maps.Equal(read, owners) {
			t.Errorf("%s answers %d pages with the billing owners %v, want 3 pages with %v", first, len(walk.responses), read, owners)
		}
		bare := apitest.WithQuery(list, "limit=2&continuation=true")
		bareWalk := walkContinuedList(t, alice, bare, nil)
		if walked := bareWalk.keys(); !slices.Equal(slices.Sorted(slices.Values(walked)), slices.Sorted(slices.Values(keys))) {
			t.Errorf("%s walks the issues %v, want each of %v once", bare, walked, keys)
		}
		for key, owner := range ownersOf(bareWalk) {
			if owner != "" {
				t.Errorf("%s gives %s the billing owner %s, want no member", bare, key, owner)
			}
		}
		later, _ := apitest.NextTargetOf(t, alice(t, first))
		dropped := strings.Replace(later, "include=billing_owner_email&", "", 1)
		requireListRefusal(t, dropped, alice(t, dropped), http.StatusBadRequest, apicode.PageTokenFilters)
	}
	for _, list := range []string{"/api/v2/projects/LEG/issues", "/api/v2/issues?project=LEG", "/api/v2/issues?project=LEG&route_status=unknown"} {
		target := apitest.WithQuery(list, "limit=2&changed_after=0&include=billing_owner_email")
		var walk continuedWalk
		for range len(keys) {
			resp := alice(t, target)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s answers %d %s, want 200", target, resp.Code, resp.Body.String())
			}
			walk.responses = append(walk.responses, resp)
			if !hasNextLink(resp) {
				break
			}
			links := resp.Header().Values("Link")
			target = apitest.LinkTarget(links[slices.IndexFunc(links, func(link string) bool { return strings.Contains(link, `rel="next"`) })])
		}
		if read := ownersOf(walk); len(walk.responses) < 2 || !maps.Equal(read, owners) {
			t.Errorf("%s and the pages behind its links answer %d pages with the billing owners %v, want 2 or more with %v", list, len(walk.responses), read, owners)
		}
	}
}

func TestALaterPageOfAProjectMadePrivateGivesItsReaderNoBillingOwner(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedPeople(t, rig.Database, "assigned@example.test")
	for range 3 {
		rig.Issue(t, apitest.PrivateTestProject, "Billed issue", map[string]any{"assignee": "assigned@example.test"})
	}
	ownersOf := func(target string, resp *httptest.ResponseRecorder) []string {
		apitest.RequireTaken(t, target, resp, http.StatusOK)
		var owners []string
		for _, item := range apitest.DecodeBody[core.PageForTest[struct {
			Owner json.RawMessage `json:"billing_owner_email"`
		}]](t, resp).Items {
			owners = append(owners, string(item.Owner))
		}
		return owners
	}
	read := func(target string) *httptest.ResponseRecorder { return rig.AsPerson(t, http.MethodGet, target, nil) }
	var later []string
	for _, list := range []string{"/api/v2/projects/" + apitest.PrivateTestProject + "/issues", "/api/v2/issues?project=" + apitest.PrivateTestProject} {
		first := apitest.WithQuery(list, "limit=1&continuation=true&include=billing_owner_email")
		resp := read(first)
		if owners := ownersOf(first, resp); !slices.Equal(owners, []string{`"assigned@example.test"`}) {
			t.Fatalf("control: %s of the public project gives the billing owners %v, want the assignee", first, owners)
		}
		next, _ := apitest.NextTargetOf(t, resp)
		later = append(later, next)
	}
	rig.MakePrivate(t)
	for _, target := range later {
		for pages := 2; target != ""; pages++ {
			resp := read(target)
			if owners := ownersOf(target, resp); !slices.Equal(owners, []string{"null"}) {
				t.Errorf("page %d, %s, of the project made private gives its member the billing owners %v, want null", pages, target, owners)
			}
			if !hasNextLink(resp) {
				if pages != 3 {
					t.Errorf("%s is page %d and the last, want 3 pages", target, pages)
				}
				break
			}
			target, _ = apitest.NextTargetOf(t, resp)
		}
	}
}

func TestAPageWhoseBillingOwnersCannotBeReadLinksNoNextPage(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	createRoutedIssues(t, handler, "LEG", 5)
	alice := signedInAs(handler, "alice")
	var bare, included []string
	for _, list := range continuedStepsLists {
		first := apitest.WithQuery(list, "limit=2&continuation=true")
		later, _ := apitest.NextTargetOf(t, alice(t, first))
		firstOwners := first + "&include=billing_owner_email"
		laterOwners, _ := apitest.NextTargetOf(t, alice(t, firstOwners))
		bare, included = append(bare, first, later), append(included, firstOwners, laterOwners)
	}
	for _, list := range []string{"/api/v2/projects/LEG/issues", "/api/v2/issues?project=LEG", "/api/v2/issues?project=LEG&route_status=unknown"} {
		changed := apitest.WithQuery(list, "limit=2&changed_after=0")
		bare, included = append(bare, changed), append(included, changed+"&include=billing_owner_email")
	}
	if _, err := database.Pool.Exec(t.Context(), `alter table projects rename column default_assignee to default_assignee_away`); err != nil {
		t.Fatal(err)
	}
	for _, target := range bare {
		if resp := alice(t, target); resp.Code != http.StatusOK || !hasNextLink(resp) {
			t.Errorf(`control: %s, without include=billing_owner_email, answers %d %s, want 200 with a rel="next"`, target, resp.Code, resp.Body.String())
		}
	}
	for _, target := range included {
		resp := alice(t, target)
		if resp.Code != http.StatusInternalServerError {
			t.Errorf("%s answers %d %s where its billing owners cannot be read, want 500", target, resp.Code, resp.Body.String())
		}
		requireNoNextLink(t, target, resp)
	}
}
