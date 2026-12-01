package prepush

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// Tools is the pinned fetcher the local actions install from; fetch.Cache is one.
type Tools interface {
	Go(ctx context.Context, version string) (fetch.Tool, error)
	Bun(ctx context.Context, version string, ciTools []byte) (fetch.Tool, error)
	Node(ctx context.Context, version, sha256X64 string) (fetch.Tool, error)
}

// Artifacts is one run's artifact store: what an upload-artifact step of one job keeps for a
// download-artifact step of a later one, as the run's own artifacts are on GitHub.
type Artifacts struct {
	Dir string
	mu  sync.Mutex
}

// LocalActions is the command's implementation of each remote action a prepare step may name:
// the setup of the exact Go, Bun and Node each job's step reads from the files CI reads it from,
// and the run's artifact store. Each returns what the action would leave the job: the PATH it
// adds, the variables it exports and the outputs it sets.
func LocalActions(tools Tools, workspace string, artifacts *Artifacts) map[string]run.LocalAction {
	return map[string]run.LocalAction{
		"actions/setup-go":          setupGo(tools),
		"oven-sh/setup-bun":         setupBun(tools),
		"actions/setup-node":        setupNode(tools),
		"actions/upload-artifact":   artifacts.upload,
		"actions/download-artifact": artifacts.download,
	}
}

// inWorkspace is a step's path input read as the runner reads it: against the workspace when
// relative.
func inWorkspace(call run.ActionCall, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(call.Workspace, p)
}

var exactGo = regexp.MustCompile(`^1\.\d+\.\d+$|^1\.\d+(rc|beta)\d+$`)

// setupGo is actions/setup-go: the exact release go-version names, or the go.mod that
// go-version-file names reads, first on PATH with GOPATH/bin after it, and GOTOOLCHAIN=local as
// setup-go exports it (src/main.ts at the pinned commit), so no go command switches toolchain.
func setupGo(tools Tools) run.LocalAction {
	return func(ctx context.Context, call run.ActionCall) (run.ActionEffect, error) {
		version := strings.TrimPrefix(call.With["go-version"], "go")
		if file := call.With["go-version-file"]; file != "" && version == "" {
			raw, err := os.ReadFile(inWorkspace(call, file))
			if err != nil {
				return run.ActionEffect{Incomplete: "setup-go cannot read its go-version-file: " + err.Error()}, nil
			}
			if version, err = fetch.GoVersionFromMod(raw); err != nil {
				return run.ActionEffect{Incomplete: "setup-go: " + err.Error()}, nil
			}
		}
		if !exactGo.MatchString(version) {
			return run.ActionEffect{Incomplete: fmt.Sprintf("setup-go names Go %q, which is no exact release: CI would take the newest that matches, and this command takes no Go but the exact one", version)}, nil
		}
		tool, err := tools.Go(ctx, version)
		if err != nil {
			return run.ActionEffect{Incomplete: "the exact Go " + version + " could not be installed: " + err.Error()}, nil
		}
		gopath := filepath.Join(call.Home, "go", "bin")
		if err := os.MkdirAll(gopath, 0o755); err != nil {
			return run.ActionEffect{}, err
		}
		env := map[string]string{"GOTOOLCHAIN": "local"}
		for _, kv := range tool.Env {
			if k, v, ok := strings.Cut(kv, "="); ok {
				env[k] = v
			}
		}
		return run.ActionEffect{
			Outputs: map[string]string{"go-version": version},
			Path:    []string{tool.Bin, gopath},
			Env:     env,
			Tools:   map[string]string{"go": version},
		}, nil
	}
}

