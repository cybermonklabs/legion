package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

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
	defer os.RemoveAll(staging)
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
