package repositoryinputs

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

type labels map[string]bool
type tuple []any

type attribute struct {
	kind     string
	fallback any
}
type schema struct {
	attrs map[string]attribute
	pkg   string
}
type binding struct{ source, symbol string }

type Module struct {
	RepoRules []string
	Overrides map[string][]string
}

func goRepositoryName(importpath, repoName string) string {
	if repoName != "" {
		return repoName
	}
	components := strings.Split(importpath, "/")
	domain := strings.Split(components[0], ".")
	slices.Reverse(domain)
	return strings.Map(func(c rune) rune {
		switch {
		case c >= 'A' && c <= 'Z':
			return c + ('a' - 'A')
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			return c
		default:
			return '_'
		}
	}, strings.Join(append(domain, components[1:]...), "_"))
}

func parse(root, name string) (*build.File, error) {
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		return nil, err
	}
	return build.Parse(name, data)
}
func unparen(expr build.Expr) build.Expr {
	for {
		group, ok := expr.(*build.ParenExpr)
		if !ok {
			return expr
		}
		expr = group.X
	}
}
func ident(expr build.Expr) string {
	if id, ok := unparen(expr).(*build.Ident); ok {
		return id.Name
	}
	return ""
}
func assignments(file *build.File) map[string]build.Expr {
	values := map[string]build.Expr{}
	for _, stmt := range file.Stmt {
		if a, ok := unparen(stmt).(*build.AssignExpr); ok && a.Op == "=" && ident(a.LHS) != "" {
			values[ident(a.LHS)] = a.RHS
		}
	}
	return values
}
func literal(expr build.Expr, values map[string]build.Expr, active map[string]bool) (any, error) {
	if expr == nil {
		return nil, nil
	}
	switch e := unparen(expr).(type) {
	case *build.StringExpr:
		return e.Value, nil
	case *build.Ident:
		switch e.Name {
		case "None":
			return nil, nil
		case "True":
			return true, nil
		case "False":
			return false, nil
		}
		if value, ok := values[e.Name]; ok && !active[e.Name] {
			if active == nil {
				active = map[string]bool{}
			}
			active[e.Name] = true
			defer delete(active, e.Name)
			return literal(value, values, active)
		}
	case *build.CallExpr:
		if ident(e.X) == "Label" && len(e.List) == 1 {
			return literal(e.List[0], values, active)
		}
	case *build.ListExpr:
		return sequence(e.List, values, active)
	case *build.TupleExpr:
		items, err := sequence(e.List, values, active)
		return tuple(items), err
	case *build.DictExpr:
		out := map[string]any{}
		for _, entry := range e.List {
			key, err := literal(entry.Key, values, active)
			if err != nil {
				return nil, err
			}
			text, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("dictionary key is not a string: %v", key)
			}
			value, err := literal(entry.Value, values, active)
			if err != nil {
				return nil, err
			}
			out[text] = value
		}
		return out, nil
	case *build.LiteralExpr:
		return e, nil
	}
	pos, _ := expr.Span()
	return nil, fmt.Errorf("cannot resolve label value at line %d", pos.Line)
}
func sequence(exprs []build.Expr, values map[string]build.Expr, active map[string]bool) ([]any, error) {
	out := make([]any, 0, len(exprs))
	for _, expr := range exprs {
		value, err := literal(expr, values, active)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}
func label(value any, pkg string) (string, error) {
	if value == nil {
		return "", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("label is not a string: %v", value)
	}
	if text == "" {
		return "", fmt.Errorf("label is empty")
	}
	if strings.HasPrefix(text, "@@//") {
		text = text[2:]
	} else if strings.HasPrefix(text, "@//") {
		text = text[1:]
	}
	if strings.HasPrefix(text, "@") {
		return "", nil
	}
	if !strings.HasPrefix(text, "//") {
		if !strings.HasPrefix(text, ":") {
			text = ":" + text
		}
		text = "//" + pkg + text
	}
	if !strings.Contains(text, ":") {
		text += ":" + path.Base(text)
	}
	return text, nil
}
func pathOf(label string) (string, error) {
	pkg, name, ok := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	if !strings.HasPrefix(label, "//") || !ok {
		return "", fmt.Errorf("repository rule source is not a local file label: %s", label)
	}
	return path.Join(pkg, name), nil
}
func labelValues(kind string, value any) ([]any, error) {
	if value == nil {
		return nil, nil
	}
	switch kind {
	case "label":
		return []any{value}, nil
	case "label_list":
		if list, ok := value.([]any); ok {
			return list, nil
		}
		if items, ok := value.(tuple); ok {
			return []any(items), nil
		}
	case "label_keyed_string_dict":
		if dict, ok := value.(map[string]any); ok {
			out := make([]any, 0, len(dict))
			for _, key := range slices.Sorted(maps.Keys(dict)) {
				out = append(out, key)
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("unsupported %s value: %v", kind, value)
}
func keywords(args []build.Expr) (map[string]build.Expr, error) {
	out := map[string]build.Expr{}
	for _, expr := range args {
		arg, ok := unparen(expr).(*build.AssignExpr)
		if !ok || arg.Op != "=" || ident(arg.LHS) == "" {
			return nil, fmt.Errorf("repository arguments must include a literal name")
		}
		out[ident(arg.LHS)] = arg.RHS
	}
	return out, nil
}
func bindingsOf(values map[string]build.Expr) (map[string]binding, error) {
	bindings := map[string]binding{}
	for name, value := range values {
		call, ok := unparen(value).(*build.CallExpr)
		if !ok || ident(call.X) != "use_repo_rule" {
			continue
		}
		if len(call.List) != 2 {
			return nil, fmt.Errorf("%s: use_repo_rule must name its source and symbol", name)
		}
		args, err := sequence(call.List, values, nil)
		if err != nil {
			return nil, err
		}
		source, a := args[0].(string)
		symbol, b := args[1].(string)
		if !a || !b {
			return nil, fmt.Errorf("%s: use_repo_rule must name its source and symbol", name)
		}
		bindings[name] = binding{source, symbol}
	}
	return bindings, nil
}
func readSchema(root, source, symbol string) (schema, error) {
	name, err := pathOf(source)
	if err != nil {
		return schema{}, err
	}
	file, err := parse(root, name)
	if err != nil {
		return schema{}, err
	}
	values := assignments(file)
	rule, ok := unparen(values[symbol]).(*build.CallExpr)
	if !ok || ident(rule.X) != "repository_rule" {
		return schema{}, fmt.Errorf("%s: %s is not a repository_rule declaration", source, symbol)
	}
	ruleArgs := rule.List
	if len(ruleArgs) != 0 {
		if _, keyword := unparen(ruleArgs[0]).(*build.AssignExpr); !keyword {
			ruleArgs = ruleArgs[1:]
		}
	}
	args, err := keywords(ruleArgs)
	if err != nil {
		return schema{}, err
	}
	attrs, ok := unparen(args["attrs"]).(*build.DictExpr)
	if !ok {
		return schema{}, fmt.Errorf("%s: %s has no literal attrs dictionary", source, symbol)
	}
	pkg := path.Dir(name)
	if pkg == "." {
		pkg = ""
	}
	result := schema{attrs: map[string]attribute{}, pkg: pkg}
	for _, entry := range attrs.List {
		call, ok := unparen(entry.Value).(*build.CallExpr)
		if !ok {
			return schema{}, fmt.Errorf("%s: cannot read a repository attribute", source)
		}
		dot, ok := unparen(call.X).(*build.DotExpr)
		if !ok || ident(dot.X) != "attr" {
			return schema{}, fmt.Errorf("%s: cannot read a repository attribute", source)
		}
		if !strings.Contains(dot.Name, "label") {
			continue
		}
		if dot.Name != "label" && dot.Name != "label_list" && dot.Name != "label_keyed_string_dict" {
			return schema{}, fmt.Errorf("%s: unsupported label attribute %s", source, dot.Name)
		}
		key, err := literal(entry.Key, values, nil)
		if err != nil {
			return schema{}, err
		}
		text, ok := key.(string)
		if !ok {
			return schema{}, fmt.Errorf("%s: attribute name is not a string", source)
		}
		args, err := keywords(call.List)
		if err != nil {
			return schema{}, err
		}
		fallback, err := literal(args["default"], values, nil)
		if err != nil {
			return schema{}, err
		}
		result.attrs[text] = attribute{kind: dot.Name, fallback: fallback}
	}
	return result, nil
}

func callName(expr build.Expr) string {
	if dot, ok := unparen(expr).(*build.DotExpr); ok {
		return callName(dot.X) + "." + dot.Name
	}
	return ident(expr)
}

func mainRepositoryLabel(value any, moduleName string) any {
	text, ok := value.(string)
	if ok && moduleName != "" && strings.HasPrefix(text, "@"+moduleName+"//") {
		return strings.TrimPrefix(text, "@"+moduleName)
	}
	return value
}

func unsupportedRelativeLabel(text string) bool {
	if strings.HasPrefix(text, "@") || strings.HasPrefix(text, "//") {
		return false
	}
	for _, part := range strings.Split(strings.TrimPrefix(text, ":"), "/") {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

func workspaceLabels(expr build.Expr, values map[string]build.Expr, moduleName string, scanRelative bool) (labels, labels, error) {
	absoluteLabels, relativeLabels := labels{}, labels{}
	var scanErr error
	var scan func(any)
	scan = func(value any) {
		switch v := value.(type) {
		case string:
			text := mainRepositoryLabel(v, moduleName).(string)
			absolute := strings.HasPrefix(text, "//") || strings.HasPrefix(text, "@//") || strings.HasPrefix(text, "@@//")
			if !absolute && (!scanRelative || text == "" || strings.ContainsAny(text, " \t\r\n") || strings.HasPrefix(text, "@") || strings.Contains(text, "://")) {
				return
			}
			if !absolute && unsupportedRelativeLabel(text) {
				scanErr = fmt.Errorf("unsupported relative workspace label %s", v)
				return
			}
			local, err := label(text, "")
			if err != nil {
				scanErr = err
			} else if local != "" && absolute {
				absoluteLabels[local] = true
			} else if local != "" {
				relativeLabels[local] = true
			}
		case []any:
			for _, item := range v {
				scan(item)
			}
		case tuple:
			for _, item := range v {
				scan(item)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				scan(key)
				scan(v[key])
			}
		}
	}
	value, err := literal(expr, values, nil)
	if err == nil {
		scan(value)
		return absoluteLabels, relativeLabels, scanErr
	}
	if scanRelative {
		return nil, nil, err
	}
	build.Walk(expr, func(node build.Expr, _ []build.Expr) {
		switch n := node.(type) {
		case *build.StringExpr:
			scan(n.Value)
		case *build.Ident:
			if value, err := literal(n, values, nil); err == nil {
				scan(value)
			}
		}
	})
	return absoluteLabels, relativeLabels, scanErr
}

func globalLabel(local string) bool {
	p, err := pathOf(local)
	return err == nil && GlobalFile(p)
}

func ReadModule(root string) (Module, error) {
	result := Module{Overrides: map[string][]string{}}
	file, err := parse(root, "MODULE.bazel")
	if err != nil {
		return result, err
	}
	values := assignments(file)
	moduleName := ""
	for _, stmt := range file.Stmt {
		call, ok := unparen(stmt).(*build.CallExpr)
		if !ok || ident(call.X) != "module" {
			continue
		}
		args, err := keywords(call.List)
		if err != nil {
			return result, fmt.Errorf("module: %w", err)
		}
		value, err := literal(args["name"], values, nil)
		if err != nil {
			return result, fmt.Errorf("module: %w", err)
		}
		moduleName, _ = value.(string)
	}
	bindings, err := bindingsOf(values)
	if err != nil {
		return result, err
	}
	goExtensions, sdkExtensions := map[string]bool{}, map[string]bool{}
	for name, expr := range values {
		call, ok := unparen(expr).(*build.CallExpr)
		if !ok || ident(call.X) != "use_extension" || len(call.List) != 2 {
			continue
		}
		args, err := sequence(call.List, values, nil)
		if err != nil {
			continue
		}
		if args[0] == "@gazelle//:extensions.bzl" && args[1] == "go_deps" {
			goExtensions[name] = true
		}
		if args[0] == "@rules_go//go:extensions.bzl" && args[1] == "go_sdk" {
			sdkExtensions[name] = true
		}
	}
	// moduleRepos is each bazel_dep's repository name, by its module: the name a
	// single_version_override's patches reach.
	moduleRepos := map[string]string{}
	for _, stmt := range file.Stmt {
		call, ok := unparen(stmt).(*build.CallExpr)
		if !ok || ident(call.X) != "bazel_dep" {
			continue
		}
		args, err := keywords(call.List)
		if err != nil {
			return result, fmt.Errorf("bazel_dep: %w", err)
		}
		nameValue, err := literal(args["name"], values, nil)
		if err != nil {
			return result, fmt.Errorf("bazel_dep: %w", err)
		}
		repoValue, err := literal(args["repo_name"], values, nil)
		if err != nil {
			return result, fmt.Errorf("bazel_dep: %w", err)
		}
		dep, ok := nameValue.(string)
		if !ok || dep == "" {
			return result, fmt.Errorf("bazel_dep: no module name")
		}
		repo, ok := repoValue.(string)
		if !ok {
			repo = dep
		}
		moduleRepos[dep] = repo
	}
	repos := labels{}
	overrides := map[string]labels{}
	for _, stmt := range file.Stmt {
		expr := unparen(stmt)
		if assignment, ok := expr.(*build.AssignExpr); ok {
			expr = unparen(assignment.RHS)
		}
		call, ok := expr.(*build.CallExpr)
		if !ok {
			continue
		}
		name := callName(call.X)
		if name == "use_repo_rule" {
			continue
		}
		if _, ok := bindings[ident(call.X)]; ok {
			args, err := keywords(call.List)
			if err != nil {
				return result, fmt.Errorf("%s: %w", name, err)
			}
			value, err := literal(args["name"], values, nil)
			if err != nil {
				return result, err
			}
			repo, ok := value.(string)
			if !ok || repo == "" || repos[repo] {
				return result, fmt.Errorf("invalid or repeated repository name: %v", value)
			}
			repos[repo] = true
			continue
		}
		dot, isDot := unparen(call.X).(*build.DotExpr)
		isGoOverride := isDot && dot.Name == "module_override" && goExtensions[ident(dot.X)]
		isModuleOverride := name == "single_version_override"
		recognized := name == "module" || name == "bazel_dep" || name == "use_extension" || name == "use_repo" || name == "local_path_override" || isModuleOverride
		if isDot {
			extension := ident(dot.X)
			if goExtensions[extension] && (dot.Name == "from_file" || dot.Name == "gazelle_override" || dot.Name == "module_override") {
				recognized = true
			}
			if sdkExtensions[extension] && dot.Name == "from_file" {
				recognized = true
			}
		}
		for i, arg := range call.List {
			value := arg
			key := ""
			if assignment, ok := unparen(arg).(*build.AssignExpr); ok && assignment.Op == "=" {
				key, value = ident(assignment.LHS), assignment.RHS
			}
			if name == "use_extension" && i == 0 && key == "" {
				// The Starlark file that declares the extension, which MODULE.bazel loads:
				// ModuleStarlark makes it, and each file it loads, an input of every target.
				continue
			}
			if name == "local_path_override" && key == "path" {
				resolved, err := literal(value, values, nil)
				if err != nil {
					return result, fmt.Errorf("%s: %w", name, err)
				}
				return result, fmt.Errorf("%s: unsupported local path %v", name, resolved)
			}
			if (isGoOverride || isModuleOverride) && key == "patches" {
				args, err := keywords(call.List)
				if err != nil {
					return result, fmt.Errorf("%s: %w", name, err)
				}
				var repo string
				if isGoOverride {
					modulePath, err := literal(args["path"], values, nil)
					if err != nil {
						return result, fmt.Errorf("%s: %w", name, err)
					}
					p, ok := modulePath.(string)
					if !ok || p == "" {
						return result, fmt.Errorf("%s: missing module path", name)
					}
					repoNameValue, err := literal(args["repo_name"], values, nil)
					if err != nil {
						return result, fmt.Errorf("%s: %w", name, err)
					}
					repoName, ok := repoNameValue.(string)
					if !ok && repoNameValue != nil {
						return result, fmt.Errorf("%s: repo_name is not a string", name)
					}
					repo = goRepositoryName(p, repoName)
				} else {
					moduleValue, err := literal(args["module_name"], values, nil)
					if err != nil {
						return result, fmt.Errorf("%s: %w", name, err)
					}
					module, _ := moduleValue.(string)
					if repo = moduleRepos[module]; repo == "" {
						return result, fmt.Errorf("%s: module_name %v names no bazel_dep", name, moduleValue)
					}
				}
				patches, err := literal(value, values, nil)
				if err != nil {
					return result, fmt.Errorf("%s: %w", name, err)
				}
				items, err := labelValues("label_list", patches)
				if err != nil {
					return result, fmt.Errorf("%s: %w", name, err)
				}
				for _, item := range items {
					if text, ok := item.(string); ok && unsupportedRelativeLabel(text) {
						return result, fmt.Errorf("%s: unsupported relative workspace label %s", name, text)
					}
					local, err := label(mainRepositoryLabel(item, moduleName), "")
					if err != nil {
						return result, fmt.Errorf("%s: %w", name, err)
					}
					if local == "" || globalLabel(local) {
						continue
					}
					if overrides[repo] == nil {
						overrides[repo] = labels{}
					}
					overrides[repo][local] = true
				}
				continue
			}
			scanRelative := !recognized || isDot && (goExtensions[ident(dot.X)] || sdkExtensions[ident(dot.X)]) && dot.Name == "from_file" && (key == "go_work" || key == "go_mod")
			absoluteLabels, relativeLabels, err := workspaceLabels(value, values, moduleName, scanRelative)
			if err != nil {
				return result, fmt.Errorf("%s: %w", name, err)
			}
			for _, found := range []labels{absoluteLabels, relativeLabels} {
				for _, local := range slices.Sorted(maps.Keys(found)) {
					if !globalLabel(local) {
						return result, fmt.Errorf("%s: unmapped workspace label %s", name, local)
					}
				}
			}
		}
	}
	result.RepoRules = slices.Sorted(maps.Keys(repos))
	for repo, inputs := range overrides {
		result.Overrides[repo] = slices.Sorted(maps.Keys(inputs))
	}
	return result, nil
}

// bazelToolsRules are the repository rules Bazel declares itself, in @bazel_tools, which no file
// of the checkout holds: each with its attributes that name files, as
// https://bazel.build/rules/lib/repo/http documents them.
var bazelToolsRules = map[binding]schema{
	{"@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive"}: {attrs: map[string]attribute{
		"build_file":     {kind: "label"},
		"patches":        {kind: "label_list"},
		"workspace_file": {kind: "label"},
	}},
	{"@bazel_tools//tools/build_defs/repo:http.bzl", "http_file"}: {attrs: map[string]attribute{}},
	{"@bazel_tools//tools/build_defs/repo:http.bzl", "http_jar"}:  {attrs: map[string]attribute{}},
}

func requiredInputs(root string) (map[string]labels, error) {
	file, err := parse(root, "MODULE.bazel")
	if err != nil {
		return nil, err
	}
	values := assignments(file)
	bindings, err := bindingsOf(values)
	if err != nil {
		return nil, err
	}
	if len(bindings) == 0 {
		return nil, fmt.Errorf("MODULE.bazel names no use_repo_rule call; no repository inputs were checked")
	}
	direct, dependencies := map[string]labels{}, map[string]labels{}
	schemas := map[binding]schema{}
	for _, stmt := range file.Stmt {
		expr := unparen(stmt)
		if assignment, ok := expr.(*build.AssignExpr); ok {
			expr = unparen(assignment.RHS)
		}
		call, ok := expr.(*build.CallExpr)
		if !ok {
			continue
		}
		b, ok := bindings[ident(call.X)]
		if !ok {
			continue
		}
		s, ok := schemas[b]
		if !ok {
			if s, ok = bazelToolsRules[b]; !ok {
				source, err := label(b.source, "")
				if err != nil {
					return nil, err
				}
				if source == "" {
					return nil, fmt.Errorf("%s: a repository rule's declaration must be a local file or one of Bazel's own http rules", b.source)
				}
				s, err = readSchema(root, source, b.symbol)
				if err != nil {
					return nil, err
				}
			}
			schemas[b] = s
		}
		supplied, err := keywords(call.List)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ident(call.X), err)
		}
		if supplied["name"] == nil {
			return nil, fmt.Errorf("%s: repository arguments must include a literal name", ident(call.X))
		}
		value, err := literal(supplied["name"], values, nil)
		if err != nil {
			return nil, err
		}
		name, ok := value.(string)
		if !ok || name == "" || direct[name] != nil {
			return nil, fmt.Errorf("invalid or repeated repository name: %v", value)
		}
		direct[name], dependencies[name] = labels{}, labels{}
		if b == (binding{"//bazel/bun:repositories.bzl", "bun_install"}) {
			direct[name]["//:bun_install_inputs"] = true
		}
		for _, attr := range slices.Sorted(maps.Keys(s.attrs)) {
			a := s.attrs[attr]
			value, pkg := a.fallback, s.pkg
			if expr, provided := supplied[attr]; provided {
				value, err = literal(expr, values, nil)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
				pkg = ""
			}
			items, err := labelValues(a.kind, value)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			for _, item := range items {
				local, err := label(item, pkg)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
				if local != "" {
					direct[name][local] = true
				} else if external, ok := item.(string); ok && strings.HasPrefix(external, "@") {
					repository, _, _ := strings.Cut(strings.TrimLeft(external, "@"), "//")
					dependencies[name][repository] = true
				}
			}
		}
	}
	if len(direct) == 0 {
		return nil, fmt.Errorf("no repository rule invocation was checked")
	}
	resolved, active := map[string]labels{}, map[string]bool{}
	var resolve func(string) (labels, error)
	resolve = func(name string) (labels, error) {
		if active[name] {
			return nil, fmt.Errorf("repository input dependency cycle at %s", name)
		}
		if inputs, ok := resolved[name]; ok {
			return inputs, nil
		}
		active[name] = true
		defer delete(active, name)
		inputs := maps.Clone(direct[name])
		for _, dependency := range slices.Sorted(maps.Keys(dependencies[name])) {
			if direct[dependency] == nil {
				continue
			}
			inherited, err := resolve(dependency)
			if err != nil {
				return nil, err
			}
			maps.Copy(inputs, inherited)
		}
		resolved[name] = inputs
		return inputs, nil
	}
	for _, name := range slices.Sorted(maps.Keys(direct)) {
		if _, err := resolve(name); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

func difference(a, b labels) []string {
	out := []string{}
	for label := range a {
		if !b[label] {
			out = append(out, label)
		}
	}
	slices.Sort(out)
	return out
}

func Check(root string) (int, int, error) {
	required, err := requiredInputs(root)
	if err != nil {
		return 0, 0, err
	}
	module, err := ReadModule(root)
	if err != nil {
		return 0, 0, err
	}
	for name, inputs := range module.Overrides {
		if required[name] == nil {
			required[name] = labels{}
		}
		for _, input := range inputs {
			required[name][input] = true
		}
	}
	file, err := parse(root, "bazel/BUILD.bazel")
	if err != nil {
		return 0, 0, err
	}
	groups := 0
	for _, stmt := range file.Stmt {
		call, ok := unparen(stmt).(*build.CallExpr)
		if !ok || ident(call.X) != "repository_inputs" {
			continue
		}
		args, err := keywords(call.List)
		if err != nil {
			return 0, 0, err
		}
		name, err := literal(args["name"], nil, nil)
		if err != nil {
			return 0, 0, err
		}
		if name == "repository_inputs" {
			groups++
		}
	}
	if groups != 1 {
		return 0, 0, fmt.Errorf("bazel/BUILD.bazel must call repository_inputs once")
	}
	file, err = parse(root, "bazel/repository_inputs.bzl")
	if err != nil {
		return 0, 0, err
	}
	expr := assignments(file)["REPOSITORY_INPUTS"]
	if expr == nil {
		return 0, 0, fmt.Errorf("repository_inputs.bzl declares no REPOSITORY_INPUTS")
	}
	value, err := literal(expr, nil, nil)
	if err != nil {
		return 0, 0, err
	}
	declared, ok := value.(map[string]any)
	if !ok {
		return 0, 0, fmt.Errorf("repository_inputs.bzl must name exactly the MODULE.bazel repositories")
	}
	heldNames, requiredNames := labels{}, labels{}
	for name := range declared {
		heldNames[name] = true
	}
	for name := range required {
		requiredNames[name] = true
	}
	missing, unexpected := difference(requiredNames, heldNames), difference(heldNames, requiredNames)
	if len(missing) != 0 || len(unexpected) != 0 {
		details := []string{}
		for _, name := range missing {
			details = append(details, fmt.Sprintf("%s: missing repository with inputs %v", name, slices.Sorted(maps.Keys(required[name]))))
		}
		return 0, 0, fmt.Errorf("repository_inputs.bzl must name exactly the MODULE.bazel repositories; missing repositories %v, unexpected repositories %v; %s", missing, unexpected, strings.Join(details, "; "))
	}
	all := labels{}
	for _, name := range slices.Sorted(maps.Keys(required)) {
		expected := required[name]
		list, ok := declared[name].([]any)
		if !ok {
			return 0, 0, fmt.Errorf("%s: repository inputs must be a label list", name)
		}
		held := labels{}
		for _, value := range list {
			local, err := label(value, "bazel")
			if err != nil {
				return 0, 0, fmt.Errorf("%s: %w", name, err)
			}
			held[local] = true
		}
		missing, unexpected := difference(expected, held), difference(held, expected)
		if len(missing) != 0 || len(unexpected) != 0 {
			return 0, 0, fmt.Errorf("%s: repository inputs differ; missing %v, unexpected %v", name, missing, unexpected)
		}
		maps.Copy(all, expected)
	}
	return len(required), len(all), nil
}
