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

type GoWorkspace struct {
	Directories  []string
	Inputs       []string
	Missing      []string
	Go           string
	members      []string
	workReplaces []goReplacement
	rewrites     map[string][]goEdit
	links        map[string]string
	left         map[string]bool
	root         string
	original     string
	fill         func(string) ([]string, error)
	roots        []string
}

type modVersion struct{ Path, Version string }

type goReplacement struct {
	path, version string
	directory     string
	text          string
	module        modVersion
}

type goEdit struct {
	path, version string
	to, directory string
}

func (e goEdit) old() string {
	if e.version == "" {
		return e.path
	}
	return e.path + "@" + e.version
}

func goCommand(ctx context.Context, dir string, args []string, env ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local"), env...)
	data, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("go %s: %s", strings.Join(args, " "), OneLine(string(exit.Stderr)))
		}
		return nil, err
	}
	return data, nil
}

func goJSON(ctx context.Context, dir string, args []string, value any) error {
	data, err := goCommand(ctx, dir, args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func ModuleDirectory(root, directory string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	return moduleDirectory(root, directory, nil)
}

func moduleDirectory(root, directory string, record func(string)) (string, error) {
	root = filepath.Clean(root)
	full := directory
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, full)
	}
	full = filepath.Clean(full)
	if !Within(root, full) {
		return "", outside(directory)
	}
	info, err := os.Stat(full)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("Go working directory %s is not a directory", directory)
	}
	for dir := full; ; dir = filepath.Dir(dir) {
		pin := filepath.Join(dir, "go.mod")
		if record != nil {
			record(pin)
		}
		info, err := os.Stat(pin)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(pin)
			if err != nil {
				return "", err
			}
			if !Within(root, resolved) {
				name, _ := filepath.Rel(root, pin)
				return "", fmt.Errorf("Go module file %s resolves to %s, outside the repository", name, resolved)
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("Go module file %s is not a regular file", pin)
			}
			return filepath.Rel(root, dir)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if dir == root {
			return "", fmt.Errorf("Go working directory %s has %w", directory, errNoModule)
		}
	}
}

var errNoModule = errors.New("no enclosing go.mod within the repository")

func ToolsModule(root string) (string, error) {
	owner, err := ModuleDirectory(root, "tools")
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoModule) {
		return "", nil
	}
	return owner, err
}

func Workspace(ctx context.Context, root string, modules ...string) (GoWorkspace, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return GoWorkspace{}, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return GoWorkspace{}, err
	}
	owners := make([]string, 0, len(modules))
	for _, directory := range modules {
		full := directory
		if !filepath.IsAbs(full) {
			full = filepath.Join(root, full)
		}
		if link, err := linkOn(root, full); err != nil {
			return GoWorkspace{}, err
		} else if link != "" {
			name, _ := filepath.Rel(root, full)
			return GoWorkspace{}, memberUnderLink(name, link)
		}
		owner, err := moduleDirectory(root, directory, nil)
		if err != nil {
			return GoWorkspace{}, err
		}
		owners = append(owners, owner)
	}
	return workspace(ctx, root, "", nil, nil, owners...)
}

func (w GoWorkspace) InTree(ctx context.Context, tree string, fill func(path string) ([]string, error)) (GoWorkspace, error) {
	return workspace(ctx, tree, w.root, w.Directories, fill, w.roots...)
}

const maxReplacementLinks = 40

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

func linkOn(root, path string) (string, error) {
	local, err := filepath.Rel(root, filepath.Clean(path))
	if err != nil || !filepath.IsLocal(local) {
		return "", nil
	}
	current := root
	for _, part := range components(local) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return filepath.Rel(root, current)
		}
	}
	return "", nil
}

func memberUnderLink(member, link string) error {
	return fmt.Errorf("Go module %s is under the symbolic link %s: Go joins a workspace module's relative replacement paths to the path that names it, and a scratch tree names the module where the link leads, so the two could build different modules", member, link)
}

func linkedMember(root, module string, uses func() ([]string, error)) error {
	members := []string{module}
	tools, err := ToolsModule(root)
	if err != nil {
		return err
	}
	if tools != "" {
		members = append(members, tools)
	}
	used, err := uses()
	if err != nil {
		return err
	}
	for _, member := range append(members, used...) {
		full := member
		if !filepath.IsAbs(full) {
			full = filepath.Join(root, full)
		}
		link, err := linkOn(root, full)
		if err != nil {
			return err
		}
		if link != "" {
			name, _ := filepath.Rel(root, filepath.Clean(full))
			return memberUnderLink(name, link)
		}
	}
	return nil
}

func workUses(ctx context.Context, root string) ([]string, error) {
	if !RegularFile(filepath.Join(root, "go.work")) {
		return nil, nil
	}
	var work struct{ Use []struct{ DiskPath string } }
	if err := goJSON(ctx, root, []string{"work", "edit", "-json", filepath.Join(root, "go.work")}, &work); err != nil {
		return nil, err
	}
	var uses []string
	for _, use := range work.Use {
		uses = append(uses, use.DiskPath)
	}
	return uses, nil
}

