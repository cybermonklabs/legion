//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type diagSent struct {
	ctx  context.Context
	pid  uint32
	sql  string
	args []any
	tag  string
	err  string
}

type diagTracer struct {
	mu   sync.Mutex
	sent []*diagSent
}

type diagKey struct{}

func (d *diagTracer) add(ctx context.Context, conn *pgx.Conn, sql string, args []any) *diagSent {
	s := &diagSent{ctx: context.WithoutCancel(ctx), sql: sql, args: slices.Clone(args)}
	if conn != nil && conn.PgConn() != nil {
		s.pid = conn.PgConn().PID()
	}
	d.mu.Lock()
	d.sent = append(d.sent, s)
	d.mu.Unlock()
	return s
}

func (d *diagTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, diagKey{}, d.add(ctx, conn, data.SQL, data.Args))
}

func (d *diagTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if s, ok := ctx.Value(diagKey{}).(*diagSent); ok {
		d.mu.Lock()
		s.tag = data.CommandTag.String()
		if data.Err != nil {
			s.err = data.Err.Error()
		}
		d.mu.Unlock()
	}
}

func (d *diagTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (d *diagTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	s := d.add(ctx, conn, data.SQL, data.Args)
	d.mu.Lock()
	s.tag = data.CommandTag.String()
	if data.Err != nil {
		s.err = data.Err.Error()
	}
	d.mu.Unlock()
}

func (d *diagTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (d *diagTracer) mark() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sent)
}

func (d *diagTracer) since(from, to int) []*diagSent {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent[from:to])
}

type diagRows struct {
	rows []string
	tag  string
	err  string
}

func diagCell(cell []byte) string {
	if cell == nil {
		return "NULL"
	}
	return string(cell)
}

func diagRun(ctx context.Context, conn *pgx.Conn, sql string, args []any) diagRows {
	if len(args) == 0 {
		results, err := conn.PgConn().Exec(ctx, sql).ReadAll()
		var out diagRows
		for _, result := range results {
			for _, row := range result.Rows {
				cells := make([]string, len(row))
				for i, cell := range row {
					cells[i] = diagCell(cell)
				}
				out.rows = append(out.rows, strings.Join(cells, "|"))
			}
			out.tag = result.CommandTag.String()
			if result.Err != nil {
				out.err = result.Err.Error()
			}
		}
		if err != nil {
			out.err = err.Error()
		}
		return out
	}
	out := diagQuery(ctx, conn, sql, append([]any{pgx.QueryResultFormats{pgx.TextFormatCode}}, args...))
	if strings.Contains(out.err, "could not determine data type") {
		out = diagQuery(ctx, conn, sql, append([]any{pgx.QueryExecModeExec}, args...))
	}
	return out
}

func diagQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) diagRows {
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return diagRows{err: err.Error()}
	}
	defer rows.Close()
	var out diagRows
	for rows.Next() {
		raw := rows.RawValues()
		cells := make([]string, len(raw))
		for i, cell := range raw {
			cells[i] = diagCell(cell)
		}
		out.rows = append(out.rows, strings.Join(cells, "|"))
		if len(out.rows) > 5000 {
			break
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		out.err = err.Error()
	}
	out.tag = rows.CommandTag().String()
	return out
}

