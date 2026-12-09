package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const releaseGoSource = "tools/bazelci/cmd/release-go/main.go"

// buildReleaseOwner compiles the standard-library-only owner once for this process's
// native platform, independently of target variables and incomplete workspace modules.
func buildReleaseOwner(root, scratch string) (string, error) {
	binary := filepath.Join(scratch, "release-go")
	cmd := exec.Command("go", "build", "-trimpath", "-o", binary, filepath.Join(root, filepath.FromSlash(releaseGoSource)))
	cmd.Dir = root
	cmd.Env = append(cleanEnvironment(), "GOWORK=off", "CGO_ENABLED=0", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build native release-go: %w: %s", err, out)
	}
	return binary, nil
}

// shippedRecipes holds only joins from a family to its platform owner.
// Execution owners hold packages, flags and environments; JSON and publishing workflows own membership.
func shippedRecipes(root, releaseGo string) ([]recipe, error) {
	archives, err := jsonPlatforms(root, releaseGo, ".github/go-release-targets.json", "envoy", "listener")
	if err != nil {
		return nil, err
	}
	secrets, err := jsonPlatforms(root, releaseGo, ".github/go-release-targets.json", "envoy", "agent-secrets")
	if err != nil {
		return nil, err
	}
	clients, err := jsonPlatforms(root, releaseGo, ".github/agent-secrets-client-targets.json", "agent-secrets-client", "")
	if err != nil {
		return nil, err
	}
	infra, err := jsonPlatforms(root, releaseGo, ".github/envoy-infra-targets.json", "envoy-infra", "")
	if err != nil {
		return nil, err
	}
	legion, err := ownerCommand(root, cleanEnvironment(), ".github/scripts/release-push.sh", "legion-targets")
	if err != nil {
		return nil, err
	}
	legionPlatforms, err := platforms(strings.Fields(legion))
	if err != nil {
		return nil, fmt.Errorf("release-push.sh legion-targets: %w", err)
	}
	envoyImages, err := os.ReadFile(filepath.Join(root, ".github/workflows/release-envoy-listener.yaml"))
	if err != nil {
		return nil, err
	}
	server, err := imagePlatforms(envoyImages, "packages/envoy/docker/Dockerfile")
	if err != nil {
		return nil, err
	}
	merge, err := imagePlatforms(envoyImages, "packages/envoy/docker/merge-window.Dockerfile")
	if err != nil {
		return nil, err
	}
	workerImage, err := os.ReadFile(filepath.Join(root, ".github/workflows/worker-image.yaml"))
	if err != nil {
		return nil, err
	}
	worker, err := imagePlatforms(workerImage, "packages/daemon/docker/worker.Dockerfile")
	if err != nil {
		return nil, err
	}
	return []recipe{
		{Name: "server-image", Platforms: server},
		{Name: "listener", Platforms: archives},
		{Name: "agent-secrets", Platforms: secrets},
		{Name: "agent-secrets-client", Platforms: clients},
		{Name: "merge-window-image", Platforms: merge},
		{Name: "worker-legion", Platforms: worker},
		{Name: "worker-agent-secrets", Platforms: worker},
		{Name: "legion", Platforms: legionPlatforms},
		{Name: "infra-plugin", Platforms: infra},
		{Name: "infra-cli", Platforms: infra},
	}, nil
}

func jsonPlatforms(root, releaseGo, file, key, unit string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(root, file))
	if err != nil {
		return nil, err
	}
	var targets map[string][]string
	if err := json.Unmarshal(raw, &targets); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	values := targets[key]
	if unit != "" {
		for i, target := range values {
			normalized, err := ownerCommand(root, cleanEnvironment(), releaseGo, "platform", unit, target)
			if err != nil {
				return nil, err
			}
			values[i] = strings.TrimSpace(normalized)
		}
	}
	result, err := platforms(values)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", file, key, err)
	}
	return result, nil
}

