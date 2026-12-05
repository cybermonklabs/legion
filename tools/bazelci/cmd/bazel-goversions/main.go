// Command bazel-goversions is R19's comparison (dispatch://INFRA-7803/spec#b-rc-go-versions): for
// each recipe that builds a Go binary a release or an image ships, it lists the module versions the
// recipe's build selects (`go list -deps` of the recipe's packages, with its GOWORK, GOFLAGS,
// CGO_ENABLED and GOOS) and the version Bazel resolves for each (`bazel mod show_repo` of the
// module's go_deps repository, whose version, or replace and its version, is Gazelle's
// resolution of the root go.work), and prints each module whose versions differ:
//
//	<recipe>	<module>	<the recipe's version>	<Bazel's version>
//
// Usage, from the root of the checkout:
//
//	bazel-goversions [-root <the root of the checkout>] [-bazel <command>]
//
// Exit codes: 0 every module agrees, 1 it printed a difference, 2 it could not answer.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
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

// recipe is one build of shipped Go binaries, as its file runs it.
type recipe struct {
	Name     string   // what ships
	Source   string   // where the build is written
	Dir      string   // the module directory the build runs in, from the root
	Work     string   // workOff, workRoot or workWorker
	Cgo      string   // CGO_ENABLED, "" for go's default
	GOOS     []string // the systems it builds for (a module's version is the same on each; the set of modules is not)
	Packages []string // the main packages it builds
}

const (
	workOff    = "off"    // GOWORK=off: the module's go.mod alone
	workRoot   = "root"   // the root go.work
	workWorker = "worker" // the root go.work without packages/envoy/infra and tools
)

// workerDrops is what the worker image's go-modules stage drops from the root go.work, copied by
// hand from that stage's `go work edit -dropuse` list (packages/daemon/docker/worker.Dockerfile).
var workerDrops = []string{"packages/envoy/infra", "tools"}

var recipes = []recipe{
	{
		Name: "the Envoy server image's envoy-listener, envoy-dispatch, envoy-broker and agent-secrets", Source: "packages/envoy/docker/Dockerfile, the build stage's go builds",
		Dir: "packages/envoy", Work: workOff, Cgo: "0", GOOS: []string{"linux"},
		Packages: []string{"./cmd/listener", "./cmd/dispatch", "./cmd/cipherd", "./cmd/cipher"},
	},
	{
		Name: "the envoy-listener release archives", Source: ".github/workflows/release-envoy-listener.yaml, the build job's step \"Build envoy binary\"",
		Dir: "packages/envoy", Work: workRoot, GOOS: []string{"linux"},
		Packages: []string{"./cmd/listener"},
	},
	{
		Name: "the agent-secrets release archives", Source: ".github/workflows/release-envoy-listener.yaml, the release_build job's step \"Build agent-secrets binaries\"",
		Dir: "packages/envoy", Work: workRoot, Cgo: "0", GOOS: []string{"linux", "darwin"},
		Packages: []string{"./cmd/cipher", "./cmd/cipher-helper"},
	},
	{
		Name: "the worker image's legion", Source: "packages/daemon/docker/worker.Dockerfile, the go-modules stage's go work edit and the go stage's go build",
		Dir: "packages/daemon", Work: workWorker, Cgo: "0", GOOS: []string{"linux"},
		Packages: []string{"./cmd/legion"},
	},
	{
		Name: "the worker image's agent-secrets", Source: "packages/daemon/docker/worker.Dockerfile, the go-modules stage's go work edit and the go stage's go build",
		Dir: "packages/envoy", Work: workWorker, Cgo: "0", GOOS: []string{"linux"},
		Packages: []string{"./cmd/cipher"},
	},
	{
		Name: "the released legion archives", Source: ".github/scripts/release-build-legion.sh, go_build",
		Dir: "packages/daemon", Work: workRoot, Cgo: "0", GOOS: []string{"linux", "darwin"},
		Packages: []string{"./cmd/legion"},
	},
}

// listFormat prints each package's module, and its replacement: `path version[ => path version]`.
const listFormat = `{{with .Module}}{{.Path}} {{.Version}}{{with .Replace}} => {{.Path}} {{.Version}}{{end}}{{end}}`

