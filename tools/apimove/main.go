package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, diagnostic io.Writer) error {
	flags := flag.NewFlagSet("apimove", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	dir := flags.String("api", "packages/envoy/internal/dispatch/api", "original api package directory")
	placement := flags.String("placement", "", "tab-separated declaration placement table")
	packages := flags.String("subjects", "", "comma-separated subjects to move in this invocation")
	tags := flags.String("tags", "testhooks", "comma-separated Go build tags")
	manifest := flags.String("mapping", "", "write the resolved per-declaration mapping to this path")
	apply := flags.Bool("apply", false, "write the prepared source move")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *placement == "" {
		return errors.New("apimove requires -placement and accepts no positional arguments")
	}
	if *apply && *manifest == "" {
		return errors.New("apimove -apply requires -mapping for the test mover")
	}
	root, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	load, err := newLoader(root, commaList(*tags))
	if err != nil {
		return err
	}
	p, err := load.program()
	if err != nil {
		return err
	}
	fmt.Fprintf(diagnostic, "read %d declarations in %d files of %s\n", len(p.decls), len(p.files), p.path)
	input, err := os.Open(*placement)
	if err != nil {
		return err
	}
	defer input.Close()
	upperState := splitUpperServerState(p)
	destination, warnings, err := planMovesWithDiagnostics(p, input, commaList(*packages))
	for _, warning := range warnings {
		fmt.Fprintln(diagnostic, warning)
	}
	if err != nil {
		return err
	}
	if err := upperState.check(p, destination); err != nil {
		return err
	}
	findings, auditErr := auditMove(p, load.fset, destination)
	for _, finding := range findings {
		fmt.Fprintln(diagnostic, finding)
	}
	if auditErr != nil {
		return auditErr
	}
	rewrite, err := newRewrite(p, load.fset, destination)
	if err != nil {
		return err
	}
	rewrite.ctx = load.ctx
	rewrite.upper = upperState
	for _, line := range rewrite.requestTypeReport() {
		fmt.Fprintln(diagnostic, line)
	}
	output, err := rewrite.prepare(root)
	for _, line := range rewrite.twinReport {
		fmt.Fprintln(diagnostic, line)
	}
	if err != nil {
		return err
	}
	if err := load.checkOutput(root, output); err != nil {
		return err
	}
	if *manifest != "" {
		if err := writeManifest(*manifest, rewrite); err != nil {
			return err
		}
	}
	counts := make(map[string]int)
	for _, d := range p.decls {
		counts[destination[d]]++
	}
	for _, name := range sorted(counts) {
		fmt.Fprintf(diagnostic, "%s: %d declarations\n", name, counts[name])
	}
	fmt.Fprintf(diagnostic, "prepared %d file changes\n", len(output))
	if !*apply {
		return nil
	}
	return output.apply()
}

func commaList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func (l *loader) program() (*pkg, error) {
	files, leftOut, err := l.read()
	if err != nil {
		return nil, err
	}
	var program []*file
	for _, f := range files {
		if f.kind == "lib" {
			program = append(program, f)
		}
	}
	if len(program) == 0 {
		return nil, fmt.Errorf("no program files at %s", l.dir)
	}
	if err := l.loadExports(program); err != nil {
		return nil, err
	}
	p, faults := l.check(l.path, program, l.importer())
	if len(faults) != 0 {
		return nil, errors.Join(faults...)
	}
	p.dir = l.dir
	p.leftOut = leftOut
	p.collect()
	return p, nil
}

func (rw *rewriter) prepare(root string) (fileChanges, error) {
	result := fileChanges{}
	source := rw.p.sourceLabel()
	for _, f := range rw.p.files {
		groups := make(map[string][]renderedDecl)
		forwards := false
		for _, d := range rw.p.decls {
			if d.file != f {
				continue
			}
			if rw.p.isRefusalForwardList(d) {
				forwards = true
				continue
			}
			piece, err := rw.fragment(d)
			if err != nil {
				return nil, fmt.Errorf("%s:%d (%s): %w", f.name, rw.fset.Position(d.node.Pos()).Line, d.name(), err)
			}
			name := rw.dest[d]
			groups[name] = append(groups[name], piece)
		}
		for _, name := range sorted(groups) {
			if name == source && len(groups) == 1 && !forwards && unchanged(groups[name]) {
				continue
			}
			filename := filepath.Join(rw.packageDir(root, name), f.name)
			content, err := renderFile(rw.fset, f, filepath.Base(name), groups[name])
			if err != nil {
				return nil, fmt.Errorf("render %s: %w", filename, err)
			}
			if name != source {
				if err := result.createOrMerge(filename, content); err != nil {
					return nil, err
				}
			} else if !bytes.Equal(content, f.src) {
				result[filename] = content
			}
		}
		if _, stays := groups[source]; !stays && (len(groups) > 0 || forwards) {
			result[filepath.Join(root, f.name)] = nil
		}
	}
	if err := rw.addRefusalForwards(root, result); err != nil {
		return nil, err
	}
	report, err := rw.moveTwinFiles(root, result)
	rw.twinReport = report
	if err != nil {
		return nil, err
	}
	if err := rw.addServers(root, result); err != nil {
		return nil, err
	}
	if err := rw.addRegistration(root, result); err != nil {
		return nil, err
	}
	if source == "core" {
		if err := rw.rewriteCoreImporters(root, result); err != nil {
			return nil, err
		}
		moduleDir := filepath.Join(rw.p.apiDir(root), "..", "..", "..")
		err := errors.Join(
			rw.rewriteIssueKeyCensus(root, moduleDir, result),
			rw.rewriteRuntimeSourceEdits(root, moduleDir, result),
		)
		if err != nil {
			return nil, err
		}
		return result, nil
	}
	if err := rw.rewriteExternal(root, result); err != nil {
		return nil, err
	}
	if err := rw.rewriteIssueDependencyLabelNames(root, result); err != nil {
		return nil, err
	}
	if err := rw.rewriteRoutePolicyFields(root, result); err != nil {
		return nil, err
	}
	return result, nil
}

func unchanged(parts []renderedDecl) bool {
	for _, part := range parts {
		if len(part.edits) != 0 {
			return false
		}
	}
	return true
}

func (p *pkg) sourceLabel() string {
	if strings.HasSuffix(p.path, "/api/core") {
		return "core"
	}
	return "api"
}

func (p *pkg) serverName() string {
	if p.sourceLabel() == "core" {
		return "Server"
	}
	return "server"
}

func (p *pkg) apiPath() string {
	if p.sourceLabel() == "core" {
		return strings.TrimSuffix(p.path, "/core")
	}
	return p.path
}

func (p *pkg) apiDir(sourceDir string) string {
	if sourceDir != "" && p.sourceLabel() == "core" {
		return filepath.Dir(sourceDir)
	}
	return sourceDir
}

func (rw *rewriter) packageDir(root, name string) string {
	return packageDir(rw.p.apiDir(root), name)
}

func packageDir(root, name string) string {
	switch name {
	case "api":
		return root
	case "app":
		return filepath.Join(filepath.Dir(root), "app")
	default:
		return filepath.Join(root, filepath.FromSlash(name))
	}
}

func (rw *rewriter) packagePath(name string) string {
	if name == "app" {
		return strings.TrimSuffix(rw.p.apiPath(), "/api") + "/app"
	}
	if name == "api" {
		return rw.p.apiPath()
	}
	return rw.p.apiPath() + "/" + name
}

func writeManifest(path string, rw *rewriter) error {
	var content bytes.Buffer
	w := csv.NewWriter(&content)
	w.Comma = '\t'
	if err := w.Write([]string{"old_package", "old_file", "old_name", "new_package", "receiver_type", "final_name", "access_kind"}); err != nil {
		return err
	}
	occurrences := map[[2]string]int{}
	for _, d := range rw.p.decls {
		for _, name := range d.names {
			old, recv := name, d.recv
			if d.recv != "" {
				old = d.recv + "." + old
				recv = rw.newReceiver(d)
			}
			if old == "_" || old == "init" {
				key := [2]string{d.file.name, old}
				occurrences[key]++
				old = fmt.Sprintf("%s#%d", old, occurrences[key])
			}
			final := rw.renameDecl(d, name)
			if err := writeMappingRow(w, rw, d, old, recv, final, d.kind); err != nil {
				return err
			}
		}
		if spec := typeSpec(d.node); spec != nil {
			iface, ok := rw.p.info.TypeOf(spec.Type).(*types.Interface)
			if _, explicit := spec.Type.(*ast.InterfaceType); explicit && ok {
				for i := range iface.NumExplicitMethods() {
					method := iface.ExplicitMethod(i)
					old := spec.Name.Name + "." + method.Name()
					if err := writeMappingRow(w, rw, d, old, rw.renameDecl(d, spec.Name.Name), rw.renamed(method), "method"); err != nil {
						return err
					}
				}
			}
			if _, ok := spec.Type.(*ast.StructType); !ok {
				continue
			}
			t := rw.p.info.TypeOf(spec.Type).(*types.Struct)
			for idx := range t.NumFields() {
				member := t.Field(idx)
				old := spec.Name.Name + "." + member.Name()
				if rw.upper != nil && rw.upper.object == member && rw.dest[d] != "api" {
					if err := w.Write([]string{rw.p.path, d.file.name, old, rw.p.path, "server", member.Name(), "private_field"}); err != nil {
						return err
					}
					continue
				}
				if err := writeMappingRow(w, rw, d, old, rw.renameDecl(d, spec.Name.Name), rw.renamed(member), "field"); err != nil {
					return err
				}
			}
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return os.WriteFile(path, content.Bytes(), 0o644)
}

func writeMappingRow(w *csv.Writer, rw *rewriter, d *decl, old, recv, final, kind string) error {
	access := "private_" + kind
	if ast.IsExported(final) {
		access = kind
	}
	return w.Write([]string{rw.p.path, d.file.name, old, rw.packagePath(rw.dest[d]), recv, final, access})
}

func typeSpec(node ast.Node) *ast.TypeSpec {
	if g, ok := node.(*ast.GenDecl); ok && g.Tok == token.TYPE && len(g.Specs) == 1 {
		node = g.Specs[0]
	}
	spec, _ := node.(*ast.TypeSpec)
	return spec
}

type fileChanges map[string][]byte

func (fc fileChanges) create(path string, content []byte) error {
	if prior, ok := fc[path]; ok && !bytes.Equal(prior, content) {
		return fmt.Errorf("two declarations produce different files at %s", path)
	}
	prior, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		fc[path] = content
	case err != nil:
		return err
	case !bytes.Equal(prior, content):
		return fmt.Errorf("destination %s already contains other source", path)
	}
	return nil
}

// createOrMerge stages a file of moved declarations. Where an earlier move already wrote a file of
// that name in the destination package, the declarations join that file.
func (fc fileChanges) createOrMerge(path string, content []byte) error {
	if _, staged := fc[path]; staged {
		return fc.create(path, content)
	}
	prior, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		fc[path] = content
		return nil
	case err != nil:
		return err
	case bytes.Equal(prior, content):
		return nil
	}
	merged, err := mergeGoFile(prior, content)
	if err != nil {
		return fmt.Errorf("merge moved declarations into %s: %w", path, err)
	}
	fc[path] = merged
	return nil
}

// mergeGoFile appends the declarations of added to existing, a file of the same package, and adds
// the imports that existing lacks.
func mergeGoFile(existing, added []byte) ([]byte, error) {
	fset := token.NewFileSet()
	old, err := parser.ParseFile(fset, "existing.go", existing, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	add, err := parser.ParseFile(fset, "added.go", added, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	if old.Name.Name != add.Name.Name {
		return nil, fmt.Errorf("package %s cannot take declarations of package %s", old.Name.Name, add.Name.Name)
	}
	if ast.IsGenerated(old) {
		return nil, errors.New("the existing file is generated")
	}
	if a, b := buildConstraint(old), buildConstraint(add); a != b {
		return nil, fmt.Errorf("the existing file is built under %q and the moved declarations under %q", a, b)
	}
	type importKey struct{ name, path string }
	key := func(spec *ast.ImportSpec) importKey {
		k := importKey{path: importPath(spec)}
		if spec.Name != nil {
			k.name = spec.Name.Name
		}
		return k
	}
	have := map[importKey]bool{}
	for _, spec := range old.Imports {
		have[key(spec)] = true
	}
	var missing strings.Builder
	for _, spec := range add.Imports {
		k := key(spec)
		if have[k] {
			continue
		}
		have[k] = true
		missing.WriteByte('\t')
		if k.name != "" {
			missing.WriteString(k.name + " ")
		}
		missing.WriteString(strconv.Quote(k.path) + "\n")
	}

	addFile, oldFile := fset.File(add.Package), fset.File(old.Package)
	bodyStart := addFile.Offset(add.Name.End())
	for _, d := range add.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			bodyStart = addFile.Offset(g.End())
		}
	}
	var out bytes.Buffer
	if missing.Len() == 0 {
		out.Write(existing)
	} else {
		var last *ast.GenDecl
		for _, d := range old.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
				last = g
			}
		}
		switch {
		case last == nil:
			at := oldFile.Offset(old.Name.End())
			out.Write(existing[:at])
			out.WriteString("\n\nimport (\n" + missing.String() + ")\n")
			out.Write(existing[at:])
		case last.Rparen.IsValid():
			at := oldFile.Offset(last.Rparen)
			out.Write(existing[:at])
			out.WriteString(missing.String())
			out.Write(existing[at:])
		default:
			at := oldFile.Offset(last.End())
			out.Write(existing[:at])
			out.WriteString("\n\nimport (\n" + missing.String() + ")\n")
			out.Write(existing[at:])
		}
	}
	out.WriteString("\n")
	out.Write(added[bodyStart:])
	return format.Source(out.Bytes())
}

