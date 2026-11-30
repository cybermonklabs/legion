package prepush

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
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
// image holds and no step sets up (census of .github/scripts, workflows and actions, 2026-11-30).
// The worker image pins node, yq and gh, which the run installs; the plan's host prerequisites
// (hostTools) come from this machine; any other of these this machine lacks is a shim that makes
// its step, or its job's failed steps, incomplete with its name.
var runnerImageTools = []string{
	"actionlint", "cosign", "crane", "gcloud", "jj", "kubectl", "nats-server", "npx", "psql",
	"shellcheck", "skopeo", "sqlite3", "tmux", "tree", "unshare", "uv", "uvx", "wget", "zip", "zsh",
}

// hostTools are the plan's host prerequisites, used as this machine has them, with the version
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
	return slices.Contains(runnerImageTools, name)
}

// missingShims is a directory holding a shim, this program under the tool's name, for each of
// runnerImageTools that path does not hold.
func missingShims(inv string, path []string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(inv, "missing-bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, name := range runnerImageTools {
		if onPath(name, path) {
			continue
		}
		if err := os.Symlink(self, filepath.Join(dir, name)); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func onPath(name string, path []string) bool {
	for _, dir := range path {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

// hostVersions is each host prerequisite's version as this machine has it, and a note for each
// that differs from the runner image's or is absent.
func hostVersions(ctx context.Context, path []string) (map[string]string, []string) {
	versions := map[string]string{}
	var notes []string
	env := []string{"PATH=" + strings.Join(path, string(os.PathListSeparator)), "LANG=C.UTF-8"}
	for _, h := range hostTools {
		bin, err := exec.LookPath(h.version[0])
		if err != nil || !onPath(h.version[0], path) {
			notes = append(notes, fmt.Sprintf("host %s: not on this machine's runner PATH, so a check that runs it is incomplete", h.name))
			continue
		}
		res, err := proc.RunCommand(ctx, proc.Command{ID: h.name + " version", Args: append([]string{bin}, h.version[1:]...), Env: env, Timeout: 30 * time.Second})
		if err != nil || res.ExitCode != 0 {
			notes = append(notes, fmt.Sprintf("host %s: its version could not be read", h.name))
			continue
		}
		line := strings.TrimSpace(strings.SplitN(res.Stdout+res.Stderr, "\n", 2)[0])
		versions[h.name] = line
		if h.runner != "" && !strings.Contains(line, " "+h.runner) && !strings.Contains(line, "-"+h.runner) {
			notes = append(notes, fmt.Sprintf("host %s is %q, where GitHub's runner image holds %s: a recorded difference, not a failure", h.name, line, h.runner))
		}
	}
	return versions, notes
}
