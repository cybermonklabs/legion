package pgtrace_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryaudit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgtrace"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// TestUntracedCallsSendWhenConnIsNil verifies Untraced still runs send and propagates its error
// when no pgx.Conn is provided (no tracer to notify).
func TestUntracedCallsSendWhenConnIsNil(t *testing.T) {
	t.Parallel()
	called := false
	wantErr := errors.New("boom")
	err := pgtrace.Untraced(context.Background(), nil, "-- ping", func(context.Context) error {
		called = true
		return wantErr
	})
	if !called {
		t.Fatal("Untraced did not call send")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("Untraced error = %v, want %v", err, wantErr)
	}
}

func TestUntracedConnectPropagatesASendFailureWithoutATracer(t *testing.T) {
	t.Parallel()
	want := errors.New("the setup failed")
	calls := 0
	err := pgtrace.UntracedConnect(context.Background(), "select 1", func(context.Context) error {
		calls++
		return want
	})
	if !errors.Is(err, want) || calls != 1 {
		t.Fatalf("setup returned %v after %d sends, want the original error after one send", err, calls)
	}
}

var pgConnSendingMethods = map[string]bool{
	"Exec":          true,
	"ExecParams":    true,
	"ExecPrepared":  true,
	"ExecBatch":     true,
	"CopyFrom":      true,
	"CopyTo":        true,
	"Prepare":       true,
	"SyncConn":      true,
	"StartPipeline": true,
	"Ping":          true,
	"Deallocate":    true,
	"DeallocateAll": true,
}

type untracedSendSite struct {
	file   string
	method string
	traced bool
}

// TestEveryUntracedSendIsTimed inventories every non-test file under packages/envoy/internal and
// packages/envoy/cmd/dispatch for calls to pgx methods that send outside QueryTracer (Ping,
// DeallocateAll, Deallocate, and every sending method on PgConn()). Each site of a package the
// Dispatch server links must go through pgtrace.Untraced and be covered by a row of
// TestTheUntracedStatementsAreTimed; only packages the server does not link are exempt.
func TestEveryUntracedSendIsTimed(t *testing.T) {
	t.Parallel()
	envoyRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve packages/envoy root: %v", err)
	}

	coveredTraced := map[string]string{
		"internal/pgmigrate/lock.go":                       "DeallocateAll",
		"internal/dispatch/store/store.go":                 "Ping",
		"internal/pglisten/listener.go":                    "Ping",
		"internal/dispatch/store/statement_timeout.go":     "Exec",
		"internal/dispatch/deliveryaudit/deliveryaudit.go": "ExecParams",
	}

	exemptPrefixes := []string{
		"internal/explaintest/",
		"internal/dispatch/store/storetest/",
		"internal/cipher/api/",
		"internal/cipher/store/",
	}
	isExempt := func(rel string) bool {
		for _, prefix := range exemptPrefixes {
			if strings.HasPrefix(rel, prefix) {
				return true
			}
		}
		return false
	}

	var found []untracedSendSite
	fset := token.NewFileSet()
	for _, dir := range []string{"internal", "cmd/dispatch"} {
		root := filepath.Join(envoyRoot, dir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			if !importsPgx(file) {
				return nil
			}
			rel, err := filepath.Rel(envoyRoot, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			found = append(found, findUntracedSends(file, rel)...)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}

	seenCovered := map[string]bool{}
	for _, site := range found {
		if isExempt(site.file) {
			continue
		}
		wantMethod, ok := coveredTraced[site.file]
		if !ok || wantMethod != site.method {
			t.Errorf("%s: untraced pgx send %s is not listed in TestEveryUntracedSendIsTimed / TestTheUntracedStatementsAreTimed", site.file, site.method)
			continue
		}
		if !site.traced {
			t.Errorf("%s: pgx send %s does not go through pgtrace.Untraced", site.file, site.method)
			continue
		}
		seenCovered[site.file] = true
	}

	for _, file := range slices.Sorted(func(yield func(string) bool) {
		for k := range coveredTraced {
			if !yield(k) {
				return
			}
		}
	}) {
		if !seenCovered[file] {
			t.Errorf("expected untraced send %s (%s) was not found in source", file, coveredTraced[file])
		}
	}
}

func importsPgx(file *ast.File) bool {
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		if path == "github.com/jackc/pgx/v5" || strings.HasPrefix(path, "github.com/jackc/pgx/v5/") {
			return true
		}
	}
	return false
}

