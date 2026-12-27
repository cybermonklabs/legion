package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

type paths []string

func (p *paths) String() string { return strings.Join(*p, ",") }
func (p *paths) Set(s string) error {
	*p = append(*p, s)
	return nil
}

type statusError struct {
	code int
	msg  string
}

func (e statusError) Error() string { return e.msg }

type lifetimeResult struct {
	status atomic.Int32
}

func (r *lifetimeResult) record(status int) {
	if r != nil && status != 0 {
		r.status.CompareAndSwap(0, int32(status))
	}
}

func (r *lifetimeResult) recordError(err error) {
	r.record(errorStatus(err))
}

func (r *lifetimeResult) load() int {
	if r == nil {
		return 0
	}
	return int(r.status.Load())
}

func (r *lifetimeResult) fail(err error) int {
	status := errorStatus(err)
	r.record(status)
	diagnostic(err)
	return status
}

type lifetime struct {
	Kind       string
	Repository string
	Scratch    string
	Workspace  string
	Head       string
	Bazel      string
	Output     string
	Protected  paths
	Roots      []identity
	Metadata   []identity
	Phase      string
	Refusal    string
	Startup    []string
	Execution  string
	Server     processIdentity
	ServerArgs string
}

func main() { os.Exit(runCLI(os.Args[1:])) }

func runCLI(args []string) int {
	if len(args) == 0 {
		return diagnostic(errors.New("expected run, bazel or batch"))
	}
	switch args[0] {
	case "run":
		return runLifetime(args[1:])
	case "bazel":
		return rawBazel(withoutSeparator(args[1:]))
	case "batch":
		return batchQuery(withoutSeparator(args[1:]))
	default:
		return diagnostic(fmt.Errorf("unknown command %q", args[0]))
	}
}

func withoutSeparator(args []string) []string {
	if len(args) > 0 && args[0] == "--" {
		return args[1:]
	}
	return args
}

func diagnostic(err error) int {
	fmt.Fprintln(os.Stderr, "ci-retire:", err)
	return errorStatus(err)
}

func errorStatus(err error) int {
	if err == nil {
		return 0
	}
	var status statusError
	if errors.As(err, &status) && status.code != 0 {
		return status.code
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exitStatus(err)
	}
	return 1
}

