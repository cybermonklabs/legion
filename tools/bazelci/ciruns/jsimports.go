package ciruns

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/evanw/esbuild/pkg/api"
)

// The JavaScript and TypeScript reader: esbuild's resolver over a temporary copy of the index's
// JavaScript, TypeScript and JSON files, one build per file, each import recorded as an edge and
// left external, so each file is parsed once and the edges serve both a program's import closure
// and the importer scan.

var jsExt = []string{".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx", ".mts", ".cts"}

// IsJS says whether a file is JavaScript or TypeScript by its extension.
func IsJS(p string) bool { return hasExt(p, jsExt) && !strings.HasSuffix(p, ".d.ts") }

// jsFile is what one JavaScript or TypeScript source says: the tracked files it imports, the
// forms the reader cannot follow, and the literal commands it starts.
type jsFile struct {
	imports  []string
	problems []jsProblem
	starts   [][]string
	shells   []string
}

type jsProblem struct{ form, reason string }

type jsReader struct {
	dir        string
	err        error
	files      map[string]*jsFile
	workspaces map[string]workspacePackage
	mu         sync.Mutex
	answers    map[resolveKey]resolveAnswer
}

// resolveKey is what decides esbuild's answer for one import in the copy: the importing
// directory, whose tsconfig.json and node_modules chain apply, the path, and the import's kind,
// whose exports conditions apply. Each build starts with empty caches and each build.Resolve
// call with a fresh resolver, whose directory reads cost most of a build, so the answers are
// kept across builds.
type resolveKey struct {
	dir, spec string
	kind      api.ResolveKind
}

type resolveAnswer struct {
	path     string
	external bool
}

// workspacePackage is what a workspace's package.json says about where its names resolve.
type workspacePackage struct {
	dir     string
	Name    string          `json:"name"`
	Main    string          `json:"main"`
	Exports json.RawMessage `json:"exports"`
}

type resolveGuard struct{}

// js gives the graph's reader, writing the temporary copy on first use.
func (g *Graph) js() *jsReader {
	if g.jsr != nil {
		return g.jsr
	}
	r := &jsReader{files: map[string]*jsFile{}, workspaces: map[string]workspacePackage{}, answers: map[resolveKey]resolveAnswer{}}
	g.jsr = r
	if r.dir, r.err = os.MkdirTemp(os.Getenv("TEST_TMPDIR"), "ci-size-js-"); r.err != nil {
		return r
	}
	// esbuild's resolver gives real paths, with symlinks followed, so the copy's root is named so.
	if real, err := filepath.EvalSymlinks(r.dir); err == nil {
		r.dir = real
	}
	for _, f := range g.Files {
		if r.err != nil {
			break
		}
		if !hasExt(f, jsExt) && !strings.HasSuffix(f, ".json") || strings.Contains(f, "/node_modules/") {
			continue
		}
		var data []byte
		if data, r.err = g.tree.Read(f); r.err == nil {
			full := filepath.Join(r.dir, filepath.FromSlash(f))
			if r.err = os.MkdirAll(filepath.Dir(full), 0o755); r.err == nil {
				r.err = os.WriteFile(full, data, 0o644)
			}
		}
	}
	var root struct {
		Workspaces json.RawMessage `json:"workspaces"`
	}
	_ = json.Unmarshal([]byte(g.Text("package.json")), &root)
	var globs []string
	if json.Unmarshal(root.Workspaces, &globs) != nil {
		var obj struct {
			Packages []string `json:"packages"`
		}
		_ = json.Unmarshal(root.Workspaces, &obj)
		globs = obj.Packages
	}
	for _, f := range g.Files {
		if path.Base(f) != "package.json" {
			continue
		}
		for _, glob := range globs {
			if ok, _ := path.Match(path.Clean(glob), dirOf(f)); ok {
				var pkg workspacePackage
				if json.Unmarshal([]byte(g.Text(f)), &pkg) == nil && pkg.Name != "" {
					pkg.dir = dirOf(f)
					r.workspaces[pkg.Name] = pkg
				}
			}
		}
	}
	return r
}

// Close removes the reader's temporary copy.
func (g *Graph) Close() error {
	if g.jsr != nil && g.jsr.dir != "" {
		return os.RemoveAll(g.jsr.dir)
	}
	return nil
}

// JSImports gives a tracked JavaScript or TypeScript file's direct imports as tracked files, and
// each form the reader cannot follow in it.
func (g *Graph) JSImports(file string) (imports, unread []string) {
	jf := g.jsRead(file)
	for _, p := range jf.problems {
		unread = append(unread, p.form)
	}
	return jf.imports, unread
}

func (g *Graph) jsRead(file string) *jsFile {
	r := g.js()
	if jf, ok := r.files[file]; ok {
		return jf
	}
	jf := g.jsFileRead(r, file)
	r.files[file] = jf
	return jf
}

func (g *Graph) jsFileRead(r *jsReader, file string) *jsFile {
	return g.jsBuild(r, api.BuildOptions{EntryPoints: []string{filepath.Join(r.dir, filepath.FromSlash(file))}}, file)
}

