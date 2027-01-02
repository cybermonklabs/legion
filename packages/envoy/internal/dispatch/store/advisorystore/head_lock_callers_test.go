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

var headLockCallForms = map[string]map[string]headLockForm{
	"PullRequestHeadLockOf":      {"LockAdvisory": headLockWait, "LockAdvisoryShared": headLockSharedWait},
	"PullRequestHeadAdvisoryKey": {"LockAdvisories": headLockWait, "LockAdvisoriesAndRead": headLockWait, "LockAdvisoriesShared": headLockSharedWait},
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
	case headLockTry:
		return row.Modes&Tried != 0
	case headLockSharedTry:
		return row.Modes&Shared != 0 && keyRules[row].triesShared
	}
	return false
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
	"packages/envoy/internal/dispatch/store/lock_sql.go":           true,
	"packages/envoy/internal/dispatch/store/advisorystore/rows.go": true,
}

type headLockScan struct {
	takes  []headLockTake
	users  []string
	faults []string
}

type headLockFunc struct {
	directory, name, qualified string
	method                     bool
}

var headLockHelper = regexp.MustCompile(`^(lock|Lock|share)([A-Z]|$)`)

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

func funcOf(file *ast.File, directory string, parents []ast.Node) headLockFunc {
	for _, parent := range parents {
		decl, ok := parent.(*ast.FuncDecl)
		if !ok {
			continue
		}
		f := headLockFunc{directory: directory, name: decl.Name.Name, qualified: file.Name.Name + "." + decl.Name.Name}
		if decl.Recv != nil && len(decl.Recv.List) > 0 {
			f.method = true
			f.qualified = file.Name.Name + "." + receiverName(decl.Recv.List[0].Type) + "." + decl.Name.Name
		}
		return f
	}
	return headLockFunc{directory: directory, qualified: file.Name.Name}
}

func receiverName(expression ast.Expr) string {
	switch e := expression.(type) {
	case *ast.StarExpr:
		return receiverName(e.X)
	case *ast.IndexExpr:
		return receiverName(e.X)
	case *ast.IndexListExpr:
		return receiverName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return ""
}

func importedDirectories(file *ast.File) map[string]string {
	directories := map[string]string{}
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		rest, envoy := strings.CutPrefix(imported, "github.com/sjawhar/envoy/")
		if err != nil || !envoy {
			continue
		}
		name := path.Base(imported)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		directories[name] = "packages/envoy/" + rest
	}
	return directories
}

func headLockCallers(f headLockFunc, names []string, files map[string][]byte, parse func(string) (*ast.File, error)) ([]headLockFunc, error) {
	var callers []headLockFunc
	for _, name := range names {
		directory := path.Dir(name)
		if directory != f.directory && !ast.IsExported(f.name) || !strings.Contains(string(files[name]), f.name) {
			continue
		}
		file, err := parse(name)
		if err != nil {
			return nil, err
		}
		imported := importedDirectories(file)
		inspectWithParents(file, func(node ast.Node, parents []ast.Node) {
			switch n := node.(type) {
			case *ast.Ident:
				if directory != f.directory || n.Name != f.name || len(parents) == 0 {
					return
				}
				switch parent := parents[len(parents)-1].(type) {
				case *ast.SelectorExpr:
					return
				case *ast.FuncDecl:
					if parent.Name == n {
						return
					}
				}
				callers = append(callers, funcOf(file, directory, parents))
			case *ast.SelectorExpr:
				if from, ok := n.X.(*ast.Ident); ok && directory != f.directory && n.Sel.Name == f.name && imported[from.Name] == f.directory {
					callers = append(callers, funcOf(file, directory, parents))
				}
			}
		})
	}
	return callers, nil
}

