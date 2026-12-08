// Command bazel-tags is the inventory of the Go files the required targets compile: it lists
// each Go file of the modules the root go.work uses, outside testdata and the paths Gazelle
// excludes and without `//go:build ignore`, with its build constraint, and names for each a
// required target and configuration that compile it. It prints each file that no required target
// compiles, one a line with its constraint, and exits 1 when it printed one.
//
// A required target belongs to a full configuration of .github/ci/configurations.json.
// The inventory includes every merge-group configuration, including suites held back on PRs.
// A file compiles in a required target in one of two ways:
//   - Bazel compiles it as a source of a go_library, go_test, go_binary or go_source.
//     cquery supplies configured edges, platforms, tags and transitions. go_srcs and
//     go_srcs_for_platform end the walk because they hold sources without compiling them.
//     Manual targets count only where the configuration names them, or a requested target
//     depends on them.
//   - The target's own command compiles it with the host go: a cross build, a go vet, a build
//     with more tags, which hostgo.json beside this file lists; `go list -deps` of each entry's
//     packages under its platform and tag sets says which files that is, and the Darwin vets'
//     sets are the lines .github/scripts/go_build_tags.py prints, as the targets read them.
//
// Usage, from the root of the checkout:
//
//	bazel-tags [-root <checkout>] [-bazel <command>] [-list <file>] [-without <target>]... [-configurations <file>] [-workflow <file>] [-hostgo <file>]
//
// -without leaves out a target's hostgo.json entries, so a run can show the files only that
// target compiles (without the three go_vet_darwin targets, a file only a Darwin vet compiles is
// printed). -list writes every file, tab-separated: its path, its constraint
// (`-` for none), and the configuration name, target and compile context, or NONE.
// -configurations overrides .github/ci/configurations.json under -root.
// -workflow overrides .github/workflows/ci.yaml under -root, whose shard timeout bounds the
// configurations' --test_timeout values.
// Exit codes: 0 every file compiles, 1 it printed a file, 2 it could not answer.
package main

import (
	"flag"
	"fmt"
	"go/build"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

func main() {
	os.Exit(runWith(os.Args[1:], os.Stdout, os.Stderr, sources{}))
}

// sources holds the repository and tool reads. A nil field reads the checkout itself.
type sources struct {
	modules        func() ([]string, error)
	configurations func() (*configurations.File, error)
	cquery         func(startupFlags, flags []string, expr string) (*cqueryOutput, error)
	tagSets        func(module, goos, goarch string) ([][]string, error)
	goList         func(e hostGoEntry, goos, goarch string, tags []string) ([]string, error)
	hostGo         []hostGoEntry
}

// goContext is what decides whether a compile takes a file: the platform, cgo, tags and race.
type goContext struct {
	GOOS, GOARCH string
	Cgo          bool
	Tags         []string
	Race         bool
}

func (c goContext) String() string {
	tags := "-"
	if len(c.Tags) > 0 {
		tags = strings.Join(c.Tags, ",")
	}
	text := fmt.Sprintf("%s/%s tags=%s", c.GOOS, c.GOARCH, tags)
	if c.Race {
		text += " race"
	}
	return text
}

// buildContext is go/build's context for the compile: the tags it is given, and race, which the
// race build sets, as the go command and rules_go set it.
func (c goContext) buildContext() build.Context {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = c.GOOS, c.GOARCH, c.Cgo
	ctx.BuildTags = append([]string(nil), c.Tags...)
	if c.Race {
		ctx.BuildTags = append(ctx.BuildTags, "race")
	}
	// The experiments the toolchain sets; the architecture levels (amd64.v1, ...) are the host's,
	// and no constraint of the repository names one.
	ctx.ToolTags = slices.DeleteFunc(slices.Clone(build.Default.ToolTags), func(tag string) bool {
		return !strings.HasPrefix(tag, "goexperiment.")
	})
	return ctx
}

// coverage is what compiles a file: a required target in a configuration.
type coverage struct {
	Configuration, Target, Config string
}

func runWith(args []string, stdout, stderr io.Writer, src sources) int {
	flags := flag.NewFlagSet("bazel-tags", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", ".", "the root of the checkout")
	hostGoFile := flags.String("hostgo", "", "the required targets that compile Go with the host go (default: tools/bazelci/cmd/bazel-tags/hostgo.json under -root)")
	var without []string
	flags.Func("without", "a target whose hostgo.json entries the run leaves out (repeatable, or comma-separated)", func(value string) error {
		for _, item := range strings.Split(value, ",") {
			if item = strings.TrimSpace(item); item != "" {
				without = append(without, item)
			}
		}
		return nil
	})
	listPath := flags.String("list", "", "write every file, its constraint and what compiles it to this file")
	configurationsPath := flags.String("configurations", "", "read this configuration file (default: .github/ci/configurations.json under -root)")
	workflowPath := flags.String("workflow", "", "read this workflow file for the shard timeout (default: .github/workflows/ci.yaml under -root)")
	bazel := flags.String("bazel", "bazel", "the Bazel command")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "bazel-tags: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	absRoot, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-tags: %v\n", err)
		return 2
	}
	scratch, err := os.MkdirTemp("", "bazel-tags-")
	if err != nil {
		fmt.Fprintf(stderr, "bazel-tags: %v\n", err)
		return 2
	}
	defer os.RemoveAll(scratch)
	src = src.withDefaults(absRoot, scratch, *bazel, *configurationsPath, *workflowPath)
	if src.hostGo == nil {
		file := *hostGoFile
		if file == "" {
			file = filepath.Join(absRoot, "tools", "bazelci", "cmd", "bazel-tags", "hostgo.json")
		}
		if src.hostGo, err = readHostGo(file); err != nil {
			fmt.Fprintf(stderr, "bazel-tags: %v\n", err)
			return 2
		}
	}
	inv, err := inventory(absRoot, src, without, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-tags: %v\n", err)
		return 2
	}
	if *listPath != "" {
		if err := os.WriteFile(*listPath, []byte(inv.listing()), 0o644); err != nil {
			fmt.Fprintf(stderr, "bazel-tags: %v\n", err)
			return 2
		}
	}
	missing := inv.uncovered()
	for _, f := range missing {
		fmt.Fprintf(stdout, "%s\t%s\n", f.Path, constraintText(f.Constraint))
	}
	fmt.Fprintf(stderr, "bazel-tags: %d Go files; %d compile in a required target, %d in none\n", len(inv.files), len(inv.files)-len(missing), len(missing))
	if len(missing) > 0 {
		return 1
	}
	return 0
}

