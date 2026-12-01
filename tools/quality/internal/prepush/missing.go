package prepush

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// MissingEnv names the directory of the missing-tool shims, so this program, called by one of
// their names from there, knows it stands in for that tool.
const MissingEnv = "QUALITY_PREPUSH_MISSING_BIN"

// runnerImageTools are the programs CI's scripts and workflows run by name that a GitHub runner's
// image holds and no step sets up. The worker image pins node and yq, which the run installs; gh
// is the run's read-only shim of the caller's gh (GHMain); the host prerequisites README.md lists
// (hostTools) come from this machine; any other of these this machine lacks is a shim that makes
// its step, or its job's failed steps, incomplete with its name.
var runnerImageTools = []string{
	"actionlint", "cosign", "crane", "gcloud", "jj", "kubectl", "nats-server", "npx", "psql",
	"shellcheck", "skopeo", "sqlite3", "tmux", "tree", "unshare", "uv", "uvx", "wget", "zip", "zsh",
}

// hostTools are the host prerequisites README.md lists, used as this machine has them, with the version
// GitHub's ubuntu-24.04 runner image holds where a check's verdict could depend on it.
var hostTools = []struct {
	name, runner string
	version      []string
}{
	{"git", "", []string{"git", "--version"}},
	{"bash", "", []string{"bash", "--version"}},
	{"python3", "3.12", []string{"python3", "--version"}},
	{"PyYAML", "", []string{"python3", "-c", "import yaml; print(yaml.__version__)"}},
	{"jq", "1.7", []string{"jq", "--version"}},
	{"curl", "", []string{"curl", "--version"}},
	{"tar", "", []string{"tar", "--version"}},
	{"xz", "", []string{"xz", "--version"}},
	{"zstd", "", []string{"zstd", "--version"}},
	{"unzip", "", []string{"unzip", "-v"}},
}

// MissingMain is a shim for the tool name, which this machine lacks and no pin supplies: it says
// so in the step's incomplete file and in the run's, under the step's job, and exits 127, as a
// shell does for a program it cannot find.
func MissingMain(name string, args []string, stderr io.Writer) int {
	why := fmt.Sprintf("%s is not on this machine, and no pin of this repository supplies it", name)
	fmt.Fprintf(stderr, "quality prepush: %s (it was run as %s %s)\n", why, name, strings.Join(args, " "))
	appendLine(os.Getenv(run.IncompleteFile), why)
	appendLine(os.Getenv(run.RunIncompleteFile), os.Getenv("GITHUB_JOB")+"\t"+why)
	return 127
}

func appendLine(path, line string) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}

// IsMissingShim reports whether name is one of the runner-image tools a shim may stand in for.
func IsMissingShim(name string) bool {
	return slices.Contains(shimNames(), name)
}

// shimNames are the runner-image tools and the host prerequisites' programs a shim may stand
// in for.
func shimNames() []string {
	names := slices.Clone(runnerImageTools)
	for _, h := range hostTools {
		if h.version[0] != "python3" || h.name == "python3" {
			names = append(names, h.version[0])
		}
	}
	return names
}

// missingShims is a directory holding a shim, this program under the tool's name, for each tool
// shimNames names that path does not hold.
func missingShims(inv string, path []string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(inv, "missing-bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, name := range shimNames() {
		if onPath(name, path) != "" {
			continue
		}
		if err := os.Symlink(self, filepath.Join(dir, name)); err != nil && !os.IsExist(err) {
			return "", err
		}
	}
	return dir, nil
}

// onPath is the first executable file named name in path's directories, or "".
func onPath(name string, path []string) string {
	for _, dir := range path {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// hostVersions is each host prerequisite's version as the runner PATH has it, a note for each
// that differs from the runner image's, and the names of those the runner PATH lacks (a shim
// stands in for each program; a missing Python module has none).
func hostVersions(ctx context.Context, path []string) (map[string]string, []string, []string) {
	versions := map[string]string{}
	var notes, missing []string
	env := []string{"PATH=" + strings.Join(path, string(os.PathListSeparator)), "LANG=C.UTF-8"}
	for _, h := range hostTools {
		bin := onPath(h.version[0], path)
		if bin == "" {
			missing = append(missing, h.name)
			continue
		}
		res, err := proc.RunCommand(ctx, proc.Command{ID: h.name + " version", Args: append([]string{bin}, h.version[1:]...), Env: env, Timeout: 30 * time.Second})
		if err != nil || res.ExitCode != 0 || res.Incomplete != "" {
			missing = append(missing, h.name)
			continue
		}
		line := strings.TrimSpace(strings.SplitN(res.Stdout+res.Stderr, "\n", 2)[0])
		versions[h.name] = line
		if h.runner != "" && !strings.Contains(line, " "+h.runner) && !strings.Contains(line, "-"+h.runner) {
			notes = append(notes, fmt.Sprintf("host %s is %q, where GitHub's runner image holds %s: a recorded difference, not a failure", h.name, line, h.runner))
		}
	}
	return versions, notes, missing
}

// ShimMain runs this program as the shim a prepush run put on its steps' PATH under the name it
// was called by: `docker`, the runner of the pinned images CI's steps name (DockerMain), `gh`,
// the run's read-only GitHub reader (GHMain), or a runner-image tool this machine lacks
// (MissingMain). ok is false when argv names neither. A
// shell runs a program found on PATH under the bare name it was called by, so a shim is known by
// that name, and a missing tool's by the run's shim directory too, not by its path.
func ShimMain(argv []string, stdout, stderr io.Writer) (code int, ok bool) {
	name := filepath.Base(argv[0])
	switch {
	case name == "docker":
		return DockerMain(argv[1:], stdout, stderr), true
	case name == "gh" && os.Getenv(GHEnv) != "":
		return GHMain(argv[1:], os.Stdin, stdout, stderr), true
	case os.Getenv(MissingEnv) != "" && IsMissingShim(name):
		return MissingMain(name, argv[1:], stderr), true
	}
	return 0, false
}
