package manifest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// GoWorkspace is the repository-local module closure needed by a Go check.
// Directories are repository-relative; Go is the highest module/workspace version.
type GoWorkspace struct {
	Directories  []string
	Inputs       []string
	Go           string
	replacements []goReplacement // from the go.mod files of the closure
	workReplaces []goReplacement // from the root go.work, which Go applies over those
	modulePaths  map[string]string
	links        map[string]string
	left         map[string]bool // directories a ".." in link text goes up from
	root         string
	original     string             // the checkout a tree was copied from, whose absolute paths it relocates
	fill         func(string) error // copies a path of that checkout the tree lacks
	roots        []string
}

// modVersion is Go's JSON shape for a module path and version.
type modVersion struct{ Path, Version string }

type goReplacement struct {
	path, version string     // the module replaced; an empty version replaces every version
	directory     string     // the repository-local directory it is replaced by, if any
	module        modVersion // the module version it is replaced by, when not local
}

func (r goReplacement) key() string { return r.path + "\x00" + r.version }

// target names what the replacement resolves to, for conflict reports.
func (r goReplacement) target() string {
	if r.directory != "" {
		return r.directory
	}
	return r.module.Path + "@" + r.module.Version
}

func goJSON(ctx context.Context, dir string, args []string, value any) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	// GOWORK=off reads the file named on the command line alone, and
	// GOTOOLCHAIN=local keeps a newer "go" line from starting a download.
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	data, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("go %s: %s", strings.Join(args, " "), OneLine(string(exit.Stderr)))
		}
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// Workspace reads Go's own JSON, not a second parser for go.mod or go.work.
// Every local replacement is checked, including unused and transitive replaces.
func Workspace(ctx context.Context, root string, modules ...string) (GoWorkspace, error) {
	return workspace(ctx, root, "", nil, modules...)
}

// InTree reads patched metadata, relocating original absolute replacements
// before resolving them so discovery never reads the original module's files.
// The copy plan came from the checkout before the patch, so a patched file may
// name a module the tree holds none of: fill copies that repository path into
// the tree, from the checkout the tree was copied from, and the walk reads the
// module there.
func (w GoWorkspace) InTree(ctx context.Context, tree string, fill func(path string) error) (GoWorkspace, error) {
	return workspace(ctx, tree, w.root, fill, w.roots...)
}

// One lookup follows at most this many links, as Linux does (MAXSYMLINKS);
// filepath.EvalSymlinks would follow 255.
const maxReplacementLinks = 40

// components splits path text into its parts, keeping each "..". A link's text
// is followed one part at a time, so a ".." in it goes up from where the parts
// before it point, which is where the kernel goes up from.
func components(path string) []string {
	var parts []string
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return parts
}

func outside(path string) error {
	return fmt.Errorf("Go module %s is outside the repository", path)
}

// materialise copies a path the tree does not hold from the checkout it was
// copied from, and says whether it copied one. A tree copied before a fault's
// patch holds no file of a module the patch names.
func (w *GoWorkspace) materialise(path string) (bool, error) {
	if w.fill == nil {
		return false, nil
	}
	name, err := filepath.Rel(w.root, path)
	if err != nil {
		return false, err
	}
	return true, w.fill(name)
}

// relocate maps a path of the original checkout into this workspace's root,
// and refuses one outside the repository.
func (w *GoWorkspace) relocate(path string) (string, error) {
	if w.original != "" && filepath.IsAbs(path) && Within(w.original, path) {
		local, err := filepath.Rel(w.original, path)
		if err != nil {
			return "", err
		}
		path = filepath.Join(w.root, local)
	}
	if !Within(w.root, filepath.Clean(path)) {
		return "", outside(path)
	}
	return path, nil
}

