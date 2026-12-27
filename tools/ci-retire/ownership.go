package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	infoCommandWait     = 10 * time.Second
	worktreeCommandWait = 10 * time.Second
	sessionWait         = 5 * time.Second
)

var expungeCommandWait = 10 * time.Second

type identity struct {
	Path   string
	Device uint64
	Inode  uint64
	Mode   uint32
}

func within(root, path string) bool {
	return root != "" && path != "" && (path == root || strings.HasPrefix(path, root+string(filepath.Separator)))
}

func overlaps(a, b string) bool { return within(a, b) || within(b, a) }

func noSymlinkAncestors(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("not an exact absolute path: %q", path)
	}
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("owned path has a symlink ancestor: %s", current)
		}
		if current == "/" {
			return nil
		}
	}
}

func recordPaths(targets ...string) ([]identity, error) {
	seen := make(map[string]bool)
	var records []identity
	for _, path := range targets {
		for current := path; ; current = filepath.Dir(current) {
			if !seen[current] {
				seen[current] = true
				id, err := recordIdentity(current)
				if err != nil {
					return nil, err
				}
				records = append(records, id)
			}
			if current == "/" {
				break
			}
		}
	}
	return records, nil
}

func appendUniqueIdentities(existing, added []identity) []identity {
	seen := make(map[string]bool, len(existing))
	for _, record := range existing {
		seen[record.Path] = true
	}
	for _, record := range added {
		if !seen[record.Path] {
			seen[record.Path] = true
			existing = append(existing, record)
		}
	}
	return existing
}

func verifyIdentities(records []identity) error {
	for _, expected := range records {
		actual, err := recordIdentity(expected.Path)
		if err != nil {
			return err
		}
		if actual != expected {
			return fmt.Errorf("owned identity changed: %s", expected.Path)
		}
	}
	return nil
}

func protectedPath(path string, owned ...string) (paths, string, error) {
	if !filepath.IsAbs(path) {
		return nil, "", fmt.Errorf("protected path is not absolute: %q", path)
	}
	fences := paths{filepath.Clean(path)}
	current := "/"
	pending := strings.Split(path, "/")
	links := 0
	missing := false
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if missing {
				return nil, "", fmt.Errorf("cannot resolve .. after missing protected component: %s", path)
			}
			for _, root := range owned {
				if within(root, current) {
					return nil, "", fmt.Errorf("protected traversal %s requires owned directory %s", path, current)
				}
			}
			current = filepath.Dir(current)
			continue
		}
		next := current
		if next != "/" {
			next += "/"
		}
		next += part
		info, err := os.Lstat(next)
		if os.IsNotExist(err) {
			missing = true
			current = next
			continue
		}
		if err != nil {
			return nil, "", err
		}
		if missing {
			return nil, "", fmt.Errorf("uncertain protected ancestor: %s", next)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 40 {
				return nil, "", errors.New("protected symlink resolution exceeded bound")
			}
			fences = append(fences, next)
			target, err := os.Readlink(next)
			if err != nil {
				return nil, "", err
			}
			if filepath.IsAbs(target) {
				current = "/"
			}
			pending = append(strings.Split(target, "/"), pending...)
			continue
		}
		if len(pending) > 0 && !info.IsDir() {
			return nil, "", fmt.Errorf("protected ancestor is not a directory: %s", next)
		}
		current = next
	}
	fences = append(fences, current)
	return fences, current, nil
}