func (s sources) withDefaults(root, scratch, bazel, configurationsPath, workflowPath string) sources {
	if s.modules == nil {
		s.modules = func() ([]string, error) { return workModules(root) }
	}
	if s.configurations == nil {
		s.configurations = func() (*configurations.File, error) {
			if configurationsPath == "" {
				configurationsPath = filepath.Join(root, ".github", "ci", "configurations.json")
			}
			if workflowPath == "" {
				workflowPath = filepath.Join(root, ".github", "workflows", "ci.yaml")
			}
			return configurations.Read(configurationsPath, workflowPath)
		}
	}
	if s.cquery == nil {
		s.cquery = func(startupFlags, flags []string, expr string) (*cqueryOutput, error) {
			return runCquery(bazel, root, scratch, startupFlags, flags, expr)
		}
	}
	if s.tagSets == nil {
		s.tagSets = func(module, goos, goarch string) ([][]string, error) {
			return scriptTagSets(root, module, goos, goarch)
		}
	}
	if s.goList == nil {
		s.goList = func(e hostGoEntry, goos, goarch string, tags []string) ([]string, error) {
			return goListFiles(root, e, goos, goarch, tags)
		}
	}
	return s
}

func constraintText(expr string) string {
	if expr == "" {
		return "-"
	}
	return expr
}

// inventoryResult is each file and the first thing found to compile it.
type inventoryResult struct {
	files  []goFile
	covers map[string]*coverage
}

func (r inventoryResult) uncovered() []goFile {
	var out []goFile
	for _, f := range r.files {
		if r.covers[f.Path] == nil {
			out = append(out, f)
		}
	}
	return out
}

func (r inventoryResult) listing() string {
	var b strings.Builder
	for _, f := range r.files {
		if c := r.covers[f.Path]; c != nil {
			fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\n", f.Path, constraintText(f.Constraint), c.Configuration, c.Target, c.Config)
		} else {
			fmt.Fprintf(&b, "%s\t%s\tNONE\n", f.Path, constraintText(f.Constraint))
		}
	}
	return b.String()
}

