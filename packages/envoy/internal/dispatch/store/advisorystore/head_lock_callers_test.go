//go:build testhooks

package advisorystore

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type headLockForm string

const (
	headLockWait       headLockForm = "exclusive"
	headLockSharedWait headLockForm = "shared"
	headLockTry        headLockForm = "exclusive try"
	headLockSharedTry  headLockForm = "shared try"
)

type headLockTake struct {
	at   string
	form headLockForm
}

var headLockNames = map[string]bool{"PullRequestHeadLockKey": true, "PullRequestHeadAdvisoryKey": true, "PullRequestHeadLockOf": true}

var headLockCallModes = map[string]map[string]Mode{
	"PullRequestHeadLockOf":      {"LockAdvisory": Exclusive, "LockAdvisoryShared": Shared},
	"PullRequestHeadAdvisoryKey": {"LockAdvisories": Exclusive, "LockAdvisoriesAndRead": Exclusive, "LockAdvisoriesShared": Shared},
}

var headLockTurnForms = map[Mode][]headLockForm{
	Exclusive: {headLockWait, headLockTry},
	Shared:    {headLockSharedWait, headLockSharedTry},
}

var headLockSQLForms = map[string]headLockForm{
	"pg_advisory_xact_lock": headLockWait, "pg_advisory_xact_lock_shared": headLockSharedWait,
	"pg_try_advisory_xact_lock": headLockTry, "pg_try_advisory_xact_lock_shared": headLockSharedTry,
}

var sqlTakeBefore = regexp.MustCompile(`(pg_(?:try_)?advisory_xact_lock(?:_shared)?)\($`)

func rowStates(row *Row, form headLockForm) bool {
	switch form {
	case headLockWait:
		return row.Modes&Exclusive != 0
	case headLockSharedWait:
		return row.Modes&Shared != 0
	}
	return slices.ContainsFunc(row.Statements, func(statement Statement) bool {
		return statement.Mode == Tried && statement.triesShared() == (form == headLockSharedTry)
	})
}

func envoySources(t *testing.T) map[string][]byte {
	t.Helper()
	const root = "../../../../../.."
	files := map[string][]byte{}
	visit := func(at string, found fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if found.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		files[name], err = os.ReadFile(at)
		return err
	}
	for _, tree := range []string{"/packages/envoy", "/dispatch"} {
		if err := filepath.WalkDir(root+tree, visit); err != nil {
			t.Fatalf("read the server's sources: %v", err)
		}
	}
	return files
}

const headLockKeyText = "pull-request-link-read:"

var headLockKeyHomes = map[string]bool{
	"packages/envoy/internal/dispatch/store/lock_sql.go":                 true,
	"packages/envoy/internal/dispatch/store/advisorystore/families.go":   true,
	"packages/envoy/internal/dispatch/store/advisorystore/statements.go": true,
}

type headLockScan struct {
	takes  []headLockTake
	faults []string
}

func inspectWithParents(file *ast.File, visit func(ast.Node, []ast.Node)) {
	var parents []ast.Node
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		visit(node, parents)
		parents = append(parents, node)
		return true
	})
}

func scanHeadLock(files map[string][]byte) (headLockScan, error) {
	var scan headLockScan
	set := token.NewFileSet()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		text := string(files[name])
		if strings.Contains(text, headLockKeyText) && !headLockKeyHomes[name] {
			scan.faults = append(scan.faults, fmt.Sprintf("%s spells the key of the pull request head lock (%q) outside its definition", name, headLockKeyText))
		}
		if !strings.Contains(text, "PullRequestHead") {
			continue
		}
		file, err := parser.ParseFile(set, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			return scan, err
		}
		directory := path.Dir(name)
		inspectWithParents(file, func(node ast.Node, parents []ast.Node) {
			use, named := headLockUse(node, parents)
			if named == "" {
				return
			}
			at := name + ":" + strconv.Itoa(set.Position(use.Pos()).Line)
			forms, read := headLockFormsOf(use, named, parents, directory)
			if !read {
				scan.faults = append(scan.faults, fmt.Sprintf("%s uses %s in a form that the check cannot read as a take", at, named))
			}
			for _, form := range forms {
				scan.takes = append(scan.takes, headLockTake{at, form})
			}
		})
	}
	return scan, nil
}