func diagIdent(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func diagCTEs(sql string) (string, []string, bool) {
	i, n := 0, len(sql)
	skip := func() {
		for i < n {
			switch {
			case sql[i] == ' ' || sql[i] == '\t' || sql[i] == '\n' || sql[i] == '\r':
				i++
			case strings.HasPrefix(sql[i:], "--"):
				for i < n && sql[i] != '\n' {
					i++
				}
			case strings.HasPrefix(sql[i:], "/*"):
				end := strings.Index(sql[i+2:], "*/")
				if end < 0 {
					i = n
				} else {
					i += end + 4
				}
			default:
				return
			}
		}
	}
	word := func() string {
		start := i
		for i < n && diagIdent(sql[i]) {
			i++
		}
		return strings.ToLower(sql[start:i])
	}
	parens := func() bool {
		depth := 0
		for i < n {
			c := sql[i]
			switch {
			case c == '\'':
				i++
				for i < n {
					if sql[i] == '\'' {
						if i+1 < n && sql[i+1] == '\'' {
							i += 2
							continue
						}
						break
					}
					i++
				}
			case c == '"':
				i++
				for i < n && sql[i] != '"' {
					i++
				}
			case c == '-' && strings.HasPrefix(sql[i:], "--"):
				for i < n && sql[i] != '\n' {
					i++
				}
				continue
			case c == '/' && strings.HasPrefix(sql[i:], "/*"):
				end := strings.Index(sql[i+2:], "*/")
				if end < 0 {
					return false
				}
				i += end + 4
				continue
			case c == '$' && i+1 < n && (sql[i+1] == '$' || (sql[i+1] >= 'a' && sql[i+1] <= 'z') || sql[i+1] == '_'):
				end := strings.IndexByte(sql[i+1:], '$')
				if end < 0 {
					return false
				}
				tag := sql[i : i+end+2]
				closing := strings.Index(sql[i+len(tag):], tag)
				if closing < 0 {
					return false
				}
				i += len(tag) + closing + len(tag)
				continue
			case c == '(':
				depth++
			case c == ')':
				depth--
				if depth == 0 {
					i++
					return true
				}
			}
			i++
		}
		return false
	}
	skip()
	if word() != "with" {
		return "", nil, false
	}
	skip()
	save := i
	if word() != "recursive" {
		i = save
	}
	var names []string
	for {
		skip()
		name := word()
		if name == "" {
			return "", nil, false
		}
		skip()
		if i < n && sql[i] == '(' {
			if !parens() {
				return "", nil, false
			}
			skip()
		}
		if word() != "as" {
			return "", nil, false
		}
		skip()
		save = i
		switch word() {
		case "not":
			skip()
			word()
			skip()
		case "materialized":
			skip()
		default:
			i = save
		}
		if i >= n || sql[i] != '(' {
			return "", nil, false
		}
		if !parens() {
			return "", nil, false
		}
		names = append(names, name)
		end := i
		skip()
		if i < n && sql[i] == ',' {
			i++
			continue
		}
		return sql[:end], names, true
	}
}

type diagReplayed struct {
	sent  *diagSent
	rows  diagRows
	ctes  []string
	probe map[string]diagRows
	role  string
}

func diagHead(sql string, size int) string {
	flat := strings.Join(strings.Fields(sql), " ")
	if len(flat) > size {
		return flat[:size]
	}
	return flat
}

func diagSkipped(sql string) bool {
	head := strings.ToLower(strings.TrimSpace(sql))
	for _, prefix := range []string{"insert", "update", "delete", "notify", "listen", "copy", "lock"} {
		if strings.HasPrefix(head, prefix) {
			return true
		}
	}
	return false
}

func diagReplay(t *testing.T, pool *pgxpool.Pool, sent []*diagSent) []*diagReplayed {
	t.Helper()
	var order []uint32
	groups := map[uint32][]*diagSent{}
	for _, s := range sent {
		if _, ok := groups[s.pid]; !ok {
			order = append(order, s.pid)
		}
		groups[s.pid] = append(groups[s.pid], s)
	}
	var out []*diagReplayed
	for _, pid := range order {
		group := groups[pid]
		ctx := group[0].ctx
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Logf("DIAG replay: acquire: %v", err)
			continue
		}
		for _, s := range group {
			if diagSkipped(s.sql) {
				continue
			}
			replayed := &diagReplayed{sent: s, rows: diagGuarded(ctx, conn.Conn(), s.sql, s.args)}
			if prefix, names, ok := diagCTEs(s.sql); ok && len(s.sql) > 1500 && replayed.rows.err == "" {
				replayed.ctes, replayed.probe = names, map[string]diagRows{}
				for _, name := range names {
					replayed.probe[name] = diagGuarded(ctx, conn.Conn(), prefix+"\nselect * from "+name, s.args)
				}
				role := diagGuarded(ctx, conn.Conn(), "select current_user::text || ' ' || current_setting('row_security') || ' ' || coalesce(current_setting('dispatch.viewer_sees', true), '-') || ' ' || coalesce(current_setting('hnsw.ef_search', true), '-') || ' ' || coalesce(current_setting('hnsw.iterative_scan', true), '-')", nil)
				replayed.role = strings.Join(role.rows, ";") + role.err
			}
			out = append(out, replayed)
			if conn.Conn().PgConn().TxStatus() == 'E' {
				_, _ = conn.Conn().PgConn().Exec(ctx, "rollback").ReadAll()
			}
		}
		if conn.Conn().PgConn().TxStatus() != 'I' {
			_, _ = conn.Conn().PgConn().Exec(ctx, "rollback").ReadAll()
		}
		conn.Release()
	}
	return out
}