func scanHeadLock(files map[string][]byte) (headLockScan, error) {
	var scan headLockScan
	set := token.NewFileSet()
	parsed := map[string]*ast.File{}
	parse := func(name string) (*ast.File, error) {
		if file, ok := parsed[name]; ok {
			return file, nil
		}
		file, err := parser.ParseFile(set, name, files[name], parser.SkipObjectResolution)
		parsed[name] = file
		return file, err
	}
	names := slices.Sorted(maps.Keys(files))
	var frontier []headLockFunc
	for _, name := range names {
		text := string(files[name])
		if strings.Contains(text, headLockKeyText) && !headLockKeyHomes[name] {
			scan.faults = append(scan.faults, fmt.Sprintf("%s spells the key of the pull request head lock (%q) outside its definition", name, headLockKeyText))
		}
		if !strings.Contains(text, "PullRequestHead") {
			continue
		}
		file, err := parse(name)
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
			form, read := headLockFormOf(use, named, parents, directory)
			switch {
			case !read:
				scan.faults = append(scan.faults, fmt.Sprintf("%s uses %s in a form that the check cannot read as a take", at, named))
			case form != "":
				scan.takes = append(scan.takes, headLockTake{at, form})
				frontier = append(frontier, funcOf(file, directory, parents))
			}
		})
	}
	seen := map[headLockFunc]bool{}
	for len(frontier) > 0 {
		f := frontier[0]
		frontier = frontier[1:]
		if seen[f] {
			continue
		}
		seen[f] = true
		if f.name == "" {
			scan.faults = append(scan.faults, fmt.Sprintf("%s takes the pull request head lock outside a function, so the check cannot name its user", f.directory))
			continue
		}
		var callers []headLockFunc
		if headLockHelper.MatchString(f.name) && !f.method {
			var err error
			if callers, err = headLockCallers(f, names, files, parse); err != nil {
				return scan, err
			}
		}
		if len(callers) == 0 {
			scan.users = append(scan.users, f.qualified)
		}
		frontier = append(frontier, callers...)
	}
	slices.Sort(scan.users)
	scan.users = slices.Compact(scan.users)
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

