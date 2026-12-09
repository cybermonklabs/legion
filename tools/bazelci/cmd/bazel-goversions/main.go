// Command bazel-goversions compares the Go modules selected by shipped release and image builds
// with Bazel's resolution. It reads each family's platforms from its execution owner and runs
// that owner's list command with its GOOS, GOARCH, cgo, flags, packages and workspace.
// Bazel's go_deps repositories resolve the root go.work. Each difference has four columns:
//
//	<recipe>	<module>	<the recipe's version>	<Bazel's version>
//
// Usage, from the root of the checkout:
//
//	bazel-goversions [-root <the root of the checkout>] [-bazel <command>] [-list]
//
// Exit codes: 0 every module agrees, 1 it printed a difference, 2 it could not answer.
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// recipe identifies a shipped family and the platforms its execution owner builds.
// Build commands, environments and package sets stay in the executed owner scripts.
type recipe struct {
	Name      string
	Platforms []string
}

// listFormat prints each package's module, and its replacement: `path version[ => path version]`.
const listFormat = `{{with .Module}}{{.Path}} {{.Version}}{{with .Replace}} => {{.Path}} {{.Version}}{{end}}{{end}}`

// version is what a build links for a module: the module (or its replacement) at a version.
type version struct{ Path, Version string }

// linkedModule retains different versions selected by different platforms of one family.
type linkedModule struct {
	Module  string
	Version version
}

func (v version) String() string { return v.Path + "@" + v.Version }

// sources is where the run reads the recipes' builds and Bazel's repositories; nil reads the
// checkout.
type sources struct {
	goList   func(r recipe, platform string) (string, error)
	showRepo func(repos []string) (string, error)
}

func main() {
	os.Exit(runWith(os.Args[1:], os.Stdout, os.Stderr, nil, sources{}))
}

func runWith(args []string, stdout, stderr io.Writer, rs []recipe, src sources) int {
	flags := flag.NewFlagSet("bazel-goversions", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", ".", "the root of the checkout")
	bazel := flags.String("bazel", "bazel", "the Bazel command")
	list := flags.Bool("list", false, "list shipped family/platform pairs without listing dependencies or running Bazel")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "bazel-goversions: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	absRoot, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-goversions: %v\n", err)
		return 2
	}
	scratch, err := os.MkdirTemp("", "bazel-goversions-")
	if err != nil {
		fmt.Fprintf(stderr, "bazel-goversions: %v\n", err)
		return 2
	}
	defer os.RemoveAll(scratch)
	var releaseGo string
	if rs == nil || (!*list && src.goList == nil) {
		releaseGo, err = buildReleaseOwner(absRoot, scratch)
		if err != nil {
			fmt.Fprintf(stderr, "bazel-goversions: %v\n", err)
			return 2
		}
	}
	if rs == nil {
		rs, err = shippedRecipes(absRoot, releaseGo)
		if err != nil {
			fmt.Fprintf(stderr, "bazel-goversions: %v\n", err)
			return 2
		}
	}
	if *list {
		for _, r := range rs {
			for _, platform := range r.Platforms {
				fmt.Fprintf(stdout, "%s\t%s\n", r.Name, platform)
			}
		}
		return 0
	}
	if src.goList == nil {
		src.goList = func(r recipe, platform string) (string, error) {
			return ownerList(absRoot, scratch, releaseGo, r, platform)
		}
	}
	if src.showRepo == nil {
		src.showRepo = func(repos []string) (string, error) { return showRepo(*bazel, absRoot, repos) }
	}
	diffs, err := compare(rs, src, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "bazel-goversions: %v\n", err)
		return 2
	}
	for _, d := range diffs {
		fmt.Fprintln(stdout, d)
	}
	if len(diffs) > 0 {
		return 1
	}
	return 0
}