// JSPrefetch reads the files' imports ahead of JSImports, as many builds at a time as Go runs
// threads, since the importer scan reads every JavaScript and TypeScript file that can decide.
func (g *Graph) JSPrefetch(files []string) {
	r := g.js()
	var todo []string
	for _, f := range files {
		if _, ok := r.files[f]; !ok {
			todo = append(todo, f)
		}
	}
	read := make([]*jsFile, len(todo))
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				read[i] = g.jsFileRead(r, todo[i])
			}
		}()
	}
	for i := range todo {
		next <- i
	}
	close(next)
	wg.Wait()
	for i, f := range todo {
		r.files[f] = read[i]
	}
}

// jsCodeRead reads code that a command line or a heredoc gives Bun or Node, run in directory cwd.
func (g *Graph) jsCodeRead(src, cwd string) *jsFile {
	r := g.js()
	return g.jsBuild(r, api.BuildOptions{Stdin: &api.StdinOptions{Contents: src, ResolveDir: filepath.Join(r.dir, filepath.FromSlash(cwd)),
		Sourcefile: "code", Loader: api.LoaderTS}}, "")
}

func (g *Graph) jsBuild(r *jsReader, opts api.BuildOptions, file string) *jsFile {
	jf := &jsFile{}
	if r.err != nil {
		jf.problems = append(jf.problems, jsProblem{"the reader's copy of the tree: " + r.err.Error(), "a file the reader cannot read"})
		return jf
	}
	seen := map[string]bool{}
	edge := func(p string) {
		if !seen[p] {
			seen[p] = true
			jf.imports = append(jf.imports, p)
		}
	}
	external := func(a api.OnResolveArgs) (api.OnResolveResult, error) {
		return api.OnResolveResult{Path: a.Path, External: true}, nil
	}
	opts.Plugins = []api.Plugin{{Name: "edges", Setup: func(b api.PluginBuild) {
		b.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(a api.OnResolveArgs) (api.OnResolveResult, error) {
			if a.Kind == api.ResolveEntryPoint || a.PluginData == (resolveGuard{}) {
				return api.OnResolveResult{}, nil
			}
			if p, ext := r.resolve(b, a.Path, a.ResolveDir, a); ext || p != "" {
				if p != "" {
					edge(p)
				}
				return external(a)
			}
			if p := r.workspace(g, b, a); p != "" {
				edge(p)
				return external(a)
			}
			if strings.HasPrefix(a.Path, ".") {
				if rel, err := filepath.Rel(r.dir, filepath.Join(a.ResolveDir, a.Path)); err == nil && g.Tracked[filepath.ToSlash(rel)] {
					edge(filepath.ToSlash(rel))
					return external(a)
				}
				return api.OnResolveResult{}, nil
			}
			if strings.HasPrefix(a.Path, "/") {
				return api.OnResolveResult{}, nil
			}
			return external(a)
		})
	}}}
	opts.Bundle, opts.Write, opts.Platform, opts.Format = true, false, api.PlatformNode, api.FormatESModule
	opts.Conditions, opts.AbsWorkingDir, opts.LogLevel = []string{"bun"}, r.dir, api.LogLevelSilent
	res := api.Build(opts)
	for _, m := range res.Errors {
		form := m.Text
		if m.Location != nil {
			form = fmt.Sprintf("%s (line %d)", m.Text, m.Location.Line)
		}
		jf.problems = append(jf.problems, jsProblem{form, "a file the reader cannot read"})
	}
	sort.Strings(jf.imports)
	src := ""
	if opts.Stdin != nil {
		src = opts.Stdin.Contents
	} else if data, err := os.ReadFile(opts.EntryPoints[0]); err == nil {
		src = string(data)
	}
	jsCalls(src, jf)
	return jf
}

// resolve runs esbuild's own resolver, which reads relative paths and each tsconfig.json's paths:
// the tracked file a path names, or whether the resolver leaves it external (a Node built-in). A
// path outside the copy, such as one in a node_modules above it, is not taken.
func (r *jsReader) resolve(b api.PluginBuild, spec, dir string, a api.OnResolveArgs) (string, bool) {
	key := resolveKey{dir, spec, a.Kind}
	r.mu.Lock()
	ans, ok := r.answers[key]
	r.mu.Unlock()
	if !ok {
		ans = r.resolveOnce(b, spec, dir, a)
		r.mu.Lock()
		r.answers[key] = ans
		r.mu.Unlock()
	}
	return ans.path, ans.external
}

func (r *jsReader) resolveOnce(b api.PluginBuild, spec, dir string, a api.OnResolveArgs) resolveAnswer {
	res := b.Resolve(spec, api.ResolveOptions{Kind: a.Kind, ResolveDir: dir, Importer: a.Importer, PluginData: resolveGuard{}})
	if len(res.Errors) > 0 {
		return resolveAnswer{}
	}
	if res.External {
		return resolveAnswer{external: true}
	}
	rel, err := filepath.Rel(r.dir, res.Path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return resolveAnswer{}
	}
	return resolveAnswer{path: filepath.ToSlash(rel)}
}