// buildConstraint returns the //go:build line of f, or "" where it has none.
func buildConstraint(f *ast.File) string {
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, c := range group.List {
			if strings.HasPrefix(c.Text, "//go:build ") {
				return c.Text
			}
		}
	}
	return ""
}

// existingNames reads the packages that an earlier move wrote under the api directory and returns
// the names already declared there: package-level names under the package's own name, and the
// methods and fields of each type T under "<package>.T". The methods of a package's Server also
// count under "<package>.server", the namespace of the api server's methods that move there.
func existingNames(apiDir, source string, placements map[*decl]string) (map[string]map[string]bool, error) {
	names := map[string]map[string]bool{}
	if apiDir == "" {
		return names, nil
	}
	packages := map[string]bool{}
	for _, dest := range placements {
		if dest != source && dest != "app" && dest != "api" {
			packages[dest] = true
		}
	}
	add := func(scope, name string) {
		if names[scope] == nil {
			names[scope] = map[string]bool{}
		}
		names[scope][name] = true
		if before, after, ok := strings.Cut(scope, "."); ok && after == "Server" {
			add2 := before + ".server"
			if names[add2] == nil {
				names[add2] = map[string]bool{}
			}
			names[add2][name] = true
		}
	}
	for _, pkg := range sorted(packages) {
		dir := packageDir(apiDir, pkg)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		fset := token.NewFileSet()
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			file, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			if file.Name.Name != filepath.Base(pkg) {
				continue
			}
			for _, d := range file.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if d.Recv == nil || len(d.Recv.List) == 0 {
						add(pkg, d.Name.Name)
					} else if recv := receiver(d); recv != "" {
						add(pkg+"."+recv, d.Name.Name)
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch spec := spec.(type) {
						case *ast.TypeSpec:
							add(pkg, spec.Name.Name)
							if shape, ok := spec.Type.(*ast.StructType); ok {
								for _, field := range shape.Fields.List {
									for _, n := range field.Names {
										add(pkg+"."+spec.Name.Name, n.Name)
									}
									if len(field.Names) == 0 {
										if n := embeddedName(field.Type); n != "" {
											add(pkg+"."+spec.Name.Name, n)
										}
									}
								}
							}
						case *ast.ValueSpec:
							for _, n := range spec.Names {
								add(pkg, n.Name)
							}
						}
					}
				}
			}
		}
	}
	return names, nil
}

func embeddedName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return embeddedName(e.X)
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.Ident:
		return e.Name
	case *ast.IndexExpr:
		return embeddedName(e.X)
	case *ast.IndexListExpr:
		return embeddedName(e.X)
	}
	return ""
}

func (fc fileChanges) apply() error {
	paths := sorted(fc)
	for _, path := range paths {
		content := fc[path]
		if content == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return err
		}
	}
	for _, path := range paths {
		if fc[path] == nil {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}