func runLifetime(args []string) (result int) {
	os.Unsetenv("LEGION_RETIRE_SESSION")
	var outcome lifetimeResult
	stopCancellation := beginCancellation(&outcome)
	defer func() {
		outcome.record(result)
		result = stopCancellation()
	}()
	var state lifetime
	flags := flag.NewFlagSet("ci-retire run", flag.ContinueOnError)
	flags.StringVar(&state.Kind, "kind", "", "inventory or selector")
	flags.StringVar(&state.Repository, "repository", "", "repository owning the registered worktree")
	flags.StringVar(&state.Scratch, "scratch", "", "exact owned scratch directory")
	flags.StringVar(&state.Workspace, "workspace", "", "exact disposable registered worktree")
	flags.StringVar(&state.Head, "head", "", "expected worktree commit")
	flags.StringVar(&state.Bazel, "bazel", "", "raw Bazel executable")
	flags.StringVar(&state.Output, "output", "", "selector batch output base")
	flags.Var(&state.Protected, "protect", "path that must remain usable")
	if err := flags.Parse(args); err != nil {
		outcome.record(2)
		return 2
	}
	if state.Kind != "inventory" && state.Kind != "selector" || len(flags.Args()) == 0 || state.Head == "" || state.Bazel == "" {
		return outcome.fail(errors.New("run requires kind, repository, scratch, workspace, head, bazel and a command"))
	}
	for _, path := range []string{state.Repository, state.Scratch, state.Workspace, state.Bazel} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
			return outcome.fail(fmt.Errorf("expected exact absolute path, got %q", path))
		}
	}
	if !within(state.Scratch, state.Workspace) || state.Scratch == state.Workspace {
		return outcome.fail(errors.New("source must be strictly within owned scratch"))
	}
	if state.Kind == "selector" {
		if !filepath.IsAbs(state.Output) || filepath.Clean(state.Output) != state.Output || !within(state.Scratch, state.Output) || state.Output == state.Scratch || overlaps(state.Output, state.Workspace) {
			return outcome.fail(errors.New("selector output must be separate from source within scratch"))
		}
	}
	if err := becomeSubreaper(); err != nil {
		return outcome.fail(err)
	}
	state.Phase = "unused"
	if err := state.initialize(); err != nil {
		state.Refusal = err.Error()
	}
	if cancelled := cancellationStatus(); cancelled != 0 {
		return cancelled
	}
	statePath := filepath.Join(state.Scratch, ".ci-retire-state")
	file, err := openState(statePath, true)
	if err != nil {
		return outcome.fail(err)
	}
	if err = saveState(file, &state); err != nil {
		status := outcome.fail(err)
		file.Close()
		return status
	}
	stateID, err := recordIdentity(statePath)
	outcome.recordError(err)
	file.Close()
	if err != nil {
		return outcome.fail(err)
	}
	if cancelled := cancellationStatus(); cancelled != 0 {
		return cancelled
	}
	completeRegistrations, stopServers, err := startServerRegistry(&state)
	if err != nil {
		return outcome.fail(err)
	}
	defer func() { _ = stopServers() }()
	work := exec.Command(flags.Args()[0], flags.Args()[1:]...)
	work.Dir, err = os.Getwd()
	if err != nil {
		return outcome.fail(err)
	}
	work.Env = append(os.Environ(), "LEGION_RETIRE_STATE="+statePath, "LEGION_RETIRE_SESSION=1")
	work.Stdin, work.Stdout, work.Stderr = os.Stdin, os.Stdout, os.Stderr
	_, settled := runOwned(work, 0, true, &outcome)
	if settled != nil {
		return outcome.fail(settled)
	}
	return state.finishLifetime(statePath, stateID, completeRegistrations, stopServers, &outcome)
}

func (s *lifetime) finishLifetime(statePath string, stateID identity, completeRegistrations, stopServers func() error, outcome *lifetimeResult) int {
	err := completeRegistrations()
	outcome.recordError(err)
	if err == nil {
		err = s.retireState(statePath, stateID, outcome)
	}
	if regErr := stopServers(); regErr != nil {
		outcome.recordError(regErr)
		err = errors.Join(err, regErr)
	}
	if err != nil {
		return outcome.fail(fmt.Errorf("cleanup refused or failed: %w", err))
	}
	return 0
}

func (s *lifetime) retireState(statePath string, stateID identity, outcome *lifetimeResult) (err error) {
	var file *os.File
	defer func() {
		outcome.recordError(err)
		if file != nil {
			file.Close()
		}
	}()
	if err = verifyIdentities([]identity{stateID}); err != nil {
		return err
	}
	file, err = openState(statePath, false)
	if err != nil {
		return err
	}
	var final lifetime
	if err = readState(file, &final); err != nil {
		return err
	}
	file.Close()
	file = nil
	if err = s.verifyFinal(&final); err != nil {
		return err
	}
	return final.retire(outcome)
}

func (s *lifetime) verifyFinal(final *lifetime) error {
	if s.Refusal != "" {
		return errors.New(s.Refusal)
	}
	if final.Repository != s.Repository || final.Scratch != s.Scratch || final.Workspace != s.Workspace || final.Head != s.Head || final.Kind != s.Kind || final.Bazel != s.Bazel {
		return errors.New("lifetime state identity changed")
	}
	if s.Kind == "selector" && final.Output != s.Output {
		return errors.New("selector output identity changed")
	}
	if len(final.Protected) < len(s.Protected) {
		return errors.New("protected paths were modified")
	}
	for i, path := range s.Protected {
		if final.Protected[i] != path {
			return errors.New("protected paths were modified")
		}
	}
	if len(final.Roots) < len(s.Roots) {
		return errors.New("initial root identities were modified")
	}
	for i, root := range s.Roots {
		if final.Roots[i] != root {
			return errors.New("initial root identities were modified")
		}
	}
	return nil
}

