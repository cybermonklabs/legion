package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// npmProject is the directory of the standalone Bun project that pins the report's npm tools.
const npmProject = "tools/quality/npm"

// npmInstalledMarker is the file NpmTools writes once an install finished; a directory without it
// is an install that did not finish, and is made again.
const npmInstalledMarker = ".quality-installed"

// npmToolsDir is the cache directory of one lockfile's install: a change of the lockfile is a new
// directory, so an install is never reused across versions.
func npmToolsDir(cache string, lock []byte) string {
	sum := sha256.Sum256(lock)
	return filepath.Join(cache, "npm-"+hex.EncodeToString(sum[:]))
}

// NpmTools installs the head's tools/quality/npm project (its package.json and bun.lock) with
// `bun install --frozen-lockfile` into a directory of env.Cache keyed by the lockfile, once, and
// returns that directory. Both sides run these tools: the head's versions, whatever the base pins.
func NpmTools(ctx context.Context, env run.Env) (string, error) {
	manifest, err := os.ReadFile(filepath.Join(env.HeadRoot, filepath.FromSlash(npmProject), "package.json"))
	if err != nil {
		return "", &run.Unreadable{Reason: fmt.Sprintf("the npm tools' manifest: %v", err)}
	}
	lock, err := os.ReadFile(filepath.Join(env.HeadRoot, filepath.FromSlash(npmProject), "bun.lock"))
	if err != nil {
		return "", &run.Unreadable{Reason: fmt.Sprintf("the npm tools' lockfile: %v", err)}
	}
	dir := npmToolsDir(env.Cache, lock)
	if _, err := os.Stat(filepath.Join(dir, npmInstalledMarker)); err == nil {
		return dir, nil
	}
	if err := os.MkdirAll(env.Cache, 0o755); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(env.Cache, "npm-install-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := os.RemoveAll(staging); err != nil {
			log.Printf("quality: remove npm staging directory %s: %v", staging, err)
		}
	}()
	if err := os.WriteFile(filepath.Join(staging, "package.json"), manifest, 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(staging, "bun.lock"), lock, 0o644); err != nil {
		return "", err
	}
	out, err := command(ctx, staging, nil, "bun", "install", "--frozen-lockfile")
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("bun install --frozen-lockfile of the npm tools exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	if err := os.WriteFile(filepath.Join(staging, npmInstalledMarker), nil, 0o644); err != nil {
		return "", err
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.Rename(staging, dir); err != nil {
		return "", err
	}
	return dir, nil
}

// An older tree renders prepareJSGeneratedAPI with prepareJSGenerator, when present; a tree from
// before that generator commits the file instead. A root manifest with the `contracts` script
// prepares its generated files through the contracts build, which must leave prepareJSStamp.
const (
	prepareJSGenerator    = "packages/contracts/scripts/gen-api.ts"
	prepareJSGeneratedAPI = "packages/contracts/src/dispatch-api.generated.ts"
	prepareJSStamp        = "packages/contracts/generated/stamp.json"
)

// rootHasContractsScript reports whether the package.json at root names a `contracts` script.
func rootHasContractsScript(root string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return false, err
	}
	var manifest struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return false, &run.Unreadable{Reason: fmt.Sprintf("the package.json in %s is not JSON: %v", root, err)}
	}
	_, ok := manifest.Scripts["contracts"]
	return ok, nil
}

// prepareJSRoot is the state of one root's preparation: done once its answer is known.
type prepareJSRoot struct {
	mu   sync.Mutex
	done bool
	err  error
}

var (
	prepareJSMu    sync.Mutex
	prepareJSRoots = map[string]*prepareJSRoot{}
)

// jsPackageAt reports whether root holds a package.json: a side without one, such as the empty
// tree, has no JavaScript project to install or read.
func jsPackageAt(root string) bool {
	_, err := os.Stat(filepath.Join(root, "package.json"))
	return err == nil
}

