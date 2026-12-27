package store

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	read := func(conn *pgx.Conn) string {
		t.Helper()
		var pid int
		var locks []string
		var setting, timeout string
		if err := conn.QueryRow(ctx, `
			select pg_backend_pid(), current_setting('dispatch.request_key_holder', true),
			       current_setting('`+defaultStatementTimeout+`', true),
			       array(select format('%s/%s/%s %s', classid, objid, objsubid, mode) from pg_locks
			             where pid = pg_backend_pid() and locktype = 'advisory' and granted order by 1)`).
			Scan(&pid, &setting, &timeout, &locks); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("pid %d, holder %q, default timeout %q, locks %q", pid, setting, timeout, locks)
	}
	var opened string
	var kept *pgx.Conn
	take := advisorystore.LockClickHouseMigration()
	if err := database.withSessionKey(ctx, take, clickHouseMigrationLockKey, clickHouseKeyName, func(_ context.Context, conn *pgxpool.Conn) error {
		kept = conn.Conn()
		if held := read(kept); strings.Count(held, " ExclusiveLock") != 1 {
			t.Errorf("under the session key: %s, want the key's lock beside the marker's", held)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fresh, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close(ctx)
	_, opened, _ = strings.Cut(read(fresh), ", ")
	if want := `locks ["20261224/3158/2 ShareLock"]`; !strings.Contains(opened, want) || !strings.Contains(opened, `holder "on"`) {
		t.Errorf("a session as it opens: %s, want holder \"on\" and %s", opened, want)
	}
	if kept.IsClosed() {
		t.Fatal("the session key's end closed its session, so this shows nothing of a reset one")
	}
	if _, after, _ := strings.Cut(read(kept), ", "); after != opened {
		t.Errorf("the session after its session key ended: %s, want it as a session opens: %s", after, opened)
	}
}

// pgx connects by a configuration that one of its parsers made, so every connection to Dispatch's
// database starts at PoolConfig, ConnConfig or Connect, which share openSessions, or is one that
// this check names.
func TestEveryConnectionConfigurationMarksItsSessions(t *testing.T) {
	t.Parallel()
	if got := connectionOffences(t, "../../..", map[string]string{
		"internal/dispatch/evals/independent/cmd/main.go":       "reads a finished evaluation's database",
		"internal/dispatch/legionfacts/independent/cmd/main.go": "checks the legion facts from outside this package",
		"internal/dispatch/store/cmd/baseline/main.go":          "compares two schemas on a scratch server",
		"internal/dispatch/store/cmd/coldmigration/main.go":     "times the migrations on a scratch server",
		"internal/dispatch/store/storetest/elsewhere.go":        "a test's connection to the server's own database",
		"internal/dispatch/store/storetest/storetest.go":        "a test's administration of its scratch databases",
		"cmd/dispatch/boot_config_features.go:loopbackDatabase": "reads the hosts and opens nothing",
		"internal/dispatch/store/store.go:declaresPoolSize":     "reads one parameter and opens nothing",
	}, "internal/dispatch", "cmd/dispatch"); len(got) != 0 {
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