func readState(file *os.File, state *lifetime) error {
	if _, err := file.Seek(0, 0); err != nil {
		return err
	}
	decoder := json.NewDecoder(io.LimitReader(file, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(state); err != nil {
		return err
	}
	if state.Phase != "unused" && state.Phase != "attempted" && state.Phase != "captured" {
		return errors.New("missing or unknown lifetime phase")
	}
	return nil
}

func saveState(file *os.File, state *lifetime) error {
	if _, err := file.Seek(0, 0); err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	if err := json.NewEncoder(file).Encode(state); err != nil {
		return err
	}
	return file.Sync()
}

func inheritedState() (*os.File, *lifetime, error) {
	path := os.Getenv("LEGION_RETIRE_STATE")
	if path == "" {
		return nil, nil, errors.New("LEGION_RETIRE_STATE is required")
	}
	if err := noSymlinkAncestors(path); err != nil {
		return nil, nil, err
	}
	file, err := openState(path, false)
	if err != nil {
		return nil, nil, err
	}
	var state lifetime
	if err = readState(file, &state); err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, &state, nil
}

func rawBazel(args []string) int {
	if len(args) == 0 {
		return diagnostic(errors.New("bazel requires original arguments"))
	}
	file, state, err := inheritedState()
	if err != nil {
		return diagnostic(err)
	}
	binary := state.Bazel
	cwd, err := os.Getwd()
	if err != nil {
		file.Close()
		return diagnostic(err)
	}
	if state.Kind != "inventory" {
		file.Close()
		return diagnostic(errors.New("raw inventory route requires inventory lifetime"))
	}
	if cwd != state.Workspace {
		file.Close()
		return nestedBazel(state, binary, args, cwd)
	}
	first := state.Phase == "unused"
	if !first {
		file.Close()
		return execute(binary, args, cwd)
	}
	stateID, err := recordIdentity(file.Name())
	if err != nil {
		file.Close()
		return diagnostic(err)
	}
	state.Phase = "attempted"
	state.Startup = startupArgs(args)
	if err := saveState(file, state); err != nil {
		file.Close()
		return diagnostic(err)
	}
	statePath := file.Name()
	file.Close()
	status := execute(binary, args, cwd)
	if status == 0 && state.Refusal == "" {
		if err := state.captureInventory(); err != nil {
			state.Refusal = err.Error()
			diagnostic(fmt.Errorf("original capture refused: %w", err))
		} else {
			state.Phase = "captured"
			if err := publishServer(state, false); err != nil {
				state.Refusal = err.Error()
				diagnostic(err)
			}
		}
	}
	if err := verifyIdentities([]identity{stateID}); err != nil {
		return postCommandError(status, err)
	}
	file, err = openState(statePath, false)
	if err != nil {
		return postCommandError(status, err)
	}
	defer file.Close()
	if err := saveState(file, state); err != nil {
		return postCommandError(status, err)
	}
	return status
}

func batchQuery(args []string) int {
	if len(args) == 0 {
		return diagnostic(errors.New("batch requires the actual base query command"))
	}
	file, state, err := inheritedState()
	if err != nil {
		return diagnostic(err)
	}
	stateID, err := recordIdentity(file.Name())
	if err != nil {
		file.Close()
		return diagnostic(err)
	}
	if state.Kind != "selector" || state.Phase != "unused" {
		file.Close()
		return diagnostic(errors.New("selector batch can be attempted only once"))
	}
	state.Phase = "attempted"
	if err := state.registerSource(); err != nil {
		state.Refusal = err.Error()
	}
	if err := saveState(file, state); err != nil {
		file.Close()
		return diagnostic(err)
	}
	statePath := file.Name()
	file.Close()
	cwd, err := os.Getwd()
	if err != nil {
		return diagnostic(err)
	}
	status := execute(args[0], args[1:], cwd)
	if status == 0 && state.Refusal == "" {
		state.Execution = filepath.Join(state.Output, "execroot", "_main")
		if err := state.captureOutput(false); err != nil {
			state.Refusal = err.Error()
			diagnostic(fmt.Errorf("original batch capture refused: %w", err))
		} else {
			state.Phase = "captured"
		}
	}
	if err := verifyIdentities([]identity{stateID}); err != nil {
		return postCommandError(status, err)
	}
	file, err = openState(statePath, false)
	if err != nil {
		return postCommandError(status, err)
	}
	defer file.Close()
	if err := saveState(file, state); err != nil {
		return postCommandError(status, err)
	}
	return status
}

func postCommandError(status int, err error) int {
	failure := diagnostic(err)
	if status != 0 {
		return status
	}
	return failure
}

func startupArgs(args []string) []string {
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			return append([]string(nil), args[:i]...)
		}
	}
	return nil
}

