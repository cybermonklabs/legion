package envoyload

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/programfile"
)

const (
	// DefaultRelayLogSetting is the setting that turns on the delivery change's relay log records.
	DefaultRelayLogSetting = "ENVOY_RELAY_LOG"
	// cranePackage is the pinned crane that exports an image's files.
	cranePackage = "github.com/google/go-containerregistry/cmd/crane@v0.22.1"
	// maxCommandOutput caps the bytes of a failed command's output kept in its error.
	maxCommandOutput = 4096
)

var (
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
)

// programPackages is the main package each program of a build is built from, relative to
// packages/envoy: the listener's, Dispatch's and fan-out's prototype's own directories under cmd/,
// and the probe's, cmd/envoy-probe. An image carries each as usr/local/bin/envoy-<program>
// (CraneExport). nats-server is no package of the module: a native run fetches it by digest alone,
// from the production NATS image.
var programPackages = map[string]string{
	programListener: "cmd/listener",
	programDispatch: "cmd/dispatch",
	programProbe:    "cmd/envoy-probe",
	programFanout:   "cmd/fanoutproto",
}

// imageBinary is the file an image carries program's binary in: the NATS image's own
// usr/local/bin/nats-server, as the hub's image lays it out, and usr/local/bin/envoy-<program> for
// each of Envoy's programs.
func imageBinary(program string) string {
	if program == programNATSServer {
		return "usr/local/bin/nats-server"
	}
	return "usr/local/bin/envoy-" + program
}

// BuildSpec is one entry of a run file's builds: one program under test, fetched by image digest
// or built from a commit. Baseline marks a Commit the render resolved from `commit: baseline`.
// Controls are paths of patches applied with git apply to the build's checkout.
type BuildSpec struct {
	Program         string            `json:"program"`
	Commit          string            `json:"commit,omitempty"`
	Digest          string            `json:"digest,omitempty"`
	Baseline        bool              `json:"baseline,omitempty"`
	Tags            []string          `json:"tags,omitempty"`
	LDFlags         []string          `json:"ldflags,omitempty"`
	Flags           map[string]string `json:"flags,omitempty"`
	Controls        []string          `json:"controls,omitempty"`
	Settings        map[string]string `json:"settings,omitempty"`
	BeforeCounters  bool              `json:"before_counters,omitempty"`
	RelayLogSetting string            `json:"relay_log_setting,omitempty"`
}

// BuildResult is results-v1.schema.json's build: what was asked for, what was fetched or built,
// and the binary's SHA-256, or the error of a build that could not be fetched or built.
// ServedSeries is each line of the listener's served-series list (servedSeriesPath) as the worktree
// of a listener's build from a commit holds it, which GitBuild keeps only for a run that selects an
// observer other than core (GitBuild.ServedSeries); nil, and absent from the record, for another
// program, a build by digest, a commit that holds no such file and a run of core alone, whose
// build record keeps its shape.
type BuildResult struct {
	Program         string            `json:"program"`
	Requested       BuildRequest      `json:"requested"`
	Commit          *string           `json:"commit"`
	Digest          *string           `json:"digest"`
	Tags            []string          `json:"tags"`
	LDFlags         []string          `json:"ldflags"`
	Flags           map[string]string `json:"flags"`
	Controls        []PatchRef        `json:"controls"`
	Settings        map[string]string `json:"settings"`
	BeforeCounters  bool              `json:"before_counters"`
	RelayLogSetting *string           `json:"relay_log_setting"`
	BinarySHA256    *string           `json:"binary_sha256"`
	Error           *string           `json:"error"`
	ServedSeries    []string          `json:"served_series,omitempty"`
}

// BuildRequest is what the run file asked for: Kind is commit, digest or baseline.
type BuildRequest struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// PatchRef is one applied patch with its SHA-256.
type PatchRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Runner runs args in dir and fails on a non-zero exit.
type Runner func(ctx context.Context, dir string, args ...string) error

// DigestFetcher writes program's binary from the image digest to out.
type DigestFetcher func(ctx context.Context, program, digest, out string) error