func inventory(root string, src sources, without []string, progress io.Writer) (inventoryResult, error) {
	modules, err := src.modules()
	if err != nil {
		return inventoryResult{}, err
	}
	files, err := listFiles(root, modules)
	if err != nil {
		return inventoryResult{}, err
	}
	slices.SortFunc(files, func(a, b goFile) int { return strings.Compare(a.Path, b.Path) })
	result := inventoryResult{files: files, covers: map[string]*coverage{}}
	known := map[string]bool{}
	for _, f := range files {
		known[f.Path] = true
	}
	cover := func(file string, c coverage) {
		if known[file] && result.covers[file] == nil {
			result.covers[file] = &c
		}
	}

	configs, err := src.configurations()
	if err != nil {
		return result, err
	}
	runs, err := configurationRuns(configs)
	if err != nil {
		return result, err
	}
	// The runs whose top targets hold each label, for the host go entries.
	holders := map[string][]configurationRun{}
	matched := map[string]bool{}
	match := func(file string, ctx goContext) (bool, error) {
		if !known[file] {
			return false, nil
		}
		key := file + "\x00" + ctx.String() + fmt.Sprint(ctx.Cgo)
		if ok, seen := matched[key]; seen {
			return ok, nil
		}
		bc := ctx.buildContext()
		path := filepath.Join(root, filepath.FromSlash(file))
		ok, err := bc.MatchFile(filepath.Dir(path), filepath.Base(path))
		if err != nil {
			return false, err
		}
		matched[key] = ok
		return ok, nil
	}
	for i, run := range runs {
		flags := run.queryFlags()
		flagText := strings.Join(flags, " ")
		fmt.Fprintf(progress, "bazel-tags: [%d/%d] %s, bazel %s %s on %s/%s\n", i+1, len(runs), run.Name, run.Command, flagText, run.GOOS, run.GOARCH)
		top, err := src.cquery(run.StartupFlags, flags, run.Expression())
		if err != nil {
			return result, err
		}
		if err := top.keepRequired(run.Configuration); err != nil {
			return result, err
		}
		for _, label := range top.topLabels() {
			holders[label] = append(holders[label], run)
		}
		closure, err := src.cquery(run.StartupFlags, flags, run.closureExpression())
		if err != nil {
			return result, err
		}
		err = compiledByBazel(run, top, closure, match, func(file, target string, ctx goContext) {
			cover(file, coverage{Configuration: run.Name, Target: target, Config: ctx.String() + " (" + flagText + ")"})
		})
		if err != nil {
			return result, err
		}
	}

	entries, err := leaveOut(src.hostGo, without)
	if err != nil {
		return result, err
	}
	// The go commands run so far, by module, packages, platform, cgo, tags, race and tests: a later
	// identical command lists the same files, each of which the first run covered already.
	listedBefore := map[string]bool{}
	for _, e := range entries {
		held := holders[e.Target]
		if len(held) == 0 {
			return result, fmt.Errorf("hostgo.json names %s, which no required configuration requests", e.Target)
		}
		platforms := map[[2]string]string{}
		for _, run := range held {
			goos, goarch := e.GOOS, e.GOARCH
			if goos == "" {
				goos = run.GOOS
			}
			if goarch == "" {
				goarch = run.GOARCH
			}
			if _, ok := platforms[[2]string{goos, goarch}]; !ok {
				platforms[[2]string{goos, goarch}] = run.Name
			}
		}
		// Sort platforms so progress and the configuration credited by -list stay deterministic.
		for _, platform := range slices.SortedFunc(maps.Keys(platforms), func(a, b [2]string) int { return slices.Compare(a[:], b[:]) }) {
			configuration := platforms[platform]
			goos, goarch := platform[0], platform[1]
			sets := e.Tags
			if e.TagsFrom != "" {
				if sets, err = src.tagSets(e.Module, goos, goarch); err != nil {
					return result, err
				}
			}
			for _, tags := range sets {
				fmt.Fprintf(progress, "bazel-tags: %s, host go %s/%s -tags=%s\n", e.Target, goos, goarch, strings.Join(tags, ","))
				key := strings.Join([]string{e.Module, strings.Join(e.Packages, " "), goos, goarch, e.Cgo, strings.Join(tags, ","), fmt.Sprint(e.Race), fmt.Sprint(e.Tests)}, "\x00")
				if listedBefore[key] {
					continue
				}
				listedBefore[key] = true
				listed, err := src.goList(e, goos, goarch, tags)
				if err != nil {
					return result, err
				}
				config := fmt.Sprintf("host go %s %s/%s -tags=%s", strings.Join(e.Packages, " "), goos, goarch, strings.Join(tags, ","))
				if e.Race {
					config += " -race"
				}
				for _, abs := range listed {
					rel, err := filepath.Rel(root, abs)
					if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
						continue
					}
					cover(filepath.ToSlash(rel), coverage{Configuration: configuration, Target: e.Target, Config: config})
				}
			}
		}
	}
	return result, nil
}

// leaveOut is the entries less those of each named target; a name no entry has is refused, so a
// mistyped -without cannot leave nothing out and pass.
func leaveOut(entries []hostGoEntry, without []string) ([]hostGoEntry, error) {
	for _, target := range without {
		if !slices.ContainsFunc(entries, func(e hostGoEntry) bool { return e.Target == target }) {
			return nil, fmt.Errorf("-without %s: hostgo.json has no entry of that target", target)
		}
	}
	return slices.DeleteFunc(slices.Clone(entries), func(e hostGoEntry) bool { return slices.Contains(without, e.Target) }), nil
}