func platforms(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, fmt.Errorf("no shipped platforms")
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		parts := strings.Split(value, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.ContainsFunc(value, func(c rune) bool {
			return c != '/' && c != '_' && (c < 'a' || c > 'z') && (c < '0' || c > '9')
		}) {
			return nil, fmt.Errorf("platform %q is not <os>/<arch>", value)
		}
		if !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	return result, nil
}

// imagePlatforms reads the build whose output is published, not the load-only smoke build.
// The release hands OCI outputs to its credential-bearing push jobs without rebuilding them.
func imagePlatforms(raw []byte, dockerfile string) ([]string, error) {
	var workflow struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix yaml.Node `yaml:"matrix"`
			} `yaml:"strategy"`
			Steps []struct {
				Uses string `yaml:"uses"`
				With struct {
					File      string `yaml:"file"`
					Platforms string `yaml:"platforms"`
					Load      bool   `yaml:"load"`
					Push      bool   `yaml:"push"`
					Outputs   string `yaml:"outputs"`
				} `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		return nil, fmt.Errorf("%s platforms: %w", dockerfile, err)
	}
	var values []string
	builds := 0
	for _, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if !strings.HasPrefix(step.Uses, "docker/build-push-action@") || step.With.File != dockerfile || step.With.Load {
				continue
			}
			if !step.With.Push && !strings.Contains(step.With.Outputs, "type=oci,") {
				continue
			}
			builds++
			text := step.With.Platforms
			if strings.Contains(text, "${{ matrix.arch }}") {
				var matrix struct {
					Arch    []string `yaml:"arch"`
					Include []struct {
						Arch string `yaml:"arch"`
					} `yaml:"include"`
					Exclude []yaml.Node `yaml:"exclude"`
				}
				if err := job.Strategy.Matrix.Decode(&matrix); err != nil {
					return nil, fmt.Errorf("%s architecture matrix: %w", dockerfile, err)
				}
				if len(matrix.Exclude) != 0 || (len(matrix.Arch) != 0 && len(matrix.Include) != 0) {
					return nil, fmt.Errorf("%s: unsupported architecture matrix", dockerfile)
				}
				arches := matrix.Arch
				for _, leg := range matrix.Include {
					arches = append(arches, leg.Arch)
				}
				if len(arches) == 0 {
					return nil, fmt.Errorf("%s: matrix.arch has no legs", dockerfile)
				}
				for _, arch := range arches {
					if arch == "" {
						return nil, fmt.Errorf("%s: matrix leg has no arch", dockerfile)
					}
					values = append(values, platformWords(strings.ReplaceAll(text, "${{ matrix.arch }}", arch))...)
				}
			} else {
				values = append(values, platformWords(text)...)
			}
		}
	}
	if builds != 1 {
		return nil, fmt.Errorf("%s: found %d publishing builds, want one", dockerfile, builds)
	}
	result, err := platforms(values)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dockerfile, err)
	}
	return result, nil
}

func platformWords(text string) []string {
	return strings.FieldsFunc(text, func(c rune) bool { return c == ',' || c == ' ' || c == '\n' || c == '\r' || c == '\t' })
}

// cleanEnvironment prevents the comparator's target and workspace from changing an owner's build.
func cleanEnvironment() []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GOFLAGS", "GOWORK", "GOOS", "GOARCH", "CGO_ENABLED", "RELEASE_GO_DIR":
			return true
		}
		return false
	})
	return append(env, "GOFLAGS=")
}

func ownerCommand(root string, env []string, program string, args ...string) (string, error) {
	path := program
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, filepath.FromSlash(path))
	}
	cmd := exec.Command(path, args...)
	if strings.HasSuffix(program, ".sh") {
		cmd = exec.Command("bash", append([]string{path}, args...)...)
	}
	cmd.Dir = root
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", program, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func ownerList(root, scratch, releaseGo string, r recipe, platform string) (string, error) {
	env := cleanEnvironment()
	program := releaseGo
	args := []string{"list", r.Name, platform, "-deps", "-f", listFormat}
	if r.Name == "legion" {
		program = ".github/scripts/release-build-legion.sh"
		env = append(env, "GOWORK="+filepath.Join(root, "go.work"))
		if _, err := ownerCommand(root, env, program, "env", platform, "GOOS", "GOARCH", "CGO_ENABLED", "GOWORK"); err != nil {
			return "", err
		}
		return ownerCommand(root, env, program, "list", platform, "-deps", "-f", listFormat)
	}
	work, err := ownerCommand(root, env, program, "workspace", r.Name)
	if err != nil {
		return "", err
	}
	switch strings.TrimSpace(work) {
	case "off":
		env = append(env, "GOWORK=off")
	case "root":
		env = append(env, "GOWORK="+filepath.Join(root, "go.work"))
	case "worker":
		work, err := workerWorkspace(root, scratch, releaseGo)
		if err != nil {
			return "", err
		}
		env = append(env, "GOWORK="+work)
	default:
		return "", fmt.Errorf("%s: unknown workspace %q", r.Name, strings.TrimSpace(work))
	}
	if r.Name != "listener" {
		return ownerCommand(root, env, program, args...)
	}
	// The listener owner leaves cgo unset. Cover both native/cross defaults without
	// making the comparator host's C compiler decide which dependencies are compared.
	var out strings.Builder
	for _, cgo := range []string{"0", "1"} {
		listed, err := ownerCommand(root, append(env, "CGO_ENABLED="+cgo), program, args...)
		if err != nil {
			return "", err
		}
		out.WriteString(listed)
		out.WriteByte('\n')
	}
	return out.String(), nil
}

// workerWorkspace executes the image's own transformation on scratch copies, then relocates
// every surviving use path. It keeps replaces and the sum file from the actual workspace.
func workerWorkspace(root, scratch, releaseGo string) (string, error) {
	dir := filepath.Join(scratch, "worker")
	work := filepath.Join(dir, "go.work")
	if _, err := os.Stat(work); err == nil {
		return work, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, name := range []string{"go.work", "go.work.sum"} {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
			return "", err
		}
	}
	env := cleanEnvironment()
	if _, err := ownerCommand(root, env, releaseGo, "workspace-edit", work); err != nil {
		return "", err
	}
	cmd := exec.Command("go", "work", "edit", "-json", work)
	cmd.Dir, cmd.Env = root, env
	raw, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go work edit -json %s: %w", work, err)
	}
	var parsed struct {
		Use []struct{ DiskPath string }
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	args := []string{"work", "edit"}
	for _, use := range parsed.Use {
		if filepath.IsAbs(use.DiskPath) {
			continue
		}
		args = append(args, "-dropuse="+use.DiskPath, "-use="+filepath.Join(root, filepath.FromSlash(use.DiskPath)))
	}
	args = append(args, work)
	cmd = exec.Command("go", args...)
	cmd.Dir, cmd.Env = root, env
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go work edit %s: %w: %s", work, err, out)
	}
	return work, nil
}