// setupBun is oven-sh/setup-bun: the Bun .bun-version (or bun-version-file) names, verified
// against .github/ci-tools.yaml's row for this machine, linked as ~/.bun/bin/bun and bunx, where
// the action installs it and the setup-bun composite's later steps read it, and that directory
// on PATH.
func setupBun(tools Tools) run.LocalAction {
	return func(ctx context.Context, call run.ActionCall) (run.ActionEffect, error) {
		version := strings.TrimPrefix(call.With["bun-version"], "v")
		if file := call.With["bun-version-file"]; file != "" && version == "" {
			raw, err := os.ReadFile(inWorkspace(call, file))
			if err != nil {
				return run.ActionEffect{Incomplete: "setup-bun cannot read its bun-version-file: " + err.Error()}, nil
			}
			version = strings.TrimSpace(string(raw))
		}
		ciTools, err := os.ReadFile(filepath.Join(call.Workspace, ".github", "ci-tools.yaml"))
		if err != nil {
			return run.ActionEffect{Incomplete: "setup-bun cannot read .github/ci-tools.yaml, which pins Bun's digest: " + err.Error()}, nil
		}
		tool, err := tools.Bun(ctx, version, ciTools)
		if err != nil {
			return run.ActionEffect{Incomplete: "the exact Bun " + version + " could not be installed: " + err.Error()}, nil
		}
		bin := filepath.Join(call.Home, ".bun", "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			return run.ActionEffect{}, err
		}
		for _, name := range []string{"bun", "bunx"} {
			link := filepath.Join(bin, name)
			if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
				return run.ActionEffect{}, err
			}
			if err := os.Symlink(filepath.Join(tool.Bin, "bun"), link); err != nil {
				return run.ActionEffect{}, err
			}
		}
		return run.ActionEffect{
			Outputs: map[string]string{"bun-version": version, "bun-path": filepath.Join(bin, "bun"), "cache-hit": "false"},
			Path:    []string{bin},
			Tools:   map[string]string{"bun": version},
		}, nil
	}
}

// setupNode is actions/setup-node with the one Node this repository pins, the worker image's
// (packages/daemon/docker/worker.Dockerfile's NODE_VERSION and NODE_SHA256): a node-version that
// names its major, its minor or itself is that Node; any other is refused. CI resolves a major
// to the newest release of it, which the result records beside the pinned one.
func setupNode(tools Tools) run.LocalAction {
	return func(ctx context.Context, call run.ActionCall) (run.ActionEffect, error) {
		version, digest, err := workerNode(call.Workspace)
		if err != nil {
			return run.ActionEffect{Incomplete: "setup-node: " + err.Error()}, nil
		}
		spec := strings.TrimPrefix(call.With["node-version"], "v")
		if spec != version && !strings.HasPrefix(version, spec+".") {
			return run.ActionEffect{Incomplete: fmt.Sprintf("setup-node names Node %q, and the one this repository pins is %s", spec, version)}, nil
		}
		tool, err := tools.Node(ctx, version, digest)
		if err != nil {
			return run.ActionEffect{Incomplete: "the pinned Node " + version + " could not be installed: " + err.Error()}, nil
		}
		return run.ActionEffect{
			Outputs: map[string]string{"node-version": "v" + version},
			Path:    []string{tool.Bin},
			Tools:   map[string]string{"node": version, "node (setup-node asked)": spec},
		}, nil
	}
}

