// Command lakebuild runs the Lean steps of a formal model as Bazel build actions: `build` builds a
// model's Lake package and records its verdict, `fault` builds it again with a planted fault and
// records whether the build caught the fault, `control-fault` records the verdict of a fault the
// build does not catch without failing, for a control that shows the CI test fails on it, and
// `retype` copies an archive for the Go link.
//
// Each run stages its sources in a scratch tree and runs Lake there with a fixed environment, a
// scratch home, Lake's caches off and git barred from every transport, so it reads nothing the
// action does not declare. The verdict holds only what the inputs decide; timings and tool output
// go to stderr. Lake writes absolute paths into its metadata (traces, module setup files, response
// files), so the exported .lake has the scratch root, the toolchain and the execution root replaced
// by markers in those files alone, and a fault's build puts its own paths back before it starts
// from that tree. A fault's audit runs in a second tree of the unpatched sources that receives the
// compiled artifacts of the patched build and nothing else, so the axioms script, its
// configuration and every file it can read beside those artifacts are the library build's, while
// the build it audits is the patch's.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/deplibs"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const usage = `usage:
  lakebuild build --lake <lake> --bash <bash> --package <dir> --model <id> --proofs <file>
                  --verdict <out> [--axioms-script <script>] [--archive <lib>=<out>]...
                  [--exe <name>=<out>]... [--allow <library>]... [--lake-dir <out>] <src>...
  lakebuild fault|control-fault --lake <lake> --bash <bash> --git <git> --library <verdict>
                  --name <fault> --patch <patch> --violates <property> --theorem <theorem>
                  --verdict <out> [--warm <dir>] <src>...
  lakebuild retype [--allow <library>]... <archive> <out>`

const leanTimeout = 30 * time.Minute

type usageError string

func (e usageError) Error() string { return string(e) }

type failure struct{ message string }

func (f failure) Error() string { return f.message }

type list []string

func (l *list) String() string { return strings.Join(*l, ",") }

func (l *list) Set(value string) error {
	*l = append(*l, value)
	return nil
}

type pairs []string

func (p *pairs) String() string { return strings.Join(*p, ",") }

func (p *pairs) Set(value string) error {
	name, path, ok := strings.Cut(value, "=")
	if !ok || name == "" || path == "" {
		return fmt.Errorf("%q is not <name>=<path>", value)
	}
	*p = append(*p, value)
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := run(ctx, os.Args[1:], os.Stderr)
	stop()
	os.Exit(status)
}

func run(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "build":
		err = build(ctx, args[1:], stderr)
	case "fault":
		err = fault(ctx, args[1:], stderr, false)
	case "control-fault":
		err = fault(ctx, args[1:], stderr, true)
	case "retype":
		err = retype(args[1:], stderr)
	default:
		err = usageError("unknown command " + args[0])
	}
	var failed failure
	switch {
	case err == nil:
		return 0
	case errors.As(err, &failed):
		fmt.Fprintln(stderr, failed.Error())
		return 1
	case errors.As(err, new(usageError)):
		fmt.Fprintf(stderr, "lakebuild: %v\n%s\n", err, usage)
		return 2
	default:
		fmt.Fprintf(stderr, "lakebuild: %v\n", err)
		return 2
	}
}

func retypeCovered(path string, archive []byte, allowed []string) error {
	names, err := deplibs.DependentLibraries(archive)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var missing []string
	for _, name := range names {
		if !slices.Contains(allowed, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s names the dependent libraries %s, which the link's flags do not name", path, strings.Join(missing, ", "))
	}
	_, err = deplibs.RetypeArchive(archive)
	return err
}

func retype(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("retype", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var allowed list
	flags.Var(&allowed, "allow", "a library the link's own flags name, which a dependent-library section may name")
	if err := flags.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if flags.NArg() != 2 {
		return usageError("retype takes an archive and its copy")
	}
	data, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		return err
	}
	if err := retypeCovered(flags.Arg(0), data, allowed); err != nil {
		return err
	}
	return os.WriteFile(flags.Arg(1), data, 0o644)
}

type tree struct {
	root, dir, lake, bash, sysroot, execroot string
	inputs                                   []verdict.LakeInput
	env                                      checker.Env
	stderr                                   io.Writer
}

func newTree(lake, bash, pkg string, srcs []string, stderr io.Writer) (*tree, error) {
	if lake == "" || bash == "" || pkg == "" {
		return nil, usageError("--lake, --bash and --package are required")
	}
	if !filepath.IsLocal(pkg) {
		return nil, usageError("--package must be a path below the execution root")
	}
	root, err := os.MkdirTemp("", "lakebuild-")
	if err != nil {
		return nil, err
	}
	t := &tree{root: root, dir: filepath.Join(root, "src", pkg), stderr: stderr}
	fail := func(err error) (*tree, error) {
		t.remove()
		return nil, err
	}
	for _, src := range srcs {
		if err := t.stage(src); err != nil {
			return fail(err)
		}
	}
	if info, err := os.Stat(t.dir); err != nil || !info.IsDir() {
		return fail(usageError(fmt.Sprintf("no source lies in the package directory %s", pkg)))
	}
	if t.execroot, err = os.Getwd(); err != nil {
		return fail(err)
	}
	if t.lake, err = filepath.Abs(lake); err != nil {
		return fail(err)
	}
	if t.bash, err = filepath.Abs(bash); err != nil {
		return fail(err)
	}
	real, err := filepath.EvalSymlinks(t.lake)
	if err != nil {
		return fail(err)
	}
	t.sysroot = filepath.Dir(filepath.Dir(real))
	for _, dir := range []string{"home", "tmp", "cache"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return fail(err)
		}
	}
	t.env = checker.Env{
		"PATH":                    filepath.Dir(t.lake) + ":/usr/bin:/bin",
		"HOME":                    filepath.Join(root, "home"),
		"TMPDIR":                  filepath.Join(root, "tmp"),
		"XDG_CACHE_HOME":          filepath.Join(root, "cache"),
		"LAKE_CACHE_DIR":          filepath.Join(root, "cache", "lake"),
		"LAKE_NO_CACHE":           "1",
		"LAKE_ARTIFACT_CACHE":     "false",
		"LANG":                    "C.UTF-8",
		"GIT_CONFIG_NOSYSTEM":     "1",
		"GIT_CONFIG_GLOBAL":       os.DevNull,
		"GIT_CONFIG_COUNT":        "1",
		"GIT_CONFIG_KEY_0":        "protocol.allow",
		"GIT_CONFIG_VALUE_0":      "never",
		"GIT_CEILING_DIRECTORIES": root,
	}
	return t, nil
}

func (t *tree) stage(src string) error {
	if !filepath.IsLocal(src) {
		return usageError(fmt.Sprintf("source %q must be a path below the execution root", src))
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	t.inputs = append(t.inputs, verdict.LakeInput{Path: filepath.ToSlash(src), SHA256: verdict.SHA256(data)})
	dest := filepath.Join(t.root, "src", src)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o644)
}

func (t *tree) remove() {
	_ = os.RemoveAll(t.root)
}

func (t *tree) lakeBuild(ctx context.Context, targets []string) checker.Output {
	defaults := checker.Capture(ctx, checker.Command{Args: []string{t.lake, "build"}, Dir: t.dir, Env: t.env, Timeout: leanTimeout})
	t.log("lake build", defaults)
	if defaults.Incomplete() || defaults.Code != 0 {
		return defaults
	}
	named := checker.Capture(ctx, checker.Command{Args: append([]string{t.lake, "build"}, targets...), Dir: t.dir, Env: t.env, Timeout: leanTimeout})
	t.log("lake build "+strings.Join(targets, " "), named)
	named.Text = defaults.Text + named.Text
	named.Elapsed = checker.Elapsed(defaults, named)
	return named
}

func (t *tree) axioms(ctx context.Context, script string) checker.Output {
	out := checker.Capture(ctx, checker.Command{Args: []string{t.bash, filepath.Join(t.root, "src", script), t.dir}, Dir: t.dir, Env: t.env, SplitStderr: true, Timeout: leanTimeout})
	t.log("axioms script "+script, out)
	return out
}

func (t *tree) log(what string, out checker.Output) {
	elapsed := "unknown"
	if out.Elapsed != nil {
		elapsed = fmt.Sprintf("%.1fs", out.Elapsed.Seconds())
	}
	fmt.Fprintf(t.stderr, "lakebuild: %s exited %d in %s\n", what, out.Code, elapsed)
	if out.Code != 0 || out.Problem != "" {
		fmt.Fprint(t.stderr, out.Problem, out.Text, out.Stderr)
	}
}

func (t *tree) noDependencies() error {
	packages := filepath.Join(".lake", "packages")
	data, err := os.ReadFile(filepath.Join(t.dir, "lake-manifest.json"))
	switch {
	case err == nil:
		var manifest struct {
			PackagesDir string `json:"packagesDir"`
			Packages    []struct {
				Name string `json:"name"`
				Type string `json:"type"`
				Dir  string `json:"dir"`
			} `json:"packages"`
		}
		if err := json.Unmarshal(data, &manifest); err != nil {
			return fmt.Errorf("lake-manifest.json: %w", err)
		}
		for _, p := range manifest.Packages {
			if p.Type != "path" {
				return fmt.Errorf("lake-manifest.json requires the %s package %s, which the build may not fetch; stage its sources as srcs and require it by path", p.Type, p.Name)
			}
			if err := t.stagedDirectory(p.Dir); err != nil {
				return fmt.Errorf("lake-manifest.json requires the path package %s from %q: %w", p.Name, p.Dir, err)
			}
		}
		packages = cmp.Or(manifest.PackagesDir, packages)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if !filepath.IsLocal(packages) {
		return fmt.Errorf("lake-manifest.json puts package dependencies in %s, outside the package", packages)
	}
	if _, err := os.Lstat(filepath.Join(t.dir, packages)); err == nil {
		return fmt.Errorf("lake fetched a package dependency into %s; stage every Lean source the build reads as srcs instead", packages)
	}
	return nil
}

func (t *tree) scrub(text string) string {
	for _, pair := range t.relocations() {
		text = strings.ReplaceAll(text, pair[0], pair[1])
	}
	return text
}

func (t *tree) stagedDirectory(dir string) error {
	if dir == "" || filepath.IsAbs(dir) {
		return errors.New("its directory is not a path from the package")
	}
	sources, err := filepath.EvalSymlinks(filepath.Join(t.root, "src"))
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(filepath.Join(t.dir, dir))
	if err != nil {
		return errors.New("no staged source lies in its directory; stage its sources as srcs")
	}
	if rel, err := filepath.Rel(sources, real); err != nil || !filepath.IsLocal(rel) {
		return errors.New("its directory lies outside the staged sources")
	}
	return nil
}

var leanArtifacts = []string{".olean", ".ilean", ".a", ".so", ".dylib"}

func copyArtifacts(src, dest string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !entry.Type().IsRegular() || !slices.Contains(leanArtifacts, filepath.Ext(path)) {
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm()|0o200)
	})
}

var printedTheorem = regexp.MustCompile(`(?m)^'([^'\n]+)' (?:depends on axioms|does not depend on any axioms)`)

