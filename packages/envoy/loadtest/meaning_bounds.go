package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	meaningGraphKindsFile      = "packages/envoy/internal/dispatch/store/meaning_graph_kinds.go"
	meaningGraphKindsVar       = "MeaningGraphKinds"
	meaningGraphKindsRef       = "store." + meaningGraphKindsVar
	meaningResidencyFile       = "packages/envoy/internal/dispatch/store/meaning_vectors_residency.go"
	meaningResidencyRead       = "ReadMeaningReach"
	meaningResidencyComparison = "meaningSliceExact"
	meaningBoundsDispatchDir   = "packages/envoy/internal/dispatch"
)

type meaningSource struct {
	File   string `json:"file"`
	Symbol string `json:"symbol"`
}

type meaningBoundSource struct {
	Key       string `json:"key"`
	Column    string `json:"column"`
	Predicate string `json:"predicate"`
	Bound     int64  `json:"bound"`
	LargeWhen string `json:"large_when"`
	File      string `json:"file"`
	Symbol    string `json:"symbol"`
}

type meaningConstant struct {
	Value  int64  `json:"value"`
	Decl   string `json:"decl"`
	File   string `json:"file"`
	Symbol string `json:"symbol"`
}

type meaningBoundsRecord struct {
	Commit     string                        `json:"commit"`
	Comparison meaningSource                 `json:"comparison"`
	Bounds     map[string]meaningBoundSource `json:"bounds"`
	Constants  map[string]meaningConstant    `json:"constants,omitempty"`
}

type meaningGraphKind struct {
	key, vectorKind, column, predicate string
	bound                              int64
	fields                             map[string]ast.Expr
}

func meaningGraphKindSymbol(key string) string {
	return meaningGraphKindsVar + "[" + key + "]"
}

func readMeaningBounds(repo, commit string) (meaningBoundsRecord, []meaningGraphKind, error) {
	sha, err := gitOutput(repo, "rev-parse", "--verify", "--end-of-options", commit+"^{commit}")
	if err != nil {
		return meaningBoundsRecord{}, nil, fmt.Errorf("-commit %s is no commit of %s: %w", commit, repo, err)
	}
	sha = strings.TrimSpace(sha)
	kindsFile, err := parseCommitFile(repo, sha, meaningGraphKindsFile)
	if err != nil {
		return meaningBoundsRecord{}, nil, err
	}
	kinds, err := readMeaningGraphKinds(kindsFile)
	if err != nil {
		return meaningBoundsRecord{}, nil, fmt.Errorf("%s at %s: %w", meaningGraphKindsFile, sha, err)
	}
	residencyFile, err := parseCommitFile(repo, sha, meaningResidencyFile)
	if err != nil {
		return meaningBoundsRecord{}, nil, err
	}
	exact, err := readMeaningComparison(residencyFile)
	if err != nil {
		return meaningBoundsRecord{}, nil, fmt.Errorf("%s at %s: %w", meaningResidencyFile, sha, err)
	}
	r := meaningBoundsRecord{Commit: sha, Comparison: meaningSource{File: meaningResidencyFile, Symbol: meaningResidencyComparison},
		Bounds: make(map[string]meaningBoundSource, len(kinds))}
	for _, k := range kinds {
		when, err := exact.largeWhen(k)
		if err != nil {
			return meaningBoundsRecord{}, nil, fmt.Errorf("%s at %s: %w", meaningGraphKindsFile, sha, err)
		}
		r.Bounds[k.vectorKind] = meaningBoundSource{Key: k.key, Column: k.column, Predicate: k.predicate, Bound: k.bound, LargeWhen: when, File: meaningGraphKindsFile,
			Symbol: meaningGraphKindSymbol(k.key) + ".ExactBound"}
	}
	return r, kinds, nil
}

