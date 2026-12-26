package transform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bazel-contrib/bazel-gazelle/v2/rule"
	"github.com/bazelbuild/buildtools/build"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

var goRuleKinds = map[string]bool{
	"go_binary":        true,
	"go_library":       true,
	"go_proto_library": true,
	"go_repository":    true,
	"go_test":          true,
	"go_tool_library":  true,
}

const buildFile = "BUILD.bazel"

func bazelFile(p string) bool { return path.Base(p) == buildFile || strings.HasSuffix(p, ".bzl") }

type movedPackage struct{ dir, old string }

func formatBazel(ctx context.Context, r *gitx.Repo, before, after string, m manifest.Manifest) (out string, err error) {
	changed, err := r.DiffPaths(ctx, before, after)
	if err != nil || len(changed) == 0 {
		return after, err
	}
	beforeEntries, err := r.LsTree(ctx, before)
	if err != nil {
		return "", err
	}
	afterEntries, err := r.LsTree(ctx, after)
	if err != nil {
		return "", err
	}
	afterByPath := make(map[string]gitx.Entry, len(afterEntries))
	dirs := map[string]bool{".": true}
	for _, e := range afterEntries {
		afterByPath[e.Path] = e
		for d := path.Dir(e.Path); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	moved := movedPackages(m, beforeEntries, afterEntries)
	update := map[string]bool{}
	for _, p := range moved {
		update[p.dir] = true
	}
	formatFiles := map[string]bool{}
	for _, p := range changed {
		if d := path.Dir(p); strings.HasSuffix(p, ".go") && dirs[d] {
			update[d] = true
		}
		if e, present := afterByPath[p]; present && bazelFile(p) && e.Type == "blob" && e.Mode != "120000" {
			formatFiles[p] = true
		}
	}
	if len(update) == 0 && len(formatFiles) == 0 {
		return after, nil
	}
	tools, err := lookBazelTools(m)
	if err != nil {
		return "", err
	}
	scratch, err := os.MkdirTemp("", "legion-carry-bazel-format-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	checkout := filepath.Join(scratch, "checkout")
	if err := os.Mkdir(checkout, 0o755); err != nil {
		return "", err
	}
	if err := r.CheckoutTree(ctx, after, checkout); err != nil {
		return "", err
	}
	outputBase := filepath.Join(scratch, "output-base")
	started := false
	bazel := func(ctx context.Context, args ...string) error {
		// PLANTED FAULT (INFRA-8350 tester, c-gazelle-configuration negative control): the native
		// runner's `bazel run //:gazelle -- <dirs>` becomes a standalone Gazelle call with no Bazel
		// repository configuration (no -bzlmod, no -repo_config) and no module download.
		if len(args) > 2 && args[0] == "run" && args[1] == "//:gazelle" && args[2] == "--" {
			return standaloneGazelle(ctx, checkout, args[3:])
		}
		started = true
		_, err := tools.run(ctx, checkout, "bazel", nil, append([]string{"--output_base=" + outputBase}, args...)...)
		return err
	}
	defer func() {
		if started {
			err = errors.Join(err, bazel(context.WithoutCancel(ctx), "clean", "--expunge"))
		}
	}()
	gazelle := func(dirs []string) error {
		return bazel(ctx, append([]string{"run", "//:gazelle", "--"}, dirs...)...)
	}

	var bazelOIDs []string
	for _, e := range afterEntries {
		if bazelFile(e.Path) && e.Type == "blob" {
			bazelOIDs = append(bazelOIDs, e.OID)
		}
	}
	original, err := r.Blobs(ctx, bazelOIDs)
	if err != nil {
		return "", err
	}
	var removals []string
	names := map[string]map[string]bool{}
	for _, p := range moved {
		e, present := afterByPath[path.Join(p.dir, buildFile)]
		if !present {
			continue
		}
		f, err := build.ParseBuild(e.Path, original[e.OID])
		if err != nil {
			return "", err
		}
		names[p.dir] = map[string]bool{}
		for _, rl := range f.Rules("") {
			names[p.dir][rl.Name()] = true
		}
		for _, rl := range generatedRules(f) {
			if rl.Attr("visibility") != nil {
				removals = append(removals, bazelLabel(p.dir, rl.Name()))
			}
		}
	}
	if len(removals) > 0 {
		if _, err := tools.run(ctx, checkout, "buildozer", nil, append([]string{"remove visibility"}, removals...)...); err != nil {
			return "", err
		}
	}
	if err := renameTargets(ctx, tools, checkout, m, names, afterEntries); err != nil {
		return "", err
	}
	if len(update) > 0 {
		if err := gazelle(slices.Sorted(maps.Keys(update))); err != nil {
			return "", err
		}
	}

	current, err := checkoutBazelFiles(checkout)
	if err != nil {
		return "", err
	}
	for p, data := range current {
		if e, present := afterByPath[p]; !present || !bytes.Equal(data, original[e.OID]) {
			formatFiles[p] = true
		}
	}
	if len(formatFiles) > 0 {
		files := slices.Sorted(maps.Keys(formatFiles))
		if _, err := tools.run(ctx, checkout, "buildifier", nil, append([]string{"--"}, files...)...); err != nil {
			return "", err
		}
		for _, p := range files {
			if current[p], err = os.ReadFile(filepath.Join(checkout, filepath.FromSlash(p))); err != nil {
				return "", err
			}
		}
	}
	var edits []gitx.Edit
	var written [][]byte
	for _, p := range slices.Sorted(maps.Keys(current)) {
		e, present := afterByPath[p]
		if present && bytes.Equal(current[p], original[e.OID]) {
			continue
		}
		mode := "100644"
		if present {
			mode = e.Mode
		}
		edits = append(edits, gitx.Edit{Path: p, Mode: mode})
		written = append(written, current[p])
	}
	ids, err := r.HashBlobs(ctx, written)
	if err != nil {
		return "", err
	}
	for i := range edits {
		edits[i].OID = ids[i]
	}
	out, err = r.EditTree(ctx, after, edits)
	if err != nil {
		return "", err
	}
	if err := compareFreshNames(ctx, tools, checkout, m, moved, current, gazelle); err != nil {
		return "", err
	}
	return out, nil
}

func movedPackages(m manifest.Manifest, before, after []gitx.Entry) []movedPackage {
	if m.Kind != manifest.FileRename {
		return nil
	}
	var moved []movedPackage
	for i, source := range m.Sources {
		if !slices.ContainsFunc(before, func(e gitx.Entry) bool { return strings.HasPrefix(e.Path, source+"/") }) {
			continue
		}
		destination := m.Destinations[i]
		for _, e := range after {
			if path.Base(e.Path) != buildFile {
				continue
			}
			if dir := path.Dir(e.Path); manifest.Under(dir, destination) {
				moved = append(moved, movedPackage{dir: dir, old: source + strings.TrimPrefix(dir, destination)})
			}
		}
	}
	return moved
}

func generatedRules(f *build.File) []*build.Rule {
	var generated []*build.Rule
	for _, rl := range f.Rules("") {
		if goRuleKinds[rl.Kind()] && !rule.ShouldKeep(rl.Call) && !keptVisibility(rl) {
			generated = append(generated, rl)
		}
	}
	return generated
}

func keptVisibility(rl *build.Rule) bool {
	kept := false
	if visibility := rl.AttrDefn("visibility"); visibility != nil {
		build.Walk(visibility, func(e build.Expr, _ []build.Expr) { kept = kept || rule.ShouldKeep(e) })
	}
	return kept
}

func renameTargets(ctx context.Context, tools bazelTools, checkout string, m manifest.Manifest, names map[string]map[string]bool, entries []gitx.Entry) error {
	if len(m.BazelRenames) == 0 {
		return nil
	}
	tree := make(map[string]bool, len(entries))
	for _, e := range entries {
		tree[e.Path] = true
	}
	var commands bytes.Buffer
	global := []textNeedle{}
	local := map[string][]textNeedle{}
	for _, old := range slices.Sorted(maps.Keys(m.BazelRenames)) {
		pkg, name, _ := manifest.SplitLabel(old)
		dir := packageDir(pkg)
		renamed := m.BazelRenames[old]
		if !names[dir][name] {
			return &refuse.Refusal{Kind: "bad-move-map", Subject: m.ID,
				Reason: fmt.Sprintf("bazel_renames renames %s, which is no rule of a BUILD.bazel this map moves", old),
				Next:   "list in bazel_renames only the targets of the moved packages, at their new package paths"}
		}
		fmt.Fprintf(&commands, "set name %s|%s\n", renamed, old)
		global = append(global, textNeedle{old: old, new: bazelLabel(dir, renamed), treePath: true})
		for _, quote := range []string{`"`, `'`} {
			for _, prefix := range []string{"", ":"} {
				local[dir] = append(local[dir], textNeedle{old: quote + prefix + name + quote, new: quote + prefix + renamed + quote})
			}
		}
	}
	if _, err := tools.run(ctx, checkout, "buildozer", commands.Bytes(), "-f", "-"); err != nil {
		return err
	}
	labelFile := func(text string) bool {
		pkg, name, found := strings.Cut(strings.TrimPrefix(text, "//"), ":")
		return found && tree[path.Join(pkg, name)]
	}
	for _, e := range entries {
		if !bazelFile(e.Path) || e.Type != "blob" || e.Mode == "120000" {
			continue
		}
		file := filepath.Join(checkout, filepath.FromSlash(e.Path))
		content, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		needles := append(slices.Clone(global), local[path.Dir(e.Path)]...)
		slices.SortStableFunc(needles, func(a, b textNeedle) int { return len(b.old) - len(a.old) })
		if rewritten := rewriteText(content, needles, labelFile, nil, nil); !bytes.Equal(rewritten, content) {
			if err := os.WriteFile(file, rewritten, 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

func compareFreshNames(ctx context.Context, tools bazelTools, checkout string, m manifest.Manifest, moved []movedPackage, formatted map[string][]byte, gazelle func([]string) error) error {
	carried := map[string][]string{}
	for _, p := range moved {
		if path.Base(p.old) == path.Base(p.dir) || formatted[path.Join(p.dir, buildFile)] == nil {
			continue
		}
		var err error
		if carried[p.dir], err = goRules(ctx, tools, checkout, p.dir); err != nil {
			return err
		}
	}
	if len(carried) == 0 {
		return nil
	}
	renamed := slices.Sorted(maps.Keys(carried))
	for _, d := range renamed {
		if err := os.Remove(filepath.Join(checkout, filepath.FromSlash(d), buildFile)); err != nil {
			return err
		}
	}
	if err := gazelle(renamed); err != nil {
		return err
	}
	for _, d := range renamed {
		fresh, err := goRules(ctx, tools, checkout, d)
		if err != nil {
			return err
		}
		if !slices.Equal(carried[d], fresh) {
			return &refuse.Refusal{Kind: "bad-move-map", Subject: refuse.Path(d),
				Reason: fmt.Sprintf("map %s moves a package to %s, whose last path element changes, and its BUILD.bazel holds the Go rules [%s] where native Gazelle writes [%s] for it fresh",
					m.ID, refuse.Path(d), strings.Join(carried[d], ", "), strings.Join(fresh, ", ")),
				Next: fmt.Sprintf("list in bazel_renames each target of %s whose name follows the old last path element, with the name Gazelle writes, and run the command again", refuse.Path(d))}
		}
	}
	return nil
}

func goRules(ctx context.Context, tools bazelTools, checkout, d string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(checkout, filepath.FromSlash(d), buildFile)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	printed, err := tools.run(ctx, checkout, "buildozer", nil, "print kind name", bazelLabel(d, "all"))
	if err != nil {
		return nil, err
	}
	var listed []string
	for line := range strings.Lines(string(printed)) {
		kind, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		if goRuleKinds[kind] {
			listed = append(listed, kind+" "+name)
		}
	}
	slices.Sort(listed)
	return listed, nil
}

func checkoutBazelFiles(checkout string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(checkout, func(file string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || !bazelFile(file) {
			return err
		}
		rel, err := filepath.Rel(checkout, file)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)], err = os.ReadFile(file)
		return err
	})
	return files, err
}

func packageDir(pkg string) string {
	if pkg == "" {
		return "."
	}
	return pkg
}

func bazelLabel(d, name string) string {
	if d == "." {
		d = ""
	}
	return "//" + d + ":" + name
}

type bazelTools map[string]string

func lookBazelTools(m manifest.Manifest) (bazelTools, error) {
	tools := bazelTools{}
	for _, name := range []string{"bazel", "buildozer", "buildifier"} {
		found, err := exec.LookPath(name)
		if err != nil {
			return nil, &refuse.Refusal{Kind: "no-bazel-tool", Subject: name,
				Reason: fmt.Sprintf("map %s sets bazel_format, which runs %s, and %s is not on PATH: %v", m.ID, name, name, err),
				Next:   fmt.Sprintf("put %s on PATH as tools/moves/README.md, \"Bazel files after a move\", says, and run the command again", name)}
		}
		tools[name] = found
	}
	return tools, nil
}

func (t bazelTools) run(ctx context.Context, dir, name string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, t[name], args...)
	cmd.Dir = dir
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if name == "buildozer" && errors.As(err, &exit) && exit.ExitCode() == 3 {
		err = nil
	}
	if err != nil {
		const keep = 8 << 10
		diagnostic := stderr.Bytes()
		if len(diagnostic) > keep {
			diagnostic = diagnostic[len(diagnostic)-keep:]
		}
		shown := args
		if len(shown) > 8 {
			shown = append(slices.Clone(shown[:8]), fmt.Sprintf("(and %d more)", len(args)-8))
		}
		return nil, fmt.Errorf("bazel_format: %s %s, in a checkout of the transformed tree: %w\n%s", name, strings.Join(shown, " "), err, diagnostic)
	}
	return stdout.Bytes(), nil
}

// standaloneGazelle is the planted fault's runner: the gazelle binary on PATH, run with
// GOPROXY=off and GOSUMDB=off, outside Bazel.
func standaloneGazelle(ctx context.Context, checkout string, dirs []string) error {
	standalone, err := exec.LookPath("gazelle")
	if err != nil {
		return fmt.Errorf("bazel_format: planted fault: no standalone gazelle on PATH: %w", err)
	}
	cmd := exec.CommandContext(ctx, standalone, append([]string{"update", "-repo_root=" + checkout, "-go_naming_convention_external=import"}, dirs...)...)
	cmd.Dir = checkout
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("bazel_format: planted fault: standalone gazelle update %s: %w\n%s", strings.Join(dirs, " "), err, stderr.Bytes())
	}
	return nil
}