func diagGuarded(ctx context.Context, conn *pgx.Conn, sql string, args []any) diagRows {
	if conn.PgConn().TxStatus() != 'T' {
		return diagRun(ctx, conn, sql, args)
	}
	if _, err := conn.PgConn().Exec(ctx, "savepoint diag_guard").ReadAll(); err != nil {
		return diagRun(ctx, conn, sql, args)
	}
	out := diagRun(ctx, conn, sql, args)
	switch conn.PgConn().TxStatus() {
	case 'E':
		_, _ = conn.PgConn().Exec(ctx, "rollback to savepoint diag_guard").ReadAll()
	case 'T':
		_, _ = conn.PgConn().Exec(ctx, "release savepoint diag_guard").ReadAll()
	}
	return out
}

func diagDiff(a, b []string) (onlyA, onlyB []string) {
	count := map[string]int{}
	for _, row := range a {
		count[row]++
	}
	for _, row := range b {
		count[row]--
	}
	for _, row := range a {
		if count[row] > 0 {
			onlyA = append(onlyA, row)
			count[row]--
		}
	}
	for row, left := range count {
		for ; left < 0; left++ {
			onlyB = append(onlyB, row)
		}
	}
	slices.Sort(onlyB)
	return onlyA, onlyB
}

func diagPrintRows(label string, rows []string) {
	for index, row := range rows {
		if index == 30 {
			fmt.Printf("DIAG-ROW\t%s\t... %d more\n", label, len(rows)-30)
			return
		}
		if len(row) > 700 {
			row = row[:700] + "..."
		}
		fmt.Printf("DIAG-ROW\t%s\t%s\n", label, row)
	}
}