// resolve follows a path one component at a time, as the kernel and
// filepath.EvalSymlinks do: a link's text stands in place of the link, and
// the components after it are read from where that text leads. Joining the
// text instead would clean away a ".." before the link it follows and read
// another module. As in the kernel, no component may follow one that is not
// a directory (ENOTDIR), and one lookup follows at most 40 links (ELOOP).
// Every link passed through is an input of the model, and so is every
// directory a ".." goes up from, since the kernel reads it, and
// every step stays inside the repository. An absolute target is measured
// against the repository boundary as text, which cleans a ".." in it, so a
// ".." there is refused rather than read where the kernel would follow a
// link.
func (w *GoWorkspace) resolve(path string) (string, error) {
	if w.links == nil {
		w.links, w.left = map[string]string{}, map[string]bool{}
	}
	path, err := w.relocate(path)
	if err != nil {
		return "", err
	}
	local, err := filepath.Rel(w.root, path)
	if err != nil {
		return "", err
	}
	current, rest := w.root, components(local)
	for followed := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		if part == ".." {
			if left, _ := filepath.Rel(w.root, current); left != "." {
				w.Inputs = append(w.Inputs, left)
				w.left[left] = true
			}
			current = filepath.Dir(current)
			if !Within(w.root, current) {
				return "", outside(current)
			}
			continue
		}
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			if filled, fillErr := w.materialise(next); fillErr != nil {
				return "", fillErr
			} else if filled {
				info, err = os.Lstat(next)
			}
		}
		if err != nil {
			return "", err
		}
		link, _ := filepath.Rel(w.root, next)
		if info.Mode()&os.ModeSymlink == 0 {
			if !info.IsDir() && len(rest) > 0 {
				return "", fmt.Errorf("Go replacement path %s: %s: %w", local, link, syscall.ENOTDIR)
			}
			current = next
			continue
		}
		followed++
		if followed > maxReplacementLinks {
			return "", fmt.Errorf("Go replacement path %s: symlink %s is past the kernel's limit of %d links: %w", local, link, maxReplacementLinks, syscall.ELOOP)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		destination, from := target, filepath.Dir(next)
		if filepath.IsAbs(target) {
			if slices.Contains(components(target), "..") {
				return "", fmt.Errorf("Go replacement symlink %s has an absolute target with a \"..\" component (%s); an absolute link target must hold none", link, target)
			}
			if target, err = w.relocate(target); err != nil {
				return "", err
			}
			if destination, err = filepath.Rel(from, target); err != nil {
				return "", err
			}
			if target, err = filepath.Rel(w.root, target); err != nil {
				return "", err
			}
			from = w.root
		}
		w.Inputs = append(w.Inputs, link)
		w.links[link] = destination
		current, rest = from, append(components(target), rest...)
	}
	return current, nil
}

// Resolve returns the repository-relative path the kernel reads name from,
// name being repository-relative too, and records each link it passes through
// and each directory a ".." goes up from, so a copy of the workspace leads
// where the kernel reads.
func (w *GoWorkspace) Resolve(name string) (string, error) {
	resolved, err := w.resolve(filepath.Join(w.root, name))
	if err != nil {
		return "", err
	}
	return filepath.Rel(w.root, resolved)
}

