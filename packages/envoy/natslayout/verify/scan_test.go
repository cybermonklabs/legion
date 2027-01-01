package verify

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

var reviewedTranslators = []string{"CanonicalTopic", "LegacyTwin"}

// TestEveryConstantSubjectUnderACaptureLiesUnderARow scans the module's production Go source for
// every constant string value under a capture of the notification stream or of the control store
// that the family table governs, and judges each by the family table: no hand-kept list of
// constructors decides it.
func TestEveryConstantSubjectUnderACaptureLiesUnderARow(t *testing.T) {
	m := loadModule(t, moduleRoot(t))

	t.Run("head-positive", func(t *testing.T) {
		s := m.scan(t)
		require.NotZero(t, s.kept, "UNKNOWN: the scan found no value under %s, so it read nothing", bus.KeptTopicPrefix)
		require.Empty(t, s.findings, "constant subjects under a governed capture that no family row covers")
		busPath := m.path + "/internal/bus"
		for _, lane := range []string{"role.", "cursor.", "for.", "expired."} {
			require.Contains(t, s.judged, busPath+" "+bus.KeptTopicPrefix+lane, "the scan judged no such value in internal/bus")
		}
		for _, translator := range reviewedTranslators {
			require.Contains(t, s.translated, translator, "the scan passed no construction inside %s", translator)
		}
		require.NotZero(t, s.refused, "the scan passed no pattern inside natsgrant's %s", denyTable)
	})

	fixture := func(t *testing.T, body string) *scanResult {
		t.Helper()
		return m.scanFixtureIn(t, "scanfixture", scanFixtureHeader+body)
	}
	t.Run("translator-result-appended", func(t *testing.T) {
		s := fixture(t, `func Kept(topic string) string {
	canonical, _ := contracts.CanonicalTopic(topic)
	return bus.KeptTopicPrefix + canonical
}`)
		require.Empty(t, s.findings)
	})
	t.Run("parameter-appended", func(t *testing.T) {
		s := fixture(t, `func Kept(topic string) string {
	_, _ = contracts.CanonicalTopic(topic)
	return bus.KeptTopicPrefix + topic
}`)
		require.Len(t, s.findings, 1, "%v", s.findings)
	})
	t.Run("uncovered-constant-constructor", func(t *testing.T) {
		s := fixture(t, `func KeptZZ(s string) string { _ = contracts.CanonicalTopic; return bus.KeptTopicPrefix + "zz." + s }`)
		require.Len(t, s.findings, 1, "%v", s.findings)
	})
	t.Run("deny-table", func(t *testing.T) {
		const table = `func protectedFamilies() string { _ = contracts.CanonicalTopic; return bus.KeptTopicPrefix + "zz.>" }`
		const beside = `func otherFamilies() string { _ = contracts.CanonicalTopic; return bus.KeptTopicPrefix + "zz.>" }`
		require.Empty(t, m.scanFixtureIn(t, "natsgrant", scanFixtureHeader+table).findings, "natsgrant's deny table")
		require.Len(t, m.scanFixtureIn(t, "natsgrant", scanFixtureHeader+beside).findings, 1, "natsgrant outside its deny table")
		require.Len(t, fixture(t, table).findings, 1, "a function of the table's name in another package")
	})
	t.Run("uncovered-named-constant", func(t *testing.T) {
		s := fixture(t, `var _ = contracts.CanonicalTopic

const keptZZ = bus.KeptTopicPrefix + "zz."`)
		require.Len(t, s.findings, 1, "%v", s.findings)
	})
	t.Run("uncovered-subject-of-a-functions-own-parts", func(t *testing.T) {
		s := fixture(t, `func Fence() string { _ = contracts.CanonicalTopic; return "notifications.en" + "voy.control.fanout.fence.0" }`)
		require.Len(t, s.findings, 1, "%v", s.findings)
	})
	t.Run("uncovered-control-constant", func(t *testing.T) {
		s := fixture(t, `var _ = contracts.CanonicalTopic

const controlFanoutFence = "notifications.envoy.control.fanout.fence.0"`)
		require.Len(t, s.findings, 1, "%v", s.findings)
	})
	t.Run("covered-constructor-and-filters", func(t *testing.T) {
		s := fixture(t, `func Kept(role string, subject string) (string, bool) {
	_ = contracts.CanonicalTopic
	if !strings.HasPrefix(subject, bus.KeptTopicPrefix) {
		return bus.KeptTopicPrefix + ">", false
	}
	return bus.KeptTopicPrefix + "role." + role, true
}`)
		require.Empty(t, s.findings)
	})
	t.Run("prefix-outside-a-filter", func(t *testing.T) {
		s := fixture(t, `func Kept(subject string) bool {
	_ = contracts.CanonicalTopic
	return strings.Contains(subject, bus.KeptTopicPrefix)
}`)
		require.Len(t, s.findings, 1, "%v", s.findings)
	})
	t.Run("pattern-outside-a-filter", func(t *testing.T) {
		s := fixture(t, `var _ = contracts.CanonicalTopic

const keptAll = "notifications.envoy.kept.>"

func All() []string { return []string{keptAll} }`)
		require.Len(t, s.findings, 1, "%v", s.findings)
	})
	t.Run("cut-prefix-filter", func(t *testing.T) {
		s := fixture(t, `func Lane(subject string) (string, bool) {
	_ = contracts.CanonicalTopic
	return strings.CutPrefix(subject, bus.KeptTopicPrefix)
}`)
		require.Empty(t, s.findings)
	})
	t.Run("trim-prefix-filter", func(t *testing.T) {
		s := fixture(t, `func Lane(subject string) string {
	_ = contracts.CanonicalTopic
	return strings.TrimPrefix(subject, bus.KeptTopicPrefix)
}`)
		require.Empty(t, s.findings)
	})
}