func module(proofs string) string {
	return strings.ReplaceAll(strings.TrimSuffix(filepath.ToSlash(proofs), ".lean"), "/", ".")
}

// onlyLeanSources refuses a src inside the Lake package's directory that is no source of the
// model, by the same rule a run reads the model's sources with (manifest.LeanSourceFile). A run
// holds the build's verdict to the sources it reads itself, so a file more here makes every test
// of the model refuse the verdict after the whole build has run. A src outside that directory is
// the manifest's business: it must be a declared lean-source input, which this command cannot see.
func onlyLeanSources(pkg string, srcs []string) error {
	for _, src := range srcs {
		rel, err := filepath.Rel(pkg, src)
		if err != nil || !filepath.IsLocal(rel) || manifest.LeanSourceFile(filepath.Base(src)) {
			continue
		}
		return usageError(fmt.Sprintf("%s lies in the model's package directory %s and is no source of the model, so a run would refuse this build: stage the package's .lean files, its lakefile and its lean-toolchain, and take %s out of the lake_library's srcs",
			filepath.ToSlash(src), filepath.ToSlash(pkg), filepath.Base(src)))
	}
	return nil
}

func build(ctx context.Context, args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("build", flag.ContinueOnError)
	flags.SetOutput(stderr)
	lake := flags.String("lake", "", "the toolchain's lake")
	bash := flags.String("bash", "", "the shell that runs the axioms script")
	pkg := flags.String("package", "", "the Lake package's directory, from the execution root")
	model := flags.String("model", "", "the model's manifest id")
	proofs := flags.String("proofs", "", "the proofs file, from the package directory")
	axiomsScript := flags.String("axioms-script", "", "the model's axioms script, from the execution root")
	out := flags.String("verdict", "", "where to write the verdict")
	lakeDir := flags.String("lake-dir", "", "where to copy the package's built .lake directory, relocatable")
	var archives, exes pairs
	var allowed list
	flags.Var(&archives, "archive", "<lean_lib>=<out>: copy the library's static archive to out")
	flags.Var(&exes, "exe", "<lean_exe>=<out>: copy the executable to out")
	flags.Var(&allowed, "allow", "a library the link's own flags name, which an archive's dependent-library section may name")
	if err := flags.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if *model == "" || *proofs == "" || *out == "" {
		return usageError("--model, --proofs and --verdict are required")
	}
	srcs := flags.Args()
	if err := onlyLeanSources(*pkg, srcs); err != nil {
		return err
	}
	if *axiomsScript != "" {
		srcs = append(srcs, *axiomsScript)
	}
	t, err := newTree(*lake, *bash, *pkg, srcs, stderr)
	if err != nil {
		return err
	}
	defer t.remove()
	targets := []string{"+" + module(*proofs)}
	for _, archive := range archives {
		name, _, _ := strings.Cut(archive, "=")
		targets = append(targets, name+":static")
	}
	for _, exe := range exes {
		name, _, _ := strings.Cut(exe, "=")
		targets = append(targets, name)
	}
	if err := t.noDependencies(); err != nil {
		return err
	}
	built := t.lakeBuild(ctx, targets)
	result, err := verdict.LeanBuild(built, *proofs, t.dir)
	if err != nil {
		return err
	}
	if result.Status != verdict.Pass {
		return failure{fmt.Sprintf("lake build of %s failed: %s", *model, result.Detail)}
	}
	if err := t.noDependencies(); err != nil {
		return err
	}
	library := verdict.LakeLibrary{
		Model: *model, Package: filepath.ToSlash(*pkg), Proofs: *proofs, AxiomsScript: filepath.ToSlash(*axiomsScript),
		Inputs: t.inputs, InputsSHA256: verdict.InputsDigest(t.inputs),
		Build: verdict.Verdict{Status: verdict.Pass, Detail: "lake build of the default targets and " + strings.Join(targets, " ") + " completed successfully"},
	}
	if *axiomsScript != "" {
		if library.Theorems, err = t.theorems(ctx, *axiomsScript, *proofs); err != nil {
			return err
		}
	}
	for _, archive := range archives {
		name, dest, _ := strings.Cut(archive, "=")
		if err := t.copyArchive(ctx, name, dest, allowed); err != nil {
			return err
		}
	}
	for _, exe := range exes {
		name, dest, _ := strings.Cut(exe, "=")
		data, err := os.ReadFile(filepath.Join(t.dir, ".lake", "build", "bin", name))
		if err != nil {
			return fmt.Errorf("lake build made no executable %s: %w", name, err)
		}
		if err := os.WriteFile(dest, data, 0o755); err != nil {
			return err
		}
	}
	if *lakeDir != "" {
		if err := t.export(*lakeDir); err != nil {
			return err
		}
	}
	return verdict.WriteJSON(*out, library)
}

