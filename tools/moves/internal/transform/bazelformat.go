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

// goRuleKinds are the kinds of rule Gazelle's Go language generates: the keys of goKinds in
// language/go/kinds.go of Gazelle v0.54.0, the release MODULE.bazel pins.
var goRuleKinds = map[string]bool{
	"go_binary":        true,
	"go_library":       true,
	"go_proto_library": true,
	"go_repository":    true,
	"go_test":          true,
	"go_tool_library":  true,
}

// buildFile is the name of the build file bazel_format reads, writes and compares, the one
// Gazelle writes first; bazelFile also takes .bzl files.
const buildFile = "BUILD.bazel"

func bazelFile(p string) bool { return path.Base(p) == buildFile || strings.HasSuffix(p, ".bzl") }

// movedPackage is a package directory under a file_rename destination, at its new path, and the
// path it had before the move.
type movedPackage struct{ dir, old string }

// formatBazel is bazel_format on after, the tree that map m's kind transform and patches made of
// before. In a checkout of after in a scratch directory it runs the standard tools, each by
// its documented command: buildozer removes the visibility of each generated rule of each moved
// package, sets each name of bazel_renames, and the carry's text rewrite of non-Go targets
// follows each reference to a renamed target; the checkout's own `bazel run //:gazelle`
// updates the moved packages and every directory of a Go file the map added, changed or removed;
// buildifier formats each Bazel file the map changed. It reads back the changed Bazel files
// alone. Last, for each moved package whose last path element changed, Gazelle writes that
// package's BUILD.bazel fresh, and a carried file whose Gazelle Go rules differ from the fresh
// one's refuses the map. The Bazel server it started stops, its output base removed, and the
// scratch directory with it.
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
	// Every bazel command names the output base, beside the checkout so that Gazelle does not
	// walk it, because clean --expunge deletes the output base it runs in: one that a user or
	// system rc names with startup --output_base would be shared, and the command line wins over
	// an rc. Nothing reads this one again, so clean --expunge stops its server and removes it.
	outputBase := filepath.Join(scratch, "output-base")
	started := false
	bazel := func(ctx context.Context, args ...string) error {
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

	// buildifier formats every Bazel file the map or the tools changed.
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

// movedPackages lists each package of a file_rename's moved directories at its new path: each
// directory at or under a destination whose source directory the tree before the move held, with
// a BUILD.bazel after it. Other kinds move no package, and a tree the map has already moved moves
// none.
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

// generatedRules are the rules of f that bazel_format may change: each of a kind Gazelle's Go
// language generates, with no `# keep` on the rule, on its visibility or on any value of it, as
// Gazelle's own rule.ShouldKeep decides it of each.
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

// renameTargets sets each name of bazel_renames with buildozer, then rewrites, through the text
// rewrite of non-Go targets, each reference in a BUILD.bazel or .bzl file to the old label, and,
// in the files of the target's own package, to its old name as a whole string or a relative
// label. Each label must name a rule of a moved package.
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
	// A label followed by '.' names a file of its package where the tree holds that file.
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

// compareFreshNames refuses the map where a moved package whose last path element changed holds
// Gazelle Go rules (buildozer's `print kind name`) other than those Gazelle writes for it fresh,
// in the checkout of the formatted tree with that package's BUILD.bazel removed.
// Gazelle's update keeps a name it matches by importpath, so this is what shows a rename that
// bazel_renames leaves out or names wrongly. A `# keep` protects a rule from edits, not its name
// from this comparison.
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

// goRules is buildozer's `print kind name` of the rules of package d of a Gazelle Go kind, sorted.
// A package with no BUILD.bazel lists none: Gazelle writes none for a package it gives no rules.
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

// checkoutBazelFiles reads every regular BUILD.bazel and .bzl file of the checkout, by its
// repository path; it follows no symbolic link, so it reads nothing of Bazel's output base.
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

// run runs tool name in dir, with stdin (nil for none) as its standard input and the caller's
// environment, and returns its standard output. buildozer's exit 3, a command that succeeded and
// changed no file, is a success.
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