func parseCommitFile(repo, sha, path string) (*ast.File, error) {
	src, err := gitOutput(repo, "show", sha+":"+path)
	if err != nil {
		return nil, fmt.Errorf("%s at %s cannot be read: %w", path, sha, err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("%s at %s is not Go source: %w", path, sha, err)
	}
	return file, nil
}

func readMeaningGraphKinds(file *ast.File) ([]meaningGraphKind, error) {
	list, err := meaningGraphKindsList(file)
	if err != nil {
		return nil, err
	}
	if len(list.Elts) == 0 {
		return nil, fmt.Errorf("%s lists no kind", meaningGraphKindsVar)
	}
	kinds := make([]meaningGraphKind, 0, len(list.Elts))
	for i, elt := range list.Elts {
		k, err := readMeaningGraphKind(i+1, elt)
		if err != nil {
			return nil, err
		}
		for j, other := range kinds {
			switch {
			case other.key == k.key:
				return nil, fmt.Errorf("%s lists the kind %s twice, in entries %d and %d", meaningGraphKindsVar, k.key, j+1, i+1)
			case other.vectorKind == k.vectorKind:
				return nil, fmt.Errorf("%s and %s both set VectorKind %s, which -bound bounds once", meaningGraphKindSymbol(other.key), meaningGraphKindSymbol(k.key), k.vectorKind)
			}
		}
		kinds = append(kinds, k)
	}
	return kinds, nil
}

func meaningGraphKindsList(file *ast.File) (*ast.CompositeLit, error) {
	for _, decl := range file.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			for i, name := range v.Names {
				if name.Name != meaningGraphKindsVar {
					continue
				}
				if len(v.Values) != len(v.Names) {
					return nil, fmt.Errorf("%s is declared with no literal of its entries", meaningGraphKindsVar)
				}
				list, ok := v.Values[i].(*ast.CompositeLit)
				if !ok {
					return nil, fmt.Errorf("%s is declared as %s, no literal of its entries", meaningGraphKindsVar, gotypes.ExprString(v.Values[i]))
				}
				return list, nil
			}
		}
	}
	return nil, fmt.Errorf("no var declares %s, the meaning graph kinds and their bounds", meaningGraphKindsVar)
}

func readMeaningGraphKind(n int, elt ast.Expr) (meaningGraphKind, error) {
	lit, ok := elt.(*ast.CompositeLit)
	if !ok {
		return meaningGraphKind{}, fmt.Errorf("entry %d of %s is %s, no literal of a kind's fields", n, meaningGraphKindsVar, gotypes.ExprString(elt))
	}
	k := meaningGraphKind{fields: make(map[string]ast.Expr, len(lit.Elts))}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		var field *ast.Ident
		if ok {
			field, ok = kv.Key.(*ast.Ident)
		}
		if !ok {
			return meaningGraphKind{}, fmt.Errorf("entry %d of %s sets %s by no field name", n, meaningGraphKindsVar, gotypes.ExprString(e))
		}
		k.fields[field.Name] = kv.Value
	}
	if k.key, ok = meaningStringLiteral(k.fields["Key"]); !ok || k.key == "" {
		return meaningGraphKind{}, fmt.Errorf("entry %d of %s sets %s; a kind is named by a Key of a string literal", n, meaningGraphKindsVar, meaningFieldFound(k.fields, "Key"))
	}
	if k.vectorKind, ok = meaningStringLiteral(k.fields["VectorKind"]); !ok || !slices.Contains(meaningVectorKinds, k.vectorKind) {
		return meaningGraphKind{}, fmt.Errorf("%s sets %s; -bound takes a kind meaning_vectors holds (%s)", meaningGraphKindSymbol(k.key), meaningFieldFound(k.fields, "VectorKind"), strings.Join(meaningVectorKinds, ", "))
	}
	if k.bound, ok = wholeNumberLiteral(k.fields["ExactBound"]); !ok {
		return meaningGraphKind{}, fmt.Errorf("%s sets %s; a kind's bound is a whole-number literal of 0 or more", meaningGraphKindSymbol(k.key), meaningFieldFound(k.fields, "ExactBound"))
	}
	if k.column, ok = meaningStringLiteral(k.fields["Column"]); !ok || k.column == "" {
		return meaningGraphKind{}, fmt.Errorf("%s sets %s; a graph column is a nonempty string literal", meaningGraphKindSymbol(k.key), meaningFieldFound(k.fields, "Column"))
	}
	if predicate, found := k.fields["Predicate"]; found {
		if k.predicate, ok = meaningStringLiteral(predicate); !ok {
			return meaningGraphKind{}, fmt.Errorf("%s sets %s; a graph predicate is a string literal", meaningGraphKindSymbol(k.key), meaningFieldFound(k.fields, "Predicate"))
		}
	}
	return k, nil
}