func (t *tree) theorems(ctx context.Context, script, proofs string) ([]verdict.LakeTheorem, error) {
	out := t.axioms(ctx, script)
	source, err := os.ReadFile(filepath.Join(t.dir, proofs))
	if err != nil {
		return nil, err
	}
	var theorems []verdict.LakeTheorem
	reported := false
	for _, match := range printedTheorem.FindAllStringSubmatch(manifest.NormalizeLines(out.Text), -1) {
		name := match[1]
		if slices.ContainsFunc(theorems, func(t verdict.LakeTheorem) bool { return t.Theorem == name }) {
			continue
		}
		result := verdict.LakeTheorem{Theorem: name, Axioms: verdict.Axioms(out, name)}
		result.Axioms.Trace = ""
		result.Axioms.Detail = t.scrub(result.Axioms.Detail)
		if verdict.DeclaresTheorem(string(source), name) {
			result.Build = verdict.Verdict{Status: verdict.Pass, Detail: "lake build of " + module(proofs) + " completed, and " + proofs + " declares " + name}
		} else {
			result.Build = verdict.Verdict{Status: verdict.NoResult, Detail: proofs + " declares no theorem " + name}
		}
		if (result.Build.Status != verdict.Pass || result.Axioms.Status != verdict.Pass) && !reported {
			fmt.Fprint(t.stderr, out.Text, out.Stderr)
			reported = true
		}
		theorems = append(theorems, result)
	}
	if len(theorems) == 0 {
		fmt.Fprint(t.stderr, out.Problem, out.Text, out.Stderr)
	}
	return theorems, nil
}

