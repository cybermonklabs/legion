package repositoryinputs

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

// ModuleStarlark lists the main repository's Starlark files that MODULE.bazel loads: each file a
// use_repo_rule or a use_extension of it names, and each main-repository file those load, directly
// or through others, as workspace paths, sorted. They make the external repositories, so a change
// to one can change any target; no package loads them, so `bazel query 'buildfiles(...)'` of a
// target never lists them. A file of another repository is no file of the checkout and is left out.
func ModuleStarlark(root string) ([]string, error) {
	file, err := parse(root, "MODULE.bazel")
	if err != nil {
		return nil, err
	}
	module := ""
	values := assignments(file)
	var sources []string
	for _, stmt := range file.Stmt {
		expr := unparen(stmt)
		if assignment, ok := expr.(*build.AssignExpr); ok {
			expr = unparen(assignment.RHS)
		}
		call, ok := expr.(*build.CallExpr)
		if !ok {
			continue
		}
		switch ident(call.X) {
		case "module":
			args, err := keywords(call.List)
			if err != nil {
				return nil, fmt.Errorf("module: %w", err)
			}
			value, err := literal(args["name"], values, nil)
			if err != nil {
				return nil, fmt.Errorf("module: %w", err)
			}
			module, _ = value.(string)
		case "use_repo_rule", "use_extension":
			if len(call.List) == 0 {
				return nil, fmt.Errorf("%s names no file", ident(call.X))
			}
			value, err := literal(call.List[0], values, nil)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", ident(call.X), err)
			}
			source, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%s names no file: %v", ident(call.X), value)
			}
			sources = append(sources, source)
		}
	}
	// paths holds each file found, by workspace path, with the package a relative load in it names.
	paths := map[string]string{}
	var queue []string
	add := func(raw, pkg string) error {
		p, filePkg, ok, err := starlarkPath(raw, pkg, module)
		if err != nil || !ok {
			return err
		}
		if _, found := paths[p]; !found {
			paths[p] = filePkg
			queue = append(queue, p)
		}
		return nil
	}
	for _, source := range sources {
		if err := add(source, ""); err != nil {
			return nil, err
		}
	}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		loaded, err := parse(root, p)
		if err != nil {
			return nil, fmt.Errorf("a Starlark file MODULE.bazel loads: %w", err)
		}
		for _, stmt := range loaded.Stmt {
			load, ok := stmt.(*build.LoadStmt)
			if !ok {
				continue
			}
			if err := add(load.Module.Value, paths[p]); err != nil {
				return nil, fmt.Errorf("%s: %w", p, err)
			}
		}
	}
	return slices.Sorted(maps.Keys(paths)), nil
}

// starlarkPath is the workspace path of a Starlark label loaded from the package pkg ("" for the
// root), the label's own package, and false for a file of another repository. The main repository
// is //, @//, @@// or the module's own name.
func starlarkPath(raw, pkg, module string) (string, string, bool, error) {
	label := raw
	for _, prefix := range []string{"@@//", "@//"} {
		if rest, ok := strings.CutPrefix(label, prefix); ok {
			label = "//" + rest
		}
	}
	if module != "" {
		if rest, ok := strings.CutPrefix(label, "@"+module+"//"); ok {
			label = "//" + rest
		}
	}
	if strings.HasPrefix(label, "@") {
		return "", "", false, nil
	}
	if !strings.HasPrefix(label, "//") {
		if !strings.HasPrefix(label, ":") {
			return "", "", false, fmt.Errorf("the load label %q is neither absolute nor relative to its package", raw)
		}
		label = "//" + pkg + label
	}
	labelPkg, _, ok := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	if !ok {
		return "", "", false, fmt.Errorf("the load label %q names no file", raw)
	}
	p, err := pathOf(label)
	if err != nil {
		return "", "", false, fmt.Errorf("the load label %q: %w", raw, err)
	}
	return p, labelPkg, true, nil
}