// compare is each module of each recipe whose version differs from Bazel's, one line each.
func compare(rs []recipe, src sources, progress io.Writer) ([]string, error) {
	selected := make([]map[linkedModule]bool, len(rs))
	paths := map[string]bool{}
	for i, r := range rs {
		selected[i] = map[linkedModule]bool{}
		for _, platform := range r.Platforms {
			fmt.Fprintf(progress, "bazel-goversions: %s (%s)\n", r.Name, platform)
			out, err := src.goList(r, platform)
			if err != nil {
				return nil, err
			}
			mods, err := parseList(out)
			if err != nil {
				return nil, fmt.Errorf("%s (%s): %v", r.Name, platform, err)
			}
			for path, v := range mods {
				selected[i][linkedModule{path, v}] = true
				paths[path] = true
			}
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	repos := make([]string, 0, len(paths))
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		repos = append(repos, canonicalRepo(path))
	}
	out, err := src.showRepo(repos)
	if err != nil {
		return nil, err
	}
	resolved, err := parseShowRepo(out)
	if err != nil {
		return nil, err
	}
	var diffs []string
	for i, r := range rs {
		modules := slices.Collect(maps.Keys(selected[i]))
		slices.SortFunc(modules, func(a, b linkedModule) int {
			if n := strings.Compare(a.Module, b.Module); n != 0 {
				return n
			}
			if n := strings.Compare(a.Version.Path, b.Version.Path); n != 0 {
				return n
			}
			return strings.Compare(a.Version.Version, b.Version.Version)
		})
		for _, linked := range modules {
			path, want := linked.Module, linked.Version
			got, ok := resolved[path]
			switch {
			case !ok:
				diffs = append(diffs, fmt.Sprintf("%s\t%s\t%s\tno repository of Bazel's", r.Name, path, want))
			case got != want:
				diffs = append(diffs, fmt.Sprintf("%s\t%s\t%s\t%s", r.Name, path, want, got))
			}
		}
	}
	return diffs, nil
}

// parseList reads go list's lines (listFormat): each module of the build by its path, at its
// version or its replacement's. A module with no version, a main module of the build, and one
// replaced by a directory are built from this checkout's source, and left out.
func parseList(out string) (map[string]version, error) {
	mods := map[string]version{}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		left, right, replaced := strings.Cut(line, " => ")
		own := strings.Fields(left)
		if len(own) == 0 || len(own) > 2 {
			return nil, fmt.Errorf("go list printed %q, which is no `path version[ => path version]`", line)
		}
		v := version{Path: own[0]}
		if len(own) == 2 {
			v.Version = own[1]
		}
		if replaced {
			by := strings.Fields(right)
			if len(by) == 0 || len(by) > 2 {
				return nil, fmt.Errorf("go list printed %q, whose replacement is no `path version`", line)
			}
			v = version{Path: by[0]}
			if len(by) == 2 {
				v.Version = by[1]
			}
		}
		if v.Version == "" {
			continue
		}
		if earlier, ok := mods[own[0]]; ok && earlier != v {
			return nil, fmt.Errorf("go list names %s at %s and at %s", own[0], earlier, v)
		}
		mods[own[0]] = v
	}
	return mods, nil
}

// canonicalRepo is the canonical name of go_deps' repository of a module: Gazelle's name for the
// path (gazelle's internal/bzlmod/go_deps.bzl, _repo_name) in the extension's namespace.
func canonicalRepo(path string) string {
	segments := strings.Split(path, "/")
	host := strings.Split(segments[0], ".")
	slices.Reverse(host)
	candidate := strings.ReplaceAll(strings.Join(append(host, segments[1:]...), "_"), "-", "_")
	var name strings.Builder
	for _, c := range candidate {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			name.WriteRune(c)
		case c >= 'A' && c <= 'Z':
			name.WriteRune(c - 'A' + 'a')
		default:
			name.WriteRune('_')
		}
	}
	return "@@gazelle++go_deps+" + name.String()
}

// showRepo runs `bazel mod show_repo` on every repository at once.
func showRepo(bazel, root string, repos []string) (string, error) {
	args := append([]string{"mod", "show_repo"}, repos...)
	cmd := exec.Command(bazel, args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s mod show_repo (%d repositories): %v: %s", bazel, len(repos), err, lastLines(stderr.String(), 5))
	}
	return string(out), nil
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// parseShowRepo reads each go_repository `bazel mod show_repo` prints, by its importpath: its
// version, and its replace with that version where it has one.
func parseShowRepo(out string) (map[string]version, error) {
	resolved := map[string]version{}
	var attrs map[string]string
	flush := func() error {
		if attrs == nil {
			return nil
		}
		path, ok := attrs["importpath"]
		if !ok {
			return fmt.Errorf("bazel mod show_repo printed a repository %q with no importpath", attrs["name"])
		}
		v := version{Path: path, Version: attrs["version"]}
		if replace := attrs["replace"]; replace != "" {
			v.Path = replace
		}
		resolved[path] = v
		attrs = nil
		return nil
	}
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "go_repository("):
			if err := flush(); err != nil {
				return nil, err
			}
			attrs = map[string]string{}
		case attrs != nil && line == ")":
			if err := flush(); err != nil {
				return nil, err
			}
		case attrs != nil:
			name, value, ok := strings.Cut(line, " = ")
			if ok && strings.HasPrefix(value, `"`) {
				attrs[name] = strings.TrimSuffix(strings.TrimSuffix(value, ","), `"`)[1:]
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return resolved, nil
}