const scanFixtureHeader = `package scanfixture

import (
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = strings.HasPrefix

`

type scanModule struct {
	path     string
	fset     *token.FileSet
	packages map[string]*scanPackage
	order    []string
	checked  map[string]*types.Package
	infos    map[string]*types.Info
	captures []governedCapture
	// starts names each package-level constant of the module that can begin a governed subject.
	starts map[string]bool
}

type scanPackage struct {
	path    string
	files   []*ast.File
	imports []string
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "no go.mod above the test's directory")
		dir = parent
	}
}

func loadModule(t *testing.T, root string) *scanModule {
	t.Helper()
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)
	m := &scanModule{
		fset: token.NewFileSet(), packages: map[string]*scanPackage{}, checked: map[string]*types.Package{},
		infos: map[string]*types.Info{}, captures: governedCaptures(), starts: map[string]bool{},
	}
	for line := range strings.Lines(string(mod)) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			m.path = strings.Trim(strings.TrimSpace(path), `"`)
			break
		}
	}
	require.NotEmpty(t, m.path, "go.mod names no module")
	dispatch := filepath.Join(root, "../../dispatch")
	visit := func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch name := d.Name(); {
			case path == root || path == dispatch:
				return nil
			case name == "testdata" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_"):
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		if ok, err := build.Default.MatchFile(dir, filepath.Base(path)); err != nil || !ok {
			return err
		}
		file, err := parser.ParseFile(m.fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return err
		}
		importPath := m.path
		if moved, ok := strings.CutPrefix(filepath.ToSlash(rel), "../../dispatch"); ok {
			importPath += "/internal/dispatch" + moved
		} else if rel != "." {
			importPath += "/" + filepath.ToSlash(rel)
		}
		p := m.packages[importPath]
		if p == nil {
			p = &scanPackage{path: importPath}
			m.packages[importPath] = p
		}
		p.files = append(p.files, file)
		for _, spec := range file.Imports {
			if imported, err := strconv.Unquote(spec.Path.Value); err == nil && !slices.Contains(p.imports, imported) {
				p.imports = append(p.imports, imported)
			}
		}
		return nil
	}
	for _, tree := range []string{root, dispatch} {
		if err = filepath.WalkDir(tree, visit); err != nil {
			break
		}
	}
	require.NoError(t, err)

	core := []string{m.path + "/internal/bus", m.path + "/internal/contracts"}
	for _, path := range core {
		require.Contains(t, m.packages, path, "the module holds no %s", path)
	}
	for path, p := range m.packages {
		if slices.Contains(core, path) || slices.ContainsFunc(p.imports, func(i string) bool { return slices.Contains(core, i) }) {
			m.order = append(m.order, path)
		}
	}
	slices.Sort(m.order)
	visited := map[string]bool{}
	var check func(path string)
	check = func(path string) {
		if visited[path] {
			return
		}
		visited[path] = true
		p := m.packages[path]
		for _, imported := range p.imports {
			if _, ok := m.packages[imported]; ok {
				check(imported)
			}
		}
		m.checked[path] = m.declare(p.path, p.files)
	}
	for _, path := range m.order {
		check(path)
	}
	for _, path := range m.order {
		m.infos[path] = m.checkGoverned(path, m.packages[path].files)
	}
	return m
}

// check type-checks a package into info, or its declarations alone for a nil info.
func (m *scanModule) check(path string, files []*ast.File, info *types.Info) *types.Package {
	conf := types.Config{Importer: m, Error: func(error) {}, IgnoreFuncBodies: info == nil}
	pkg, _ := conf.Check(path, m.fset, files, info)
	return pkg
}

