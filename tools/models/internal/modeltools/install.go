// Package modeltools runs the pinned model tools installer and validates its shell settings.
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
	"strings"
	"syscall"
	"time"
	"unicode"
)

const installer = ".github/actions/install-model-tools/install.sh"

func toolsDir(root string) (string, error) {
	dir := os.Getenv("MODELS_TOOLS_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "legion-models-tools")
	} else if !filepath.IsAbs(dir) {
		// Join without cleaning: a symlink followed by .. needs filesystem resolution.
		dir = root + string(filepath.Separator) + dir
	}
	dir = strings.TrimRight(dir, string(filepath.Separator))
	if dir == "" {
		dir = string(filepath.Separator)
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
		return "", fmt.Errorf("tools directory %s must be a directory you own and not writable by group or others", repr(dir))
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	return filepath.Abs(dir)
}

func Install(ctx context.Context, root string, java bool, stdout, stderr io.Writer) error {
	dir, err := toolsDir(root)
	if err != nil {
		return err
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
	cmd := exec.CommandContext(ctx, "bash", args...)
	cmd.Dir = root
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("model tools installer exited %d", exit.ExitCode())
	}
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(output), "\r\n", "\n"), "\n"), "\n")
	if len(output) == 0 {
		lines = nil
	}
	seen := map[string]bool{}
	for _, line := range lines {
		key, value, ok := strings.Cut(line, "=")
		if !ok || value == "" || !slices.Contains(required, key) || seen[key] {
			return fmt.Errorf("unexpected model tools installer output: %s", repr(line))
		}
		seen[key] = true
	}
	var missing []string
	for _, key := range required {
		if !seen[key] {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("model tools installer omitted %s", strings.Join(missing, ", "))
	}
	_, err = io.WriteString(stdout, strings.Join(lines, "\n")+"\n")
	return err
}

// repr uses Python's string-literal quoting for paths and installer lines.
func repr(s string) string {
	quote := '\''
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var out strings.Builder
	out.WriteRune(quote)
	for _, r := range s {
		switch {
		case r == quote || r == '\\':
			out.WriteByte('\\')
			out.WriteRune(r)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == '\t':
			out.WriteString(`\t`)
		case unicode.IsPrint(r):
			out.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&out, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			fmt.Fprintf(&out, `\U%08x`, r)
		}
	}
	out.WriteRune(quote)
	return out.String()
}