func (w *GoWorkspace) materialise(path string) (bool, error) {
	if w.fill == nil {
		return false, nil
	}
	name, err := filepath.Rel(w.root, path)
	if err != nil {
		return false, err
	}
	return true, w.fillFrom(name)
}

func (w *GoWorkspace) fillFrom(name string) error {
	links, err := w.fill(name)
	if err != nil {
		return err
	}
	for _, link := range links {
		if _, err := w.resolve(filepath.Join(w.root, link)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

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

func (w *GoWorkspace) Resolve(name string) (string, error) {
	resolved, err := w.resolve(filepath.Join(w.root, name))
	if err != nil {
		return "", err
	}
	return filepath.Rel(w.root, resolved)
}

func (w *GoWorkspace) ModulePins() ([]string, error) {
	pins := make([]string, 0, 2*len(w.Directories))
	for _, dir := range w.Directories {
		for _, name := range [...]string{"go.mod", "go.sum"} {
			pin := filepath.Join(dir, name)
			read, err := w.Resolve(pin)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			pins = append(pins, pin)
			if err == nil && read != pin {
				pins = append(pins, read)
			}
		}
	}
	return pins, nil
}

func workspace(ctx context.Context, root, original string, reached []string, fill func(string) ([]string, error), modules ...string) (GoWorkspace, error) {
	result := GoWorkspace{rewrites: map[string][]goEdit{}, links: map[string]string{}, left: map[string]bool{}, fill: fill, roots: modules}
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
	type goMod struct {
		Module  struct{ Path string }
		Go      string
		Replace []struct{ Old, New modVersion }
	}
	mods := map[string]goMod{}
	filled := map[string]bool{}
	fillModule := func(local string) error {
		if fill == nil || filled[local] || slices.Contains(reached, local) {
			return nil
		}
		filled[local] = true
		return result.fillFrom(local)
	}
	module := func(resolved string, target bool) (string, error) {
		local, err := filepath.Rel(root, resolved)
		if err != nil {
			return "", err
		}
		if _, ok := mods[resolved]; ok {
			return local, nil
		}
		if err := fillModule(local); err != nil {
			return "", err
		}
		if target {
			if _, err := resolve(filepath.Join(resolved, "go.mod")); err != nil {
				return "", err
			}
		}
		var mod goMod
		if err := goJSON(ctx, resolved, []string{"mod", "edit", "-json", filepath.Join(resolved, "go.mod")}, &mod); err != nil {
			return "", err
		}
		mods[resolved] = mod
		result.Directories = append(result.Directories, local)
		return local, nil
	}
	missing := func(err error) bool {
		var lookup *fs.PathError
		if !errors.Is(err, fs.ErrNotExist) || !errors.As(err, &lookup) {
			return false
		}
		local, err := filepath.Rel(root, lookup.Path)
		if err != nil || !filepath.IsLocal(local) {
			return false
		}
		result.Missing = append(result.Missing, local)
		return true
	}
	target := func(from, path string) (string, error) {
		full := path
		if !filepath.IsAbs(full) {
			full = filepath.Join(from, full)
		}
		full, err := relocate(full)
		if err != nil {
			return "", err
		}
		declared, err := filepath.Rel(root, full)
		if err != nil {
			return "", err
		}
		result.Inputs = append(result.Inputs, declared)
		resolved, err := resolve(full)
		if err == nil {
			_, err = module(resolved, true)
		}
		if err != nil && !missing(err) {
			return "", err
		}
		return declared, nil
	}
	followed := map[string]bool{}
	member := func(directory string) (string, error) {
		full := directory
		if !filepath.IsAbs(full) {
			full = filepath.Join(root, full)
		}
		lexical, err := relocate(full)
		if err != nil {
			return "", err
		}
		resolved, err := resolve(lexical)
		if err != nil {
			return "", err
		}
		if link, err := linkOn(root, lexical); err != nil {
			return "", err
		} else if link != "" {
			name, _ := filepath.Rel(root, filepath.Clean(lexical))
			return "", memberUnderLink(name, link)
		}
		local, err := module(resolved, false)
		if err != nil || followed[local] {
			return local, err
		}
		followed[local] = true
		newest(mods[resolved].Go)
		replaces := mods[resolved].Replace
		rewritten := map[string]bool{}
		declared := make([]string, len(replaces))
		for i, replace := range replaces {
			if replace.New.Version != "" {
				continue
			}
			if declared[i], err = target(resolved, replace.New.Path); err != nil {
				return "", err
			}
			if filepath.IsAbs(replace.New.Path) {
				rewritten[replace.Old.Path] = true
			}
		}
		for i, replace := range replaces {
			if !rewritten[replace.Old.Path] {
				continue
			}
			edit := goEdit{path: replace.Old.Path, version: replace.Old.Version, to: replace.New.Path}
			switch {
			case replace.New.Version != "":
				edit.to += "@" + replace.New.Version
			case filepath.IsAbs(replace.New.Path):
				edit.directory = declared[i]
			}
			result.rewrites[local] = append(result.rewrites[local], edit)
		}
		return local, nil
	}
	var named []string
	for _, module := range modules {
		local, err := member(module)
		if err != nil {
			return result, err
		}
		named = append(named, local)
	}
	for _, use := range work.Use {
		local, err := member(use.DiskPath)
		if err != nil {
			return result, err
		}
		if !slices.Contains(result.members, local) {
			result.members = append(result.members, local)
		}
	}
	added := map[string]string{}
	for _, local := range named {
		if !slices.Contains(result.members, local) {
			result.members = append(result.members, local)
			added[local] = mods[filepath.Join(root, local)].Module.Path
		}
	}
	for _, replace := range work.Replace {
		entry := goReplacement{path: replace.Old.Path, version: replace.Old.Version, module: replace.New}
		if replace.New.Version == "" {
			declared, err := target(root, replace.New.Path)
			if err != nil {
				return result, err
			}
			if read, err := result.Resolve(declared); err == nil && replace.Old.Version == "" && added[read] == replace.Old.Path {
				continue
			}
			entry = goReplacement{path: replace.Old.Path, version: replace.Old.Version, directory: declared, text: replace.New.Path}
		}
		result.workReplaces = append(result.workReplaces, entry)
	}
	if result.Go == "" {
		result.Go = "1.21"
	}
	slices.Sort(result.Inputs)
	result.Inputs = slices.Compact(result.Inputs)
	slices.Sort(result.Missing)
	result.Missing = slices.Compact(result.Missing)
	return result, nil
}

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
		if err := os.RemoveAll(link); err != nil {
			return err
		}
		if err := os.Symlink(target, link); err != nil {
			return err
		}
	}
	return nil
}

func (w GoWorkspace) Write(tree, base string) error {
	name := func(directory string) string {
		full := filepath.Join(base, directory)
		if local, err := filepath.Rel(tree, full); err == nil && filepath.IsLocal(local) {
			return localPath(local)
		}
		return filepath.ToSlash(full)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "go %s\n\nuse (\n", w.Go)
	for _, member := range w.members {
		fmt.Fprintf(&text, "\t%s\n", strconv.Quote(name(member)))
	}
	text.WriteString(")\n")
	for _, replace := range w.workReplaces {
		fmt.Fprintf(&text, "\nreplace %s", strconv.Quote(replace.path))
		if replace.version != "" {
			fmt.Fprintf(&text, " %s", replace.version)
		}
		switch {
		case replace.directory == "":
			fmt.Fprintf(&text, " => %s %s\n", strconv.Quote(replace.module.Path), replace.module.Version)
		case filepath.IsAbs(replace.text):
			path, err := w.absoluteReplacement(replace.text, replace.directory, base)
			if err != nil {
				return err
			}
			fmt.Fprintf(&text, " => %s\n", strconv.Quote(filepath.ToSlash(path)))
		case base == tree:
			fmt.Fprintf(&text, " => %s\n", strconv.Quote(replace.text))
		default:
			fmt.Fprintf(&text, " => %s\n", strconv.Quote(filepath.ToSlash(filepath.Join(base, replace.directory))))
		}
	}
	// A staged go.work can retain a read-only mode or be a link. Replace
	// its directory entry without writing through it or changing its mode.
	tmp, err := os.CreateTemp(tree, ".go.work-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(text.String()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(tree, "go.work"))
}

func (w GoWorkspace) absoluteReplacement(path, directory, base string) (string, error) {
	source := w.root
	if w.original != "" && Within(w.original, path) {
		source = w.original
	}
	if source == base {
		return path, nil
	}
	suffix, ok := strings.CutPrefix(path, source)
	if ok && (suffix == "" || os.IsPathSeparator(suffix[0])) {
		rebased := base + suffix
		if filepath.Clean(rebased) == filepath.Join(base, directory) {
			return rebased, nil
		}
	}
	return "", fmt.Errorf("cannot relocate Go replacement %q without changing its spelling relative to %q", path, source)
}

func localPath(relative string) string {
	relative = filepath.ToSlash(relative)
	if relative == "." || relative == ".." || strings.HasPrefix(relative, "../") {
		return relative
	}
	return "./" + relative
}

func (w GoWorkspace) Mirror(ctx context.Context, tree string) error {
	for _, member := range slices.Sorted(maps.Keys(w.rewrites)) {
		edits := slices.Clone(w.rewrites[member])
		slices.SortStableFunc(edits, func(a, b goEdit) int {
			return strings.Compare(a.version, b.version)
		})
		args := []string{"mod", "edit"}
		for _, edit := range edits {
			args = append(args, "-dropreplace="+edit.old())
		}
		for _, edit := range edits {
			to := edit.to
			if edit.directory != "" {
				var err error
				to, err = w.absoluteReplacement(to, edit.directory, tree)
				if err != nil {
					return err
				}
			}
			args = append(args, "-replace="+edit.old()+"="+to)
		}
		directory := filepath.Join(tree, member)
		if _, err := goCommand(ctx, directory, append(args, filepath.Join(directory, "go.mod")), "GOFLAGS="); err != nil {
			return err
		}
	}
	return nil
}
