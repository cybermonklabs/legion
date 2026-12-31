// Package release implements the Legion CLI build, checks and installation commands.
package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// Runner runs a child process and returns its output.
type Runner interface {
	Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error)
	RunCaptured(ctx context.Context, unset []string, name string, args ...string) (stdout, stderr []byte, err error)
}

type processRunner struct{ stderr io.Writer }

func (r processRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), env...)
	cmd.Stderr = r.stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

func (r processRunner) RunCaptured(ctx context.Context, unset []string, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains(unset, key)
	})
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	return stdout, stderr.Bytes(), err
}

type application struct {
	repo   string
	runner Runner
	stdout io.Writer
}

const (
	defaultRepository = "cybermonklabs/legion"
	listFile          = ".github/legion-cli.json"
	launcherFile      = "packages/legion-cli/launcher.js"
	stampFile         = "bin/legion-cli.json"
)

type inputError struct{ error }

func usage(format string, args ...any) error {
	return inputError{fmt.Errorf(format, args...)}
}

type commandError struct {
	prefix string
	err    error
}

func (e commandError) Error() string { return e.prefix + e.err.Error() }
func (e commandError) Unwrap() error { return e.err }

func (a *application) command(use, description, prefix string, nargs int, run func(context.Context, []string) error) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: description,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != nargs {
				return fmt.Errorf("usage: %s", cmd.UseLine())
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			repo, err := filepath.Abs(a.repo)
			if err != nil {
				return commandError{prefix, err}
			}
			a.repo = repo
			if err := run(cmd.Context(), args); err != nil {
				return commandError{prefix, err}
			}
			return nil
		},
	}
}

func repository() string {
	if repo := os.Getenv("GITHUB_REPOSITORY"); repo != "" {
		return repo
	}
	return defaultRepository
}

func requiredEnv(name string) (string, error) {
	value := os.Getenv(name)
	if value == "" {
		return "", usage("%s is required", name)
	}
	return value, nil
}

// Execute runs the release command and returns its process exit status.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer, runner Runner) int {
	if runner == nil {
		runner = processRunner{stderr}
	}
	app := application{runner: runner, stdout: stdout}
	root := &cobra.Command{Use: "legion-cli-release", Short: "Build, check and install the Legion CLI release", SilenceErrors: true, SilenceUsage: true, Args: cobra.NoArgs}
	root.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVar(&app.repo, "repo", ".", "repository root")
	root.AddCommand(app.buildCommand(), app.carryCommand(), app.checkPackedCommand(),
		app.imageAssetsCommand(), app.imageInstallCommand(), app.notesCommand(), app.releaseCarryCommand(), app.shipCommand())
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(stderr, err)
		var failed commandError
		var input inputError
		if errors.As(err, &failed) && !errors.As(err, &input) {
			return 1
		}
		return 2
	}
	return 0
}