func meaningFieldFound(fields map[string]ast.Expr, name string) string {
	if e, ok := fields[name]; ok {
		return name + " to " + gotypes.ExprString(e)
	}
	return "no " + name
}

func meaningStringLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func wholeNumberLiteral(e ast.Expr) (int64, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	n, exact := constant.Int64Val(constant.MakeFromLiteral(lit.Value, lit.Kind, 0))
	return n, exact && n >= 0
}

type meaningComparison struct {
	field      string
	set, unset token.Token
}

func readMeaningComparison(file *ast.File) (meaningComparison, error) {
	funcs := map[string]*ast.FuncDecl{}
	for _, decl := range file.Decls {
		if f, ok := decl.(*ast.FuncDecl); ok && f.Recv == nil && f.Body != nil {
			funcs[f.Name.Name] = f
		}
	}
	read, compare := funcs[meaningResidencyRead], funcs[meaningResidencyComparison]
	switch {
	case read == nil:
		return meaningComparison{}, fmt.Errorf("declares no %s, the residency read whose comparison decides which side of each kind's bound is large", meaningResidencyRead)
	case !callsFunc(read.Body, meaningResidencyComparison):
		return meaningComparison{}, fmt.Errorf("%s calls no %s, so which side of each kind's bound it reads exactly cannot be read", meaningResidencyRead, meaningResidencyComparison)
	case compare == nil:
		return meaningComparison{}, fmt.Errorf("declares no %s, the comparison %s calls", meaningResidencyComparison, meaningResidencyRead)
	}
	f := meaningComparisonFunc{}
	params := 0
	for _, p := range compare.Type.Params.List {
		for _, name := range p.Names {
			params++
			if id, ok := p.Type.(*ast.Ident); ok && id.Name == "MeaningGraphKind" {
				f.kind = name.Name
			} else {
				f.copies = name.Name
			}
		}
	}
	if params != 2 || f.kind == "" || f.copies == "" {
		return meaningComparison{}, fmt.Errorf("%s is %s, not a function of a MeaningGraphKind and a count of copies", meaningResidencyComparison, gotypes.ExprString(compare.Type))
	}
	body := compare.Body.List
	switch len(body) {
	case 1:
		op, err := f.exactWhen(body[0])
		return meaningComparison{set: op}, err
	case 2:
		branch, ok := body[0].(*ast.IfStmt)
		if !ok || branch.Init != nil || branch.Else != nil || len(branch.Body.List) != 1 {
			break
		}
		field, set, err := f.emptiness(branch.Cond)
		if err != nil {
			return meaningComparison{}, err
		}
		then, err := f.exactWhen(branch.Body.List[0])
		if err != nil {
			return meaningComparison{}, err
		}
		rest, err := f.exactWhen(body[1])
		if err != nil {
			return meaningComparison{}, err
		}
		if set {
			return meaningComparison{field: field, set: then, unset: rest}, nil
		}
		return meaningComparison{field: field, set: rest, unset: then}, nil
	}
	return meaningComparison{}, fmt.Errorf("%s's body is %d statements, neither one return of %s < or <= %s.ExactBound nor an if on whether a field of %s is \"\" and two such returns",
		meaningResidencyComparison, len(body), f.copies, f.kind, f.kind)
}