// workspace maps a bare name to a workspace package's tracked file, as Bun resolves it: the
// package's exports under the bun condition, else its main.
func (r *jsReader) workspace(g *Graph, b api.PluginBuild, a api.OnResolveArgs) string {
	parts := strings.SplitN(a.Path, "/", 3)
	name, sub := parts[0], strings.Join(parts[1:], "/")
	if strings.HasPrefix(a.Path, "@") && len(parts) > 1 {
		name, sub = parts[0]+"/"+parts[1], strings.Join(parts[2:], "/")
	}
	pkg, ok := r.workspaces[name]
	if !ok {
		return ""
	}
	target := "./" + sub
	switch {
	case len(pkg.Exports) > 0:
		target = exportTarget(pkg.Exports, strings.TrimSuffix("./"+sub, "/"))
	case sub == "" && pkg.Main != "":
		target = pkg.Main
	}
	if target == "" {
		return ""
	}
	if !strings.HasPrefix(target, ".") {
		target = "./" + target
	}
	abs := filepath.Join(r.dir, filepath.FromSlash(pkg.dir))
	if p, _ := r.resolve(b, target, abs, a); p != "" {
		return p
	}
	if f := join(pkg.dir, target); g.Tracked[f] {
		return f
	}
	return ""
}

var bunConditions = map[string]bool{"bun": true, "import": true, "require": true, "node": true, "default": true}

// exportTarget reads a package's exports for one subpath ("." or "./x"): a subpath key, a key
// with one *, or a conditions object for ".", whose first condition Bun holds wins.
func exportTarget(exports json.RawMessage, sub string) string {
	keys, vals := orderedObject(exports)
	if keys == nil || !strings.HasPrefix(keys[0], ".") {
		if sub == "." {
			return conditionTarget(exports)
		}
		return ""
	}
	if v, ok := vals[sub]; ok {
		return conditionTarget(v)
	}
	best, star := "", ""
	for _, k := range keys {
		pre, post, ok := strings.Cut(k, "*")
		if ok && len(pre) > len(best) && strings.HasPrefix(sub, pre) && strings.HasSuffix(sub[len(pre):], post) {
			best, star = k, strings.TrimSuffix(sub[len(pre):], post)
		}
	}
	if best == "" {
		return ""
	}
	return strings.ReplaceAll(conditionTarget(vals[best]), "*", star)
}

func conditionTarget(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var list []json.RawMessage
	if json.Unmarshal(v, &list) == nil {
		for _, x := range list {
			if t := conditionTarget(x); t != "" {
				return t
			}
		}
		return ""
	}
	keys, vals := orderedObject(v)
	for _, k := range keys {
		if bunConditions[k] {
			if t := conditionTarget(vals[k]); t != "" {
				return t
			}
		}
	}
	return ""
}

// orderedObject reads a JSON object's keys in their order, which decides which condition wins.
func orderedObject(raw json.RawMessage) ([]string, map[string]json.RawMessage) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil
	}
	var keys []string
	vals := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		k, ok := t.(string)
		var v json.RawMessage
		if err != nil || !ok || dec.Decode(&v) != nil {
			return nil, nil
		}
		keys = append(keys, k)
		vals[k] = v
	}
	return keys, vals
}

// javascript follows a JavaScript or TypeScript program: the tracked modules of its import
// closure, which run with it, and the literal commands they start.
func (w *Walk) javascript(file string, f frame) {
	g := f
	g.chain = append(append([]string(nil), f.chain...), path.Base(file))
	w.jsClosure(w.g.jsRead(file), file, g)
}

// jsCode follows code that a command line or a heredoc gives Bun or Node.
func (w *Walk) jsCode(src string, f frame) {
	if w.collect != nil {
		*w.collect = append(*w.collect, inlineCode{"js", src, f.cwd, f.env})
		return
	}
	w.jsClosure(w.g.jsCodeRead(src, f.cwd), "", f)
}

func (w *Walk) jsClosure(first *jsFile, file string, f frame) {
	type item struct {
		file string
		js   *jsFile
		f    frame
	}
	queue := []item{{file, first, f}}
	done := map[string]bool{file: true}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		at := it.f
		if it.file != "" {
			at.why = "run by " + it.file
		}
		for _, p := range it.js.problems {
			w.unresolved(at, p.form, p.reason)
		}
		for _, m := range it.js.imports {
			if done[m] {
				continue
			}
			done[m] = true
			h := it.f.with("import", "")
			w.record(m, h)
			w.Imported[m] = true
			if IsJS(m) {
				queue = append(queue, item{m, w.g.jsRead(m), h.with("import", m)})
			}
		}
		h := it.f.with("subprocess", "")
		h.why = at.why
		for _, argv := range it.js.starts {
			w.argv(argv, h, &shell{w: w, f: h, files: map[string]string{}})
		}
		for _, text := range it.js.shells {
			w.code("bash", text, h, "")
		}
	}
}
