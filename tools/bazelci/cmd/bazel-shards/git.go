package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// impactedTargets invokes standard bazel-diff directly. Both commits are hashed in this run;
// no result or hash file from another run participates. The live checkout is never replaced.
func impactedTargets(root, bazel, scratch, base, head string, log io.Writer) (map[string]bool, error) {
	actual, err := gitOutput(root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	if actual != head {
		return nil, fmt.Errorf("checkout head differs from planned head")
	}
	tool := os.Getenv("BAZEL_DIFF")
	if tool == "" {
		tool = "bazel-diff"
	}
	worktree := filepath.Join(scratch, "base")
	cmd := exec.Command("git", "-C", root, "worktree", "add", "--quiet", "--detach", worktree, base)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("creating comparison worktree: %w", err)
	}
	defer func() {
		// This run owns the base worktree and its otherwise orphaned per-path output base.
		clean := exec.Command(bazel, "clean", "--expunge")
		clean.Dir = worktree
		clean.Stdout, clean.Stderr = log, log
		_ = clean.Run()
		drop := exec.Command("git", "-C", root, "worktree", "remove", "--force", worktree)
		drop.Stdout, drop.Stderr = log, log
		_ = drop.Run()
	}()
	invoke := func(args ...string) error {
		command := exec.Command(tool, args...)
		command.Dir = root
		command.Stdout, command.Stderr = log, log
		if err := command.Run(); err != nil {
			return fmt.Errorf("bazel-diff %s: %w", strings.Join(args, " "), err)
		}
		return nil
	}
	baseHashes, headHashes := filepath.Join(scratch, "base.json"), filepath.Join(scratch, "head.json")
	if err := invoke("generate-hashes", "--workspacePath", worktree, "--bazelPath", bazel, "--partialGraph", baseHashes); err != nil {
		return nil, err
	}
	if err := invoke("generate-hashes", "--workspacePath", root, "--bazelPath", bazel, "--partialGraph", "--baseHashes", baseHashes,
		"--partialGraphRebuildPattern", "go.mod", "--partialGraphRebuildPattern", "go.sum", "--partialGraphRebuildPattern", "go.work.sum", headHashes); err != nil {
		return nil, err
	}
	impacted := filepath.Join(scratch, "impacted.txt")
	if err := invoke("get-impacted-targets", "--startingHashes", baseHashes, "--finalHashes", headHashes, "--output", impacted); err != nil {
		return nil, err
	}
	body, err := os.ReadFile(impacted)
	if err != nil {
		return nil, err
	}
	labels := map[string]bool{}
	for _, label := range strings.Fields(string(body)) {
		labels[label] = true
	}
	return labels, nil
}

// bazelrcNoOption matches a line of .bazelrc that sets no option: a comment or a blank line, the
// lines .github/actions/bazel-test leaves out of the runtime identity too.
var bazelrcNoOption = regexp.MustCompile(`^[[:space:]]*(#|$)`)

// bazelrcOptionsChanged says whether a line of .bazelrc that sets an option differs between base
// and head. Such a line can change what any test runs, and no test's data holds the file, so the
// graph's reach does not see it.
func bazelrcOptionsChanged(root, base, head string) (bool, error) {
	text, err := gitOutput(root, "diff", "--no-ext-diff", "--no-color", "--unified=0", base, head, "--", ".bazelrc")
	if err != nil {
		return false, err
	}
	inHunk := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "@@") {
			inHunk = true
			continue
		}
		if inHunk && (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-")) && !bazelrcNoOption.MatchString(line[1:]) {
			return true, nil
		}
	}
	return false, nil
}

func changedWorkflows(root, base, head string) (map[string]bool, error) {
	text, err := gitOutput(root, "diff", "--name-only", "--no-renames", base, head, "--", ".github/workflows/")
	if err != nil {
		return nil, err
	}
	changed := map[string]bool{}
	for _, path := range strings.Split(text, "\n") {
		if path != "" {
			changed[path] = true
		}
	}
	if len(changed) == 0 {
		return changed, nil
	}
	// Read each workflow once. Only a job's uses field creates a reusable-workflow edge.
	callers := map[string][]string{}
	paths, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.yaml"))
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return nil, err
		}
		relative = filepath.ToSlash(relative)
		if changed[relative] || relative == ".github/workflows/ci.yaml" {
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var workflow struct {
			Jobs map[string]struct {
				Uses string `yaml:"uses"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(body, &workflow); err != nil {
			return nil, fmt.Errorf("%s: %w", relative, err)
		}
		for _, job := range workflow.Jobs {
			if strings.HasPrefix(job.Uses, "./.github/workflows/") {
				child := strings.TrimPrefix(job.Uses, "./")
				callers[child] = append(callers[child], relative)
			}
		}
	}
	pending := make([]string, 0, len(changed))
	for path := range changed {
		pending = append(pending, path)
	}
	for at := 0; at < len(pending); at++ {
		for _, caller := range callers[pending[at]] {
			if !changed[caller] {
				changed[caller] = true
				pending = append(pending, caller)
			}
		}
	}
	return changed, nil
}

// projectPlacement calls the actual shared measured-placement reader. It remains the sole
// policy implementation; the planner supplies source executor identity through its catalog.
func projectPlacement(root, event, eventPath string, outputs map[string]string, log io.Writer) (map[string]string, error) {
	raw, err := json.Marshal(outputs)
	if err != nil {
		return nil, err
	}
	command := exec.Command("python3", filepath.Join(root, ".github/scripts/ci_ok_classes.py"), "--configured-plan", "--root", root, "--event", event, "--event-path", eventPath)
	command.Dir = root
	command.Stdin = strings.NewReader(string(raw))
	command.Stderr = log
	body, commandErr := command.Output()
	var response struct {
		Outputs map[string]string `json:"outputs"`
		Error   string            `json:"error"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("unreadable placement response: %w", err)
	}
	if response.Outputs == nil {
		return nil, fmt.Errorf("placement response holds no admission metadata")
	}
	if commandErr != nil || response.Error != "" {
		return response.Outputs, fmt.Errorf("measured placement refused: %s (%v)", response.Error, commandErr)
	}
	return response.Outputs, nil
}
