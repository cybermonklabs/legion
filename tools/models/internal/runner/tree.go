package runner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/deplibs"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// cgoTarget is the Lake target that lays out `.lake/build/cgo`, the headers and archives the
// `leanlink` build of a cgo model's Go tests links outside Bazel. It is no default target of the
// model's Lake package: `lake build` in a Bazel action does not build it, so the linker script's
// absolute paths reach no exported `.lake`, and only a run of the models runner builds it.
const cgoTarget = "cgo"

type treeOptions struct {
	lean, axioms bool
	test         *manifest.GoTest
	extra        []string
	patched      map[string]bool
	fault, warm  string
	workspace    *manifest.GoWorkspace
	sourceLinks  map[string]bool
}

func (s *session) inputs(model manifest.Model, use string) []string {
	var paths []string
	for _, input := range model.Inputs {
		if input.Use == use && manifest.InputAt(input.Depth, s.options.Depth) {
			paths = append(paths, filepath.Clean(input.Path))
		}
	}
	return paths
}

func (s *session) linkLeanBuild(ctx context.Context, m manifest.Model, exe, tree, mod string, env checker.Env) error {
	if !m.Lean.Cgo {
		return nil
	}
	if exe == "" {
		return errors.New("Lean build did not pass")
	}
	out := s.capture(ctx, checker.Command{Args: []string{"go", "env", "CGO_ENABLED"}, Dir: mod, Env: env, SplitStderr: true})
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if out.Incomplete() || out.Code != 0 {
		return fmt.Errorf("go env CGO_ENABLED: %s", cmp.Or(out.Problem, manifest.OneLine(out.Stderr), fmt.Sprintf("exit %d", out.Code)))
	}
	if strings.TrimSpace(out.Text) != "1" {
		return errors.New("linked Lean comparison requires CGO_ENABLED=1")
	}
	build := filepath.Dir(filepath.Dir(exe))
	dir := filepath.Dir(filepath.Dir(build))
	if out := s.capture(ctx, checker.Command{Args: []string{"lake", "build", cgoTarget}, Dir: dir, Env: s.leanEnv, Timeout: 30 * time.Minute}); out.Incomplete() || out.Code != 0 {
		return fmt.Errorf("lake build %s: %s", cgoTarget, cmp.Or(out.Problem, manifest.OneLine(out.Text+out.Stderr), fmt.Sprintf("exit %d", out.Code)))
	}
	source := filepath.Join(build, "cgo")
	if info, err := os.Stat(source); err != nil || !info.IsDir() {
		return fmt.Errorf("lake build %s did not produce .lake/build/cgo", cgoTarget)
	}
	dest := filepath.Join(tree, m.Dir, ".lake", "build", "cgo")
	if _, err := os.Lstat(dest); errors.Is(err, fs.ErrNotExist) {
		if err := deplibs.LinkableCgo(source, dest); err != nil {
			os.RemoveAll(dest)
			return fmt.Errorf("hand Lake's cgo output to the Go link: %w", err)
		}
	} else if err != nil {
		return err
	}
	hash := sha256.New()
	add := func(path, name string) error {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		sum := sha256.New()
		if _, err := io.Copy(sum, f); err != nil {
			return err
		}
		fmt.Fprintf(hash, "%q %x\n", name, sum.Sum(nil))
		return nil
	}
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == filepath.Join(dir, ".lake") {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		return add(path, name)
	}); err != nil {
		return err
	}
	for _, input := range s.inputs(m, "lean-source") {
		name, err := filepath.Rel(m.Dir, input)
		if err != nil {
			return err
		}
		if err := add(filepath.Join(dir, name), name); err != nil {
			return err
		}
	}
	libraries, err := filepath.Glob(filepath.Join(dest, "lib*.a"))
	if err != nil {
		return err
	}
	if len(libraries) == 0 {
		return errors.New("lake build laid out no lib*.a in .lake/build/cgo")
	}
	link := []string{cmp.Or(env["CGO_LDFLAGS"], "-O2 -g"), "-Wl,--start-group"}
	for _, library := range libraries {
		flag, err := cgoFlag(library)
		if err != nil {
			return err
		}
		link = append(link, flag)
	}
	env["CGO_LDFLAGS"] = strings.Join(append(link, "-Wl,--end-group"), " ")
	include, err := cgoFlag("-I" + filepath.Join(dest, "include"))
	if err != nil {
		return err
	}
	env["CGO_CFLAGS"] = fmt.Sprintf("%s %s -DLEGION_LEAN_MODEL_BUILD=H%x", cmp.Or(env["CGO_CFLAGS"], "-O2 -g"), include, hash.Sum(nil))
	return nil
}