func callsFunc(body *ast.BlockStmt, name string) bool {
	calls := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
				calls = true
			}
		}
		return !calls
	})
	return calls
}

type meaningComparisonFunc struct {
	kind, copies string
}

func (f meaningComparisonFunc) exactWhen(s ast.Stmt) (token.Token, error) {
	ret, ok := s.(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return 0, fmt.Errorf("%s holds a statement that is no return of one value where it returns %s < or <= %s.ExactBound", meaningResidencyComparison, f.copies, f.kind)
	}
	if b, ok := ret.Results[0].(*ast.BinaryExpr); ok && (b.Op == token.LSS || b.Op == token.LEQ) && isIdentNamed(b.X, f.copies) && f.isBound(b.Y) {
		return b.Op, nil
	}
	return 0, fmt.Errorf("%s returns %s, not %s < or <= %s.ExactBound", meaningResidencyComparison, gotypes.ExprString(ret.Results[0]), f.copies, f.kind)
}

func (f meaningComparisonFunc) isBound(e ast.Expr) bool {
	if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 && isIntegerType(call.Fun) {
		e = call.Args[0]
	}
	sel, ok := e.(*ast.SelectorExpr)
	return ok && isIdentNamed(sel.X, f.kind) && sel.Sel.Name == "ExactBound"
}

func (f meaningComparisonFunc) emptiness(cond ast.Expr) (field string, set bool, err error) {
	if b, ok := cond.(*ast.BinaryExpr); ok && (b.Op == token.NEQ || b.Op == token.EQL) {
		sel, isField := b.X.(*ast.SelectorExpr)
		if s, isString := meaningStringLiteral(b.Y); isField && isString && s == "" && isIdentNamed(sel.X, f.kind) {
			return sel.Sel.Name, b.Op == token.NEQ, nil
		}
	}
	return "", false, fmt.Errorf("%s branches on %s, not on whether a field of %s is \"\"", meaningResidencyComparison, gotypes.ExprString(cond), f.kind)
}

func (c meaningComparison) largeWhen(k meaningGraphKind) (string, error) {
	exact := c.set
	if c.field != "" {
		value := ""
		if e, ok := k.fields[c.field]; ok {
			if value, ok = meaningStringLiteral(e); !ok {
				return "", fmt.Errorf("%s sets %s to %s, no string literal, so whether %s reads it exactly below or up to its bound cannot be read",
					meaningGraphKindSymbol(k.key), c.field, gotypes.ExprString(e), meaningResidencyComparison)
			}
		}
		if value == "" {
			exact = c.unset
		}
	}
	if exact == token.LSS {
		return meaningLargeAtLeast, nil
	}
	return meaningLargeAbove, nil
}

