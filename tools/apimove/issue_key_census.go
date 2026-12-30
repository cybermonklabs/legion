package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

func (rw *rewriter) rewriteIssueKeyCensus(root, moduleDir string, out fileChanges) error {
	path := filepath.Join(root, "testdata", "issue_key_census.txt")
	src, err := externalSource(path, out)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	census := issueKeyCensusTypes{
		root: root, moduleDir: moduleDir, ctx: rw.ctx,
		api: map[string]string{}, existing: map[string]map[string]string{},
	}
	scope := rw.p.types.Scope()
	for _, name := range scope.Names() {
		obj, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || obj.IsAlias() || name == "_" {
			continue
		}
		if dest := rw.dest[rw.p.declOf(obj)]; dest != "" {
			census.api[rw.p.types.Name()+"."+name] = dest + "." + rw.renamed(obj)
		}
	}

	original := string(src)
	var updated strings.Builder
	updated.Grow(len(original))
	origins := map[string]string{}
	rows := map[[2]string]bool{}
	number := 0
	for line := range strings.Lines(original) {
		number++
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			updated.WriteString(line)
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 3 || fields[2] != "issue" && fields[2] != "none" {
			return fmt.Errorf("%s:%d: %q is not <request type> <JSON path> issue|none", path, number, strings.TrimSpace(line))
		}
		key := fields[0]
		final, err := census.resolve(key)
		if err != nil {
			return fmt.Errorf("%s:%d: %w", path, number, err)
		}
		if prior := origins[final]; prior != "" && prior != key {
			return fmt.Errorf("%s:%d: %q and %q both map to %q", path, number, prior, key, final)
		}
		origins[final] = key
		row := [2]string{final, fields[1]}
		if rows[row] {
			return fmt.Errorf("%s:%d: %s %s is recorded twice", path, number, final, fields[1])
		}
		rows[row] = true
		updated.WriteString(line[:len(line)-len(trimmed)])
		updated.WriteString(final)
		updated.WriteString(trimmed[len(key):])
	}
	if result := updated.String(); result != original {
		out[path] = []byte(result)
	}
	return nil
}

type issueKeyCensusTypes struct {
	root, moduleDir string
	ctx             build.Context
	api             map[string]string
	existing        map[string]map[string]string
}

func (c *issueKeyCensusTypes) resolve(key string) (string, error) {
	if key == "path" {
		return key, nil
	}
	if final := c.api[key]; final != "" {
		if final != key {
			decl, err := c.existingDeclaration(final)
			if err != nil {
				return "", err
			}
			if decl != "" {
				return "", fmt.Errorf("%q moves to %q, already declared in %s", key, final, decl)
			}
		}
		return final, nil
	}
	decl, err := c.existingDeclaration(key)
	if err != nil {
		return "", err
	}
	if decl == "" {
		return "", fmt.Errorf("request type %q has no declaration in the census mapping", key)
	}
	return key, nil
}

func (c *issueKeyCensusTypes) existingDeclaration(key string) (string, error) {
	pkg, name, ok := strings.Cut(key, ".")
	if !ok || !token.IsIdentifier(name) || name == "_" {
		return "", nil
	}
	names, loaded := c.existing[pkg]
	if !loaded {
		var dir string
		switch pkg {
		case "report":
			dir = filepath.Join(c.moduleDir, "dispatchwire", "report")
		case "wire":
			dir = filepath.Join(c.moduleDir, "internal", "cipher", "wire")
		case "core", "app":
			dir = packageDir(c.root, pkg)
		default:
			if !slices.Contains(moveSubjectOrder, pkg) {
				return "", nil
			}
			dir = packageDir(c.root, pkg)
		}
		var err error
		names, err = c.readNamedTypes(dir, pkg)
		if err != nil {
			return "", err
		}
		c.existing[pkg] = names
	}
	return names[name], nil
}

func (c *issueKeyCensusTypes) readNamedTypes(dir, pkg string) (map[string]string, error) {
	files, err := externalPackageFiles(dir, nil)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	fset := token.NewFileSet()
	for _, filename := range files {
		if strings.HasSuffix(filename, "_test.go") {
			continue
		}
		matches, err := c.ctx.MatchFile(dir, filepath.Base(filename))
		if err != nil {
			return nil, err
		}
		if !matches {
			continue
		}
		file, err := parser.ParseFile(fset, filename, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		if file.Name.Name != pkg {
			continue
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.TYPE {
				continue
			}
			for _, spec := range group.Specs {
				typ := spec.(*ast.TypeSpec)
				name := typ.Name.Name
				if name == "_" || typ.Assign.IsValid() {
					continue
				}
				if prior := names[name]; prior != "" {
					return nil, fmt.Errorf("request type %s.%s has multiple declarations in %s and %s", pkg, name, prior, filename)
				}
				names[name] = filename
			}
		}
	}
	return names, nil
}