// CommitBuilder builds spec's program at spec.Commit to out.
type CommitBuilder func(ctx context.Context, spec BuildSpec, out string) error

// Validate refuses a spec of a program none of programPackages builds, one that names both or
// neither of commit and digest, and tags, ldflags, flags or controls beside a digest: those need a
// build from a commit.
func (s BuildSpec) Validate() error {
	switch {
	case s.Program == programNATSServer && (s.Digest == "" || s.Commit != ""):
		return fmt.Errorf("build %s: give the image digest alone: nats-server is fetched from its image", s.Program)
	case programPackages[s.Program] == "" && s.Program != programNATSServer:
		return fmt.Errorf("build program %q is none of listener, dispatch, probe, fanoutproto and nats-server", s.Program)
	case (s.Commit == "") == (s.Digest == ""):
		return fmt.Errorf("build %s: give exactly one of commit and digest", s.Program)
	case s.Commit != "" && !commitPattern.MatchString(s.Commit):
		return fmt.Errorf("build %s: commit %q is not 40 lowercase hex digits", s.Program, s.Commit)
	case s.Digest != "" && !digestPattern.MatchString(s.Digest):
		return fmt.Errorf("build %s: digest %q is not <image>@sha256:<64 hex digits>", s.Program, s.Digest)
	case s.Digest != "" && (len(s.Tags) > 0 || len(s.LDFlags) > 0 || len(s.Flags) > 0 || len(s.Controls) > 0):
		return fmt.Errorf("build %s: tags, ldflags, flags and controls need a build from a commit, not a digest", s.Program)
	case s.Baseline && s.Commit == "":
		return fmt.Errorf("build %s: a baseline build needs its resolved commit", s.Program)
	}
	for name, value := range s.Flags {
		if !token.IsIdentifier(name) || value == "" || strings.ContainsAny(value, " \t\r\n'\"") {
			return fmt.Errorf("build %s: flag %s=%q needs an identifier and a value without spaces or quotes", s.Program, name, value)
		}
	}
	return nil
}

// BuildProgram fetches or builds spec's program to out and records it. It returns an error only
// for a refused spec; a build that could not be fetched or built is a result with its Error and
// no BinarySHA256. A listener built from a commit takes the served-series list its builder kept
// beside out (servedSeriesFile).
func BuildProgram(ctx context.Context, spec BuildSpec, out string, fetch DigestFetcher, build CommitBuilder) (BuildResult, error) {
	if err := spec.Validate(); err != nil {
		return BuildResult{}, err
	}
	relayLog := cmp.Or(spec.RelayLogSetting, DefaultRelayLogSetting)
	r := BuildResult{
		Program:         spec.Program,
		Tags:            nonNilSlice(spec.Tags),
		LDFlags:         nonNilSlice(spec.LDFlags),
		Flags:           nonNilMap(spec.Flags),
		Controls:        []PatchRef{},
		Settings:        nonNilMap(spec.Settings),
		BeforeCounters:  spec.BeforeCounters,
		RelayLogSetting: &relayLog,
	}
	var err error
	if spec.Digest != "" {
		r.Requested = BuildRequest{Kind: "digest", Value: spec.Digest}
		r.Digest = &spec.Digest
		err = fetch(ctx, spec.Program, spec.Digest, out)
	} else {
		r.Requested = BuildRequest{Kind: "commit", Value: spec.Commit}
		if spec.Baseline {
			r.Requested = BuildRequest{Kind: "baseline", Value: "baseline"}
		}
		r.Commit = &spec.Commit
		var refs []PatchRef
		if refs, err = patchRefs(spec.Controls); err == nil {
			r.Controls = refs
			// A list another build left beside out is no list of this one's commit.
			if err = os.Remove(servedSeriesFile(out)); errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		}
		if err == nil {
			err = build(ctx, spec, out)
		}
		if err == nil && spec.Program == programListener {
			r.ServedSeries, err = readServedSeries(servedSeriesFile(out))
		}
	}
	if err == nil {
		var sum string
		if sum, err = fileSHA256(out); err == nil {
			r.BinarySHA256 = &sum
		}
	}
	if err != nil {
		msg := err.Error()
		r.Error = &msg
	}
	return r, nil
}

