// Package modeltools runs the pinned model tools installer and validates its shell settings.
package modeltools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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

const installer = ".github/actions/install-model-tools/install.sh"

func ToolsDir(root string) (string, error) {
	dir := os.Getenv("MODELS_TOOLS_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "legion-models-tools")
	} else if !filepath.IsAbs(dir) {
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

// Tools returns the validated settings of the model tools: those a Bazel target declared
// (declaredTools), where it names them, else those the pinned installer emits.
func Tools(ctx context.Context, root string, java bool, stderr io.Writer) (map[string]string, error) {
	if os.Getenv("QUINT_ROW") != "" {
		values, _, err := declaredTools(java)
		return values, err
	}
	values, _, err := tools(ctx, root, java, stderr)
	return values, err
}

// lockInstall holds a directory's installer lock until the returned file and any inherited
// descriptors close. The wait is cancellable, like the installation it protects.
func lockInstall(ctx context.Context, dir string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(dir, ".install.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	fd := int(lock.Fd())
	var wait *time.Ticker
	for {
		if err := ctx.Err(); err != nil {
			lock.Close()
			return nil, err
		}
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			lock.Close()
			return nil, fmt.Errorf("lock model tools directory %q: %w", dir, err)
		}
		if wait == nil {
			wait = time.NewTicker(50 * time.Millisecond)
			defer wait.Stop()
		}
		select {
		case <-ctx.Done():
		case <-wait.C:
		}
	}
}

// declaredTools returns the settings of the model tools a Bazel target declared
// (bazel/tools/defs.bzl's model_tools), running no installer and fetching nothing: QUINT and
// QUINT_HOME as the target's variables name them, JAVA_HOME with java, and each version from the
// row its repository was fetched by (QUINT_ROW, QUINT_EVALUATOR_ROW and APALACHE_ROW, each file a
// line `<row> <version> <digest>`, bazel/ci_tools.bzl). It fails, naming it, where a variable is
// unset or a file the settings lead to is not there: the evaluator and Apalache under QUINT_HOME
// are where Quint and the runner read them, and a missing one would send Quint to the network.
func declaredTools(java bool) (map[string]string, []string, error) {
	order := []string{"QUINT", "QUINT_VERSION", "QUINT_HOME", "QUINT_EVALUATOR_VERSION"}
	values := map[string]string{"QUINT": os.Getenv("QUINT"), "QUINT_HOME": os.Getenv("QUINT_HOME")}
	rows := map[string]string{"QUINT_VERSION": "QUINT_ROW", "QUINT_EVALUATOR_VERSION": "QUINT_EVALUATOR_ROW"}
	if java {
		order = append(order, "JAVA_HOME", "APALACHE_VERSION")
		values["JAVA_HOME"] = os.Getenv("JAVA_HOME")
		rows["APALACHE_VERSION"] = "APALACHE_ROW"
	}
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		version, err := rowVersion(rows[key])
		if err != nil {
			return nil, nil, err
		}
		values[key] = version
	}
	for _, key := range order {
		if values[key] == "" {
			return nil, nil, fmt.Errorf("declared model tools: %s is unset", key)
		}
	}
	files := []string{values["QUINT"], filepath.Join(values["QUINT_HOME"], "rust-evaluator-v"+values["QUINT_EVALUATOR_VERSION"], "quint_evaluator")}
	if java {
		files = append(files, filepath.Join(values["JAVA_HOME"], "bin", "java"),
			filepath.Join(values["QUINT_HOME"], "apalache-dist-"+values["APALACHE_VERSION"], "apalache", "lib", "apalache.jar"))
	}
	for _, file := range files {
		if !manifest.RegularFile(file) {
			return nil, nil, fmt.Errorf("declared model tools: %s is not there", strconv.Quote(file))
		}
	}
	return values, order, nil
}

// rowVersion is the version the row file the variable names gives: its second field.
func rowVersion(variable string) (string, error) {
	path := os.Getenv(variable)
	if path == "" {
		return "", fmt.Errorf("declared model tools: %s is unset", variable)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("declared model tools: read %s: %w", variable, err)
	}
	fields := strings.Fields(string(text))
	if len(fields) < 3 {
		return "", fmt.Errorf("declared model tools: %s (%s) is no `<row> <version> <digest>` line", variable, strconv.Quote(path))
	}
	return fields[1], nil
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
	lock, err := lockInstall(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	defer lock.Close()
	cmd := exec.CommandContext(ctx, "bash", args...)
	// If cancellation stops Bash during a publish, its child must finish before another installer
	// sees the destination. flock is released when the last copy of this descriptor closes.
	cmd.ExtraFiles = []*os.File{lock}
	cmd.Dir = root
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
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