func (t *tree) copyArchive(ctx context.Context, name, dest string, allowed []string) error {
	out := checker.Capture(ctx, checker.Command{Args: []string{t.lake, "query", name + ":static"}, Dir: t.dir, Env: t.env, SplitStderr: true, Timeout: leanTimeout})
	lines := strings.Split(strings.TrimSpace(out.Text), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if out.Incomplete() || out.Code != 0 || !filepath.IsAbs(path) {
		return fmt.Errorf("lake query %s:static: exit %d: %s%s", name, out.Code, out.Problem, strings.TrimSpace(out.Text+"\n"+out.Stderr))
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	inside, err := filepath.EvalSymlinks(filepath.Join(t.dir, ".lake"))
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(inside, real); err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("lake query %s:static names %s, outside the package's .lake", name, path)
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return err
	}
	if err := retypeCovered(name+":static", data, allowed); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o644)
}

const (
	rootMark     = "@LAKEBUILD_ROOT@"
	sysrootMark  = "@LAKEBUILD_LEAN@"
	execrootMark = "@LAKEBUILD_EXECROOT@"
)

func (t *tree) relocations() [][2]string {
	pairs := [][2]string{{t.root, rootMark}, {t.sysroot, sysrootMark}, {t.execroot, execrootMark}}
	slices.SortFunc(pairs, func(a, b [2]string) int { return len(b[0]) - len(a[0]) })
	return pairs
}