func cgoFlag(arg string) (string, error) {
	switch {
	case !strings.ContainsAny(arg, " \t\n\r'\""):
		return arg, nil
	case !strings.Contains(arg, "'"):
		return "'" + arg + "'", nil
	case !strings.Contains(arg, `"`):
		return `"` + arg + `"`, nil
	}
	return "", fmt.Errorf("the cgo argument %q holds both quote characters, which go cannot pass to the C toolchain", arg)
}

func (s *session) quintTree(ctx context.Context, model manifest.Model, opts treeOptions) (string, error) {
	tree, err := s.tree(ctx, model, opts)
	if err != nil && limitDetail(ctx, "") != "" {
		return "", nil
	}
	return tree, err
}

func (s *session) tree(ctx context.Context, model manifest.Model, opts treeOptions) (string, error) {
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	paths := append([]string{model.Dir}, opts.extra...)
	if opts.lean {
		inputs := s.inputs(model, "lean-source")
		targets := model.LinkTargets(inputs)
		if len(targets) > 0 {
			opts.sourceLinks = make(map[string]bool)
			for _, p := range append(slices.Clone(inputs), targets...) {
				if info, err := os.Lstat(filepath.Join(s.Root, p)); err == nil && info.Mode()&fs.ModeSymlink != 0 {
					opts.sourceLinks[p] = true
				}
			}
		}
		paths = append(paths, inputs...)
		paths = append(paths, targets...)
	}
	if model.Kind == "quint" {
		imports, err := manifest.QuintImportsOutside(s.Root, filepath.Join(s.Root, model.Dir))
		if err != nil {
			return "", err
		}
		for _, imp := range imports {
			paths = append(paths, imp.Path)
		}
	}
	copyCode := opts.lean || opts.test != nil
	for path := range opts.patched {
		paths = append(paths, path)
		copyCode = copyCode || slices.ContainsFunc(model.Code, func(code string) bool { return manifest.Within(code, path) })
	}
	if copyCode {
		paths = append(paths, model.Code...)
	}
	if opts.axioms {
		paths = append(paths, model.Lean.AxiomsScript)
	}
	var workspace manifest.GoWorkspace
	if opts.test != nil {
		test := *opts.test
		modules := []string{test.Module}
		tools, err := manifest.ToolsModule(s.Root)
		if err != nil {
			return "", err
		}
		if tools != "" {
			modules = append(modules, tools)
			paths = append(paths, "tools/models")
		}
		workspace, err = manifest.Workspace(ctx, s.Root, modules...)
		if err != nil {
			return "", err
		}
		opts.workspace = &workspace
		pins, err := workspace.ModulePins()
		if err != nil {
			return "", err
		}
		paths = append(paths, pins...)
		for _, directory := range workspace.Directories[1:] {
			if directory != "." && directory != tools {
				paths = append(paths, directory)
			}
		}
		paths = append(paths, manifest.Path, ".bazelversion", "go.work", "go.work.sum")
		if manifest.RegularFile(filepath.Join(s.Root, manifest.Path)) {
			inputs, err := manifest.ValidationInputs(ctx, s.Root)
			if err != nil {
				return "", err
			}
			paths = append(paths, inputs...)
		}
		paths = append(paths, filepath.Join(test.Module, test.Package, "testdata"))
		paths = append(paths, s.inputs(model, "go-test-data")...)
		packages, err := s.Packages(ctx, test)
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		if err != nil {
			return "", err
		}
		for dir, embeds := range packages {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			entries, err := os.ReadDir(filepath.Join(s.Root, dir))
			if err != nil {
				return "", err
			}
			for _, entry := range entries {
				p := filepath.Join(dir, entry.Name())
				if manifest.RegularFile(filepath.Join(s.Root, p)) {
					paths = append(paths, p)
				}
			}
			for _, file := range embeds {
				paths = append(paths, filepath.Join(dir, file))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	tree, err := os.MkdirTemp(s.work, "tree-")
	if err != nil {
		return "", err
	}
	if err := s.populateTree(ctx, model, opts, tree, paths); err != nil {
		os.RemoveAll(tree)
		return "", err
	}
	if opts.test != nil {
		if opts.fault != "" {
			removed, err := s.patchRemovals(ctx, tree, opts.fault)
			if err == nil {
				workspace, err = workspace.InTree(ctx, tree, func(path string) ([]string, error) {
					var links []string
					err := copyPaths(ctx, s.Root, tree, []string{path}, copyMode{keep: true, removed: removed, links: &links})
					return links, err
				})
			}
			if err == nil {
				err = workspace.CopyLinks(tree)
			}
			if err != nil {
				os.RemoveAll(tree)
				return "", err
			}
		}
		err := workspace.Write(tree, tree)
		if err == nil {
			err = workspace.Mirror(ctx, tree)
		}
		if err != nil {
			os.RemoveAll(tree)
			return "", err
		}
	}
	return tree, nil
}

func (s *session) patchRemovals(ctx context.Context, tree, patch string) (map[string]bool, error) {
	out := s.capture(ctx, checker.Command{Args: []string{"git", "apply", "--summary", "-p1", filepath.Join(s.Root, patch)}, Dir: tree, Env: s.env, Timeout: manifest.FaultPatchBound})
	if out.Problem != "" {
		return nil, errors.New(out.Problem)
	}
	if out.Code != 0 {
		return nil, fmt.Errorf("git apply could not read the patch: %s", manifest.OneLine(out.Text))
	}
	return manifest.PatchRemovals(out.Text), nil
}

func (s *session) populateTree(ctx context.Context, m manifest.Model, opts treeOptions, tree string, paths []string) error {
	var links []string
	mode := copyMode{sourceLinks: opts.sourceLinks}
	if opts.workspace != nil {
		paths = slices.Clone(paths)
		for i, p := range paths {
			read, err := opts.workspace.Resolve(p)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			paths[i] = read
		}
		mode.links = &links
	}
	if err := copyPaths(ctx, s.Root, tree, paths, mode); err != nil {
		return err
	}
	if opts.workspace != nil {
		mode.keep = true
		copied := slices.Clone(paths)
		for len(links) > 0 {
			var next []string
			for _, link := range links {
				read, err := opts.workspace.Resolve(link)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				if !slices.ContainsFunc(copied, func(p string) bool { return manifest.Within(p, read) }) {
					copied, next = append(copied, read), append(next, read)
				}
			}
			links = nil
			if err := copyPaths(ctx, s.Root, tree, next, mode); err != nil {
				return err
			}
		}
		if err := opts.workspace.CopyLinks(tree); err != nil {
			return err
		}
	}
	if opts.warm != "" {
		lake := filepath.Join(m.Dir, ".lake")
		source := filepath.Join(opts.warm, lake)
		if info, err := os.Stat(source); err == nil && info.IsDir() {
			root, err := os.OpenRoot(opts.warm)
			if err != nil {
				return err
			}
			defer root.Close()
			mode := copyMode{verbatim: true}
			if m.Lean.Cgo {
				mode.removed = map[string]bool{filepath.Join(lake, "build", "cgo"): true}
			}
			if err := copyPath(ctx, root, lake, filepath.Join(tree, lake), info, nil, mode); err != nil {
				return err
			}
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if opts.fault != "" {
		out := s.capture(ctx, checker.Command{Args: []string{"git", "apply", "-p1", filepath.Join(s.Root, opts.fault)}, Dir: tree, Env: s.env, Timeout: manifest.FaultPatchBound})
		if out.Problem != "" {
			return errors.New(out.Problem)
		}
		if out.Incomplete() || out.Code != 0 {
			return fmt.Errorf("patch did not apply in the copy: %s", manifest.OneLine(out.Text))
		}
	}
	return ctx.Err()
}

type copyMode struct {
	verbatim    bool
	keep        bool
	removed     map[string]bool
	links       *[]string
	sourceLinks map[string]bool
}

func (mode copyMode) belowSourceLink(path string) bool {
	for dir := filepath.Dir(path); dir != "." && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
		if mode.sourceLinks[dir] {
			return true
		}
	}
	return false
}
func (mode copyMode) asLinks() bool { return mode.verbatim || mode.links != nil }

func copyPaths(ctx context.Context, source, target string, paths []string, mode copyMode) error {
	paths = slices.Clone(paths)
	for i, p := range paths {
		paths[i] = filepath.Clean(p)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	slices.SortStableFunc(paths, func(a, b string) int { return strings.Count(a, "/") - strings.Count(b, "/") })
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	var directories []string
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if slices.ContainsFunc(directories, func(dir string) bool { return manifest.Within(dir, p) }) {
			continue
		}
		if mode.belowSourceLink(p) {
			continue
		}
		stat := root.Stat
		if mode.asLinks() || mode.sourceLinks[p] {
			stat = root.Lstat
		}
		info, err := stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := copyPath(ctx, root, p, filepath.Join(target, p), info, nil, mode); err != nil {
			return err
		}
		if info.IsDir() {
			directories = append(directories, p)
		}
	}
	return nil
}

func copyPath(ctx context.Context, root *os.Root, source, target string, info fs.FileInfo, parents []fs.FileInfo, mode copyMode) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if mode.removed[source] {
		return nil
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return copyLink(root, source, target, mode)
	}
	if info.IsDir() {
		for _, parent := range parents {
			if os.SameFile(parent, info) {
				return fmt.Errorf("copy %s: directory link forms a cycle", source)
			}
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return err
		}
		entries, err := fs.ReadDir(root.FS(), source)
		if err != nil {
			return err
		}
		parents = append(parents, info)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if !mode.verbatim && manifest.SkippedInCopy(name) {
				continue
			}
			p := filepath.Join(source, name)
			stat := root.Stat
			if mode.asLinks() || mode.sourceLinks[p] {
				stat = root.Lstat
			}
			child, err := stat(p)
			if err != nil {
				return err
			}
			if err := copyPath(ctx, root, p, filepath.Join(target, name), child, parents, mode); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("copy %s: not a regular file", source)
	}
	if mode.keep {
		if _, err := os.Lstat(target); err == nil {
			return nil
		}
	}
	in, err := root.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := copyFile(in, target, info.Mode().Perm()); err != nil {
		return err
	}
	return os.Chtimes(target, info.ModTime(), info.ModTime())
}

func copyLink(root *os.Root, source, target string, mode copyMode) error {
	if mode.links != nil {
		*mode.links = append(*mode.links, source)
	}
	if mode.keep {
		if _, err := os.Lstat(target); err == nil {
			return nil
		}
	}
	text, err := root.Readlink(source)
	if err != nil {
		return err
	}
	if mode.sourceLinks[source] {
		base := filepath.Join(root.Name(), filepath.Dir(source))
		full := text
		if !filepath.IsAbs(full) {
			full = filepath.Join(base, text)
		}
		if !manifest.Within(root.Name(), full) {
			return fmt.Errorf("copy %s: Lean source link leaves the repository", source)
		}
		if filepath.IsAbs(text) {
			text, err = filepath.Rel(base, full)
			if err != nil {
				return err
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.Symlink(text, target)
}

func copyFile(in io.Reader, target string, mode fs.FileMode) (err error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}()
	_, err = io.Copy(file, in)
	return err
}