// upload is actions/upload-artifact: each file the path lines name, kept under the artifact's
// name relative to the deepest directory holding them all, as the action roots them.
func (a *Artifacts) upload(_ context.Context, call run.ActionCall) (run.ActionEffect, error) {
	if a == nil {
		return run.ActionEffect{Incomplete: "this run keeps no artifacts"}, nil
	}
	name := call.With["name"]
	if name == "" {
		name = "artifact"
	}
	var files []string
	for _, line := range strings.Split(call.With["path"], "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "!") {
			return run.ActionEffect{Incomplete: "upload-artifact's exclusion " + line + " is not read by this command"}, nil
		}
		matches, err := filepath.Glob(inWorkspace(call, line))
		if err != nil {
			return run.ActionEffect{Incomplete: err.Error()}, nil
		}
		for _, m := range matches {
			err := filepath.WalkDir(m, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					files = append(files, p)
				}
				return err
			})
			if err != nil {
				return run.ActionEffect{Incomplete: err.Error()}, nil
			}
		}
	}
	if len(files) == 0 {
		switch call.With["if-no-files-found"] {
		case "error":
			return run.ActionEffect{Failed: "upload-artifact found no file at " + call.With["path"]}, nil
		default:
			return run.ActionEffect{}, nil
		}
	}
	root := filepath.Dir(files[0])
	for _, f := range files[1:] {
		for !strings.HasPrefix(f, root+string(filepath.Separator)) {
			root = filepath.Dir(root)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	dest := filepath.Join(a.Dir, name)
	if _, err := os.Stat(dest); err == nil {
		return run.ActionEffect{Failed: "an artifact named " + name + " was already uploaded by this run"}, nil
	}
	for _, f := range files {
		rel, err := filepath.Rel(root, f)
		if err != nil {
			return run.ActionEffect{}, err
		}
		if err := copyFile(f, filepath.Join(dest, rel)); err != nil {
			return run.ActionEffect{}, err
		}
	}
	return run.ActionEffect{Outputs: map[string]string{"artifact-id": name}}, nil
}

// download is actions/download-artifact: the named artifact's files under path.
func (a *Artifacts) download(_ context.Context, call run.ActionCall) (run.ActionEffect, error) {
	if a == nil {
		return run.ActionEffect{Incomplete: "this run keeps no artifacts"}, nil
	}
	name := call.With["name"]
	if name == "" {
		return run.ActionEffect{Incomplete: "download-artifact names no artifact, and this command downloads one by name"}, nil
	}
	dest := call.Workspace
	if p := call.With["path"]; p != "" {
		dest = inWorkspace(call, p)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	src := filepath.Join(a.Dir, name)
	if _, err := os.Stat(src); err != nil {
		return run.ActionEffect{Failed: "no job of this run uploaded an artifact named " + name}, nil
	}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		return copyFile(p, filepath.Join(dest, rel))
	})
	if err != nil {
		return run.ActionEffect{}, err
	}
	return run.ActionEffect{Outputs: map[string]string{"download-path": dest}}, nil
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, info.Mode().Perm())
}

// workerDockerfile is the worker image's Dockerfile under tree, which pins the runner image's
// Node and yq.
func workerDockerfile(tree string) ([]byte, error) {
	dockerfile, err := os.ReadFile(filepath.Join(tree, "packages", "daemon", "docker", "worker.Dockerfile"))
	if err != nil {
		return nil, fmt.Errorf("the worker image's tool pins cannot be read: %w", err)
	}
	return dockerfile, nil
}

// workerNode is the Node release and tarball digest the worker image pins under tree.
func workerNode(tree string) (version, digest string, err error) {
	dockerfile, err := workerDockerfile(tree)
	if err != nil {
		return "", "", err
	}
	return fetch.NodePin(dockerfile)
}

// Checkout is actions/checkout into a path of its own, as a pull_request_target workflow checks
// the target and the head out side by side: a clone of repo, the execution tree, that reads its
// objects, at the commit ref names (defaultRef, the event's github.sha, with none), into the
// path under the workspace. A checkout into the workspace itself is the run's tree already and
// never reaches this action.
func Checkout(repo, defaultRef string) run.LocalAction {
	return func(ctx context.Context, call run.ActionCall) (run.ActionEffect, error) {
		path := call.With["path"]
		if path == "" {
			return run.ActionEffect{Incomplete: "actions/checkout names no path, and only a checkout into a path of its own is made here"}, nil
		}
		dest := inWorkspace(call, path)
		if rel, err := filepath.Rel(call.Workspace, dest); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return run.ActionEffect{Failed: fmt.Sprintf("actions/checkout's path %s is not under the workspace", path)}, nil
		}
		ref := call.With["ref"]
		if ref == "" {
			ref = defaultRef
		}
		commit, err := gitx.Run(ctx, repo, nil, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
		if err != nil {
			return run.ActionEffect{Failed: fmt.Sprintf("actions/checkout: %s is no commit of the execution tree: %v", ref, err)}, nil
		}
		return run.ActionEffect{}, checkoutInto(ctx, repo, strings.TrimSpace(string(commit)), dest)
	}
}

// checkoutInto makes dest a clone of repo that reads its objects, checked out at commit.
func checkoutInto(ctx context.Context, repo, commit, dest string) error {
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if _, err := gitx.Run(ctx, filepath.Dir(dest), nil, "clone", "-q", "--shared", "--no-checkout", repo, dest); err != nil {
		return err
	}
	_, err := gitx.Run(ctx, dest, nil, "checkout", "-q", "--detach", commit)
	return err
}