func diagCompare(world string, request, owner []*diagReplayed) {
	seen := map[string]int{}
	ownerBy := map[string][]*diagReplayed{}
	for _, r := range owner {
		ownerBy[r.sent.sql] = append(ownerBy[r.sent.sql], r)
	}
	used := map[*diagReplayed]bool{}
	for index, r := range request {
		k := seen[r.sent.sql]
		seen[r.sent.sql]++
		head := diagHead(r.sent.sql, 160)
		if k >= len(ownerBy[r.sent.sql]) {
			fmt.Printf("DIAG-ONLY\t%s\trequest\t#%d\tpid=%d\tlen=%d\tlive=%q/%q\treplay=%s/%q rows=%d\t%s\n", world, index, r.sent.pid, len(r.sent.sql), r.sent.tag, r.sent.err, r.rows.tag, r.rows.err, len(r.rows.rows), head)
			continue
		}
		o := ownerBy[r.sent.sql][k]
		used[o] = true
		onlyR, onlyO := diagDiff(r.rows.rows, o.rows.rows)
		same := len(onlyR) == 0 && len(onlyO) == 0 && r.rows.err == o.rows.err
		if r.sent.tag != o.sent.tag || r.sent.err != o.sent.err || !same {
			fmt.Printf("DIAG-PAIR\t%s\t#%d\tsame_replay=%v\tlive request=%q/%q owner=%q/%q\treplay request=%d/%q owner=%d/%q\t%s\n", world, index, same, r.sent.tag, r.sent.err, o.sent.tag, o.sent.err, len(r.rows.rows), r.rows.err, len(o.rows.rows), o.rows.err, head)
			if !same {
				fmt.Printf("DIAG-ARGS\t%s\t#%d\trequest=%.1500v\n", world, index, r.sent.args)
				fmt.Printf("DIAG-ARGS\t%s\t#%d\towner=%.1500v\n", world, index, o.sent.args)
				diagPrintRows(world+" only-request", onlyR)
				diagPrintRows(world+" only-owner", onlyO)
			}
		}
		if r.probe != nil && o.probe != nil {
			fmt.Printf("DIAG-ROLE\t%s\t#%d\trequest=%s\towner=%s\n", world, index, r.role, o.role)
			var differing []string
			for _, name := range r.ctes {
				pr, po := r.probe[name], o.probe[name]
				a, b := diagDiff(pr.rows, po.rows)
				if len(a) != 0 || len(b) != 0 || pr.err != po.err {
					differing = append(differing, fmt.Sprintf("%s(%d/%d %q/%q)", name, len(pr.rows), len(po.rows), pr.err, po.err))
				}
			}
			fmt.Printf("DIAG-CTES\t%s\t#%d\tctes=%d\tdiffering=%v\t%s\n", world, index, len(r.ctes), differing, head)
			shown := 0
			for _, name := range r.ctes {
				pr, po := r.probe[name], o.probe[name]
				a, b := diagDiff(pr.rows, po.rows)
				if (len(a) != 0 || len(b) != 0) && shown < 10 {
					shown++
					fmt.Printf("DIAG-CTE\t%s\t#%d\t%s\trequest=%d owner=%d\n", world, index, name, len(pr.rows), len(po.rows))
					diagPrintRows(world+" "+name+" only-request", a)
					diagPrintRows(world+" "+name+" only-owner", b)
				}
			}
		}
	}
	for index, o := range owner {
		if !used[o] {
			fmt.Printf("DIAG-ONLY\t%s\towner\t#%d\tpid=%d\tlen=%d\tlive=%q/%q\treplay=%s/%q rows=%d\t%s\n", world, index, o.sent.pid, len(o.sent.sql), o.sent.tag, o.sent.err, o.rows.tag, o.rows.err, len(o.rows.rows), diagHead(o.sent.sql, 160))
		}
	}
}

func diagPrintLive(world, side string, sent []*diagSent) {
	for index, s := range sent {
		fmt.Printf("DIAG-LIVE\t%s\t%s\t#%d\tpid=%d\tlen=%d\targs=%d\ttag=%q\terr=%q\t%s\n", world, side, index, s.pid, len(s.sql), len(s.args), s.tag, s.err, diagHead(s.sql, 140))
	}
}

// TestScratchWhyOpenOneRanksFirst (scratch, never merged): in fresh worlds, alice's meaning search for the fixture's word,
// beside the request pool and on the tables' owner's pool, many times in each state; for the first search whose two answers
// differ, every statement of both sides is replayed on its own pool in its own order, and the rows of each statement and of
// each of its top-level common table expressions are compared between the sides.
func TestScratchWhyOpenOneRanksFirst(t *testing.T) {
	for world := range 4 {
		t.Run(fmt.Sprint(world), func(t *testing.T) {
			t.Parallel()
			diagWorld(t, fmt.Sprintf("w%d", world))
		})
	}
	t.Errorf("DIAG done: this scratch test fails on purpose, so that its log comes back")
}