func isIdentNamed(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func isIntegerType(t ast.Expr) bool {
	id, ok := t.(*ast.Ident)
	if !ok {
		return false
	}
	switch id.Name {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
		return true
	}
	return false
}

func gitOutput(repo string, args ...string) (string, error) {
	var stderr strings.Builder
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Stderr = repo, &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func gitBlobs(repo string, oids []string) ([][]byte, error) {
	var stderr strings.Builder
	cmd := exec.Command("git", "cat-file", "--batch")
	cmd.Dir, cmd.Stdin, cmd.Stderr = repo, strings.NewReader(strings.Join(oids, "\n")+"\n"), &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git cat-file --batch: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	blobs := make([][]byte, 0, len(oids))
	for range oids {
		header, rest, _ := bytes.Cut(out, []byte{'\n'})
		fields := strings.Fields(string(header))
		size := -1
		if len(fields) == 3 {
			size, _ = strconv.Atoi(fields[2])
		}
		if size < 0 || len(rest) <= size {
			return nil, fmt.Errorf("git cat-file --batch answered %q", header)
		}
		blobs, out = append(blobs, rest[:size]), rest[size+1:]
	}
	return blobs, nil
}

type meaningRef struct {
	pkg, name  string
	key, field string
}

func parseMeaningRef(v string) (meaningRef, error) {
	if rest, ok := strings.CutPrefix(v, meaningGraphKindsRef+"["); ok {
		key, field, ok := strings.Cut(rest, "].")
		if ok && key != "" && !strings.ContainsAny(key, "[]") && token.IsIdentifier(field) {
			return meaningRef{key: key, field: field}, nil
		}
	} else if i := strings.LastIndexByte(v, '.'); i >= 0 && !strings.ContainsAny(v, "[]") && filepath.IsLocal(v[:i]) && filepath.Clean(v[:i]) == v[:i] && token.IsIdentifier(v[i+1:]) {
		return meaningRef{pkg: v[:i], name: v[i+1:]}, nil
	}
	return meaningRef{}, fmt.Errorf("-constant %q is neither PKG.NAME, PKG a directory under %s such as api or store and NAME a Go identifier, nor %s[KEY].FIELD, KEY a kind's Key and FIELD a field its entry sets, such as L, D, OneProjectDepth or ExactBound",
		v, meaningBoundsDispatchDir, meaningGraphKindsRef)
}

func readMeaningConstants(repo, sha string, kinds []meaningGraphKind, refs []string) (map[string]meaningConstant, error) {
	pkgs := map[string]*meaningConstantPackage{}
	constants := make(map[string]meaningConstant, len(refs))
	for _, qualified := range refs {
		ref, err := parseMeaningRef(qualified)
		if err != nil {
			return nil, err
		}
		if ref.field != "" {
			if constants[qualified], err = meaningGraphKindField(kinds, ref.key, ref.field); err != nil {
				return nil, fmt.Errorf("-constant %s at %s: %w", qualified, sha, err)
			}
			continue
		}
		pkg, ok := pkgs[ref.pkg]
		if !ok {
			if pkg, err = readMeaningConstantPackage(repo, sha, meaningBoundsDispatchDir+"/"+ref.pkg); err != nil {
				return nil, fmt.Errorf("-constant %s: %w", qualified, err)
			}
			pkgs[ref.pkg] = pkg
		}
		if constants[qualified], err = pkg.read(ref.name); err != nil {
			return nil, fmt.Errorf("-constant %s at %s: %w", qualified, sha, err)
		}
	}
	return constants, nil
}

func meaningGraphKindField(kinds []meaningGraphKind, key, field string) (meaningConstant, error) {
	i := slices.IndexFunc(kinds, func(k meaningGraphKind) bool { return k.key == key })
	if i < 0 {
		keys := make([]string, len(kinds))
		for j, k := range kinds {
			keys[j] = k.key
		}
		return meaningConstant{}, fmt.Errorf("%s lists no kind %s, only %s", meaningGraphKindsVar, key, strings.Join(keys, ", "))
	}
	n, ok := wholeNumberLiteral(kinds[i].fields[field])
	if !ok {
		return meaningConstant{}, fmt.Errorf("%s sets %s; a field is read only as a whole-number literal of 0 or more", meaningGraphKindSymbol(key), meaningFieldFound(kinds[i].fields, field))
	}
	return meaningConstant{Value: n, Decl: "field", File: meaningGraphKindsFile, Symbol: meaningGraphKindSymbol(key) + "." + field}, nil
}

type meaningConstantPackage struct {
	dir      string
	decls    map[string][]meaningConstantDecl
	assigned map[string]string
}

type meaningConstantDecl struct {
	file  string
	tok   token.Token
	value ast.Expr
}

func readMeaningConstantPackage(repo, sha, dir string) (*meaningConstantPackage, error) {
	tree, err := gitOutput(repo, "ls-tree", "-z", "--full-tree", sha, "--", dir+"/")
	if err != nil {
		return nil, fmt.Errorf("%s at %s cannot be listed: %w", dir, sha, err)
	}
	var paths, oids []string
	for _, entry := range strings.Split(tree, "\x00") {
		meta, path, _ := strings.Cut(entry, "\t")
		if fields := strings.Fields(meta); len(fields) == 3 && fields[1] == "blob" && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			paths, oids = append(paths, path), append(oids, fields[2])
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s at %s holds no Go file outside its tests, so it is no Dispatch package", dir, sha)
	}
	srcs, err := gitBlobs(repo, oids)
	if err != nil {
		return nil, fmt.Errorf("%s at %s cannot be read: %w", dir, sha, err)
	}
	p := &meaningConstantPackage{dir: dir, decls: map[string][]meaningConstantDecl{}, assigned: map[string]string{}}
	fset := token.NewFileSet()
	for i, path := range paths {
		file, err := parser.ParseFile(fset, path, srcs[i], parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("%s at %s is not Go source: %w", path, sha, err)
		}
		p.add(path, file)
	}
	return p, nil
}

func (p *meaningConstantPackage) add(path string, file *ast.File) {
	for _, decl := range file.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || (g.Tok != token.CONST && g.Tok != token.VAR) {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			for i, name := range v.Names {
				if name.Name == "_" {
					continue
				}
				d := meaningConstantDecl{file: path, tok: g.Tok}
				if len(v.Values) == len(v.Names) {
					d.value = v.Values[i]
				}
				p.decls[name.Name] = append(p.decls[name.Name], d)
			}
		}
	}
	assigns := func(e ast.Expr) {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			if _, seen := p.assigned[id.Name]; !seen {
				p.assigned[id.Name] = path
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				for _, lhs := range n.Lhs {
					assigns(lhs)
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				assigns(n.Key)
				assigns(n.Value)
			}
		case *ast.IncDecStmt:
			assigns(n.X)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				assigns(n.X)
			}
		}
		return true
	})
}