// declare type-checks a package's declarations and adds its constants to starts.
func (m *scanModule) declare(path string, files []*ast.File) *types.Package {
	declared := m.check(path, files, nil)
	for _, name := range declared.Scope().Names() {
		if c, ok := declared.Scope().Lookup(name).(*types.Const); ok && c.Val().Kind() == constant.String && m.startsACapture(constant.StringVal(c.Val())) {
			m.starts[name] = true
		}
	}
	return declared
}

// checkGoverned type-checks a package without the functions that can build no governed subject, whose
// bodies it drops from files: most of the module's source is theirs. A constant subject begins with a
// string constant, so a function whose body holds no literal and names no constant that can begin one
// builds none.
func (m *scanModule) checkGoverned(path string, files []*ast.File) *types.Info {
	for _, file := range files {
		for _, d := range file.Decls {
			if f, ok := d.(*ast.FuncDecl); ok && f.Body != nil && !m.holdsAStart(f.Body) {
				f.Body = nil
			}
		}
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}
	m.check(path, files, info)
	return info
}

func (m *scanModule) holdsAStart(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			found = found || m.starts[n.Name]
		case *ast.BasicLit:
			value, err := strconv.Unquote(n.Value)
			found = found || (n.Kind == token.STRING && err == nil && m.startsACapture(value))
		}
		return !found
	})
	return found
}

func (m *scanModule) startsACapture(value string) bool {
	return value != "" && slices.ContainsFunc(m.captures, func(c governedCapture) bool {
		return strings.HasPrefix(value, c.prefix) || strings.HasPrefix(c.prefix, value)
	})
}

// Import is each module package already checked, and an empty package for any other.
func (m *scanModule) Import(path string) (*types.Package, error) {
	if pkg, ok := m.checked[path]; ok {
		return pkg, nil
	}
	pkg := types.NewPackage(path, filepath.Base(path))
	pkg.MarkComplete()
	return pkg, nil
}

type scanResult struct {
	findings   []string
	judged     []string
	translated []string
	kept       int
	refused    int
}

func (m *scanModule) scan(t *testing.T) *scanResult {
	t.Helper()
	s := &scanResult{}
	for _, path := range m.order {
		m.scanFiles(path, m.infos[path], m.packages[path].files, s)
	}
	return s
}

func (m *scanModule) scanFixtureIn(t *testing.T, dir, source string) *scanResult {
	t.Helper()
	file, err := parser.ParseFile(m.fset, "scanfixture.go", source, parser.SkipObjectResolution)
	require.NoError(t, err)
	files := []*ast.File{file}
	m.declare(m.path+"/scanfixture", files)
	info := m.checkGoverned(m.path+"/scanfixture", files)
	s := &scanResult{}
	m.scanFiles(m.path+"/"+dir, info, files, s)
	return s
}

type governedCapture struct {
	pattern, prefix string
	whole           bool
}

func governedCaptures() []governedCapture {
	var out []governedCapture
	for _, c := range slices.Concat(bus.StreamCarriedSubjects(), controlCaptures()) {
		if !slices.ContainsFunc(governed, func(space string) bool { return subjectUnder(c, space) }) || !strings.HasSuffix(c, ".>") {
			continue
		}
		_, whole := Covered(c)
		out = append(out, governedCapture{pattern: c, prefix: strings.TrimSuffix(c, ">"), whole: whole})
	}
	return out
}

func (m *scanModule) scanFiles(path string, info *types.Info, files []*ast.File, s *scanResult) {
	contracts := m.path + "/internal/contracts"
	for _, file := range files {
		var stack []ast.Node
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			parent := ast.Node(nil)
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, n)
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			if path == m.path+"/natsgrant" && insideFunc(stack, denyTable) {
				if value, ok := stringConstant(info, e); ok && strings.HasPrefix(value, bus.KeptTopicPrefix) {
					s.refused++
				}
				return true
			}
			translator := enclosingTranslator(stack, path == contracts)
			if bin, ok := e.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
				m.judgeAppend(info, bin, stack, translator, s)
			}
			value, ok := stringConstant(info, e)
			if !ok {
				return true
			}
			for _, c := range m.captures {
				if !strings.HasPrefix(value, c.prefix) && value != c.pattern {
					continue
				}
				if strings.HasPrefix(value, bus.KeptTopicPrefix) {
					s.kept++
				}
				where := m.fset.Position(e.Pos()).String()
				bare := value == c.prefix || value == c.pattern
				if bare && isLeftOperand(parent, e) {
					break
				}
				if bare && !c.whole {
					if translator != "" {
						s.translated = append(s.translated, translator)
					} else if !filterUse(info, parent, e, path == contracts) && !constDeclaration(stack) {
						s.findings = append(s.findings, fmt.Sprintf("%s: %q is the capture %s's own pattern or prefix outside a filter", where, value, c.pattern))
					}
					break
				}
				s.judged = append(s.judged, path+" "+value)
				if _, ok := Covered(subjectOf(value)); !ok {
					s.findings = append(s.findings, fmt.Sprintf("%s: %q lies under no family row", where, value))
				}
				break
			}
			return true
		})
	}
}

