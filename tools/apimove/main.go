package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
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
	output, err := rewrite.prepare(root)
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
	files, _, err := l.read()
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
	p.collect()
	return p, nil
}

func (rw *rewriter) prepare(root string) (fileChanges, error) {
	result := fileChanges{}
	for _, f := range rw.p.files {
		groups := make(map[string][]renderedDecl)
		for _, d := range rw.p.decls {
			if d.file != f {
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
			if name == "api" && len(groups) == 1 && unchanged(groups[name]) {
				continue
			}
			filename := filepath.Join(packageDir(root, name), f.name)
			content, err := renderFile(rw.fset, f, name, groups[name])
			if err != nil {
				return nil, fmt.Errorf("render %s: %w", filename, err)
			}
			if name != "api" {
				if err := result.create(filename, content); err != nil {
					return nil, err
				}
			} else if !bytes.Equal(content, f.src) {
				result[filename] = content
			}
		}
		if _, stays := groups["api"]; !stays && len(groups) > 0 {
			result[filepath.Join(root, f.name)] = nil
		}
	}
	if err := rw.addServers(root, result); err != nil {
		return nil, err
	}
	if err := rw.addRegistration(root, result); err != nil {
		return nil, err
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

func packageDir(root, name string) string {
	switch name {
	case "api":
		return root
	case "app":
		return filepath.Join(filepath.Dir(root), "app")
	default:
		return filepath.Join(root, name)
	}
}

func (rw *rewriter) packagePath(name string) string {
	if name == "app" {
		return strings.TrimSuffix(rw.p.path, "/api") + "/app"
	}
	if name == "api" {
		return rw.p.path
	}
	return rw.p.path + "/" + name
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
