package textcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// TestEveryKeyATurnOpeningTakesHasItsRowsTry holds the registry to what store's turn queue tries:
// in a write's opening (Pool.BeginInTurn) the queue tries each key that the opening takes, in the
// mode in which the opening takes it. It reads, in every non-test file of package store, each
// exported function that calls lockAdvisories, with each mode it passes there, and each mode in
// which store takes owners (ownerLockLevel). A level that names no mode fails, unless store only
// reads its fields and methods, in functions that do not call lockOwnersAt, as TryLockOwners reads
// ownerLockTry's; so does a level whose type a slice or map literal leaves out. Then it reads each
// direct call of such a function in internal/dispatch and cmd/dispatch, in an opening or not, with
// the key it names, a constant or an AdvisoryLock literal that its file binds to that name once,
// and holds each owner row of the registry (owner-lock/) to each owner mode. It fails for a mode it
// cannot read, for a key that no row's key form names, and for a row that lists no try in a mode
// in which it is taken (advisorystore.Row.Tries), so a row without its try fails here and not in a
// request.
func TestEveryKeyATurnOpeningTakesHasItsRowsTry(t *testing.T) {
	t.Parallel()
	const storeDir = "../dispatch/store"
	code := readPackages(t, []string{"../dispatch", "../../cmd/dispatch"})
	takers, ownerModes := code.turnTakes(t, storeDir)
	if len(takers) == 0 || len(ownerModes) == 0 {
		t.Fatalf("store takes advisory keys through %v and owners in %v: want both found", takers, ownerModes)
	}
	type take struct {
		row  *advisorystore.Row
		mode advisorystore.Mode
	}
	sites := map[take][]string{}
	owners := 0
	for _, row := range advisorystore.Rows {
		if !strings.HasPrefix(row.Name, "owner-lock/") {
			continue
		}
		owners++
		for _, mode := range ownerModes {
			sites[take{row, mode}] = append(sites[take{row, mode}], "store's "+modeWord(mode)+" owner locks")
		}
	}
	if owners == 0 {
		t.Fatal("the registry lists no owner-lock/ row")
	}
	calls := 0
	for _, file := range code.files {
		stores := importNames(file.ast, "github.com/sjawhar/envoy/internal/dispatch/store")
		inStore := file.dir == storeDir
		locals := localLocks(file.ast)
		ast.Inspect(file.ast, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, ok := calledFromStore(call.Fun, stores, inStore)
			modes, taker := takers[name]
			if !ok || !taker {
				return true
			}
			calls++
			at := code.fileSet.Position(call.Pos()).String()
			if len(call.Args) < 3 {
				t.Errorf("%s: store.%s names no key", at, name)
				return true
			}
			arg := call.Args[2]
			if local, ok := arg.(*ast.Ident); ok && len(locals[local.Name]) == 1 {
				arg = locals[local.Name][0]
			}
			key, ok := code.keyOf(arg, file.dir, stores, storeDir)
			if !ok {
				t.Errorf("%s: store.%s takes a key that this test cannot read as a constant", at, name)
				return true
			}
			row, problem := rowOfKey(key)
			if row == nil {
				t.Errorf("%s: store.%s takes %s, which %s", at, name, key, problem)
				return true
			}
			for _, mode := range modes {
				sites[take{row, mode}] = append(sites[take{row, mode}], at)
			}
			return true
		})
	}
	if calls == 0 {
		t.Fatalf("of %d files, none calls %v", len(code.files), takers)
	}
	for taken, at := range sites {
		if !taken.row.Tries(taken.mode) {
			t.Errorf("a turn's opening takes %s %s (%s), and the row lists no try in that mode", taken.row.Name, modeWord(taken.mode), strings.Join(at, ", "))
		}
	}
}

func modeWord(mode advisorystore.Mode) string {
	if mode == advisorystore.Shared {
		return "shared"
	}
	return "exclusive"
}

var turnModes = map[string]advisorystore.Mode{"turnExclusive": advisorystore.Exclusive, "turnShared": advisorystore.Shared}