func headLockFormOf(use ast.Node, named string, parents []ast.Node, directory string) (headLockForm, bool) {
	if strings.HasSuffix(directory, "internal/dispatch/store") {
		for _, parent := range parents {
			if decl, ok := parent.(*ast.FuncDecl); ok && decl.Name.Name == "PullRequestHeadLockOf" {
				return "", true
			}
		}
	}
	parent := parents[len(parents)-1]
	if call, ok := parent.(*ast.CallExpr); ok && call.Fun == use && named == "PullRequestHeadLockOf" && len(parents) > 1 {
		if outer, ok := parents[len(parents)-2].(*ast.CallExpr); ok && slices.Contains(outer.Args, ast.Expr(call)) {
			form, read := headLockCallForms[named][calledName(outer)]
			return form, read
		}
		return "", false
	}
	if call, ok := parent.(*ast.CallExpr); ok && named == "PullRequestHeadAdvisoryKey" && slices.Contains(call.Args, use.(ast.Expr)) {
		form, read := headLockCallForms[named][calledName(call)]
		return form, read
	}
	if sum, ok := parent.(*ast.BinaryExpr); ok && named == "PullRequestHeadLockKey" && sum.Op == token.ADD && sum.Y == use {
		if before := lastText(sum.X); before != "" {
			if match := sqlTakeBefore.FindStringSubmatch(strings.TrimRight(before, " \t\n")); match != nil {
				return headLockSQLForms[match[1]], true
			}
		}
	}
	return "", false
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
// form of take that the server takes (a wait in its Modes, a shared try in its key rule), and no
// form that none takes. A use of those names that the check cannot read as a take fails, and so
// does a file that spells the key's text itself, so a new form of take cannot go past it unread. A
// take or a call of a lock helper outside a function fails too, since it has no user to name.
//
// The row's Guards also names, as package.Function or package.Type.Method, each user of the lock:
// each function that takes it, unless that function is a lock helper (a function whose name starts
// with lock, Lock or share and a capital), whose users are the functions that call it, by its name in
// its own package or through its package's import in another one, up to the first caller that is no
// helper. The check does not follow the callers of a method, so a helper method is itself a user.
func TestEachTakeOfThePullRequestHeadLockIsAModeOfItsRow(t *testing.T) {
	t.Parallel()
	scan, err := scanHeadLock(envoySources(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range scan.faults {
		t.Error(fault)
	}
	if len(scan.takes) == 0 || len(scan.users) == 0 {
		t.Fatalf("the check found %d takes and %d users of the pull request head lock, so it read nothing", len(scan.takes), len(scan.users))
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
	for _, user := range scan.users {
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(user) + `\b`).MatchString(PullRequestLinkRead.Guards) {
			t.Errorf("%s takes the pull request head lock, and the Guards of the row %s does not name it", user, PullRequestLinkRead.Name)
		}
	}
}

// TestTheHeadLockCheckReadsEachFormOfATake gives the check planted files: one with each form of take
// that the server uses and one use that is no take the check can read; an exported Lock function of
// store that takes the lock through a helper, and a method of store that calls that helper; callers
// of the Lock function in another package through its import and through an alias, and one through
// another package of the same name; a take in a constant outside any function; and a file that
// spells the key's text.
func TestTheHeadLockCheckReadsEachFormOfATake(t *testing.T) {
	t.Parallel()
	const (
		planted   = "packages/envoy/internal/dispatch/planted/planted.go"
		wrapper   = "packages/envoy/internal/dispatch/store/planted.go"
		caller    = "packages/envoy/internal/dispatch/other/caller.go"
		level     = "packages/envoy/internal/dispatch/other/level.go"
		aliased   = "packages/envoy/internal/dispatch/other/aliased.go"
		unrelated = "packages/envoy/internal/dispatch/other/unrelated.go"
		spelled   = "packages/envoy/internal/dispatch/other/spelled.go"
		store     = `"github.com/sjawhar/envoy/internal/dispatch/store"`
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
			"func LockPlantedHead(ctx context.Context, tx pgx.Tx, repo string, number int) error {\n" +
			"\treturn lockPlantedHead(ctx, tx, repo, number)\n}\n\n" +
			"func lockPlantedHead(ctx context.Context, tx pgx.Tx, repo string, number int) error {\n" +
			"\treturn LockAdvisory(ctx, tx, PullRequestHeadLockOf(repo, number))\n}\n\n" +
			"func (p *Pool) Settle() error { return lockPlantedHead(ctx, tx, repo, 7) }\n"),
		caller:    []byte("package other\n\nimport " + store + "\n\nfunc (s *S) Retire() { _ = store.LockPlantedHead(ctx, tx, repo, 7) }\n"),
		level:     []byte("package other\n\nimport " + store + "\n\nconst lockSQL = `select pg_advisory_xact_lock(` + store.PullRequestHeadLockKey + `)`\n"),
		aliased:   []byte("package other\n\nimport st " + store + "\n\nfunc Aliased() { _ = st.LockPlantedHead(ctx, tx, repo, 7) }\n"),
		unrelated: []byte("package other\n\nimport store \"example.com/elsewhere/store\"\n\nfunc Unrelated() { _ = store.LockPlantedHead(ctx, tx, repo, 7) }\n"),
		spelled:   []byte("package other\n\nconst key = `hashtextextended('" + headLockKeyText + "' || $1, 0)`\n"),
	}
	scan, err := scanHeadLock(files)
	if err != nil {
		t.Fatal(err)
	}
	want := []headLockTake{{level + ":5", headLockWait}, {planted + ":3", headLockWait}, {planted + ":4", headLockSharedWait},
		{planted + ":5", headLockWait}, {planted + ":6", headLockSharedTry}, {planted + ":7", headLockSharedWait}, {wrapper + ":8", headLockWait}}
	if !slices.Equal(scan.takes, want) {
		t.Errorf("the check read the takes %v, want %v", scan.takes, want)
	}
	if want := []string{"other.Aliased", "other.S.Retire", "planted.a", "planted.b", "planted.c", "planted.d", "planted.e", "store.Pool.Settle"}; !slices.Equal(scan.users, want) {
		t.Errorf("the check read the users %q, want %q", scan.users, want)
	}
	if len(scan.faults) != 3 || !strings.HasPrefix(scan.faults[0], spelled+" spells the key") ||
		!strings.Contains(scan.faults[1], planted+":8 uses PullRequestHeadLockKey") ||
		scan.faults[2] != path.Dir(level)+" takes the pull request head lock outside a function, so the check cannot name its user" {
		t.Errorf("the check found the faults %q, want one for %s, one at %s:8 and one for the constant of %s", scan.faults, spelled, planted, level)
	}
}
