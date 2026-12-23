package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

const npmProject = "tools/quality/npm"

const npmInstalledMarker = ".quality-installed"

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

const prepareJSGenerator = "packages/contracts/scripts/gen-api.ts"

const prepareJSGeneratedAPI = "packages/contracts/src/dispatch-api.generated.ts"

type prepareJSRoot struct {
	mu   sync.Mutex
	done bool
	err  error
}

var (
	prepareJSMu    sync.Mutex
	prepareJSRoots = map[string]*prepareJSRoot{}
)

func jsPackageAt(root string) bool {
	_, err := os.Stat(filepath.Join(root, "package.json"))
	return err == nil
}

// PrepareJS readies the JavaScript tree at root for the tools that read it whole (tsc,
// dependency-cruiser and Knip), once per root for the life of the process: `bun install
// --frozen-lockfile --ignore-scripts`, which runs no dependency's install script and no root
// postinstall; then, where packages/contracts/package.json exists, `bun
// packages/contracts/scripts/gen-api.ts` where the tree holds that generator, the check that
// packages/contracts/src/dispatch-api.generated.ts exists, and `bun run --cwd packages/contracts
// build`. A failed step is *run.Unreadable, a failed render among them even where an earlier
// render's file is still there. Every later call for the root returns the first call's answer, but a
// call that its context ended is run again by the next caller.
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
	out, err = command(ctx, root, nil, "bun", "run", "--cwd", "packages/contracts", "build")
	if err != nil {
		return err
	}
	if out.Exit != 0 {
		return &run.Unreadable{Reason: fmt.Sprintf("bun run --cwd packages/contracts build exited %d in %s: %s", out.Exit, root, lastLines(out.Stderr, 20))}
	}
	return nil
}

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
