// Command bazel-tags is the inventory of the Go files the required targets compile: it lists
// each Go file of the modules the root go.work uses, outside testdata and the paths Gazelle
// excludes and without `//go:build ignore`, with its build constraint, and names for each a
// required target and configuration that compile it. It prints each file that no required target
// compiles, one a line with its constraint, and exits 1 when it printed one.
//
// A required target belongs to a full configuration of .github/ci/configurations.json.
// The inventory includes every merge-group configuration, including suites held back on PRs.
// A file compiles in a required target in one of two ways:
//   - Bazel compiles it as a source of a go_library, go_test or go_binary.
//     cquery supplies configured edges, platforms, tags and transitions. go_srcs,
//     go_srcs_for_platform and standalone go_source providers compile nothing. Embedded sources
//     are credited to their real compiler. Manual targets count only where the configuration
//     names them, or a requested target depends on them.
//   - A required test actually runs a host-Go compiler. Its configured execution constructor
//     supplies the command, preparation and owning Go test; a build-only holder earns no nested
//     execution credit. Native CGO defaults must resolve or give identical repository file sets.
//
// Usage, from the root of the checkout:
//
//	bazel-tags [-root <checkout>] [-bazel <command>] [-list <file>] [-without <target>]... [-configurations <file>] [-workflow <file>]
//
// -without leaves out a target's host-Go commands, so a run can show the files only that
// target compiles. -list writes every file, tab-separated: its path, its constraint
// (`-` for none), and the configuration name, target and compile context, or NONE.
// -configurations overrides .github/ci/configurations.json under -root.
// -workflow overrides .github/workflows/ci.yaml under -root, whose shard timeout bounds the
// configurations' --test_timeout values.
// Exit codes: 0 every file compiles, 1 it printed a file, 2 it could not answer.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/build"
	"io"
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
	hostFiles      func(h hostCompile) ([]string, string, error)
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
	var without []string
	flags.Func("without", "a target whose host-Go commands the run leaves out (repeatable, or comma-separated)", func(value string) error {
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
	if s.hostFiles == nil {
		s.hostFiles = func(h hostCompile) ([]string, string, error) {
			return hostFiles(root, h)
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
	var host []hostCompile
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
		closure, err := src.cquery(run.StartupFlags, flags, run.closureExpression())
		if err != nil {
			return result, err
		}
		commands, err := configuredHostCompiles(run, top, closure)
		if err != nil {
			return result, err
		}
		host = append(host, commands...)
		err = compiledByBazel(run, top, closure, match, func(file, target string, ctx goContext) {
			cover(file, coverage{Configuration: run.Name, Target: target, Config: ctx.String() + " (" + flagText + ")"})
		})
		if err != nil {
			return result, err
		}
	}

	commands, err := leaveOut(host, without)
	if err != nil {
		return result, err
	}
	// Sort deterministically by platform, target and configuration name so -list and progress
	// stay reproducible across runs.
	slices.SortStableFunc(commands, func(a, b hostCompile) int {
		if c := strings.Compare(a.Run.GOOS+"/"+a.Run.GOARCH, b.Run.GOOS+"/"+b.Run.GOARCH); c != 0 {
			return c
		}
		if c := strings.Compare(a.Target, b.Target); c != 0 {
			return c
		}
		return strings.Compare(a.Run.Name, b.Run.Name)
	})
	// Deduplicate only on full compile/selection/variant identity, never on a narrow tag/platform
	// subset that would collapse distinct server variants, overlays, workspaces or test filters.
	type dedupeKey struct {
		Target      string
		GOOS        string
		GOARCH      string
		Tag         string
		Flags       []string
		Args        []string
		Config      buildConfig
		Environment []string
		Command     hostCommand
	}
	listedBefore := map[string]bool{}
	for _, h := range commands {
		if h.Run.Command != "test" {
			fmt.Fprintf(progress, "bazel-tags: %s/%s is build-only; no nested execution credit\n", h.Run.Name, h.Target)
			continue
		}
		identity, err := json.Marshal(dedupeKey{
			Target:      h.Target,
			GOOS:        h.Run.GOOS,
			GOARCH:      h.Run.GOARCH,
			Tag:         h.Run.Tag,
			Flags:       h.Run.Flags,
			Args:        h.Args,
			Config:      h.Config,
			Environment: h.Environment,
			Command:     h.Command,
		})
		if err != nil {
			return result, err
		}
		key := string(identity)
		if listedBefore[key] {
			continue
		}
		listedBefore[key] = true
		listed, context, err := src.hostFiles(h)
		if err != nil {
			return result, fmt.Errorf("%s: %s: %w", h.Run.Name, h.Target, err)
		}
		fmt.Fprintf(progress, "bazel-tags: %s, %s\n", h.Target, context)
		for _, abs := range listed {
			rel, err := filepath.Rel(root, abs)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			cover(filepath.ToSlash(rel), coverage{Configuration: h.Run.Name, Target: h.Target, Config: context})
		}
	}
	return result, nil
}

// leaveOut refuses an unknown target, so a misspelled control cannot leave nothing out and pass.
func leaveOut(commands []hostCompile, without []string) ([]hostCompile, error) {
	for _, target := range without {
		if !slices.ContainsFunc(commands, func(h hostCompile) bool { return h.Run.Command == "test" && h.Target == target }) {
			return nil, fmt.Errorf("-without %s: no configured host-Go command of that target", target)
		}
	}
	return slices.DeleteFunc(slices.Clone(commands), func(h hostCompile) bool { return slices.Contains(without, h.Target) }), nil
}