func (code *packages) turnTakes(t *testing.T, storeDir string) (takers map[string][]advisorystore.Mode, ownerModes []advisorystore.Mode) {
	t.Helper()
	takers = map[string][]advisorystore.Mode{}
	modeOf := func(expr ast.Expr, what string) (advisorystore.Mode, bool) {
		if name, ok := expr.(*ast.Ident); ok {
			if mode, ok := turnModes[name.Name]; ok {
				return mode, true
			}
		}
		t.Errorf("%s: %s takes its keys in a mode that is neither turnExclusive nor turnShared", code.fileSet.Position(expr.Pos()), what)
		return 0, false
	}
	type modeless struct {
		variable string
		at       token.Pos
	}
	var modelessLevels []modeless
	for _, file := range code.files {
		if file.dir != storeDir {
			continue
		}
		for _, declared := range file.ast.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok || function.Recv != nil || !function.Name.IsExported() || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && len(call.Args) > 3 {
					if callee, ok := call.Fun.(*ast.Ident); ok && callee.Name == "lockAdvisories" {
						if mode, ok := modeOf(call.Args[3], "store."+function.Name.Name); ok && !slices.Contains(takers[function.Name.Name], mode) {
							takers[function.Name.Name] = append(takers[function.Name.Name], mode)
						}
					}
				}
				return true
			})
		}
		bound := map[*ast.CompositeLit]string{}
		ast.Inspect(file.ast, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.ValueSpec:
				for i, name := range node.Names {
					if i < len(node.Values) {
						if level := levelLiteral(node.Values[i]); level != nil {
							bound[level] = name.Name
						}
					}
				}
			case *ast.CompositeLit:
				for _, elided := range elidedLevels(node) {
					t.Errorf("%s: an owner lock level whose type the literal leaves out, which this test cannot read; write ownerLockLevel{...}", code.fileSet.Position(elided.Pos()))
				}
				if !isOwnerLockLevel(node.Type) {
					return true
				}
				if value := fieldValue(node, "mode"); value != nil {
					if mode, ok := modeOf(value, "an owner lock level"); ok && !slices.Contains(ownerModes, mode) {
						ownerModes = append(ownerModes, mode)
					}
				} else {
					modelessLevels = append(modelessLevels, modeless{bound[node], node.Pos()})
				}
			}
			return true
		})
	}
	for _, level := range modelessLevels {
		if use := code.queueUseOf(storeDir, level.variable); use != "" {
			t.Errorf("%s: an owner lock level names no mode by key, and %s, so this test cannot tell in which mode the queue takes its owners", code.fileSet.Position(level.at), use)
		}
	}
	return takers, ownerModes
}

func isOwnerLockLevel(expr ast.Expr) bool {
	if pointer, ok := expr.(*ast.StarExpr); ok {
		expr = pointer.X
	}
	name, ok := expr.(*ast.Ident)
	return ok && name.Name == "ownerLockLevel"
}

func levelLiteral(expr ast.Expr) *ast.CompositeLit {
	if address, ok := expr.(*ast.UnaryExpr); ok {
		expr = address.X
	}
	if level, ok := expr.(*ast.CompositeLit); ok && isOwnerLockLevel(level.Type) {
		return level
	}
	return nil
}

func elidedLevels(outer *ast.CompositeLit) []ast.Expr {
	var element ast.Expr
	switch kind := outer.Type.(type) {
	case *ast.ArrayType:
		element = kind.Elt
	case *ast.MapType:
		element = kind.Value
	}
	if !isOwnerLockLevel(element) {
		return nil
	}
	var elided []ast.Expr
	for _, value := range outer.Elts {
		if pair, ok := value.(*ast.KeyValueExpr); ok {
			value = pair.Value
		}
		if level, ok := value.(*ast.CompositeLit); ok && level.Type == nil {
			elided = append(elided, level)
		}
	}
	return elided
}

func (code *packages) queueUseOf(storeDir, variable string) string {
	if variable == "" {
		return "it is bound to no variable"
	}
	for _, file := range code.files {
		if file.dir != storeDir {
			continue
		}
		var stack []ast.Node
		use := ""
		ast.Inspect(file.ast, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if use != "" {
				return false
			}
			if ident, ok := node.(*ast.Ident); ok && ident.Name == variable && len(stack) > 0 {
				use = code.levelUse(ident, stack)
			}
			stack = append(stack, node)
			return true
		})
		if use != "" {
			return use
		}
	}
	return ""
}