// PrepareJS readies the JavaScript tree at root for the tools that read it whole (tsc,
// dependency-cruiser and Knip), once per root for the life of the process: `bun install
// --frozen-lockfile --ignore-scripts`, which runs no lifecycle script. Where
// packages/contracts/package.json exists, an older tree runs its own gen-api.ts if present and
// must hold prepareJSGeneratedAPI. The contracts build then runs; in a tree whose root manifest
// names `contracts`, it runs that command and must leave prepareJSStamp.
// A failed step is *run.Unreadable, even where an earlier render's output remains.
// Every later call for the root returns the first call's answer, but a call that its context
// ended is run again by the next caller.
func PrepareJS(ctx context.Context, root string) error {
	prepareJSMu.Lock()
	state, ok := prepareJSRoots[root]
	if !ok {
		state = &prepareJSRoot{}
		prepareJSRoots[root] = state
	}
	prepareJSMu.Unlock()

	state.mu.Lock()
	defer state.mu.Unlock()
	if state.done {
		return state.err
	}
	err := prepareJSRun(ctx, root)
	if ctx.Err() == nil {
		state.done, state.err = true, err
	}
	return err
}

func prepareJSRun(ctx context.Context, root string) error {
	out, err := command(ctx, root, nil, "bun", "install", "--frozen-lockfile", "--ignore-scripts")
	if err != nil {
		return err
	}
	if out.Exit != 0 {
		return &run.Unreadable{Reason: fmt.Sprintf("bun install --frozen-lockfile --ignore-scripts exited %d in %s: %s", out.Exit, root, lastLines(out.Stderr, 20))}
	}
	if _, err := os.Stat(filepath.Join(root, "packages", "contracts", "package.json")); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	contracts, err := rootHasContractsScript(root)
	if err != nil {
		return err
	}
	if !contracts {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(prepareJSGenerator))); err == nil {
			out, err = command(ctx, root, nil, "bun", prepareJSGenerator)
			if err != nil {
				return err
			}
			if out.Exit != 0 {
				return &run.Unreadable{Reason: fmt.Sprintf("bun %s exited %d in %s: %s", prepareJSGenerator, out.Exit, root, lastLines(out.Stderr, 20))}
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(prepareJSGeneratedAPI))); err != nil {
			return &run.Unreadable{Reason: fmt.Sprintf("%s is missing in %s: %s renders it, and a tree without that generator commits it", prepareJSGeneratedAPI, root, prepareJSGenerator)}
		}
	}
	out, err = command(ctx, root, nil, "bun", "run", "--cwd", "packages/contracts", "build")
	if err != nil {
		return err
	}
	if out.Exit != 0 {
		return &run.Unreadable{Reason: fmt.Sprintf("bun run --cwd packages/contracts build exited %d in %s: %s", out.Exit, root, lastLines(out.Stderr, 20))}
	}
	if contracts {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(prepareJSStamp))); err != nil {
			return &run.Unreadable{Reason: fmt.Sprintf("%s is missing after bun run --cwd packages/contracts build in %s", prepareJSStamp, root)}
		}
	}
	return nil
}

// prepareJSToolVersion is what `bun <script> --version` prints in dir, trimmed: the version of a
// tool installed from npm, which its row must hold at its pin.
func prepareJSToolVersion(ctx context.Context, dir, script string) (string, error) {
	out, err := command(ctx, dir, nil, "bun", script, "--version")
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", &run.Unreadable{Reason: fmt.Sprintf("bun %s --version exited %d: %s", script, out.Exit, lastLines(out.Stderr, 20))}
	}
	return strings.TrimSpace(string(out.Stdout)), nil
}

// npmWholeTree readies an npm tool that reads side's whole tree (dependency-cruiser, Knip): it
// prepares the side's tree (PrepareJS), installs the npm tools (NpmTools), and reads the version
// of script, a path under their node_modules. It returns the arguments of `bun` that run the tool
// with the configuration file config read from the base, for the caller to add the tool's own
// arguments to. A side with no package.json, such as an empty base, has no project to read: ok is
// false, and nothing is installed.
func npmWholeTree(ctx context.Context, env run.Env, side run.Side, script, config string) (args []string, version string, ok bool, err error) {
	if !jsPackageAt(side.Root) {
		return nil, "", false, nil
	}
	if err := PrepareJS(ctx, side.Root); err != nil {
		return nil, "", false, err
	}
	npm, err := NpmTools(ctx, env)
	if err != nil {
		return nil, "", false, err
	}
	bin := filepath.Join(npm, "node_modules", filepath.FromSlash(script))
	if version, err = prepareJSToolVersion(ctx, side.Root, bin); err != nil {
		return nil, "", false, err
	}
	configPath, err := env.Config(config)
	if err != nil {
		return nil, "", false, err
	}
	return []string{bin, "--config", configPath}, version, true, nil
}