func headLockUse(node ast.Node, parents []ast.Node) (ast.Node, string) {
	switch n := node.(type) {
	case *ast.SelectorExpr:
		if headLockNames[n.Sel.Name] {
			return n, n.Sel.Name
		}
	case *ast.Ident:
		if !headLockNames[n.Name] || len(parents) == 0 {
			return nil, ""
		}
		switch parent := parents[len(parents)-1].(type) {
		case *ast.SelectorExpr:
			return nil, ""
		case *ast.ValueSpec:
			if slices.Contains(parent.Names, n) {
				return nil, ""
			}
		case *ast.FuncDecl:
			if parent.Name == n {
				return nil, ""
			}
		}
		return n, n.Name
	}
	return nil, ""
}

func headLockFormsOf(use ast.Node, named string, parents []ast.Node, directory string) ([]headLockForm, bool) {
	if strings.HasSuffix(directory, "internal/dispatch/store") {
		for _, parent := range parents {
			if decl, ok := parent.(*ast.FuncDecl); ok && decl.Name.Name == "PullRequestHeadLockOf" {
				return nil, true
			}
		}
	}
	parent := parents[len(parents)-1]
	if call, ok := parent.(*ast.CallExpr); ok && call.Fun == use && named == "PullRequestHeadLockOf" && len(parents) > 1 {
		if outer, ok := parents[len(parents)-2].(*ast.CallExpr); ok && slices.Contains(outer.Args, ast.Expr(call)) {
			mode, read := headLockCallModes[named][calledName(outer)]
			return headLockTurnForms[mode], read
		}
		return nil, false
	}
	if call, ok := parent.(*ast.CallExpr); ok && named == "PullRequestHeadAdvisoryKey" && slices.Contains(call.Args, use.(ast.Expr)) {
		mode, read := headLockCallModes[named][calledName(call)]
		return headLockTurnForms[mode], read
	}
	if sum, ok := parent.(*ast.BinaryExpr); ok && named == "PullRequestHeadLockKey" && sum.Op == token.ADD && sum.Y == use {
		if before := lastText(sum.X); before != "" {
			if match := sqlTakeBefore.FindStringSubmatch(strings.TrimRight(before, " \t\n")); match != nil {
				return []headLockForm{headLockSQLForms[match[1]]}, true
			}
		}
	}
	return nil, false
}

func calledName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

func lastText(expression ast.Expr) string {
	switch e := expression.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			return strings.Trim(e.Value, "`\"")
		}
	case *ast.BinaryExpr:
		return lastText(e.Y)
	case *ast.ParenExpr:
		return lastText(e.X)
	}
	return ""
}