func (code *packages) levelUse(ident *ast.Ident, stack []ast.Node) string {
	at := code.fileSet.Position(ident.Pos())
	switch parent := stack[len(stack)-1].(type) {
	case *ast.ValueSpec:
		if slices.Contains(parent.Names, ident) {
			return ""
		}
		return fmt.Sprintf("store uses %s as a value at %s", ident.Name, at)
	case *ast.SelectorExpr:
		if parent.X != ident {
			return fmt.Sprintf("store uses %s as a value at %s", ident.Name, at)
		}
	default:
		return fmt.Sprintf("store uses %s as a value at %s", ident.Name, at)
	}
	for i := len(stack) - 1; i >= 0; i-- {
		function, ok := stack[i].(*ast.FuncDecl)
		if !ok {
			continue
		}
		if function.Name.Name == "lockOwnersAt" || callsLockOwnersAt(function.Body) {
			return fmt.Sprintf("store reads %s in %s, which reaches lockOwnersAt, at %s", ident.Name, function.Name.Name, at)
		}
		break
	}
	return ""
}

func callsLockOwnersAt(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if callee, ok := call.Fun.(*ast.Ident); ok && callee.Name == "lockOwnersAt" {
				found = true
			}
		}
		return !found
	})
	return found
}

func calledFromStore(fun ast.Expr, stores map[string]bool, inStore bool) (string, bool) {
	switch callee := fun.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := callee.X.(*ast.Ident); ok && stores[pkg.Name] {
			return callee.Sel.Name, true
		}
	case *ast.Ident:
		return callee.Name, inStore
	}
	return "", false
}

var (
	hashedKey    = regexp.MustCompile(`^(hashtext|hashtextextended)\('((?:[^']|'')*)' \|\| (?:lower\(\$1\)|\$1)(, 0)?\)$`)
	namedPairKey = regexp.MustCompile(`^hashtext\('((?:[^']|'')*)'\), hashtext\(\$1\)$`)
)

