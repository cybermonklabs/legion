package store

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const markedSession = `holder "on", locks ["20261224/3158/2 ShareLock"]`

// readSession answers what only the session itself can see of its settings, and its advisory locks.
func readSession(ctx context.Context, t *testing.T, conn *pgx.Conn) (marks, timeout string) {
	t.Helper()
	var locks []string
	var holder string
	if err := conn.QueryRow(ctx, `
		select coalesce(current_setting('dispatch.request_key_holder', true), ''),
		       coalesce(current_setting('`+defaultStatementTimeout+`', true), ''),
		       array(select format('%s/%s/%s %s', classid, objid, objsubid, mode) from pg_locks
		             where pid = pg_backend_pid() and locktype = 'advisory' and granted order by 1)`).
		Scan(&holder, &timeout, &locks); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("holder %q, locks %q", holder, locks), timeout
}

// Each pool of a process, its listener's included, opens sessions that show the build. A pool added
// to Pool fails here until it has an opener.
func TestEveryPoolsSessionsShowTheirBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	pool := database.Pool
	listener, err := pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(context.Background())
	if marks, _ := readSession(ctx, t, listener); marks != markedSession {
		t.Errorf("the listener's session: %s, want %s", marks, markedSession)
	}
	for _, open := range []func() error{
		func() error { _, err := pool.Rooms(); return err },
		func() error { _, err := pool.RoomAppends(); return err },
		func() error { _, err := pool.Leases(); return err },
		func() error { _, err := pool.Outbox(); return err },
		func() error { _, err := pool.Compaction(); return err },
		func() error { _, err := pool.TextTrees(); return err },
		func() error { _, err := pool.Horizon(); return err },
		func() error { _, err := pool.githubGraphQLPool(true); return err },
		func() error { _, err := pool.githubGraphQLPool(false); return err },
		func() error { _, err := pool.sessionLockPool(); return err },
		func() error { _, err := pool.healthPool(); return err },
		pool.OpenRelay,
	} {
		if err := open(); err != nil {
			t.Fatal(err)
		}
	}
	fields := reflect.ValueOf(pool).Elem()
	for i := range fields.NumField() {
		name := fields.Type().Field(i).Name
		var opened *pgxpool.Pool
		switch fields.Type().Field(i).Type {
		case reflect.TypeFor[*pgxpool.Pool]():
			opened = (*pgxpool.Pool)(fields.Field(i).UnsafePointer())
		case reflect.TypeFor[atomic.Pointer[pgxpool.Pool]]():
			opened = pool.relay.Load()
		default:
			continue
		}
		if opened == nil {
			t.Errorf("nothing here opens the pool %s, so its sessions are unread", name)
			continue
		}
		if err := opened.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
			if marks, _ := readSession(ctx, t, conn.Conn()); marks != markedSession {
				t.Errorf("a session of the pool %s: %s, want %s", name, marks, markedSession)
			}
			return nil
		}); err != nil {
			t.Errorf("take a session of the pool %s: %v", name, err)
		}
	}
}