// version is what a build links for a module: the module (or its replacement) at a version.
type version struct{ Path, Version string }

func (v version) String() string { return v.Path + "@" + v.Version }

// sources is where the run reads the recipes' builds and Bazel's repositories; nil reads the
// checkout.
type sources struct {
	goList   func(r recipe, goos string) (string, error)
	showRepo func(repos []string) (string, error)
}

func main() {
	os.Exit(runWith(os.Args[1:], os.Stdout, os.Stderr, recipes, sources{}))
}

func runWith(args []string, stdout, stderr io.Writer, rs []recipe, src sources) int {
	flags := flag.NewFlagSet("bazel-goversions", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", ".", "the root of the checkout")
	bazel := flags.String("bazel", "bazel", "the Bazel command")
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
	if src.goList == nil {
		src.goList = func(r recipe, goos string) (string, error) { return goList(absRoot, scratch, r, goos) }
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
	selected := make([]map[string]version, len(rs))
	paths := map[string]bool{}
	for i, r := range rs {
		selected[i] = map[string]version{}
		for _, goos := range r.GOOS {
			out, err := src.goList(r, goos)
			if err != nil {
				return nil, err
			}
			mods, err := parseList(out)
			if err != nil {
				return nil, fmt.Errorf("%s (GOOS=%s): %v", r.Name, goos, err)
			}
			for path, v := range mods {
				selected[i][path] = v
				paths[path] = true
			}
		}
		fmt.Fprintf(progress, "bazel-goversions: %s (%s) links %d modules\n", r.Name, r.Source, len(selected[i]))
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
		for _, path := range slices.Sorted(maps.Keys(selected[i])) {
			want := selected[i][path]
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

// goList runs the recipe's go list in its directory, with its workspace, for one GOOS.
func goList(root, scratch string, r recipe, goos string) (string, error) {
	env := append(os.Environ(), "GOFLAGS=", "GOOS="+goos)
	if r.Cgo != "" {
		env = append(env, "CGO_ENABLED="+r.Cgo)
	}
	switch r.Work {
	case workOff:
		env = append(env, "GOWORK=off")
	case workRoot:
		env = append(env, "GOWORK="+filepath.Join(root, "go.work"))
	case workWorker:
		work, err := workerWorkspace(root, scratch)
		if err != nil {
			return "", err
		}
		env = append(env, "GOWORK="+work)
	default:
		return "", fmt.Errorf("%s: no workspace %q", r.Name, r.Work)
	}
	args := append([]string{"list", "-deps", "-f", listFormat}, r.Packages...)
	cmd := exec.Command("go", args...)
	cmd.Dir = filepath.Join(root, filepath.FromSlash(r.Dir))
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: go list -deps in %s (GOOS=%s, workspace %s): %v: %s", r.Name, r.Dir, goos, r.Work, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// workerWorkspace writes, once, the worker image's go.work: the root's, with its sum file, less
// the modules the image drops, its other modules named by absolute path so it works from scratch.
func workerWorkspace(root, scratch string) (string, error) {
	dir := filepath.Join(scratch, "worker")
	work := filepath.Join(dir, "go.work")
	if _, err := os.Stat(work); err == nil {
		return work, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, name := range []string{"go.work", "go.work.sum"} {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
			return "", err
		}
	}
	uses, err := exec.Command("go", "work", "edit", "-json", work).Output()
	if err != nil {
		return "", fmt.Errorf("go work edit -json %s: %v", work, err)
	}
	var parsed struct{ Use []struct{ DiskPath string } }
	if err := json.Unmarshal(uses, &parsed); err != nil {
		return "", err
	}
	args := []string{"work", "edit"}
	for _, use := range parsed.Use {
		args = append(args, "-dropuse="+use.DiskPath)
		clean := filepath.ToSlash(filepath.Clean(use.DiskPath))
		if !slices.Contains(workerDrops, clean) {
			args = append(args, "-use="+filepath.Join(root, filepath.FromSlash(clean)))
		}
	}
	args = append(args, work)
	if out, err := exec.Command("go", args...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("go %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return work, nil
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