func execute(binary string, args []string, directory string) int {
	cmd := exec.Command(binary, args...)
	cmd.Dir = directory
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return exitStatus(cmd.Run())
}

func (s *lifetime) retire(outcome *lifetimeResult) error {
	if s.Refusal != "" {
		return errors.New(s.Refusal)
	}
	if err := verifyIdentities(s.Roots); err != nil {
		return err
	}
	if err := s.checkProtection(); err != nil {
		return err
	}
	if s.Phase == "attempted" {
		return errors.New("original attempted work has no successful ownership capture")
	}
	if s.Phase == "unused" && s.Kind == "selector" {
		if _, err := os.Lstat(s.Workspace); !os.IsNotExist(err) {
			return errors.New("uncaptured selector worktree exists")
		}
		if _, err := os.Lstat(s.Output); !os.IsNotExist(err) {
			return errors.New("uncaptured selector output exists")
		}
		return removeOwnedTree(s.Scratch)
	}
	if err := s.validateWorktree(false, outcome); err != nil {
		return err
	}
	if s.Phase == "captured" {
		if err := verifyIdentities(s.Metadata); err != nil {
			return err
		}
		if err := s.validateOutput(s.Kind == "inventory"); err != nil {
			return err
		}
		if s.Kind == "inventory" {
			args := append([]string(nil), s.Startup...)
			args = append(args, "--output_base="+s.Output, "clean", "--expunge")
			cmd := exec.Command(s.Bazel, args...)
			cmd.Dir, cmd.Stdout, cmd.Stderr = s.Workspace, os.Stdout, os.Stderr
			status, settled := runOwned(cmd, expungeCommandWait, false, outcome)
			if settled != nil {
				return settled
			}
			if status != 0 {
				return statusError{code: status, msg: fmt.Sprintf("bazel clean --expunge failed with status %d", status)}
			}
			if err := waitServerGone(s.Server, time.Now().Add(sessionWait)); err != nil {
				return err
			}
			if _, err := os.Lstat(s.Output); !os.IsNotExist(err) {
				return fmt.Errorf("expunge retained output base %s: %v", s.Output, err)
			}
		}
	}
	if err := verifyIdentities(s.Roots); err != nil {
		return err
	}
	if err := s.validateWorktree(false, outcome); err != nil {
		return err
	}
	if err := s.checkProtection(); err != nil {
		return err
	}
	cmd := exec.Command("git", "worktree", "remove", "--force", s.Workspace)
	cmd.Dir, cmd.Stdout, cmd.Stderr = s.Repository, os.Stdout, os.Stderr
	status, settled := runOwned(cmd, worktreeCommandWait, false, outcome)
	if settled != nil {
		return settled
	}
	if status != 0 {
		return statusError{code: status, msg: fmt.Sprintf("git worktree remove failed with status %d", status)}
	}
	if _, err := os.Lstat(s.Workspace); !os.IsNotExist(err) {
		return fmt.Errorf("worktree removal retained source: %v", err)
	}
	if s.Kind == "selector" && s.Phase == "captured" {
		if err := verifyIdentities(s.Metadata); err != nil {
			return err
		}
		if err := removeOwnedTree(s.Output); err != nil {
			return err
		}
	}
	return removeOwnedTree(s.Scratch)
}