func workspace(ctx context.Context, root, original string, fill func(string) error, modules ...string) (GoWorkspace, error) {
	result := GoWorkspace{modulePaths: map[string]string{}, links: map[string]string{}, left: map[string]bool{}, fill: fill, roots: modules}
	root, err := filepath.Abs(root)
	if err != nil {
		return result, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return result, err
	}
	result.root, result.original = root, original
	resolve, relocate := result.resolve, result.relocate
	newest := func(v string) {
		if v != "" && (result.Go == "" || version.Compare("go"+v, "go"+result.Go) > 0) {
			result.Go = v
		}
	}
	var work struct {
		Go      string
		Use     []struct{ DiskPath string }
		Replace []struct{ Old, New modVersion }
	}
	if RegularFile(filepath.Join(root, "go.work")) {
		if err := goJSON(ctx, root, []string{"work", "edit", "-json", filepath.Join(root, "go.work")}, &work); err != nil {
			return result, err
		}
		newest(work.Go)
	}
	// Go looks a module version up in the go.work's replacements by its path
	// and version, then by its path alone, and reads a go.mod replacement only
	// when the go.work has none. A go.mod replacement the go.work stands over,
	// one of the same path and version or any of a path the go.work replaces
	// without a version, is neither read nor copied.
	workReplaced := map[string]bool{}
	for _, replace := range work.Replace {
		workReplaced[replace.Old.Path+"\x00"+replace.Old.Version] = true
	}
	overridden := func(path, version string) bool {
		return workReplaced[path+"\x00"] || workReplaced[path+"\x00"+version]
	}
	type goMod struct {
		Module  struct{ Path string }
		Go      string
		Replace []struct{ Old, New modVersion }
	}
	mods := map[string]goMod{}
	readMod := func(resolved string) (goMod, error) {
		if mod, ok := mods[resolved]; ok {
			return mod, nil
		}
		var mod goMod
		if err := goJSON(ctx, resolved, []string{"mod", "edit", "-json"}, &mod); err != nil {
			return mod, err
		}
		mods[resolved] = mod
		return mod, nil
	}
	// A module the workspace uses stands over every go.mod replacement of its
	// path, which Go then leaves unread, so the used paths are read before the
	// walk follows a replacement.
	used := map[string]bool{}
	for _, use := range work.Use {
		full := use.DiskPath
		if !filepath.IsAbs(full) {
			full = filepath.Join(root, full)
		}
		resolved, err := resolve(full)
		if err != nil {
			return result, err
		}
		mod, err := readMod(resolved)
		if err != nil {
			return result, err
		}
		used[mod.Module.Path] = true
	}
	seen := map[string]bool{}
	var visit func(string) (string, error)
	// replaced reads the directory a replacement names, from the directory of
	// the file that declares it, and records the declared path as an input.
	replaced := func(from, path string) (string, error) {
		target := path
		if !filepath.IsAbs(target) {
			target = filepath.Join(from, target)
		}
		target, err := relocate(target)
		if err != nil {
			return "", err
		}
		declared, _ := filepath.Rel(root, target)
		result.Inputs = append(result.Inputs, declared)
		return visit(target)
	}
	visit = func(directory string) (string, error) {
		full := directory
		if !filepath.IsAbs(full) {
			full = filepath.Join(root, full)
		}
		resolved, err := resolve(full)
		if err != nil {
			return "", err
		}
		local, err := filepath.Rel(root, resolved)
		if err != nil {
			return "", err
		}
		if seen[local] {
			return local, nil
		}
		seen[local] = true
		if fill != nil && !RegularFile(filepath.Join(resolved, "go.mod")) {
			// The tree holds part of this directory, copied for another
			// reason, but not the module the patch now names.
			if err := fill(local); err != nil {
				return "", err
			}
		}
		mod, err := readMod(resolved)
		if err != nil {
			return "", err
		}
		newest(mod.Go)
		result.Directories = append(result.Directories, local)
		result.modulePaths[local] = mod.Module.Path
		for _, replace := range mod.Replace {
			if replace.New.Version != "" || overridden(replace.Old.Path, replace.Old.Version) || used[replace.Old.Path] {
				continue
			}
			directory, err := replaced(resolved, replace.New.Path)
			if err != nil {
				return "", err
			}
			result.replacements = append(result.replacements, goReplacement{path: replace.Old.Path, version: replace.Old.Version, directory: directory})
		}
		return local, nil
	}
	for _, module := range modules {
		if _, err := visit(module); err != nil {
			return result, err
		}
	}
	// The root workspace's own modules come after the requested ones, so
	// Directories[0] stays the module the caller named.
	for _, use := range work.Use {
		if _, err := visit(use.DiskPath); err != nil {
			return result, err
		}
	}
	for _, replace := range work.Replace {
		entry := goReplacement{path: replace.Old.Path, version: replace.Old.Version, module: replace.New}
		if replace.New.Version == "" {
			directory, err := replaced(root, replace.New.Path)
			if err != nil {
				return result, err
			}
			entry = goReplacement{path: replace.Old.Path, version: replace.Old.Version, directory: directory}
		}
		result.workReplaces = append(result.workReplaces, entry)
	}
	if result.Go == "" {
		result.Go = "1.21"
	}
	slices.Sort(result.Inputs)
	result.Inputs = slices.Compact(result.Inputs)
	return result, nil
}