// servedSeriesFile is where GitBuild keeps, beside out, the served-series list of the listener it
// built to out.
func servedSeriesFile(out string) string { return out + ".served-series" }

// readServedSeries is each line of the served-series list file, nil where there is no such file.
func readServedSeries(file string) ([]string, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lines := []string{}
	for line := range strings.Lines(string(data)) {
		lines = append(lines, strings.TrimSuffix(line, "\n"))
	}
	return lines, nil
}

// ExecRunner is the Runner of real builds. A failed command's error ends with the end of its
// output.
func ExecRunner(ctx context.Context, dir string, args ...string) error {
	if len(args) == 0 {
		return errors.New("run: no command")
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		if len(out) > maxCommandOutput {
			out = out[len(out)-maxCommandOutput:]
		}
		return fmt.Errorf("%s: %w\n%s", strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

// CraneExport fetches a program from an image with `crane export <digest> <tar>` and takes its
// binary, usr/local/bin/envoy-<program>, from the tar. Crane is the command that runs crane
// (`go run` of the pinned crane where nil); the tar goes under TempDir (os.TempDir where empty);
// Run is ExecRunner where nil.
type CraneExport struct {
	Crane   []string
	TempDir string
	Run     Runner
}

// Fetch is a DigestFetcher.
func (c CraneExport) Fetch(ctx context.Context, program, digest, out string) error {
	dir, err := os.MkdirTemp(c.TempDir, "crane-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	crane := c.Crane
	if crane == nil {
		crane = []string{"go", "run", cranePackage}
	}
	image := filepath.Join(dir, "image.tar")
	if err := runnerOr(c.Run)(ctx, dir, append(slices.Clone(crane), "export", digest, image)...); err != nil {
		return err
	}
	return extractImageFile(image, imageBinary(program), out)
}

// extractImageFile writes the regular file name of the tar at image to out as an executable,
// mode 0755. programfile.Write writes it, since the run starts the program while other goroutines
// of its process start commands; its content is read from the tar on local disk.
func extractImageFile(image, name, out string) error {
	f, err := os.Open(image)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("the image has no %s", name)
		}
		if err != nil {
			return fmt.Errorf("reading the image: %w", err)
		}
		if path.Clean(strings.TrimPrefix(h.Name, "/")) != name {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("the image's %s is not a regular file", name)
		}
		return programfile.Write(out, os.O_TRUNC, 0o755, tr)
	}
}

// GitBuild builds a program from a commit of Repo, a git repository that holds it: a detached
// worktree under WorkDir, each control applied with git apply, `bun install --frozen-lockfile`,
// `bun run gen:go` in packages/contracts, then `go build` of the program's main package
// (programPackages: ./cmd/<program>, but ./cmd/envoy-probe for the probe) in packages/envoy with
// the spec's tags and linker flags. Each flag is a `-X` at the linker path of its variable in the
// code at the commit. Run is ExecRunner where nil. ServedSeries has a listener's build keep the
// worktree's served-series list (servedSeriesPath) beside out (servedSeriesFile) before the
// worktree is removed, for BuildResult.ServedSeries; a commit that holds none keeps nothing.
type GitBuild struct {
	Repo         string
	WorkDir      string
	Run          Runner
	ServedSeries bool
}

// Build is a CommitBuilder.
func (g GitBuild) Build(ctx context.Context, spec BuildSpec, out string) error {
	run := runnerOr(g.Run)
	out, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(g.WorkDir, spec.Program+"-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := run(ctx, g.Repo, "git", "worktree", "add", "--detach", dir, spec.Commit); err != nil {
		return err
	}
	// The binary is outside the checkout: a worktree left behind costs disk, never the build.
	defer func() { _ = run(context.WithoutCancel(ctx), g.Repo, "git", "worktree", "remove", "--force", dir) }()
	for _, control := range spec.Controls {
		patch, err := filepath.Abs(control)
		if err != nil {
			return err
		}
		if err := run(ctx, dir, "git", "apply", patch); err != nil {
			return err
		}
	}
	if err := run(ctx, dir, "bun", "install", "--frozen-lockfile"); err != nil {
		return err
	}
	if err := run(ctx, filepath.Join(dir, "packages", "contracts"), "bun", "run", "gen:go"); err != nil {
		return err
	}
	module := filepath.Join(dir, "packages", "envoy")
	mainPackage := programPackages[spec.Program]
	ldflags := slices.Clone(spec.LDFlags)
	if len(spec.Flags) > 0 {
		names := slices.Sorted(maps.Keys(spec.Flags))
		paths, err := linkerPaths(module, mainPackage, names)
		if err != nil {
			return err
		}
		for _, name := range names {
			ldflags = append(ldflags, "-X", paths[name]+"="+spec.Flags[name])
		}
	}
	args := []string{"go", "build"}
	if len(spec.Tags) > 0 {
		args = append(args, "-tags", strings.Join(spec.Tags, ","))
	}
	if len(ldflags) > 0 {
		args = append(args, "-ldflags", strings.Join(ldflags, " "))
	}
	if err := run(ctx, module, append(args, "-o", out, "./"+mainPackage)...); err != nil {
		return err
	}
	if !g.ServedSeries || spec.Program != programListener {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(servedSeriesPath)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(servedSeriesFile(out), data, 0o644)
}

// linkerPaths finds the package-level variable of each name in the module at moduleDir and
// returns its -X path. A main package's variable counts only in mainPackage, the directory of the
// one main package the build links, relative to moduleDir.
func linkerPaths(moduleDir, mainPackage string, names []string) (map[string]string, error) {
	modFile, err := os.ReadFile(filepath.Join(moduleDir, "go.mod"))
	if err != nil {
		return nil, err
	}
	var modPath string
	for line := range strings.Lines(string(modFile)) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			modPath = strings.Trim(strings.TrimSpace(p), `"`)
			break
		}
	}
	if modPath == "" {
		return nil, fmt.Errorf("%s/go.mod names no module", moduleDir)
	}
	mainDir := filepath.Join(moduleDir, filepath.FromSlash(mainPackage))
	found := map[string][]string{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(moduleDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == moduleDir {
				return nil
			}
			if n := d.Name(); n == "testdata" || n == "node_modules" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(names, func(n string) bool { return bytes.Contains(src, []byte(n)) }) {
			return nil
		}
		f, err := parser.ParseFile(fset, p, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(moduleDir, filepath.Dir(p))
		if err != nil {
			return err
		}
		pkg := path.Join(modPath, filepath.ToSlash(rel))
		if f.Name.Name == "main" {
			if filepath.Dir(p) != mainDir {
				return nil
			}
			pkg = "main"
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, s := range gd.Specs {
				for _, id := range s.(*ast.ValueSpec).Names {
					if slices.Contains(names, id.Name) {
						found[id.Name] = append(found[id.Name], pkg+"."+id.Name)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("finding the build flags' variables: %w", err)
	}
	paths := map[string]string{}
	for _, name := range names {
		switch at := slices.Compact(slices.Sorted(slices.Values(found[name]))); len(at) {
		case 0:
			return nil, fmt.Errorf("flag %s: no package-level variable of that name", name)
		case 1:
			paths[name] = at[0]
		default:
			return nil, fmt.Errorf("flag %s: a variable of that name in each of %s", name, strings.Join(at, ", "))
		}
	}
	return paths, nil
}

func patchRefs(controls []string) ([]PatchRef, error) {
	refs := make([]PatchRef, 0, len(controls))
	for _, c := range controls {
		sum, err := fileSHA256(c)
		if err != nil {
			return nil, fmt.Errorf("control %s: %w", c, err)
		}
		refs = append(refs, PatchRef{Path: c, SHA256: sum})
	}
	return refs, nil
}

func fileSHA256(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func runnerOr(run Runner) Runner {
	if run == nil {
		return ExecRunner
	}
	return run
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func nonNilMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return map[K]V{}
	}
	return m
}