func relocatableText(data []byte) bool {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	// An `ar` archive and an ELF object can begin with text and hold no NUL, and rewriting a path
	// inside one would change a length its header records, so each is refused by its own magic.
	for _, magic := range []string{"!<arch>\n", "\x7fELF"} {
		if bytes.HasPrefix(data, []byte(magic)) {
			return false
		}
	}
	return true
}

func (t *tree) export(dest string) error {
	src := filepath.Join(t.dir, ".lake")
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s in .lake is not a regular file", rel)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := relocatableText(data)
		for _, pair := range t.relocations() {
			if text && bytes.Contains(data, []byte(pair[1])) {
				return fmt.Errorf("%s in .lake holds the marker %s, so its paths cannot be relocated and put back", rel, pair[1])
			}
		}
		for _, pair := range t.relocations() {
			if !bytes.Contains(data, []byte(pair[0])) {
				continue
			}
			if !text {
				return fmt.Errorf("%s in .lake holds the absolute path %s and is no text file, so it cannot be relocated", rel, pair[0])
			}
			data = bytes.ReplaceAll(data, []byte(pair[0]), []byte(pair[1]))
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm()|0o200)
	})
}

func (t *tree) importLake(src string) error {
	dest := filepath.Join(t.dir, ".lake")
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if relocatableText(data) {
			for _, pair := range t.relocations() {
				data = bytes.ReplaceAll(data, []byte(pair[1]), []byte(pair[0]))
			}
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm()|0o200)
	})
}

