package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

type localInvocation struct {
	Env               map[string]string          `json:"env"`
	CacheRestorePaths []string                   `json:"cache_restore_paths"`
	Error             string                     `json:"error"`
	GraphAudit        *configurations.GraphAudit `json:"graph_audit,omitempty"`
}

// localInvocations extends the existing inventory projection, not the planner's authority.
// Only an admitted entry with runnable labels asks for its workflow/setup/environment facts.
func localInvocations(ctx context.Context, root string, p *shardPlan, e entry, runnerTemp, runtimeInputs string) ([]localInvocation, error) {
	environment := map[string]string{}
	for _, assignment := range commandEnvironment(p) {
		name, value, _ := strings.Cut(assignment, "=")
		environment[name] = value
	}
	request, err := json.Marshal(struct {
		Plan          *shardPlan        `json:"plan"`
		Entry         entry             `json:"entry"`
		Environment   map[string]string `json:"environment"`
		RunnerTemp    string            `json:"runner_temp"`
		RuntimeInputs string            `json:"runtime_inputs"`
	}{p, e, environment, runnerTemp, runtimeInputs})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "python3", filepath.Join(root, "bazel/bazel_patterns.py"), "invocation")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = childGrace
	cmd.Dir, cmd.Stdin = root, bytes.NewReader(request)
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("shared invocation projection: %w: %s", err, diagnostics.String())
	}
	var calls []localInvocation
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil, err
	}
	if len(calls) == 0 {
		return nil, fmt.Errorf("shared invocation projection returned no execution facts")
	}
	return calls, nil
}

func (c localInvocation) environment(g group, runnerTemp string) ([]string, error) {
	if c.Error != "" {
		return nil, fmt.Errorf("%s", c.Error)
	}
	if (c.GraphAudit == nil) != (g.GraphAudit == nil) || c.GraphAudit != nil && *c.GraphAudit != *g.GraphAudit {
		return nil, fmt.Errorf("shared invocation projection and planned graph preparation disagree")
	}
	if len(c.Env) == 0 {
		return nil, fmt.Errorf("shared invocation projection returned no environment")
	}
	for _, flag := range g.StartupFlags {
		name, _, _ := strings.Cut(flag, "=")
		if slices.Contains([]string{"--batch", "--nobatch", "--output_base"}, name) {
			return nil, fmt.Errorf("CI's startup flags conflict with this run's batch output base")
		}
	}
	if g.RunUnder != "" && (c.Env["GITHUB_JOB"] == "" || c.Env["GITHUB_ACTION"] == "") {
		return nil, fmt.Errorf("its CPU record wrapper reads GITHUB_JOB and GITHUB_ACTION, which only a CI runner gives")
	}
	// Only an earlier admitted CI restore of this exact GOCACHE permits persistent bytes.
	cache := filepath.Clean(c.Env["GOCACHE"])
	relative, err := filepath.Rel(runnerTemp, cache)
	if c.Env["GOCACHE"] != "" && err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
		restored := slices.ContainsFunc(c.CacheRestorePaths, func(path string) bool { return filepath.Clean(path) == cache })
		if restored {
			backing := filepath.Join(filepath.Dir(runnerTemp), "go-caches", relative)
			for parent := filepath.Dir(cache); parent != runnerTemp; parent = filepath.Dir(parent) {
				if info, err := os.Lstat(parent); err == nil && info.Mode()&os.ModeSymlink != 0 {
					return nil, fmt.Errorf("CI-restored Go cache paths overlap at %s", parent)
				}
			}
			if err := os.MkdirAll(backing, 0o755); err != nil {
				return nil, err
			}
			if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
				return nil, err
			}
			if target, err := os.Readlink(cache); err != nil || target != backing {
				if err := os.Symlink(backing, cache); err != nil {
					return nil, err
				}
			}
		}
	}
	var environment []string
	for name, value := range c.Env {
		environment = append(environment, name+"="+value)
	}
	slices.Sort(environment)
	return environment, nil
}
