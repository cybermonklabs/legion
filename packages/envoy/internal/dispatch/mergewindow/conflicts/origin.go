package conflicts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ReadOnlyOrigin serves a captured bare, regular or worktree clone through a
// temporary bare repository with alternates into the source's common object store.
// It never configures or fetches into the source.
type ReadOnlyOrigin struct {
	root string
	url  string
}

// URL is the private file:// server root expected by NewHandler and NewBatch.
func (o *ReadOnlyOrigin) URL() string { return o.url }

// Close removes only the directory OpenReadOnlyOrigin created. All workers using
// the origin must have stopped requests and finished maintenance first.
func (o *ReadOnlyOrigin) Close() error {
	if o == nil || o.root == "" {
		return nil
	}
	return os.RemoveAll(o.root)
}

// OpenReadOnlyOrigin moves no source refs or objects. It creates a fresh child of
// scratchParent (the system temporary directory when empty), never uses the source
// as worker scratch, and refuses scratch inside the source or its common store.
func OpenReadOnlyOrigin(ctx context.Context, gitPath, repo, scratchParent string) (*ReadOnlyOrigin, error) {
	if err := CheckRepo(repo); err != nil {
		return nil, fmt.Errorf("invalid repo for origin: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	absGit, err := filepath.Abs(gitPath)
	if err != nil {
		return nil, fmt.Errorf("resolve captured clone path: %w", err)
	}
	info, err := os.Stat(absGit)
	if err != nil {
		return nil, errors.New("captured clone path does not exist or is unreadable")
	}
	if !info.IsDir() {
		return nil, errors.New("captured clone path must be a directory")
	}
	absGit, err = filepath.EvalSymlinks(absGit)
	if err != nil {
		return nil, fmt.Errorf("resolve captured clone path: %w", err)
	}
	// Resolve the common store before creating scratch, including for worktrees.
	commonOut, err := runIsolatedGit(ctx, absGit, os.DevNull, "rev-parse", "--git-common-dir")
	if err != nil {
		return nil, errors.Join(errors.New("resolve captured clone common directory: git rev-parse failed"), ctx.Err())
	}
	commonDir := strings.TrimSpace(string(commonOut))
	if commonDir == "" {
		return nil, errors.New("resolve captured clone common directory: empty result")
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(absGit, commonDir)
	}
	commonDir, err = filepath.EvalSymlinks(commonDir)
	if err != nil {
		return nil, errors.New("resolved captured clone objects directory does not exist")
	}
	objectsDir := filepath.Join(commonDir, "objects")
	if resolved, err := filepath.EvalSymlinks(objectsDir); err == nil {
		objectsDir = resolved
	}
	objInfo, err := os.Stat(objectsDir)
	if err != nil || !objInfo.IsDir() {
		return nil, errors.New("resolved captured clone objects directory does not exist")
	}
	if scratchParent == "" {
		scratchParent = os.TempDir()
	}
	parent, err := filepath.Abs(scratchParent)
	if err != nil {
		return nil, fmt.Errorf("resolve temporary origin dir: %w", err)
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, fmt.Errorf("resolve temporary origin dir: %w", err)
	}
	sources := []string{absGit, commonDir, objectsDir}
	if filepath.Base(commonDir) == ".git" {
		sources = append(sources, filepath.Dir(commonDir))
	}
	for _, source := range sources {
		rel, err := filepath.Rel(source, parent)
		if err != nil || rel == "." || filepath.IsLocal(rel) {
			return nil, errors.New("temporary origin directory must be outside the captured clone")
		}
	}
	root, err := os.MkdirTemp(parent, "mwr-origin-*")
	if err != nil {
		return nil, fmt.Errorf("create temporary origin dir: %w", err)
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(root)
		}
	}()
	homeDir := filepath.Join(root, "home")
	serverDir := filepath.Join(root, "server")
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create temporary git home: %w", err)
	}
	owner, name, _ := strings.Cut(repo, "/")
	bareDir := filepath.Join(serverDir, owner, name+".git")
	if err := os.MkdirAll(filepath.Dir(bareDir), 0o700); err != nil {
		return nil, fmt.Errorf("create temporary origin repo dir: %w", err)
	}
	if _, err := runIsolatedGit(ctx, serverDir, homeDir, "init", "--quiet", "--bare", bareDir); err != nil {
		return nil, errors.Join(errors.New("initialize temporary bare origin: git init failed"), ctx.Err())
	}
	if _, err := runIsolatedGit(ctx, bareDir, homeDir, "config", "uploadpack.allowFilter", "true"); err != nil {
		return nil, errors.Join(errors.New("configure temporary bare origin allowFilter: git config failed"), ctx.Err())
	}
	if _, err := runIsolatedGit(ctx, bareDir, homeDir, "config", "uploadpack.allowAnySHA1InWant", "true"); err != nil {
		return nil, errors.Join(errors.New("configure temporary bare origin allowAnySHA1InWant: git config failed"), ctx.Err())
	}
	infoDir := filepath.Join(bareDir, "objects", "info")
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		return nil, fmt.Errorf("create temporary origin alternates dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(infoDir, "alternates"), []byte(objectsDir+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("write temporary origin alternates: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleanupOnErr = false
	return &ReadOnlyOrigin{root: root, url: (&url.URL{Scheme: "file", Path: serverDir}).String()}, nil
}

func runIsolatedGit(ctx context.Context, dir, homeDir string, args ...string) ([]byte, error) {
	fullArgs := append([]string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "core.attributesFile=/dev/null",
		"-c", "safe.directory=*",
		"-c", "protocol.allow=never",
		"-c", "protocol.file.allow=always",
	}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + homeDir,
		"XDG_CONFIG_HOME=" + homeDir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ATTR_NOSYSTEM=1",
		"LC_ALL=C",
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}
