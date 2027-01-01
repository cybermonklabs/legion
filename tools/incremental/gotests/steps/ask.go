package steps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// environment gives the variables that a test's rule sets or passes on. The list of steps does not hold them.
const environment = `[sorted(providers(target)["RunEnvironmentInfo"].environment.items()), sorted(providers(target)["RunEnvironmentInfo"].inherited_environment)] if "RunEnvironmentInfo" in providers(target) else "the rule gives none"`

// Ask asks Bazel in a workspace about the target of a label. command is how it is started, such as bazel --output_user_root=…, and flags are
// those with which the test runs, such as --config=ci.
func Ask(ctx context.Context, root, label string, command, flags []string) (*Answer, error) {
	bazel := func(verb string, more ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, command[0], slices.Concat(command[1:], []string{verb}, flags, more)...)
		cmd.Dir = root
		return cmd
	}
	tree := Tree{Root: root}
	dir, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	for tree.Module = dir; ; tree.Module = path.Dir(tree.Module) {
		if _, err := os.Stat(filepath.Join(root, tree.Module, "go.mod")); err == nil {
			break
		}
		if tree.Module == "." || tree.Module == "" {
			return nil, fmt.Errorf("%s is in no Go module", label)
		}
	}
	base, err := output(bazel("info", "output_base"))
	if err != nil {
		return nil, err
	}
	tree.Base = strings.TrimSpace(string(base))
	list := func() ([]byte, error) {
		return output(bazel("aquery", "--output=jsonproto", "--include_param_files", "--include_artifacts", "--include_file_write_contents", "deps("+label+")"))
	}
	listed, err := list()
	if err != nil && strings.Contains(err.Error(), "Inconsistent filesystem operations") {
		// A running Bazel can take a change of commits that removed a directory for damage, and says so each time until it starts anew.
		stop := exec.CommandContext(ctx, command[0], append(slices.Clone(command[1:]), "shutdown")...)
		stop.Dir = root
		if _, err := output(stop); err != nil {
			return nil, err
		}
		listed, err = list()
	}
	if err != nil {
		return nil, err
	}
	a, err := Read(bytes.NewReader(listed), label, tree)
	if err != nil {
		return nil, err
	}
	given, err := output(bazel("cquery", "--output=starlark", "--starlark:expr="+environment, label))
	if err != nil {
		return nil, err
	}
	says, err := settings(root)
	if err != nil {
		return nil, err
	}
	a.Lines = append(a.Lines, "the variables of the test "+digest(string(given)), "the settings of Bazel "+digest(says...))
	a.Steps = digest(a.Lines...)
	return a, nil
}

func output(cmd *exec.Cmd) ([]byte, error) {
	var said bytes.Buffer
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(said.String()), "\n")
		return nil, fmt.Errorf("%s: %w\n%s", strings.Join(cmd.Args[:min(4, len(cmd.Args))], " "), err, strings.Join(lines[max(0, len(lines)-12):], "\n"))
	}
	return out, nil
}

// settings are the lines of .bazelrc that say something, and the version of Bazel. How a test is started depends on both, and the list
// shows only a part of it.
func settings(root string) (out []string, err error) {
	for _, name := range []string{".bazelrc", ".bazelversion"} {
		text, err := os.ReadFile(filepath.Join(root, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(text)) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				out = append(out, name+": "+line)
			}
		}
	}
	return out, nil
}