func diagWorld(t *testing.T, world string) {
	requestTrace, ownerTrace := &diagTracer{}, &diagTracer{}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	var requests *store.Store
	open := func(t testing.TB, database *store.Store) *store.Store {
		traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = requestTrace })
		requests = storetest.RequestAsReleased(t, traced)
		return requests
	}
	f := testserver.SeedProjectAccessRegistered(t, true, apitest.SearchTestOptions{}, testserver.BesideRequests(t, roles.Load, open, api.RegisterForTest))
	deps := *api.ServerDepsForTest(f.Served)
	owner := f.Served.Deps
	ownerStore := storetest.Reopened(t, owner.Store, func(config *pgxpool.Config) { config.ConnConfig.Tracer = ownerTrace })
	owner.Store, owner.Requests = ownerStore, ownerStore
	direct := testserver.DirectServer(owner)
	(*api.ServerSearchBoundForTest(direct)) = apitest.PastTheRun
	byRule := testserver.RoutesUnderViewer(t, f.Served, direct, searchRouteNames...)
	plain := f.Served.Deps
	plain.Requests = plain.Store
	directPlain := testserver.DirectServer(plain)
	(*api.ServerSearchBoundForTest(directPlain)) = apitest.PastTheRun
	byRulePlain := testserver.RoutesUnderViewer(t, f.Served, directPlain, searchRouteNames...)
	raw := func(s *store.Store) *pgxpool.Pool {
		config := s.Pool.Config().Copy()
		config.ConnConfig.Tracer = nil
		config.MaxConns = 4
		pool, err := pgxpool.NewWithConfig(context.Background(), config)
		if err != nil {
			t.Fatalf("open a replay pool: %v", err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	requestRaw, ownerRaw := raw(requests), raw(ownerStore)
	target := "/api/v1/search?q=" + apitest.ProjectAccessWord
	ask := func(on http.Handler) apitest.ProjectAccessAnswer {
		response := httptest.NewRecorder()
		on.ServeHTTP(response, f.Request(t, http.MethodGet, target, "alice", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %.400s", target, response.Code, response.Body.String())
		}
		return testserver.SearchAnswerOf(t, target, response)
	}
	replayed := false
	state := func(name string, rounds int) {
		differ := 0
		for round := range rounds {
			r0 := requestTrace.mark()
			got := ask(f.Handler)
			r1 := requestTrace.mark()
			o0 := ownerTrace.mark()
			want := ask(byRule)
			o1 := ownerTrace.mark()
			plainAnswer := ask(byRulePlain)
			same := slices.Equal(got.Hits, want.Hits) && slices.Equal(got.Ranks, want.Ranks)
			samePlain := slices.Equal(plainAnswer.Hits, want.Hits) && slices.Equal(plainAnswer.Ranks, want.Ranks)
			fmt.Printf("DIAG-ROUND\t%s\t%s\t%d\tsame=%v\tplain_same_as_traced_owner=%v\trequest_statements=%d\towner_statements=%d\tgot=%v\n", world, name, round, same, samePlain, r1-r0, o1-o0, got.Hits)
			if same {
				continue
			}
			differ++
			if replayed {
				continue
			}
			replayed = true
			fmt.Printf("DIAG-GOT\t%s\t%s\t%d\t%+v\n", world, name, round, got)
			fmt.Printf("DIAG-WANT\t%s\t%s\t%d\t%+v\n", world, name, round, want)
			request, ownerSide := requestTrace.since(r0, r1), ownerTrace.since(o0, o1)
			diagPrintLive(world, "request", request)
			diagPrintLive(world, "owner", ownerSide)
			diagCompare(world+" "+name, diagReplay(t, requestRaw, request), diagReplay(t, ownerRaw, ownerSide))
		}
		fmt.Printf("DIAG-STATE\t%s\t%s\tdiffer=%d of %d\n", world, name, differ, rounds)
	}
	state("nobody limited", 2)
	testserver.SeedMember(t, f.Database, deps, searchRoutesRestricted, "restricted", "OPEN")
	state("a member limited", 6)
	storetest.TurnRowSecurityOn(t, f.Database)
	state("row security on", 3)
}