func (p *meaningConstantPackage) read(name string) (meaningConstant, error) {
	d, err := p.decl(name)
	if err != nil {
		return meaningConstant{}, err
	}
	if d.tok == token.VAR {
		if ast.IsExported(name) {
			return meaningConstant{}, fmt.Errorf("%s declares %s an exported variable, which another package may assign", d.file, name)
		}
		if file, ok := p.assigned[name]; ok {
			return meaningConstant{}, fmt.Errorf("%s assigns the variable %s, so its declaration in %s need not be its value", file, name, d.file)
		}
	}
	v, err := p.value(name, d, map[string]bool{})
	if err != nil {
		return meaningConstant{}, err
	}
	if v = constant.ToInt(v); v.Kind() != constant.Int {
		return meaningConstant{}, fmt.Errorf("%s declares %s as %s, no whole number", d.file, name, v)
	}
	n, exact := constant.Int64Val(v)
	if !exact {
		return meaningConstant{}, fmt.Errorf("%s declares %s as %s, beyond a 64-bit integer", d.file, name, v)
	}
	return meaningConstant{Value: n, Decl: d.tok.String(), File: d.file, Symbol: name}, nil
}

func (p *meaningConstantPackage) decl(name string) (meaningConstantDecl, error) {
	decls := p.decls[name]
	switch len(decls) {
	case 0:
		return meaningConstantDecl{}, fmt.Errorf("no Go file of %s outside its tests declares a constant or variable %s", p.dir, name)
	case 1:
		return decls[0], nil
	}
	files := make([]string, len(decls))
	for i, d := range decls {
		files[i] = d.file
	}
	return meaningConstantDecl{}, fmt.Errorf("%s is declared %d times, in %s", name, len(decls), strings.Join(files, ", "))
}

func (p *meaningConstantPackage) value(name string, d meaningConstantDecl, seen map[string]bool) (constant.Value, error) {
	if d.value == nil {
		return nil, fmt.Errorf("%s declares %s with no expression of its own", d.file, name)
	}
	if seen[name] {
		return nil, fmt.Errorf("%s refers to itself", name)
	}
	seen[name] = true
	defer delete(seen, name)
	return p.eval(d.value, seen)
}