// TestEachTakeOfThePullRequestHeadLockIsAModeOfItsRow reads every Go file of the server and finds
// each take of the pull request head lock (store.PullRequestHeadLockKey, PullRequestHeadAdvisoryKey
// and PullRequestHeadLockOf), which is the key of the pull-request-link-read row. The row states each
// form of take that the server takes (a wait in its Modes, a try in its Tried statements), and no
// form that none takes. A take through store's lock functions waits, and tries in the opening of a
// turn, so it takes both forms of its mode. A use of those names that the check cannot read as a
// take fails, and so does a file that spells the key's text itself, so a new form of take cannot go
// past it unread.
func TestEachTakeOfThePullRequestHeadLockIsAModeOfItsRow(t *testing.T) {
	t.Parallel()
	scan, err := scanHeadLock(envoySources(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range scan.faults {
		t.Error(fault)
	}
	if len(scan.takes) == 0 {
		t.Fatal("the check found no take of the pull request head lock, so it read nothing")
	}
	taken := map[headLockForm]bool{}
	for _, take := range scan.takes {
		taken[take.form] = true
		if !rowStates(&PullRequestLinkRead, take.form) {
			t.Errorf("%s takes the pull request head lock as a %s, and the row %s does not state that form", take.at, take.form, PullRequestLinkRead.Name)
		}
	}
	for _, form := range []headLockForm{headLockWait, headLockSharedWait, headLockTry, headLockSharedTry} {
		if rowStates(&PullRequestLinkRead, form) && !taken[form] {
			t.Errorf("the row %s states the form %s, and no take of the pull request head lock takes it", PullRequestLinkRead.Name, form)
		}
	}
}

// TestTheHeadLockCheckReadsEachFormOfATake gives the check planted files: one with each form of take
// that the server uses and one use that is no take the check can read; a take of store by the names
// of its own package; a take in a constant outside any function; and a file that spells the key's
// text.
func TestTheHeadLockCheckReadsEachFormOfATake(t *testing.T) {
	t.Parallel()
	const (
		planted = "packages/envoy/internal/dispatch/planted/planted.go"
		wrapper = "packages/envoy/internal/dispatch/store/planted.go"
		level   = "packages/envoy/internal/dispatch/other/level.go"
		spelled = "packages/envoy/internal/dispatch/other/spelled.go"
		store   = `"github.com/sjawhar/envoy/internal/dispatch/store"`
	)
	files := map[string][]byte{
		planted: []byte("package planted\n\n" +
			"func a() { _ = store.LockAdvisory(ctx, tx, store.PullRequestHeadLockOf(repo, number)) }\n" +
			"func b() { _ = store.LockAdvisoryShared(ctx, tx, store.PullRequestHeadLockOf(repo, number)) }\n" +
			"func c() { _ = store.LockAdvisoriesAndRead(ctx, tx, store.PullRequestHeadAdvisoryKey, args, read, nil) }\n" +
			"func d() { _ = tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+store.PullRequestHeadLockKey+`) from x`) }\n" +
			"func e() { _ = store.LockAdvisoriesShared(ctx, tx, store.PullRequestHeadAdvisoryKey, args) }\n" +
			"func f() { key := store.PullRequestHeadLockKey; _ = key }\n"),
		wrapper: []byte("package store\n\n" +
			"func lockPlantedHead(ctx context.Context, tx pgx.Tx, repo string, number int) error {\n" +
			"\treturn LockAdvisory(ctx, tx, PullRequestHeadLockOf(repo, number))\n}\n"),
		level:   []byte("package other\n\nimport " + store + "\n\nconst lockSQL = `select pg_advisory_xact_lock(` + store.PullRequestHeadLockKey + `)`\n"),
		spelled: []byte("package other\n\nconst key = `hashtextextended('" + headLockKeyText + "' || $1, 0)`\n"),
	}
	scan, err := scanHeadLock(files)
	if err != nil {
		t.Fatal(err)
	}
	want := []headLockTake{{level + ":5", headLockWait}, {planted + ":3", headLockWait}, {planted + ":3", headLockTry},
		{planted + ":4", headLockSharedWait}, {planted + ":4", headLockSharedTry}, {planted + ":5", headLockWait}, {planted + ":5", headLockTry},
		{planted + ":6", headLockSharedTry}, {planted + ":7", headLockSharedWait}, {planted + ":7", headLockSharedTry},
		{wrapper + ":4", headLockWait}, {wrapper + ":4", headLockTry}}
	if !slices.Equal(scan.takes, want) {
		t.Errorf("the check read the takes %v, want %v", scan.takes, want)
	}
	if len(scan.faults) != 2 || !strings.HasPrefix(scan.faults[0], spelled+" spells the key") ||
		!strings.Contains(scan.faults[1], planted+":8 uses PullRequestHeadLockKey") {
		t.Errorf("the check found the faults %q, want one for %s and one at %s:8", scan.faults, spelled, planted)
	}
}
