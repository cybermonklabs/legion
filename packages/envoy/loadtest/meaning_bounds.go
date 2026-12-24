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
	"strconv"
	"strings"
)

const (
	meaningBoundsStoreFile   = "packages/envoy/internal/dispatch/store/meaning_vectors_residency.go"
	meaningBoundsOneConstant = "MeaningVectorExactWindows"
	meaningBoundsDispatchDir = "packages/envoy/internal/dispatch"
)

type meaningBoundSource struct {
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
	Commit    string                        `json:"commit"`
	Form      string                        `json:"form"`
	Bounds    map[string]meaningBoundSource `json:"bounds"`
	Constants map[string]meaningConstant    `json:"constants,omitempty"`
}

func readMeaningBounds(repo, commit string) (meaningBoundsRecord, error) {
	sha, err := gitOutput(repo, "rev-parse", "--verify", "--end-of-options", commit+"^{commit}")
	if err != nil {
		return meaningBoundsRecord{}, fmt.Errorf("-commit %s is no commit of %s: %w", commit, repo, err)
	}
	sha = strings.TrimSpace(sha)
	src, err := gitOutput(repo, "show", sha+":"+meaningBoundsStoreFile)
	if err != nil {
		return meaningBoundsRecord{}, fmt.Errorf("%s at %s cannot be read: %w", meaningBoundsStoreFile, sha, err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), meaningBoundsStoreFile, src, parser.SkipObjectResolution)
	if err != nil {
		return meaningBoundsRecord{}, fmt.Errorf("%s at %s is not Go source: %w", meaningBoundsStoreFile, sha, err)
	}
	var bound *int64
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.IsExported() && d.Type.Params.NumFields() == 1 && d.Type.Results.NumFields() == 1 && isIntegerType(d.Type.Results.List[0].Type) {
				return meaningBoundsRecord{}, fmt.Errorf("%s at %s declares %s, a function of the kind that returns its bound: each kind has a bound of its own there, which meaning-bounds cannot read, and %s is not every kind's bound",
					meaningBoundsStoreFile, sha, d.Name.Name, meaningBoundsOneConstant)
			}
		case *ast.GenDecl:
			if d.Tok != token.CONST {
				continue
			}
			for _, spec := range d.Specs {
				v := spec.(*ast.ValueSpec)
				for i, name := range v.Names {
					if name.Name != meaningBoundsOneConstant {
						continue
					}
					n, ok := integerLiteral(v, i)
					if !ok {
						return meaningBoundsRecord{}, fmt.Errorf("%s at %s declares %s with no whole-number literal of 0 or more", meaningBoundsStoreFile, sha, meaningBoundsOneConstant)
					}
					bound = &n
				}
			}
		}
	}
	if bound == nil {
		return meaningBoundsRecord{}, fmt.Errorf("%s at %s declares no %s, the bound of every kind, nor any other form of the bound", meaningBoundsStoreFile, sha, meaningBoundsOneConstant)
	}
	r := meaningBoundsRecord{Commit: sha, Form: "one-constant", Bounds: map[string]meaningBoundSource{}}
	for _, kind := range meaningVectorKinds {
		r.Bounds[kind] = meaningBoundSource{Bound: *bound, LargeWhen: meaningLargeAbove, File: meaningBoundsStoreFile, Symbol: meaningBoundsOneConstant}
	}
	return r, nil
}