// CopyLinks preserves immediate link targets and relative link text. Absolute
// targets are re-rooted into the copy without flattening replacement chains.
// It creates each directory a ".." goes up from, which no copied module holds,
// so the copied links lead where the kernel reads. A file the tree copied
// through a link, such as the go.mod of a module under a linked directory,
// moves to where the kernel reads it before the link takes its place.
func (w GoWorkspace) CopyLinks(tree string) error {
	for _, name := range slices.Sorted(maps.Keys(w.left)) {
		if err := os.MkdirAll(filepath.Join(tree, name), 0o755); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(w.links)) {
		link := filepath.Join(tree, name)
		target := w.links[name]
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return err
		}
		if err := w.moveCopiedThrough(tree, name); err != nil {
			return err
		}
		if err := os.RemoveAll(link); err != nil {
			return err
		}
		if err := os.Symlink(target, link); err != nil {
			return err
		}
	}
	return nil
}

// moveCopiedThrough moves each file under tree/name, a copy made through the
// link name, to the path the kernel reads it from in the source, unless the
// tree holds that path already. Such a path has no link in it, so no link the
// tree writes later replaces it.
func (w GoWorkspace) moveCopiedThrough(tree, name string) error {
	copied := filepath.Join(tree, name)
	info, err := os.Lstat(copied)
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if err != nil {
		return err
	}
	return filepath.WalkDir(copied, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		local, err := filepath.Rel(tree, path)
		if err != nil {
			return err
		}
		read, err := w.Resolve(local)
		if err != nil {
			return err
		}
		moved := filepath.Join(tree, read)
		if _, err := os.Lstat(moved); !errors.Is(err, fs.ErrNotExist) {
			return err // nil: the tree copied the file where the kernel reads it too.
		}
		if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
			return err
		}
		return os.Rename(path, moved)
	})
}

// Write places a workspace at tree, naming each module directory under base:
// the tree's own copies for a scratch tree, the source modules for a caller
// that reads the repository in place, such as the Go package listing.
func (w GoWorkspace) Write(tree, base string) error {
	var text strings.Builder
	fmt.Fprintf(&text, "go %s\n\nuse (\n", w.Go)
	for _, module := range w.Directories {
		fmt.Fprintf(&text, "\t%s\n", strconv.Quote(filepath.ToSlash(filepath.Join(base, module))))
	}
	text.WriteString(")\n")
	replaced := map[string]string{}
	write := func(replacements []goReplacement) error {
		for _, replace := range replacements {
			if replace.directory != "" && w.modulePaths[replace.directory] == replace.path {
				continue // Workspace membership already resolves this identity locally.
			}
			if previous, ok := replaced[replace.key()]; ok {
				if previous != replace.target() {
					return fmt.Errorf("conflicting local replacements for %s %s", replace.path, replace.version)
				}
				continue
			}
			replaced[replace.key()] = replace.target()
			fmt.Fprintf(&text, "\nreplace %s", strconv.Quote(replace.path))
			if replace.version != "" {
				fmt.Fprintf(&text, " %s", replace.version)
			}
			if replace.directory == "" {
				fmt.Fprintf(&text, " => %s %s\n", strconv.Quote(replace.module.Path), replace.module.Version)
				continue
			}
			fmt.Fprintf(&text, " => %s\n", strconv.Quote(filepath.ToSlash(filepath.Join(base, replace.directory))))
		}
		return nil
	}
	// workspace() left out each go.mod replacement a go.work replacement
	// stands over, so no module and version is in both lists.
	if err := write(w.workReplaces); err != nil {
		return err
	}
	if err := write(w.replacements); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(tree, "go.work"), []byte(text.String()), 0o600)
}
