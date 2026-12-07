package serverwait

//ci:reads packages/envoy/**/*.go TestOnlyServerwaitDefinesWaitable walks packages/envoy (moduleRoot, ../..) but its node_modules and parses every .go file it finds, test files included; TestTheTwoRetriesAskServerwait parses internal/cipher/secrets/retry.go and agentloop's transport.go (agentloopDir) under it

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestWaitable: Waitable answers whether a context has the time to wait out a retry's wait, read
// at the caller's now. A done context has none, even with a deadline far off; one with no
// deadline always has it; and a deadline has it only when it is more than the wait past now, so
// one exactly the wait ahead has none. now is the caller's own clock, never the wall clock: a now
// 10 minutes behind the wall clock reads a deadline 5 minutes ahead of the wall clock as 15
// minutes off, which leaves a 10-minute wait. The test counts the rows it drove and fails under
// the number the table must hold.
func TestWaitable(t *testing.T) {
	const rowsToDrive = 6
	const wait = time.Hour
	wall := time.Now()
	deadline := func(at time.Time) context.Context {
		ctx, cancel := context.WithDeadline(t.Context(), at)
		t.Cleanup(cancel)
		return ctx
	}
	done, cancel := context.WithDeadline(t.Context(), wall.Add(2*wait))
	cancel()
	rows := []struct {
		name string
		ctx  context.Context
		wait time.Duration
		now  time.Time
		want bool
	}{
		{"a done context", done, wait, wall, false},
		{"no deadline", t.Context(), wait, wall, true},
		{"a deadline more than wait ahead", deadline(wall.Add(wait + time.Minute)), wait, wall, true},
		{"a deadline exactly wait ahead", deadline(wall.Add(wait)), wait, wall, false},
		{"a deadline less than wait ahead", deadline(wall.Add(wait - time.Minute)), wait, wall, false},
		{"a now 10 minutes behind the wall clock", deadline(wall.Add(5 * time.Minute)), 10 * time.Minute, wall.Add(-10 * time.Minute), true},
	}
	driven := 0
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			driven++
			if got := Waitable(row.ctx, row.wait, row.now); got != row.want {
				t.Errorf("Waitable for a wait of %s = %t, want %t", row.wait, got, row.want)
			}
		})
	}
	if driven < rowsToDrive {
		t.Fatalf("the table drove %d rows, want %d", driven, rowsToDrive)
	}
}

// moduleRoot is the envoy module's root, from this package.
const moduleRoot = "../.."

// agentloopDir is the directory of the model loop's package under moduleRoot, whose transport.go
// makes the loop's one retry. A move of the package changes it here alone.
const agentloopDir = "internal/cipher/judge/internal/agentloop"

// serverwaitImport is this package's import path, which a caller of Waitable imports.
const serverwaitImport = "github.com/sjawhar/envoy/internal/serverwait"

// TestOnlyServerwaitDefinesWaitable holds the one rule for whether a context has the time to wait
// out a retry to Waitable: no Go file of the module, test files included, declares a function or
// a method named waitable outside this package, or one named retryFits, the two copies Waitable
// replaced, each of which could drift from it. The walk passes over node_modules alone, which
// holds no Go of the module's own. It fails when it parsed fewer than 500 files, since a walk from
// the wrong root would pass by seeing nothing.
func TestOnlyServerwaitDefinesWaitable(t *testing.T) {
	t.Parallel()
	positions := token.NewFileSet()
	var offences []string
	parsed := 0
	if err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(positions, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		parsed++
		inServerwait := filepath.Dir(path) == filepath.Join(moduleRoot, "internal", "serverwait")
		for _, declared := range file.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if name := function.Name.Name; name == "retryFits" || (name == "waitable" && !inServerwait) {
				offences = append(offences, positions.Position(function.Pos()).String()+": "+name)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("parse the module: %v", err)
	}
	if parsed < 500 {
		t.Fatalf("the module walk parsed %d Go files, want the module: %s is not its root", parsed, moduleRoot)
	}
	if len(offences) > 0 {
		t.Fatalf("only serverwait.Waitable may answer whether a context has the time to wait out a retry, "+
			"and these declare a copy of it:\n\t%s\nCall serverwait.Waitable with the caller's own clock's now.",
			strings.Join(offences, "\n\t"))
	}
	t.Logf("%d Go files of the module parsed; none declares waitable or retryFits outside internal/serverwait", parsed)
}

// TestTheTwoRetriesAskServerwait: the broker's mint retry (internal/cipher/secrets, retry.go) and
// the model loop's one retry (agentloop's transport.go) each ask Waitable whether the caller's
// context leaves the time for the retry's wait: each file holds a call of serverwait.Waitable,
// under whatever name the file imports this package as.
func TestTheTwoRetriesAskServerwait(t *testing.T) {
	t.Parallel()
	for _, file := range []string{
		"internal/cipher/secrets/retry.go",
		agentloopDir + "/transport.go",
	} {
		t.Run(file, func(t *testing.T) {
			path := filepath.Join(moduleRoot, filepath.FromSlash(file))
			parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			if calls := waitableCalls(t, parsed); calls == 0 {
				t.Errorf("%s holds no call of serverwait.Waitable: its retry must ask it whether the caller's context leaves the wait", file)
			}
		})
	}
}

// waitableCalls counts the calls of Waitable in file through the name file imports this package
// as, and 0 where file does not import it.
func waitableCalls(t *testing.T, file *ast.File) int {
	t.Helper()
	local := ""
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatalf("an import path that does not unquote: %s", spec.Path.Value)
		}
		if path != serverwaitImport {
			continue
		}
		local = "serverwait"
		if spec.Name != nil {
			local = spec.Name.Name
		}
	}
	if local == "" {
		return 0
	}
	calls := 0
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Waitable" {
			return true
		}
		if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == local {
			calls++
		}
		return true
	})
	return calls
}