func integerLiteral(v *ast.ValueSpec, i int) (int64, bool) {
	if i >= len(v.Values) {
		return 0, false
	}
	lit, ok := v.Values[i].(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	n, exact := constant.Int64Val(constant.MakeFromLiteral(lit.Value, lit.Kind, 0))
	return n, exact && n >= 0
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

func splitMeaningConstant(v string) (pkg, name string, err error) {
	i := strings.LastIndexByte(v, '.')
	if i < 0 || !filepath.IsLocal(v[:i]) || filepath.Clean(v[:i]) != v[:i] || !token.IsIdentifier(v[i+1:]) {
		return "", "", fmt.Errorf("-constant %q is not PKG.NAME: PKG a directory under %s, such as api or store, and NAME a Go identifier", v, meaningBoundsDispatchDir)
	}
	return v[:i], v[i+1:], nil
}

func readMeaningConstants(repo, sha string, names []string) (map[string]meaningConstant, error) {
	pkgs := map[string]*meaningConstantPackage{}
	constants := make(map[string]meaningConstant, len(names))
	for _, qualified := range names {
		pkgDir, name, err := splitMeaningConstant(qualified)
		if err != nil {
			return nil, err
		}
		pkg, ok := pkgs[pkgDir]
		if !ok {
			if pkg, err = readMeaningConstantPackage(repo, sha, meaningBoundsDispatchDir+"/"+pkgDir); err != nil {
				return nil, fmt.Errorf("-constant %s: %w", qualified, err)
			}
			pkgs[pkgDir] = pkg
		}
		if constants[qualified], err = pkg.read(name); err != nil {
			return nil, fmt.Errorf("-constant %s at %s: %w", qualified, sha, err)
		}
	}
	return constants, nil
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
	var constants repeatedValues
	fs.Var(&constants, "constant", "an integer the build's Dispatch source declares, added to the record: `PKG.NAME`, NAME a constant, or an unexported variable no statement there assigns, of the package in PKG, a directory under "+meaningBoundsDispatchDir+" such as api or store, as in api.meaningVectorWalkDepth (repeated)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen meaning-bounds -repo <git repository> -commit <commit> [-constant PKG.NAME ...]")
		_, _ = fmt.Fprintln(fs.Output(), `Prints each kind's exact-read bound in the Dispatch build of -commit, as its store's source
declares it: a partition of meaning_vectors is large, and a search walks its graph rather than
reading the kind exactly, where it holds more copies of a kind than the kind's bound. The command
reads `+meaningBoundsStoreFile+` at the commit
and parses its declarations, never its text, so a comment is not read as a value.
  - one-constant form: the constant `+meaningBoundsOneConstant+` is every kind's bound, each
    large above it (">").
A store that declares an exported function of one argument returning an integer, the form in
which each kind has a bound of its own, is refused, since this command cannot read that form
and the one constant would misjudge the kinds whose bound differs. A commit the repository does
not hold, or a store that declares the bound in no form, is refused too; a refusal prints
nothing and exits 1.

Each -constant PKG.NAME adds to the record an integer the build's source declares, such as a
search's walk depth, so a run records the depths of the build it measures: NAME as the Go files
of `+meaningBoundsDispatchDir+`/PKG declare it, outside its tests and the packages below it, a
constant, or an unexported variable that no statement there assigns, of integer, floating-point
and rune literals and the package's own constants, a whole number of 64 bits. A name those files
declare nowhere or more than once, a variable assigned there or exported, and an expression of
anything else, such as another package's constant, iota or a string, are refused, naming it.

The first line printed is the flags that loadgen graph-walkable and loadgen pg-statements
-meaning-graphs take: one -bound KIND>N (large above N) or -bound KIND>=N (large at N or more) for
each kind, unquoted, so a shell that reads them needs each value quoted, as it reads > as a
redirection. The lines after it are the record, JSON: commit (as git resolves it), form
("one-constant") and bounds, by kind, each with bound, large_when (">" or ">="), file and symbol,
where the build declares it, and with -constant, constants, by PKG.NAME, each with value, decl
("const" or "var"), file and symbol.`)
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
		if _, _, err := splitMeaningConstant(c); err != nil {
			return err
		}
	}
	r, err := readMeaningBounds(*repo, *commit)
	if err != nil {
		return err
	}
	if r.Constants, err = readMeaningConstants(*repo, r.Commit, constants); err != nil {
		return err
	}
	record, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	var flags []string
	for _, kind := range meaningVectorKinds {
		b := r.Bounds[kind]
		flags = append(flags, fmt.Sprintf("-bound %s%s%d", kind, b.LargeWhen, b.Bound))
	}
	_, err = fmt.Fprintf(os.Stdout, "%s\n%s\n", strings.Join(flags, " "), record)
	return err
}
