// Command lakebuild runs the Lean steps of a formal model as Bazel build actions: `build` builds a
// model's Lake package and records its verdict, and `retype` copies an archive for the Go link.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/deplibs"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const usage = `usage:
  lakebuild build --lake <lake> --package <dir> --model <id> --proofs <file> --verdict <out>
                  [--axioms-script <script>] [--archive <lib>=<out>]... [--exe <name>=<out>]...
                  [--lake-dir <out>] <src>...
  lakebuild retype <archive> <out>`

const leanTimeout = 30 * time.Minute

type usageError string

func (e usageError) Error() string { return string(e) }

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
	case "retype":
		err = retype(args[1:])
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

type failure struct{ message string }

func (f failure) Error() string { return f.message }

func retype(args []string) error {
	if len(args) != 2 {
		return usageError("retype takes an archive and its copy")
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	if _, err := deplibs.RetypeArchive(data); err != nil {
		return fmt.Errorf("%s: %w", args[0], err)
	}
	return os.WriteFile(args[1], data, 0o644)
}

type tree struct {
	root, dir string
	inputs    []verdict.LakeInput
	env       checker.Env
	lake      string
}

func newTree(lake, pkg string, srcs []string) (*tree, error) {
	if lake == "" || pkg == "" {
		return nil, usageError("--lake and --package are required")
	}
	if !filepath.IsLocal(pkg) {
		return nil, usageError("--package must be a path below the execution root")
	}
	root, err := os.MkdirTemp("", "lakebuild-")
	if err != nil {
		return nil, err
	}
	t := &tree{root: root, dir: filepath.Join(root, pkg), env: checker.Environment()}
	for _, src := range srcs {
		if !filepath.IsLocal(src) {
			t.remove()
			return nil, usageError(fmt.Sprintf("source %q must be a path below the execution root", src))
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.remove()
			return nil, err
		}
		sum, err := verdict.FileSHA256(src)
		if err != nil {
			t.remove()
			return nil, err
		}
		t.inputs = append(t.inputs, verdict.LakeInput{Path: filepath.ToSlash(src), SHA256: sum})
		dest := filepath.Join(root, src)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.remove()
			return nil, err
		}
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			t.remove()
			return nil, err
		}
	}
	if info, err := os.Stat(t.dir); err != nil || !info.IsDir() {
		t.remove()
		return nil, usageError(fmt.Sprintf("no source lies in the package directory %s", pkg))
	}
	t.lake, err = filepath.Abs(lake)
	if err != nil {
		t.remove()
		return nil, err
	}
	t.env.PrependPath(filepath.Dir(t.lake))
	if t.env["HOME"] == "" {
		t.env["HOME"] = root
	}
	return t, nil
}

func (t *tree) remove() {
	_ = os.RemoveAll(t.root)
}

func (t *tree) lakeBuild(ctx context.Context) checker.Output {
	return checker.Capture(ctx, checker.Command{Args: []string{t.lake, "build"}, Dir: t.dir, Env: t.env, Timeout: leanTimeout})
}

func (t *tree) axioms(ctx context.Context, script string) (*verdict.LakeRun, error) {
	if script == "" {
		return nil, nil
	}
	path, err := filepath.Abs(script)
	if err != nil {
		return nil, err
	}
	out := checker.Capture(ctx, checker.Command{Args: []string{"bash", path, t.dir}, Dir: t.dir, Env: t.env, SplitStderr: true, Timeout: leanTimeout})
	run := verdict.RunOf(out)
	return &run, nil
}

func build(ctx context.Context, args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("build", flag.ContinueOnError)
	flags.SetOutput(stderr)
	lake := flags.String("lake", "", "the toolchain's lake")
	pkg := flags.String("package", "", "the Lake package's directory, from the execution root")
	model := flags.String("model", "", "the model's manifest id")
	proofs := flags.String("proofs", "", "the proofs file, from the package directory")
	axiomsScript := flags.String("axioms-script", "", "the model's axioms script, from the execution root")
	out := flags.String("verdict", "", "where to write the verdict")
	lakeDir := flags.String("lake-dir", "", "where to copy the package's .lake directory")
	var archives, exes pairs
	flags.Var(&archives, "archive", "<lean_lib>=<out>: copy the library's static archive to out")
	flags.Var(&exes, "exe", "<lean_exe>=<out>: copy the executable to out")
	if err := flags.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if *model == "" || *proofs == "" || *out == "" {
		return usageError("--model, --proofs and --verdict are required")
	}
	t, err := newTree(*lake, *pkg, flags.Args())
	if err != nil {
		return err
	}
	defer t.remove()
	if *axiomsScript != "" {
		sum, err := verdict.FileSHA256(*axiomsScript)
		if err != nil {
			return err
		}
		t.inputs = append(t.inputs, verdict.LakeInput{Path: filepath.ToSlash(*axiomsScript), SHA256: sum})
	}
	built := t.lakeBuild(ctx)
	result, err := verdict.LeanBuild(built, *proofs, t.dir)
	if err != nil {
		return err
	}
	library := verdict.LakeLibrary{
		Model: *model, Package: filepath.ToSlash(*pkg), Proofs: *proofs, AxiomsScript: filepath.ToSlash(*axiomsScript),
		Inputs: t.inputs, InputsSHA256: verdict.InputsDigest(t.inputs), Build: result.Verdict, Failing: result.Failing(), BuildRun: verdict.RunOf(built),
	}
	if result.Status != verdict.Pass {
		if err := verdict.WriteJSON(*out, library); err != nil {
			return err
		}
		return failure{fmt.Sprintf("lake build of %s failed: %s\n%s", *model, result.Detail, built.Text)}
	}
	if library.Axioms, err = t.axioms(ctx, *axiomsScript); err != nil {
		return err
	}
	for _, archive := range archives {
		name, dest, _ := strings.Cut(archive, "=")
		if err := t.copyArchive(ctx, name, dest); err != nil {
			return err
		}
	}
	for _, exe := range exes {
		name, dest, _ := strings.Cut(exe, "=")
		if err := copyFile(filepath.Join(t.dir, ".lake", "build", "bin", name), dest, 0o755); err != nil {
			return fmt.Errorf("lake build made no executable %s: %w", name, err)
		}
	}
	if *lakeDir != "" {
		if err := copyTree(filepath.Join(t.dir, ".lake"), *lakeDir); err != nil {
			return err
		}
	}
	return verdict.WriteJSON(*out, library)
}

func (t *tree) copyArchive(ctx context.Context, name, dest string) error {
	out := checker.Capture(ctx, checker.Command{Args: []string{t.lake, "query", name + ":static"}, Dir: t.dir, Env: t.env, SplitStderr: true, Timeout: leanTimeout})
	lines := strings.Split(strings.TrimSpace(out.Text), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if out.Incomplete() || out.Code != 0 || !filepath.IsAbs(path) {
		return fmt.Errorf("lake query %s:static: exit %d: %s%s", name, out.Code, out.Problem, strings.TrimSpace(out.Text+"\n"+out.Stderr))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if _, err := deplibs.RetypeArchive(data); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return os.WriteFile(dest, data, 0o644)
}

func copyFile(src, dest string, mode os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dest, data, mode)
}

func copyTree(src, dest string) error {
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, 0o755)
		case entry.Type().IsRegular():
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return copyFile(path, target, info.Mode().Perm()|0o200)
		default:
			return nil
		}
	})
}