func (p *meaningConstantPackage) eval(e ast.Expr, seen map[string]bool) (constant.Value, error) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.INT || e.Kind == token.FLOAT || e.Kind == token.CHAR {
			return constant.MakeFromLiteral(e.Value, e.Kind, 0), nil
		}
	case *ast.ParenExpr:
		return p.eval(e.X, seen)
	case *ast.Ident:
		if e.Name == "iota" {
			break
		}
		d, err := p.decl(e.Name)
		if err != nil {
			return nil, err
		}
		if d.tok != token.CONST {
			return nil, fmt.Errorf("%s is a variable, not a constant", e.Name)
		}
		return p.value(e.Name, d, seen)
	case *ast.SelectorExpr:
		return nil, fmt.Errorf("%s is another package's, which -constant does not read", gotypes.ExprString(e))
	case *ast.UnaryExpr:
		x, err := p.eval(e.X, seen)
		if err != nil {
			return nil, err
		}
		if e.Op == token.ADD || e.Op == token.SUB || (e.Op == token.XOR && x.Kind() == constant.Int) {
			return constant.UnaryOp(e.Op, x, 0), nil
		}
	case *ast.BinaryExpr:
		x, err := p.eval(e.X, seen)
		if err != nil {
			return nil, err
		}
		y, err := p.eval(e.Y, seen)
		if err != nil {
			return nil, err
		}
		ints := x.Kind() == constant.Int && y.Kind() == constant.Int
		switch e.Op {
		case token.ADD, token.SUB, token.MUL:
			return constant.BinaryOp(x, e.Op, y), nil
		case token.QUO:
			if constant.Sign(y) != 0 {
				op := token.QUO
				if ints {
					op = token.QUO_ASSIGN
				}
				return constant.BinaryOp(x, op, y), nil
			}
		case token.REM:
			if constant.Sign(y) != 0 && ints {
				return constant.BinaryOp(x, token.REM, y), nil
			}
		case token.AND, token.OR, token.XOR, token.AND_NOT:
			if ints {
				return constant.BinaryOp(x, e.Op, y), nil
			}
		case token.SHL, token.SHR:
			if x, s := constant.ToInt(x), constant.ToInt(y); x.Kind() == constant.Int && s.Kind() == constant.Int {
				if n, exact := constant.Uint64Val(s); exact && n < 64 {
					return constant.Shift(x, e.Op, uint(n)), nil
				}
			}
		}
	}
	return nil, fmt.Errorf("%s is no integer of literals and the package's constants", gotypes.ExprString(e))
}