func findUntracedSends(file *ast.File, rel string) []untracedSendSite {
	var sites []untracedSendSite

	pgConnIdents := map[*ast.Object]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Type.Params == nil {
			return true
		}
		for _, field := range fn.Type.Params.List {
			if isPgConnType(field.Type) {
				for _, name := range field.Names {
					if name.Obj != nil {
						pgConnIdents[name.Obj] = true
					}
				}
			}
		}
		return true
	})

	tracedNodes := map[ast.Node]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Untraced" && sel.Sel.Name != "UntracedConnect") {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "pgtrace" {
			return true
		}
		sendIndex := 3
		if sel.Sel.Name == "UntracedConnect" {
			sendIndex = 2
		}
		if len(call.Args) != sendIndex+1 {
			return true
		}
		sendArg := call.Args[sendIndex]
		switch arg := sendArg.(type) {
		case *ast.SelectorExpr:
			if arg.Sel.Name == "Ping" || arg.Sel.Name == "DeallocateAll" || arg.Sel.Name == "Deallocate" {
				tracedNodes[arg] = true
				sites = append(sites, untracedSendSite{file: rel, method: arg.Sel.Name, traced: true})
			}
		case *ast.FuncLit:
			ast.Inspect(arg.Body, func(inner ast.Node) bool {
				innerCall, ok := inner.(*ast.CallExpr)
				if !ok {
					return true
				}
				innerSel, ok := innerCall.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if isUntracedCall(innerCall, innerSel, pgConnIdents) {
					tracedNodes[innerCall] = true
					sites = append(sites, untracedSendSite{file: rel, method: innerSel.Sel.Name, traced: true})
				}
				return true
			})
		}
		return true
	})

	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || tracedNodes[call] {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if isUntracedCall(call, sel, pgConnIdents) {
			sites = append(sites, untracedSendSite{file: rel, method: sel.Sel.Name, traced: false})
		}
		return true
	})

	return sites
}

func isUntracedCall(call *ast.CallExpr, sel *ast.SelectorExpr, pgConnIdents map[*ast.Object]bool) bool {
	name := sel.Sel.Name
	switch name {
	case "Ping":
		return len(call.Args) == 1
	case "DeallocateAll":
		return len(call.Args) == 1
	case "Deallocate":
		return len(call.Args) == 2
	}
	if !pgConnSendingMethods[name] {
		return false
	}
	if innerCall, ok := sel.X.(*ast.CallExpr); ok {
		if innerSel, ok := innerCall.Fun.(*ast.SelectorExpr); ok && innerSel.Sel.Name == "PgConn" {
			return true
		}
	}
	if id, ok := sel.X.(*ast.Ident); ok && id.Obj != nil && pgConnIdents[id.Obj] {
		return true
	}
	return false
}

func isPgConnType(expr ast.Expr) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "pgconn" && sel.Sel.Name == "PgConn"
}

type statementKey struct {
	module    string
	statement string
}

func statementCounts(t *testing.T, registry *metrics.Registry) map[statementKey]int64 {
	t.Helper()
	counts := map[statementKey]int64{}
	prefix := store.StatementDurationMetric + "_count{"
	for line := range strings.SplitSeq(string(registry.Text(store.StatementDurationMetric)), "\n") {
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		cut := strings.LastIndexByte(rest, '}')
		if cut < 0 || cut+2 > len(rest) {
			continue
		}
		labelsPart := rest[:cut]
		valStr := strings.TrimSpace(rest[cut+1:])
		count, err := strconv.ParseInt(valStr, 10, 64)
		if err != nil {
			t.Fatalf("parse count in %q: %v", line, err)
		}
		var key statementKey
		for pair := range strings.SplitSeq(labelsPart, ",") {
			k, v, found := strings.Cut(pair, "=")
			if !found {
				continue
			}
			unquoted, err := strconv.Unquote(v)
			if err != nil {
				continue
			}
			switch k {
			case "module":
				key.module = unquoted
			case "statement":
				key.statement = unquoted
			}
		}
		counts[key] = count
	}
	return counts
}