func (m *scanModule) judgeAppend(info *types.Info, bin *ast.BinaryExpr, stack []ast.Node, translator string, s *scanResult) {
	left, ok := stringConstant(info, bin.X)
	if !ok {
		return
	}
	if _, constant := stringConstant(info, bin.Y); constant {
		return
	}
	for _, c := range m.captures {
		if c.whole || left != c.prefix {
			continue
		}
		switch {
		case translator != "":
			s.translated = append(s.translated, translator)
		case m.translatorResult(info, bin.Y, stack):
		default:
			s.findings = append(s.findings, fmt.Sprintf("%s: a value that is not constant appended to %q outside the reviewed translators", m.fset.Position(bin.Pos()), left))
		}
	}
}

func (m *scanModule) translatorResult(info *types.Info, y ast.Expr, stack []ast.Node) bool {
	ident, ok := ast.Unparen(y).(*ast.Ident)
	if !ok {
		return false
	}
	v := info.Uses[ident]
	if v == nil {
		return false
	}
	var body *ast.BlockStmt
	for k := len(stack) - 1; k >= 0 && body == nil; k-- {
		switch f := stack[k].(type) {
		case *ast.FuncDecl:
			body = f.Body
		case *ast.FuncLit:
			body = f.Body
		}
	}
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) == 0 || len(assign.Rhs) != 1 {
			return !found
		}
		lhs, ok := assign.Lhs[0].(*ast.Ident)
		if !ok || (info.Defs[lhs] != v && info.Uses[lhs] != v) {
			return !found
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok {
			return !found
		}
		if fn := calledFunc(info, call); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == m.path+"/internal/contracts" && slices.Contains(reviewedTranslators, fn.Name()) {
			found = true
		}
		return !found
	})
	return found
}

func calledFunc(info *types.Info, call *ast.CallExpr) *types.Func {
	var ident *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		ident = fun
	case *ast.SelectorExpr:
		ident = fun.Sel
	default:
		return nil
	}
	fn, _ := info.Uses[ident].(*types.Func)
	return fn
}

func enclosingTranslator(stack []ast.Node, inContracts bool) string {
	if !inContracts {
		return ""
	}
	for _, name := range reviewedTranslators {
		if insideFunc(stack, name) {
			return name
		}
	}
	return ""
}

// denyTable is the function of natsgrant whose patterns grants refuse. A pattern there can name a
// family no program publishes yet; the publisher's own constant is still judged.
const denyTable = "protectedFamilies"

func insideFunc(stack []ast.Node, name string) bool {
	return slices.ContainsFunc(stack, func(n ast.Node) bool {
		f, ok := n.(*ast.FuncDecl)
		return ok && f.Recv == nil && f.Name.Name == name
	})
}

func stringConstant(info *types.Info, e ast.Expr) (string, bool) {
	tv, ok := info.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

func isLeftOperand(parent ast.Node, e ast.Expr) bool {
	bin, ok := parent.(*ast.BinaryExpr)
	return ok && bin.Op == token.ADD && bin.X == e
}

func filterUse(info *types.Info, parent ast.Node, e ast.Expr, inContracts bool) bool {
	if bin, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && bin.Op == token.ADD {
		right, ok := stringConstant(info, bin.Y)
		return ok && right == ">"
	}
	switch p := parent.(type) {
	case *ast.CallExpr:
		if sel, ok := ast.Unparen(p.Fun).(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok {
				if name, ok := info.Uses[pkg].(*types.PkgName); ok && name.Imported().Path() == "strings" {
					return slices.Contains([]string{"HasPrefix", "CutPrefix", "TrimPrefix"}, sel.Sel.Name)
				}
			}
		}
	case *ast.KeyValueExpr:
		key, ok := p.Key.(*ast.Ident)
		return inContracts && ok && key.Name == "family" && p.Value == e
	}
	return false
}

func constDeclaration(stack []ast.Node) bool {
	for k := len(stack) - 2; k >= 0; k-- {
		switch n := stack[k].(type) {
		case *ast.ValueSpec:
			continue
		case *ast.GenDecl:
			return n.Tok == token.CONST
		case ast.Expr:
			continue
		default:
			return false
		}
	}
	return false
}

func subjectOf(value string) string {
	if strings.HasSuffix(value, ".") {
		value += ">"
	}
	tokens := strings.Split(value, ".")
	for k, tok := range tokens {
		if tok == "" || strings.ContainsAny(tok, "% \t{}") {
			tokens[k] = "*"
		}
	}
	return strings.Join(tokens, ".")
}