// The end of a session key resets the pooled session that held it, which frees each of its locks and
// clears its settings back to those it started with. The session goes back to the pool with the
// marker's lock, its setting and its recorded default statement_timeout, and with no other lock.
func TestASessionKeysEndLeavesTheSessionItsMarker(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	var kept *pgx.Conn
	var recorded string
	take := advisorystore.LockClickHouseMigration()
	if err := database.withSessionKey(ctx, take, clickHouseMigrationLockKey, clickHouseKeyName, func(_ context.Context, conn *pgxpool.Conn) error {
		kept = conn.Conn()
		var held string
		if held, recorded = readSession(ctx, t, kept); strings.Count(held, " ExclusiveLock") != 1 {
			t.Errorf("under the session key: %s, want the key's lock beside the marker's", held)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if kept.IsClosed() {
		t.Fatal("the session key's end closed its session, so this shows nothing of a reset one")
	}
	marks, timeout := readSession(ctx, t, kept)
	if marks != markedSession {
		t.Errorf("the session after its session key ended: %s, want %s", marks, markedSession)
	}
	if recorded == "" || timeout != recorded {
		t.Errorf("the session's recorded default statement_timeout is %q after its session key ended, want the %q it opened with", timeout, recorded)
	}
}

// pgx connects by a configuration that one of its parsers made, so every connection to Dispatch's
// database starts at PoolConfig, ConnConfig or Connect, which share openSessions, or is one that
// this check names.
func TestEveryConnectionConfigurationMarksItsSessions(t *testing.T) {
	t.Parallel()
	allowed := map[string]string{
		"internal/dispatch/evals/independent/cmd/main.go":       "connects by itself: reads a finished evaluation",
		"internal/dispatch/legionfacts/independent/cmd/main.go": "connects by itself: checks the legion facts apart from this package",
		"internal/dispatch/store/cmd/baseline/main.go":          "connects by itself: compares two schemas on a scratch server",
		"internal/dispatch/store/cmd/coldmigration/main.go":     "connects by itself: times the migrations on a scratch server",
		"cmd/dispatch/boot_config_features.go:loopbackDatabase": "opens nothing: reads the hosts",
		"internal/dispatch/store/store.go:declaresPoolSize":     "opens nothing: reads one parameter",
		"internal/dispatch/store/storetest/elsewhere.go":        "a test's connection to its server's own database",
		"internal/dispatch/store/storetest/storetest.go":        "a test's administration of its scratch databases",
		"cmd/dispatch-write-counts-test/cases_install.go":       "a test program on its scratch database",
		"cmd/dispatch-write-counts-test/main.go":                "a test program on its scratch database",
	}
	if got := connectionOffences(t, "../../..", allowed, "internal/dispatch", "cmd"); len(got) != 0 {
		t.Errorf("connections to Dispatch's database that openSessions does not mark:\n%s", strings.Join(got, "\n"))
	}
	want := []string{
		"outside.go:14: calls pgxpool.New",
		"outside.go:18: calls pgx.ParseConfig in a function that does not call openSessions",
		"outside.go:27: sets AfterConnect of a connection's configuration",
		"outside.go:32: calls pgconn.Connect",
	}
	if got := connectionOffences(t, "testdata/connection_guard", nil, "."); !slices.Equal(got, want) {
		t.Errorf("planted offences: got %q, want %q", got, want)
	}
}

func connectionOffences(t *testing.T, module string, allowed map[string]string, roots ...string) []string {
	t.Helper()
	openers := map[string][]string{
		"github.com/jackc/pgx/v5":         {"Connect", "ConnectWithOptions", "ParseConfig", "ParseConfigWithOptions"},
		"github.com/jackc/pgx/v5/pgxpool": {"New", "ParseConfig"},
		"github.com/jackc/pgx/v5/pgconn":  {"Connect", "ConnectWithOptions", "ParseConfig", "ParseConfigWithOptions"},
		"github.com/jackc/pgx/v5/stdlib":  nil,
	}
	used := map[string]bool{}
	allow := func(name string) bool {
		_, ok := allowed[name]
		used[name] = used[name] || ok
		return ok
	}
	fset := token.NewFileSet()
	var offences []string
	for _, root := range roots {
		if err := filepath.WalkDir(filepath.Join(module, root), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "testdata" && root != "." {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(module, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			offend := func(node ast.Node, format string, args ...any) {
				offences = append(offences, fmt.Sprintf("%s:%d: ", rel, fset.Position(node.Pos()).Line)+fmt.Sprintf(format, args...))
			}
			packages := map[string]string{}
			for _, imported := range file.Imports {
				name, err := strconv.Unquote(imported.Path.Value)
				if err != nil {
					return err
				}
				functions, watched := openers[name]
				if !watched {
					continue
				}
				local := filepath.Base(name)
				if local == "v5" {
					local = "pgx"
				}
				if imported.Name != nil {
					local = imported.Name.Name
				}
				if functions == nil || local == "." {
					offend(imported, "imports %s, whose calls this check cannot read", name)
				}
				packages[local] = name
			}
			for _, decl := range file.Decls {
				function, _ := decl.(*ast.FuncDecl)
				marks := false
				ast.Inspect(decl, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "openSessions" {
							marks = true
						}
					}
					return true
				})
				ast.Inspect(decl, func(node ast.Node) bool {
					switch n := node.(type) {
					case *ast.AssignStmt:
						for _, target := range n.Lhs {
							if field, ok := target.(*ast.SelectorExpr); ok && field.Sel.Name == "AfterConnect" &&
								!(function != nil && (function.Name.Name == "openSessions" || function.Name.Name == "PoolConfig")) && !allow(rel) {
								offend(n, "sets AfterConnect of a connection's configuration")
							}
						}
					case *ast.SelectorExpr:
						local, ok := n.X.(*ast.Ident)
						if !ok || local.Obj != nil || !slices.Contains(openers[packages[local.Name]], n.Sel.Name) {
							return true
						}
						if allow(rel) || function != nil && allow(rel+":"+function.Name.Name) {
							return true
						}
						called := filepath.Base(strings.TrimSuffix(packages[local.Name], "/v5")) + "." + n.Sel.Name
						switch {
						case !strings.HasPrefix(n.Sel.Name, "ParseConfig"):
							offend(n, "calls %s", called)
						case !marks:
							offend(n, "calls %s in a function that does not call openSessions", called)
						}
					}
					return true
				})
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for name := range allowed {
		if !used[name] {
			offences = append(offences, name+": no longer opens or parses a connection, so take it off the list")
		}
	}
	slices.Sort(offences)
	return offences
}
