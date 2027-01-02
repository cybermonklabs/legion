package steps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Environment is a question for bazel cquery --output=starlark: the variables that a test's rule sets or passes on. The list of steps does not
// hold them.
const Environment = `[sorted(providers(target)["RunEnvironmentInfo"].environment.items()), sorted(providers(target)["RunEnvironmentInfo"].inherited_environment)] if "RunEnvironmentInfo" in providers(target) else "the rule gives none"`

// Options say how Bazel is asked. Command is how it is started, such as bazel --output_user_root=…, and Flags are those with which the test runs, such
// as --config=ci. Keep is a directory for the content of what Bazel built before, and Runner is that of Tree.
type Options struct {
	Command, Flags []string
	Keep           string
	Runner         *regexp.Regexp
}

// Ask asks Bazel about the target of a label. dir is any directory of the workspace.
func Ask(ctx context.Context, dir, label string, o Options) (*Answer, error) {
	bazel := func(verb string, more ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, o.Command[0], slices.Concat(o.Command[1:], []string{verb}, o.Flags, more)...)
		cmd.Dir = dir
		return cmd
	}
	places, err := output(bazel("info", "output_base", "workspace"))
	if err != nil {
		return nil, err
	}
	tree := Tree{Runner: o.Runner}
	for line := range strings.Lines(string(places)) {
		switch name, at, _ := strings.Cut(strings.TrimSpace(line), ": "); name {
		case "output_base":
			tree.Base = at
		case "workspace":
			tree.Root = at
		}
	}
	if tree.Base == "" || tree.Root == "" {
		return nil, fmt.Errorf("bazel info does not say where the workspace is: %q", places)
	}
	list := func() ([]byte, error) {
		return output(bazel("aquery", "--output=jsonproto", "--include_param_files", "--include_artifacts", "--include_file_write_contents", "deps("+label+")"))
	}
	listed, err := list()
	if err != nil && strings.Contains(err.Error(), "Inconsistent filesystem operations") {
		// A running Bazel can take a change of commits that removed a directory for damage, and says so each time until it starts anew.
		stop := exec.CommandContext(ctx, o.Command[0], append(slices.Clone(o.Command[1:]), "shutdown")...)
		stop.Dir = dir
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
	if err := a.byContent(bazel, o.Keep); err != nil {
		a.Doubt = err.Error()
	}
	given, err := output(bazel("cquery", "--output=starlark", "--starlark:expr="+Environment, label))
	if err != nil {
		return nil, err
	}
	says, err := Settings(tree.Root)
	if err != nil {
		return nil, err
	}
	a.Lines = append(a.Lines, "the variables of the test "+digest(string(given)), "the settings of Bazel "+digest(says...))
	a.Steps = digest(a.Lines...)
	return a, nil
}

// byContent lets what programs of the repository make for the tests count by its content. It has Bazel build only that of which another step is new,
// and what it cannot tell stays as Read says it.
func (a *Answer) byContent(bazel func(verb string, more ...string) *exec.Cmd, keep string) error {
	at := func(m Made) string { return filepath.Join(keep, m.By) }
	var build []string
	for _, m := range a.Made {
		if _, err := os.Stat(at(m)); err != nil {
			build = append(build, m.Label)
		}
	}
	if len(build) > 0 {
		slices.Sort(build)
		build = slices.Compact(build)
		if err := os.MkdirAll(keep, 0o755); err != nil {
			return err
		}
		if _, err := output(bazel("build", append([]string{"--remote_download_outputs=toplevel"}, build...)...)); err != nil {
			return err
		}
		root, err := output(bazel("info", "execution_root"))
		if err != nil {
			return err
		}
		// A file that Bazel did not build for these labels can be one of an earlier build.
		built, err := output(bazel("cquery", "--output=files", "set("+strings.Join(build, " ")+")"))
		if err != nil {
			return err
		}
		for _, m := range a.Made {
			if _, err := os.Stat(at(m)); err == nil {
				continue
			}
			var held []string
			for _, file := range m.Files {
				if !slices.Contains(strings.Fields(string(built)), file) {
					a.Doubt = m.Label + " does not build " + file + " by itself"
					break
				}
				content, err := contentOf(filepath.Join(strings.TrimSpace(string(root)), file))
				if err != nil {
					return err
				}
				held = append(held, file+" "+content)
			}
			if len(held) < len(m.Files) {
				continue
			}
			part := fmt.Sprintf("%s.%d", at(m), os.Getpid())
			if err := errors.Join(os.WriteFile(part, []byte(digest(held...)), 0o644), os.Rename(part, at(m))); err != nil {
				return err
			}
		}
	}
	for _, m := range a.Made {
		if held, err := os.ReadFile(at(m)); err == nil {
			a.Lines[slices.Index(a.Lines, m.line)] = m.says(string(held))
		}
	}
	return nil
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

// Settings are the lines of .bazelrc that say something, and the version of Bazel. How a test is started depends on both, and the list
// shows only a part of it.
func Settings(root string) (out []string, err error) {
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