func fault(ctx context.Context, args []string, stderr io.Writer, record bool) error {
	flags := flag.NewFlagSet("fault", flag.ContinueOnError)
	flags.SetOutput(stderr)
	lake := flags.String("lake", "", "the toolchain's lake")
	bash := flags.String("bash", "", "the shell that runs the axioms script")
	git := flags.String("git", "", "the git that applies the patch")
	libraryPath := flags.String("library", "", "the verdict of the model's lakebuild build")
	name := flags.String("name", "", "the fault's manifest name")
	patch := flags.String("patch", "", "the fault's patch, from the execution root")
	violates := flags.String("violates", "", "the property the fault violates")
	theorem := flags.String("theorem", "", "the property's theorem")
	out := flags.String("verdict", "", "where to write the fault's verdict")
	warm := flags.String("warm", "", "the library build's exported .lake, which the fault's build starts from")
	if err := flags.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if *git == "" || *libraryPath == "" || *name == "" || *patch == "" || *violates == "" || *theorem == "" || *out == "" {
		return usageError("--git, --library, --name, --patch, --violates, --theorem and --verdict are required")
	}
	var library verdict.LakeLibrary
	if err := verdict.ReadJSON(*libraryPath, &library); err != nil {
		return err
	}
	if library.Build.Status != verdict.Pass {
		return fmt.Errorf("the library build of %s did not pass: %s", library.Model, library.Build.Detail)
	}
	for _, baseline := range []verdict.Verdict{library.TheoremBuild(*theorem), library.TheoremAxioms(*theorem)} {
		if baseline.Status != verdict.Pass {
			return failure{fmt.Sprintf("planted fault %s cannot be judged: the unpatched %s does not pass: %s", *name, *theorem, baseline.Detail)}
		}
	}
	srcs := append(flags.Args(), library.AxiomsScript)
	t, err := newTree(*lake, *bash, library.Package, srcs, stderr)
	if err != nil {
		return err
	}
	defer t.remove()
	if digest := verdict.InputsDigest(t.inputs); digest != library.InputsSHA256 {
		return fmt.Errorf("the fault's sources (sha256 %s) are not the library build's (sha256 %s)", digest, library.InputsSHA256)
	}
	diff, err := os.ReadFile(*patch)
	if err != nil {
		return err
	}
	staged := filepath.Join(t.root, "fault.patch")
	if err := os.WriteFile(staged, diff, 0o644); err != nil {
		return err
	}
	if *warm != "" {
		if err := t.importLake(*warm); err != nil {
			return err
		}
	}
	gitPath, err := filepath.Abs(*git)
	if err != nil {
		return err
	}
	env := maps.Clone(t.env)
	env["PATH"] = "/usr/bin:/bin"
	applied := checker.Capture(ctx, checker.Command{Args: []string{gitPath, "apply", "-p1", staged}, Dir: filepath.Join(t.root, "src"), Env: env, SplitStderr: true, Timeout: time.Minute})
	if applied.Incomplete() || applied.Code != 0 {
		return fmt.Errorf("planted fault %s: %s does not apply: exit %d: %s%s", *name, *patch, applied.Code, applied.Problem, strings.TrimSpace(applied.Text+"\n"+applied.Stderr))
	}
	if err := t.noDependencies(); err != nil {
		return err
	}
	fault_ := verdict.LakeFault{
		Model: library.Model, Fault: *name, Patch: filepath.ToSlash(*patch), PatchSHA256: verdict.SHA256(diff), Violates: *violates, Theorem: *theorem,
		Package: library.Package, InputsSHA256: library.InputsSHA256,
	}
	built := t.lakeBuild(ctx, []string{"+" + module(library.Proofs)})
	result, err := verdict.LeanBuild(built, library.Proofs, t.dir)
	if err != nil {
		return err
	}
	if err := t.noDependencies(); err != nil {
		return err
	}
	if result.Status != verdict.Pass {
		fault_.Stage, fault_.Verdict = "build", verdict.Fault(verdict.TheoremBuild(built, result, *theorem))
	} else {
		clean, err := newTree(*lake, *bash, library.Package, srcs, stderr)
		if err != nil {
			return err
		}
		defer clean.remove()
		if digest := verdict.InputsDigest(clean.inputs); digest != library.InputsSHA256 {
			return fmt.Errorf("the audit's sources (sha256 %s) are not the library build's (sha256 %s)", digest, library.InputsSHA256)
		}
		lib := filepath.Join(".lake", "build", "lib")
		if err := copyArtifacts(filepath.Join(t.dir, lib), filepath.Join(clean.dir, lib)); err != nil {
			return err
		}
		axioms := clean.axioms(ctx, library.AxiomsScript)
		fmt.Fprint(t.stderr, axioms.Text, axioms.Stderr)
		fault_.Stage, fault_.Verdict = "axioms", verdict.Fault(verdict.Axioms(axioms, *theorem))
		fault_.Verdict.Detail = clean.scrub(fault_.Verdict.Detail)
	}
	fault_.Verdict.Trace = ""
	fault_.Verdict.Detail = t.scrub(fault_.Verdict.Detail)
	if err := verdict.WriteJSON(*out, fault_); err != nil {
		return err
	}
	if !fault_.Caught() && !record {
		return failure{fault_.Uncaught()}
	}
	return nil
}
