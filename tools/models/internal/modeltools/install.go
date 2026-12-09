// Package modeltools resolves the model tools directory, prepares the pinned Conftest with
// prepare-conftest.sh, runs the pinned model tools installer with it, and validates the shell
// settings the installer prints.
package modeltools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

const (
	installer = ".github/actions/install-model-tools/install.sh"
	preparer  = ".github/actions/install-model-tools/prepare-conftest.sh"
)

// groupGrace is each wait a cancelled script gets to end. The cancellation's SIGTERM to the
// script's process group runs the traps that remove what the scripts staged. bash, if it is still
// running, gets SIGKILL groupGrace after the SIGTERM. endGroup's own wait of groupGrace starts
// only once cmd.Output has returned, which can itself take groupGrace, so another member still
// there gets SIGKILL up to about twice groupGrace after the SIGTERM. endGroup then waits
// groupGrace more for the killed members to go.
const groupGrace = 10 * time.Second

// script is bash running args from root in a process group of its own. Cancellation, the
// caller's or the 30-minute bound's, sends the whole group SIGTERM: a signal to bash alone
// would leave the processes it started running after the command, an installer subshell that
// holds a publication lock and its fetch among them. bash itself gets SIGKILL groupGrace later
// (WaitDelay), which also bounds the wait for a pipe a surviving child still holds after bash
// exits; runScript then ends the rest of the group.
func script(ctx context.Context, root string, stderr io.Writer, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "bash", args...)
	cmd.Dir = root
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = groupGrace
	return cmd
}

// runScript returns the standard output of cmd and its error. After a cancellation it returns
// only once the script's whole process group has ended, with no output and the context's error,
// or with endGroup's error where members outlive their SIGKILL; neither is an *exec.ExitError.
func runScript(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	out, err := cmd.Output()
	if ctx.Err() == nil {
		return out, err
	}
	if cmd.Process != nil {
		if err := endGroup(cmd.Process.Pid); err != nil {
			return nil, err
		}
	}
	return nil, ctx.Err()
}

// endGroup returns once no process of the group pgid is left. A member still there groupGrace
// after endGroup starts, once the cancelled script's cmd.Output has returned, gets SIGKILL, and
// a member still there groupGrace after that is an error. It reaps the members this process
// inherited, as a PID 1 inherits the orphans of the script it ran, since an unreaped member
// stays in the group.
func endGroup(pgid int) error {
	deadline := time.Now().Add(groupGrace)
	killed := false
	for {
		for {
			if pid, err := syscall.Wait4(-pgid, nil, syscall.WNOHANG, nil); pid <= 0 || err != nil {
				break
			}
		}
		if err := syscall.Kill(-pgid, 0); errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if time.Now().After(deadline) {
			if killed {
				return fmt.Errorf("the model tools process group %d still had members %s after SIGKILL", pgid, groupGrace)
			}
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			killed = true
			deadline = time.Now().Add(groupGrace)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func ToolsDir(root string) (string, error) {
	dir := os.Getenv("MODELS_TOOLS_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "legion-models-tools")
	} else if !filepath.IsAbs(dir) {
		// Join without cleaning: a symlink followed by .. needs filesystem resolution.
		dir = root + string(filepath.Separator) + dir
	}
	separator := string(filepath.Separator)
	for {
		dir = strings.TrimRight(dir, separator)
		parent, ok := strings.CutSuffix(dir, separator+".")
		if !ok {
			break
		}
		dir = parent
	}
	if dir == "" {
		dir = separator
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		i := strings.LastIndexByte(dir, byte(filepath.Separator))
		if err := os.MkdirAll(dir[:i+1], 0o777); err != nil {
			return "", err
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("tools directory %s must be a directory you own and not writable by group or others", strconv.Quote(dir))
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	return filepath.Abs(dir)
}

func Install(ctx context.Context, root string, java bool, stdout, stderr io.Writer) error {
	values, order, err := tools(ctx, root, java, stderr)
	if err != nil {
		return err
	}
	var output strings.Builder
	for _, key := range order {
		fmt.Fprintf(&output, "%s=%s\n", key, values[key])
	}
	_, err = io.WriteString(stdout, output.String())
	return err
}

// Tools returns the validated settings emitted by the pinned installer.
func Tools(ctx context.Context, root string, java bool, stderr io.Writer) (map[string]string, error) {
	values, _, err := tools(ctx, root, java, stderr)
	return values, err
}

func tools(ctx context.Context, root string, java bool, stderr io.Writer) (map[string]string, []string, error) {
	dir, err := ToolsDir(root)
	if err != nil {
		return nil, nil, err
	}
	args := []string{filepath.Join(root, installer)}
	required := []string{"QUINT", "QUINT_VERSION", "QUINT_HOME", "QUINT_EVALUATOR_VERSION"}
	if java {
		args = append(args, "--java")
		required = append(required, "JAVA_HOME", "APALACHE_VERSION")
	}
	args = append(args, dir)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	preparation := script(ctx, root, stderr, filepath.Join(root, preparer), filepath.Join(dir, ".prerequisites"))
	prepared, err := runScript(ctx, preparation)
	var preparationExit *exec.ExitError
	if errors.As(err, &preparationExit) {
		return nil, nil, fmt.Errorf("model tools prerequisite preparation exited %d", preparationExit.ExitCode())
	}
	if err != nil {
		return nil, nil, err
	}
	conftest := strings.TrimSuffix(string(prepared), "\n")
	if !filepath.IsAbs(conftest) || strings.ContainsAny(conftest, "\r\n") || !executableFile(conftest) {
		return nil, nil, fmt.Errorf("unexpected model tools prerequisite output: %s", strconv.Quote(string(prepared)))
	}
	cmd := script(ctx, root, stderr, args...)
	cmd.Env = append(os.Environ(), "CI_TOOLS_CONFTEST="+conftest)
	output, err := runScript(ctx, cmd)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, nil, fmt.Errorf("model tools installer exited %d", exit.ExitCode())
	}
	if err != nil {
		return nil, nil, err
	}
	values := make(map[string]string, len(required))
	order := make([]string, 0, len(required))
	for line := range manifest.Lines(string(output)) {
		key, value, ok := strings.Cut(line, "=")
		if !ok || value == "" || !slices.Contains(required, key) || values[key] != "" {
			return nil, nil, fmt.Errorf("unexpected model tools installer output: %s", strconv.Quote(line))
		}
		values[key] = value
		order = append(order, key)
	}
	var missing []string
	for _, key := range required {
		if values[key] == "" {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, nil, fmt.Errorf("model tools installer omitted %s", strings.Join(missing, ", "))
	}
	return values, order, nil
}

// executableFile reports whether path names a regular file that someone may execute.
func executableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}