// TestTheUntracedStatementsAreTimed verifies that each pgx send outside QueryTracer routed
// through pgtrace.Untraced is observed by Dispatch's statement timer under its owning module and
// function: pgmigrate.ResetSession's discard all and deallocate all (leaving the statement cache
// cleared so the next cached query prepares again and answers), store.Open's ping, pglisten's
// idle ping, and the delivery audit's statements on a connection of a timed pool.
func TestTheUntracedStatementsAreTimed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("pgmigrate.ResetSession observes discard all and deallocate all and resets cache", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		registry := metrics.New()
		database.Pool.ObserveStatements(registry)

		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire connection: %v", err)
		}
		defer conn.Release()

		var got int
		if err := conn.QueryRow(ctx, "select $1::int + 1", 41).Scan(&got); err != nil {
			t.Fatalf("warm cached query: %v", err)
		}
		if got != 42 {
			t.Fatalf("warm cached query = %d, want 42", got)
		}

		before := statementCounts(t, registry)
		if err := pgmigrate.ResetSession(ctx, conn.Conn()); err != nil {
			t.Fatalf("ResetSession: %v", err)
		}
		after := statementCounts(t, registry)

		discardKey := statementKey{
			module:    "internal/pgmigrate",
			statement: "ResetSession/" + store.StatementFingerprint("discard all"),
		}
		deallocKey := statementKey{
			module:    "internal/pgmigrate",
			statement: "ResetSession/" + store.StatementFingerprint("deallocate all"),
		}
		if diff := after[discardKey] - before[discardKey]; diff != 1 {
			t.Errorf("discard all observations = %d, want 1 (key=%+v, after=%+v)", diff, discardKey, after)
		}
		if diff := after[deallocKey] - before[deallocKey]; diff != 1 {
			t.Errorf("deallocate all observations = %d, want 1 (key=%+v, after=%+v)", diff, deallocKey, after)
		}

		var again int
		if err := conn.QueryRow(ctx, "select $1::int + 1", 99).Scan(&again); err != nil {
			t.Fatalf("re-run cached query after ResetSession: %v", err)
		}
		if again != 100 {
			t.Fatalf("re-run cached query = %d, want 100", again)
		}
	})

	t.Run("store.Open ping is observed under store.Open", func(t *testing.T) {
		t.Parallel()
		base := storetest.Open(t)
		registry := metrics.New()
		opened, err := store.Open(ctx, base.Pool.Config().ConnString(), store.ObservingStatements(registry))
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		t.Cleanup(opened.Pool.Close)

		counts := statementCounts(t, registry)
		pingKey := statementKey{
			module:    "store",
			statement: "Open/" + store.StatementFingerprint("-- ping"),
		}
		if got := counts[pingKey]; got != 1 {
			t.Errorf("store.Open ping observations = %d, want 1 (key=%+v, all=%+v)", got, pingKey, counts)
		}
		setupKey := statementKey{
			module:    "store",
			statement: "recordDefaultStatementTimeout/" + store.StatementFingerprint(store.RecordDefaultStatementTimeoutQuery),
		}
		if got := counts[setupKey]; got != 1 {
			t.Errorf("store.Open setup observations = %d, want 1 (all=%+v)", got, counts)
		}
	})

	t.Run("pglisten idle ping is observed under internal/pglisten (*Listener).listen", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		registry := metrics.New()
		database.Pool.ObserveStatements(registry)

		listenCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		listener := &pglisten.Listener{
			Owner:      "pgtrace-test",
			Channels:   []string{"pgtrace_test_channel"},
			ListenIdle: 50 * time.Millisecond,
			Dial: func(dialCtx context.Context) (*pgx.Conn, error) {
				return database.Pool.Listener(dialCtx)
			},
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			listener.Run(listenCtx)
		}()

		pingKey := statementKey{
			module:    "internal/pglisten",
			statement: "(*Listener).listen/" + store.StatementFingerprint("-- ping"),
		}
		testwait.Eventually(t, "pglisten idle ping to be observed", func() bool {
			return statementCounts(t, registry)[pingKey] >= 1
		})
		cancel()
		testwait.Receive[struct{}](t, "pglisten.Listener.Run to return", done)
	})

	t.Run("deliveryaudit's statements are observed under deliveryaudit runStatement", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		registry := metrics.New()
		database.Pool.ObserveStatements(registry)
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire connection: %v", err)
		}
		defer conn.Release()

		const script = "select :'answer'::int as delivery_audit_col;\n"
		var out strings.Builder
		if err := deliveryaudit.RunOn(ctx, conn.Conn(), script, map[string]string{"answer": "42"}, &out); err != nil {
			t.Fatalf("RunOn: %v", err)
		}
		if got := out.String(); got != "delivery_audit_col\n42\n" {
			t.Errorf("RunOn wrote %q, want the column and its one row", got)
		}
		key := statementKey{
			module:    "deliveryaudit",
			statement: "runStatement/" + store.StatementFingerprint("select $1::int as delivery_audit_col;\n"),
		}
		if got := statementCounts(t, registry)[key]; got != 1 {
			t.Errorf("deliveryaudit statement observations = %d, want 1 (key=%+v, all=%+v)", got, key, statementCounts(t, registry))
		}
	})

	t.Run("the timeout setup follows copied connection tracers", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		first, second := metrics.New(), metrics.New()
		var sent storetest.SentStatements
		recorded := storetest.SentStore(t, database, &sent)
		database.Pool.ObserveStatements(first)
		other := storetest.Open(t)
		other.Pool.ObserveStatements(second)
		base := recorded.Pool.Config().ConnConfig
		key := statementKey{
			module:    "store",
			statement: "recordDefaultStatementTimeout/" + store.StatementFingerprint(store.RecordDefaultStatementTimeoutQuery),
		}
		setupCount := func(registry *metrics.Registry) int64 {
			return statementCounts(t, registry)[key]
		}
		for _, row := range []struct {
			name   string
			tracer pgx.QueryTracer
			first  int64
			second int64
		}{
			{"original", base.Tracer, 1, 0},
			{"wrapped", multitracer.New(base.Tracer), 1, 0},
			{"nil", nil, 0, 0},
			{"replacement", other.Pool.Config().ConnConfig.Tracer, 0, 1},
		} {
			t.Run(row.name, func(t *testing.T) {
				beforeFirst, beforeSecond := setupCount(first), setupCount(second)
				beforeSent := len(sent.Statements())
				config := base.Copy()
				config.Tracer = row.tracer
				conn, err := pgx.ConnectConfig(ctx, config)
				if err != nil {
					t.Fatalf("connect with %s tracer: %v", row.name, err)
				}
				defer conn.Close(ctx)
				var saved, current string
				if err := conn.QueryRow(ctx, `select current_setting('dispatch.default_statement_timeout'), current_setting('statement_timeout')`).Scan(&saved, &current); err != nil || saved != current {
					t.Fatalf("the setup saved timeout %q, current timeout %q, error %v", saved, current, err)
				}
				statements := sent.Statements()[beforeSent:]
				if len(statements) != 2 || statements[0].SQL != store.RecordDefaultStatementTimeoutQuery ||
					!statements[0].ConnectionFirst || statements[1].ConnectionFirst || len(sent.Blind()) != 0 {
					t.Fatalf("setup and verification statements = %+v, blind = %v; want the setup once and first", statements, sent.Blind())
				}
				if got := setupCount(first) - beforeFirst; got != row.first {
					t.Errorf("original registry setup observations = %d, want %d", got, row.first)
				}
				if got := setupCount(second) - beforeSecond; got != row.second {
					t.Errorf("replacement registry setup observations = %d, want %d", got, row.second)
				}
			})
		}

		beforeFirst, beforeSecond := setupCount(first), setupCount(second)
		connectCtx, cancelConnect := context.WithCancel(ctx)
		defer cancelConnect()
		arrived := make(chan error, 2)
		release := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
		finished := [2]chan error{make(chan error, 1), make(chan error, 1)}
		configs := [2]*pgx.ConnConfig{base.Copy(), base.Copy()}
		configs[1].Tracer = other.Pool.Config().ConnConfig.Tracer
		for i, config := range configs {
			afterConnect := config.AfterConnect
			reached := false
			config.AfterConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
				reached = true
				arrived <- nil
				select {
				case <-release[i]:
					return afterConnect(ctx, conn)
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			go func() {
				conn, err := pgx.ConnectConfig(connectCtx, config)
				if !reached {
					arrived <- err
				}
				if conn != nil {
					if closeErr := conn.Close(ctx); err == nil {
						err = closeErr
					}
				}
				finished[i] <- err
			}()
		}
		for range configs {
			if err := testwait.Receive(t, "both copied connections to reach their setup hook", arrived); err != nil {
				t.Fatalf("connect before the setup hook: %v", err)
			}
		}
		close(release[0])
		if err := testwait.Receive(t, "the original connection's setup to finish", finished[0]); err != nil {
			t.Fatalf("connect with the original timer: %v", err)
		}
		if gotFirst, gotSecond := setupCount(first)-beforeFirst, setupCount(second)-beforeSecond; gotFirst != 1 || gotSecond != 0 {
			t.Fatalf("with the replacement setup still held, the registries observed %d and %d setups, want 1 and 0", gotFirst, gotSecond)
		}
		close(release[1])
		if err := testwait.Receive(t, "the replacement connection's setup to finish", finished[1]); err != nil {
			t.Fatalf("connect with the replacement timer: %v", err)
		}
		if gotFirst, gotSecond := setupCount(first)-beforeFirst, setupCount(second)-beforeSecond; gotFirst != 1 || gotSecond != 1 {
			t.Fatalf("after both simultaneous opens, the registries observed %d and %d setups, want exactly 1 each", gotFirst, gotSecond)
		}
	})
}