func rowOfKey(key string) (*advisorystore.Row, string) {
	first, second := advisorystore.KeyPart{}, advisorystore.KeyPart{}
	if match := namedPairKey.FindStringSubmatch(key); match != nil {
		first = advisorystore.KeyPart{Form: advisorystore.HashLiteral, Text: strings.ReplaceAll(match[1], "''", "'")}
		second = advisorystore.KeyPart{Form: advisorystore.HashInput}
	} else {
		match := hashedKey.FindStringSubmatch(key)
		if match == nil || (match[1] == "hashtextextended") != (match[3] != "") {
			return nil, "is no hash of one input, nor a hashed name and a hashed input"
		}
		first = advisorystore.KeyPart{Form: advisorystore.HashInput, Text: strings.ReplaceAll(match[2], "''", "'")}
		if match[1] == "hashtextextended" {
			first.Form = advisorystore.ExtendedHashInput
		}
	}
	var found []*advisorystore.Row
	for _, row := range advisorystore.Rows {
		if row.Key.First.Form == first.Form && row.Key.First.Text == first.Text &&
			row.Key.Second.Form == second.Form && row.Key.Second.Text == second.Text {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		return nil, "is the key form of " + strconv.Itoa(len(found)) + " registry rows, want one"
	}
	return found[0], ""
}

func localLocks(file *ast.File) map[string][]ast.Expr {
	locks := map[string][]ast.Expr{}
	ast.Inspect(file, func(node ast.Node) bool {
		if assign, ok := node.(*ast.AssignStmt); ok && len(assign.Lhs) == len(assign.Rhs) {
			for i, target := range assign.Lhs {
				if name, ok := target.(*ast.Ident); ok && lockKeyField(assign.Rhs[i]) != nil {
					locks[name.Name] = append(locks[name.Name], assign.Rhs[i])
				}
			}
		}
		return true
	})
	return locks
}

type parsedFile struct {
	dir string
	ast *ast.File
}

type packages struct {
	fileSet *token.FileSet
	files   []parsedFile
	consts  map[string]map[string]ast.Expr
	locks   map[string]map[string]ast.Expr
}

func readPackages(t *testing.T, roots []string) *packages {
	t.Helper()
	code := &packages{consts: map[string]map[string]ast.Expr{}, locks: map[string]map[string]ast.Expr{}}
	_, err := goFiles(roots, false, func(at string, file *ast.File, fileSet *token.FileSet) {
		code.fileSet = fileSet
		dir := filepath.ToSlash(filepath.Dir(at))
		code.files = append(code.files, parsedFile{dir, file})
		if code.consts[dir] == nil {
			code.consts[dir], code.locks[dir] = map[string]ast.Expr{}, map[string]ast.Expr{}
		}
		for _, declared := range file.Decls {
			switch declared := declared.(type) {
			case *ast.GenDecl:
				if declared.Tok != token.CONST {
					continue
				}
				for _, spec := range declared.Specs {
					values := spec.(*ast.ValueSpec)
					for i, name := range values.Names {
						if i < len(values.Values) {
							code.consts[dir][name.Name] = values.Values[i]
						}
					}
				}
			case *ast.FuncDecl:
				if key := advisoryLockKey(declared); key != nil {
					code.locks[dir][declared.Name.Name] = key
				}
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func advisoryLockKey(function *ast.FuncDecl) ast.Expr {
	if function.Recv != nil || function.Body == nil || len(function.Body.List) != 1 {
		return nil
	}
	returned, ok := function.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(returned.Results) != 1 {
		return nil
	}
	return lockKeyField(returned.Results[0])
}

func lockKeyField(expr ast.Expr) ast.Expr {
	literal, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	switch named := literal.Type.(type) {
	case *ast.Ident:
		ok = named.Name == "AdvisoryLock"
	case *ast.SelectorExpr:
		ok = named.Sel.Name == "AdvisoryLock"
	default:
		ok = false
	}
	if !ok {
		return nil
	}
	return fieldValue(literal, "Key")
}

func fieldValue(literal *ast.CompositeLit, name string) ast.Expr {
	for _, element := range literal.Elts {
		if field, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := field.Key.(*ast.Ident); ok && key.Name == name {
				return field.Value
			}
		}
	}
	return nil
}

func (code *packages) keyOf(expr ast.Expr, dir string, stores map[string]bool, storeDir string) (string, bool) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		text, err := strconv.Unquote(expr.Value)
		return text, err == nil && expr.Kind == token.STRING
	case *ast.ParenExpr:
		return code.keyOf(expr.X, dir, stores, storeDir)
	case *ast.BinaryExpr:
		left, ok := code.keyOf(expr.X, dir, stores, storeDir)
		right, also := code.keyOf(expr.Y, dir, stores, storeDir)
		return left + right, ok && also && expr.Op == token.ADD
	case *ast.Ident:
		if value, ok := code.consts[dir][expr.Name]; ok {
			return code.keyOf(value, dir, stores, storeDir)
		}
	case *ast.SelectorExpr:
		if pkg, ok := expr.X.(*ast.Ident); ok && stores[pkg.Name] {
			if value, ok := code.consts[storeDir][expr.Sel.Name]; ok {
				return code.keyOf(value, storeDir, nil, storeDir)
			}
		}
	case *ast.CompositeLit:
		if key := lockKeyField(expr); key != nil {
			return code.keyOf(key, dir, stores, storeDir)
		}
	case *ast.CallExpr:
		switch callee := expr.Fun.(type) {
		case *ast.SelectorExpr:
			if pkg, ok := callee.X.(*ast.Ident); ok && stores[pkg.Name] {
				if key, ok := code.locks[storeDir][callee.Sel.Name]; ok {
					return code.keyOf(key, storeDir, nil, storeDir)
				}
			}
		case *ast.Ident:
			if key, ok := code.locks[dir][callee.Name]; ok {
				return code.keyOf(key, dir, stores, storeDir)
			}
		}
	}
	return "", false
}