func runMeaningBounds(args []string) error {
	fs := newCommandFlagSet("meaning-bounds", "", "")
	repo := fs.String("repo", "", "a git repository holding the Dispatch build's commit (required)")
	commit := fs.String("commit", "", "the commit the Dispatch build was made from, as git names it (required)")
	out := fs.String("out", "", "also write the JSON record, including each kind's key, column, predicate and bound, to this file for graph-walkable and pg-statements -graph-kinds")
	var constants repeatedValues
	fs.Var(&constants, "constant", "a whole number the build's Dispatch source declares, added to the record: `REF`, "+meaningGraphKindsRef+"[KEY].FIELD, a field of the entry whose Key is KEY, as in "+meaningGraphKindsRef+"[issue].L, or PKG.NAME, NAME a constant, or an unexported variable no statement there assigns, of the package in PKG, a directory under "+meaningBoundsDispatchDir+" such as api or store, as in api.meaningVectorWalkDepth (repeated)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen meaning-bounds -repo <git repository> -commit <commit> [-out <file>] [-constant REF ...]")
		_, _ = fmt.Fprintln(fs.Output(), `Prints each kind's exact-read bound in the Dispatch build of -commit, as its store's source
declares it: a partition of meaning_vectors is large, and a search walks its graph rather than
reading the kind exactly, where it holds more copies of a kind than the kind's bound. The command
reads two files of the store at the commit and parses their declarations, never their text, so
a comment is not read as a value:
  - `+meaningGraphKindsFile+`: each entry of
    `+meaningGraphKindsVar+` is a kind, named by its Key, a string literal; its VectorKind, a kind
    meaning_vectors holds, names its -bound; its Column, a string literal, and Predicate, an
    optional string literal, match catalog HNSW indexes to it; and its ExactBound, a whole-number
    literal, is its bound.
  - `+meaningResidencyFile+`: `+meaningResidencyRead+`,
    the residency read, calls `+meaningResidencyComparison+`, which answers whether a slice is read
    exactly: copies < ExactBound makes the kind large at its bound (">="), and copies <=
    ExactBound large above it (">"), for every kind or by whether a string field of the kind,
    such as Predicate, is "".
An entry with no Key, a kind listed twice by its Key or by its VectorKind, a VectorKind
meaning_vectors does not hold, an ExactBound of no whole-number literal of 0 or more, a
comparison of any other form, a commit the repository does not hold, and a store that lacks
either file or declares no `+meaningGraphKindsVar+` are refused, naming what was found; a refusal
prints nothing and exits 1.

Each -constant REF adds to the record a whole number the build's source declares, such as a
search's walk depth, so a run records the depths of the build it measures:
  - `+meaningGraphKindsRef+`[KEY].FIELD: the whole-number literal the entry whose Key is KEY
    sets FIELD to, such as L, D, OneProjectDepth or ExactBound. A KEY no entry has, and a FIELD
    the entry sets to no whole-number literal of 0 or more or does not set, are refused.
  - PKG.NAME: NAME as the Go files of `+meaningBoundsDispatchDir+`/PKG declare it, outside its
    tests and the packages below it, a constant, or an unexported variable that no statement
    there assigns, of integer, floating-point and rune literals and the package's own constants,
    a whole number of 64 bits. A name those files declare nowhere or more than once, a variable
    assigned there or exported, and an expression of anything else, such as another package's
    constant, iota or a string, are refused, naming it.

The first line printed is the flags that loadgen graph-walkable and loadgen pg-statements
-meaning-graphs take: one -bound KIND>N (large above N) or -bound KIND>=N (large at N or more) for
each kind the store lists, KIND its VectorKind, unquoted, so a shell that reads them needs each
value quoted, as it reads > as a redirection. The lines after it are the record, JSON: commit (as
git resolves it), comparison (the file and symbol of the comparison read), bounds, by VectorKind,
each with key, column, predicate, bound, large_when (">" or ">="), file and symbol, where the build
declares it (with -out, the JSON record is also written to that file),
and with -constant, constants, by REF, each with value, decl ("const", "var" or "field"), file
and symbol.`)
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *repo == "":
		return errors.New("-repo is required: the git repository holding the Dispatch build's commit")
	case *commit == "":
		return errors.New("-commit is required: the commit the Dispatch build was made from")
	}
	for _, c := range constants {
		if _, err := parseMeaningRef(c); err != nil {
			return err
		}
	}
	r, kinds, err := readMeaningBounds(*repo, *commit)
	if err != nil {
		return err
	}
	if r.Constants, err = readMeaningConstants(*repo, r.Commit, kinds, constants); err != nil {
		return err
	}
	record, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if *out != "" {
		if err := writeIndentedJSON(*out, r); err != nil {
			return err
		}
	}
	var flags []string
	for _, kind := range meaningVectorKinds {
		if b, ok := r.Bounds[kind]; ok {
			flags = append(flags, fmt.Sprintf("-bound %s%s%d", kind, b.LargeWhen, b.Bound))
		}
	}
	_, err = fmt.Fprintf(os.Stdout, "%s\n%s\n", strings.Join(flags, " "), record)
	return err
}