func resolveExisting(path string) (string, error) {
	_, resolved, err := protectedPath(path)
	return resolved, err
}
func (s *lifetime) initialize() error {
	roots, err := recordPaths(s.Repository, s.Scratch)
	if err != nil {
		return err
	}
	s.Roots = roots
	for _, name := range []string{"GOROOT", "GOCACHE", "GOMODCACHE", "GOPATH", "LEGION_BASE_SNAPSHOTS", "BEP_DIR", "GITHUB_ENV"} {
		if path := os.Getenv(name); path != "" {
			s.Protected = append(s.Protected, path)
		}
	}
	if directory := os.Getenv("GITHUB_WORKSPACE"); directory != "" {
		s.Protected = append(s.Protected, directory)
		if directory != s.Repository {
			common, err := gitOutput(directory, true, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil {
				return err
			}
			if err := s.protectObjects(filepath.Join(common, "objects"), make(map[string]bool)); err != nil {
				return err
			}
		}
	}
	objects, err := gitOutput(s.Repository, true, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if err := s.protectObjects(filepath.Join(objects, "objects"), make(map[string]bool)); err != nil {
		return err
	}
	original := append(paths(nil), s.Protected...)
	for _, path := range original {
		fences, _, err := protectedPath(path)
		if err != nil {
			return fmt.Errorf("resolve protected path %s: %w", path, err)
		}
		s.Protected = append(s.Protected, fences...)
	}
	if err := s.checkProtection(); err != nil {
		return err
	}
	if s.Kind == "inventory" {
		return s.registerSource()
	}
	if _, err := os.Lstat(s.Workspace); err == nil {
		return s.registerSource()
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *lifetime) protectObjects(path string, seen map[string]bool) error {
	resolved, err := resolveExisting(path)
	if err != nil {
		return err
	}
	s.Protected = append(s.Protected, path, resolved)
	if seen[resolved] {
		return nil
	}
	if len(seen) >= 128 {
		return errors.New("Git object alternates exceed ownership bound")
	}
	seen[resolved] = true
	data, err := os.ReadFile(filepath.Join(resolved, "info", "alternates"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, alternate := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if alternate == "" {
			continue
		}
		if !filepath.IsAbs(alternate) {
			alternate = resolved + "/" + alternate
		}
		if err := s.protectObjects(alternate, seen); err != nil {
			return err
		}
	}
	return nil
}

func (s *lifetime) checkProtection() error {
	owned := []string{s.Scratch, s.Workspace}
	if s.Output != "" {
		owned = append(owned, s.Output)
	}
	for _, root := range owned {
		if err := noSymlinkAncestors(root); err != nil {
			return err
		}
		for _, protected := range s.Protected {
			fences, _, err := protectedPath(protected, root)
			if err != nil {
				return err
			}
			for _, fence := range fences {
				if overlaps(root, fence) {
					return fmt.Errorf("owned root %s overlaps protected path %s", root, protected)
				}
			}
		}
	}
	return nil
}

func gitOutput(directory string, stopOnCancel bool, outcome *lifetimeResult, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = directory
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	status, settled := runOwned(cmd, infoCommandWait, stopOnCancel, outcome)
	if settled != nil {
		return "", settled
	}
	if status != 0 {
		return "", fmt.Errorf("git %q failed with status %d", args, status)
	}
	return strings.TrimSpace(out.String()), nil
}

func (s *lifetime) registerSource() error {
	if err := s.validateWorktree(true, nil); err != nil {
		return err
	}
	common, err := gitOutput(s.Workspace, true, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if err := s.protectObjects(filepath.Join(common, "objects"), make(map[string]bool)); err != nil {
		return err
	}
	gitdir, err := gitOutput(s.Workspace, true, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	records, err := recordPaths(s.Workspace, filepath.Join(s.Workspace, ".git"), gitdir, filepath.Join(gitdir, "HEAD"), filepath.Join(gitdir, "commondir"), filepath.Join(gitdir, "gitdir"))
	if err != nil {
		return err
	}
	s.Roots = appendUniqueIdentities(s.Roots, records)
	return s.checkProtection()
}

func (s *lifetime) validateWorktree(stopOnCancel bool, outcome *lifetimeResult) error {
	return s.validateWorktreeWith(func(directory string, args ...string) (string, error) {
		return gitOutput(directory, stopOnCancel, outcome, args...)
	})
}

func (s *lifetime) validateWorktreeWith(gitOutput func(string, ...string) (string, error)) error {
	if err := noSymlinkAncestors(s.Workspace); err != nil {
		return err
	}
	listing, err := gitOutput(s.Repository, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	found := false
	for _, block := range strings.Split(listing, "\x00\x00") {
		fields := strings.Split(block, "\x00")
		if len(fields) == 0 || fields[0] != "worktree "+s.Workspace {
			continue
		}
		found = true
		matched := false
		for _, field := range fields[1:] {
			if field == "HEAD "+s.Head {
				matched = true
			}
			if field == "locked" || strings.HasPrefix(field, "locked ") || field == "prunable" || strings.HasPrefix(field, "prunable ") {
				return errors.New("registered worktree is locked or prunable")
			}
		}
		if !matched {
			return errors.New("registered worktree HEAD differs from expected commit")
		}
	}
	if !found {
		return fmt.Errorf("expected registered worktree is missing: %s", s.Workspace)
	}
	head, err := gitOutput(s.Workspace, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head != s.Head {
		return errors.New("source HEAD differs from expected commit")
	}
	common, err := gitOutput(s.Workspace, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	repoCommon, err := gitOutput(s.Repository, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if common != repoCommon {
		return errors.New("source is registered to a different repository")
	}
	return nil
}

func (s *lifetime) captureInventory() error {
	if err := verifyIdentities(s.Roots); err != nil {
		return err
	}
	if err := s.validateWorktree(true, nil); err != nil {
		return err
	}
	args := append(append([]string(nil), s.Startup...), "info", "workspace", "output_base", "execution_root")
	cmd := exec.Command(s.Bazel, args...)
	cmd.Dir = s.Workspace
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	status, settled := runOwned(cmd, infoCommandWait, true, nil)
	if settled != nil {
		return settled
	}
	if status != 0 {
		return fmt.Errorf("original raw info failed with status %d", status)
	}
	values := make(map[string]string, 3)
	for _, row := range strings.Split(out.String(), "\n") {
		key, value, ok := strings.Cut(row, ": ")
		if !ok {
			continue
		}
		if key != "workspace" && key != "output_base" && key != "execution_root" {
			continue
		}
		if _, exists := values[key]; exists {
			return fmt.Errorf("duplicate raw info field %q", key)
		}
		values[key] = value
	}
	if values["workspace"] != s.Workspace {
		return errors.New("raw workspace differs from registered source")
	}
	s.Output, s.Execution = values["output_base"], values["execution_root"]
	return s.captureOutput(true)
}

func (s *lifetime) captureOutput(server bool) error {
	if err := s.checkProtection(); err != nil {
		return err
	}
	if err := s.validateOutput(false); err != nil {
		return err
	}
	targets := []string{s.Output, filepath.Join(s.Output, "DO_NOT_BUILD_HERE"), filepath.Join(s.Output, "execroot"), filepath.Join(s.Output, "execroot", "DO_NOT_BUILD_HERE")}
	if server {
		pidPath := filepath.Join(s.Output, "server", "server.pid.txt")
		if err := noSymlinkAncestors(pidPath); err != nil {
			return err
		}
		info, err := os.Lstat(pidPath)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("server pid file is not regular: %v", err)
		}
		data, err := os.ReadFile(pidPath)
		if err != nil {
			return err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 1 {
			return errors.New("invalid independently named Bazel server PID")
		}
		proc, err := readProcess(pid)
		if err != nil {
			return err
		}
		if proc.exited() {
			return errors.New("original Bazel server is not alive")
		}
		argv, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		if err != nil {
			return err
		}
		arguments := strings.Split(string(argv), "\x00")
		workspaceArg, outputArg := false, false
		for _, arg := range arguments {
			if arg == "--workspace_directory="+s.Workspace {
				workspaceArg = true
			}
			if arg == "--output_base="+s.Output {
				outputArg = true
			}
		}
		if !workspaceArg || !outputArg {
			return errors.New("live server argv does not name exact workspace and output base")
		}
		s.Server, s.ServerArgs = proc.processIdentity, string(argv)
		targets = append(targets, filepath.Join(s.Output, "server"), pidPath)
	}
	records, err := recordPaths(targets...)
	if err != nil {
		return err
	}
	s.Metadata = records
	return nil
}

func (s *lifetime) validateOutput(server bool) error {
	if s.Output == "" || s.Output == "/" || !filepath.IsAbs(s.Output) || filepath.Clean(s.Output) != s.Output {
		return errors.New("missing or invalid actual output base")
	}
	if overlaps(s.Output, s.Workspace) || (s.Kind == "inventory" && overlaps(s.Output, s.Scratch)) {
		return errors.New("raw output overlaps disposable source or scratch")
	}
	if err := noSymlinkAncestors(s.Output); err != nil {
		return err
	}
	if !within(filepath.Join(s.Output, "execroot"), s.Execution) || s.Execution == filepath.Join(s.Output, "execroot") {
		return errors.New("execution root escapes output base")
	}
	if err := noSymlinkAncestors(s.Execution); err != nil {
		return err
	}
	for _, marker := range []string{filepath.Join(s.Output, "DO_NOT_BUILD_HERE"), filepath.Join(s.Output, "execroot", "DO_NOT_BUILD_HERE")} {
		if err := noSymlinkAncestors(marker); err != nil {
			return err
		}
		info, err := os.Lstat(marker)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("ownership marker must be regular: %s: %v", marker, err)
		}
		data, err := os.ReadFile(marker)
		if err != nil {
			return err
		}
		if string(data) != s.Workspace {
			return fmt.Errorf("ownership marker does not name exact source: %s", marker)
		}
	}
	if info, err := os.Lstat(s.Execution); err == nil {
		if !info.IsDir() {
			return errors.New("materialized execution root is not a directory")
		}
		link := filepath.Join(s.Execution, "MODULE.bazel")
		info, err := os.Lstat(link)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return errors.New("materialized execution root has no source-facing MODULE.bazel link")
		}
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil {
			return err
		}
		expected, err := filepath.EvalSymlinks(filepath.Join(s.Workspace, "MODULE.bazel"))
		if err != nil {
			return err
		}
		if resolved != expected || !within(s.Workspace, resolved) {
			return errors.New("materialized execution root source link escapes source")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if server {
		current, err := readProcess(s.Server.PID)
		if err != nil {
			return err
		}
		if current.processIdentity != s.Server || current.exited() {
			return errors.New("recorded Bazel server identity changed or exited")
		}
		argv, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(s.Server.PID), "cmdline"))
		if err != nil || string(argv) != s.ServerArgs {
			return fmt.Errorf("recorded Bazel server argv changed: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(s.Output, "server", "server.pid.txt"))
		if err != nil || strings.TrimSpace(string(data)) != strconv.Itoa(s.Server.PID) {
			return fmt.Errorf("recorded server PID metadata changed: %v", err)
		}
	}
	return nil
}

func removeOwnedTree(root string) error {
	if err := noSymlinkAncestors(root); err != nil {
		return err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("owned root is not a directory: %s", root)
	}
	if err := makeOwnedDirsWritable(root); err != nil {
		return err
	}
	return os.RemoveAll(root)
}

func makeOwnedDirsWritable(root string) error {
	stack := []string{root}
	for len(stack) > 0 {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !within(root, dir) {
			return fmt.Errorf("traversal escaped owned root: %s", dir)
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		if info.Mode().Perm()&0700 != 0700 {
			if err := os.Chmod(dir, info.Mode().Perm()|0700); err != nil {
				return err
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
				continue
			}
			stack = append(stack, filepath.Join(dir, entry.Name()))
		}
	}
	return nil
}
